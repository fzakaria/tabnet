//go:build js

// Command node is the network member a page runs: internal/node built
// for WebAssembly, with the handful of functions the page's scripts
// call.
//
// The program sets one global, tabnetStart(config), which returns a
// promise of the running node:
//
//	const node = await tabnetStart({
//	  controlURL, authKey, hostname,
//	  onStatus(json) { ... },              // the network, each time it changes
//	  async onRequest(request) { ... },    // a peer's request; returns a response
//	});
//	const response = await node.fetch(url, { method, headers, body });
//
// A request is { method, path, query, headers, body, from }, where from
// is the sender's identity as the network reports it. A response is
// { status, headers, body }. Bodies are Uint8Arrays.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall/js"
	"time"

	"tailscale.com/envknob"

	"github.com/fzakaria/tabnet/internal/node"
)

const (
	// stateDir is the directory tsnet is told to use. The page gives the
	// program a file system that has this one directory and nothing else
	// (web/tabnet.js).
	stateDir = "/tabnet"

	// maxBody is the largest request or response body a node takes from a
	// peer. The whole body is held in the tab's memory.
	maxBody = 32 << 20

	// fetchTimeout bounds one request to a peer, from dialing to the last
	// byte of the body.
	fetchTimeout = 60 * time.Second

	// handlerTimeout bounds how long the page's script may take to answer
	// a peer.
	handlerTimeout = 60 * time.Second

	// plainSchemePrefix marks a gate that is served without TLS, which is
	// the case on a developer's own machine only.
	plainSchemePrefix = "http://"

	// derpPlainKnob makes the relay client dial ws:// instead of wss://.
	derpPlainKnob = "TS_DEBUG_USE_DERP_HTTP"
)

func main() {
	js.Global().Set("tabnetStart", js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) != 1 {
			return rejected(errors.New("tabnetStart takes one config object"))
		}
		return promise(func() (any, error) { return start(args[0]) })
	}))

	// The program has to stay alive for the functions above to be
	// callable.
	select {}
}

// start joins the network with the page's config and returns the object
// the page keeps.
func start(config js.Value) (any, error) {
	controlURL := config.Get("controlURL").String()

	// A gate without TLS has a relay without TLS.
	if strings.HasPrefix(controlURL, plainSchemePrefix) {
		envknob.Setenv(derpPlainKnob, "true")
	}

	// The node times the relay with requests Go's default client makes,
	// to an address that leaves out the gate's port and assumes TLS.
	// The requests are sent to the gate's own address.
	probes, err := node.ProbeTransport(controlURL, http.DefaultTransport)
	if err != nil {
		return nil, err
	}
	http.DefaultClient.Transport = probes

	logf := func(format string, args ...any) {}
	if config.Get("verbose").Truthy() {
		logf = func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
	}

	n, err := node.Start(context.Background(), node.Config{
		ControlURL: controlURL,
		AuthKey:    config.Get("authKey").String(),
		Hostname:   config.Get("hostname").String(),
		Dir:        stateDir,
		Logf:       logf,
	})
	if err != nil {
		return nil, err
	}

	// Peers' requests go to the page's onRequest.
	onRequest := config.Get("onRequest")
	go func() {
		err := n.Serve(func(w http.ResponseWriter, r *http.Request, from node.Identity) {
			serve(onRequest, w, r, from)
		})
		if err != nil {
			fmt.Printf("tabnet: serve: %v\n", err)
		}
	}()

	// The network's changes go to the page's onStatus, as JSON.
	onStatus := config.Get("onStatus")
	go n.Watch(context.Background(), func(status node.Status) {
		encoded, err := json.Marshal(status)
		if err != nil {
			return
		}
		onStatus.Invoke(string(encoded))
	})

	client := n.Client()
	return map[string]any{
		"fetch": js.FuncOf(func(this js.Value, args []js.Value) any {
			if len(args) < 1 {
				return rejected(errors.New("fetch takes a URL"))
			}
			url := args[0].String()
			init := js.Undefined()
			if len(args) > 1 {
				init = args[1]
			}
			return promise(func() (any, error) { return fetch(client, url, init) })
		}),
		"close": js.FuncOf(func(this js.Value, args []js.Value) any {
			n.Close()
			return nil
		}),
	}, nil
}

// serve hands one peer's request to the page and writes what the page
// answers.
func serve(onRequest js.Value, w http.ResponseWriter, r *http.Request, from node.Identity) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}

	headers := map[string]any{}
	for name, values := range r.Header {
		headers[strings.ToLower(name)] = strings.Join(values, ", ")
	}

	request := map[string]any{
		"method":  r.Method,
		"path":    r.URL.Path,
		"query":   r.URL.RawQuery,
		"headers": headers,
		"body":    bytesToJS(body),
		"from": map[string]any{
			"login": from.Login,
			"name":  from.Name,
			"node":  from.Node,
			"addr":  from.Addr,
		},
	}

	ctx, cancel := context.WithTimeout(r.Context(), handlerTimeout)
	defer cancel()

	response, err := await(ctx, onRequest.Invoke(request))
	if err != nil {
		http.Error(w, "the page failed to answer", http.StatusInternalServerError)
		return
	}

	// Headers first, then the status, then the body.
	if responseHeaders := response.Get("headers"); responseHeaders.Type() == js.TypeObject {
		names := js.Global().Get("Object").Call("keys", responseHeaders)
		for i := 0; i < names.Length(); i++ {
			name := names.Index(i).String()
			w.Header().Set(name, responseHeaders.Get(name).String())
		}
	}

	status := http.StatusOK
	if s := response.Get("status"); s.Type() == js.TypeNumber {
		status = s.Int()
	}
	w.WriteHeader(status)

	if responseBody := response.Get("body"); responseBody.Truthy() {
		w.Write(bytesFromJS(responseBody))
	}
}

// fetch makes one request to a peer and returns { status, headers, body }.
func fetch(client *http.Client, url string, init js.Value) (any, error) {
	method := http.MethodGet
	var body io.Reader

	if init.Type() == js.TypeObject {
		if m := init.Get("method"); m.Type() == js.TypeString {
			method = m.String()
		}
		if b := init.Get("body"); b.Truthy() {
			body = bytes.NewReader(bytesFromJS(b))
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}

	if init.Type() == js.TypeObject {
		if headers := init.Get("headers"); headers.Type() == js.TypeObject {
			names := js.Global().Get("Object").Call("keys", headers)
			for i := 0; i < names.Length(); i++ {
				name := names.Index(i).String()
				request.Header.Set(name, headers.Get(name).String())
			}
		}
	}

	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()

	// One byte more than the limit is read, to tell a body at the limit
	// from one over it.
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(responseBody) > maxBody {
		return nil, errors.New("the peer's answer is too large")
	}

	headers := map[string]any{}
	for name, values := range response.Header {
		headers[strings.ToLower(name)] = strings.Join(values, ", ")
	}

	return map[string]any{
		"status":  response.StatusCode,
		"headers": headers,
		"body":    bytesToJS(responseBody),
	}, nil
}

// promise runs fn on its own goroutine and returns a JavaScript promise
// of its result.
func promise(fn func() (any, error)) js.Value {
	executor := js.FuncOf(func(this js.Value, args []js.Value) any {
		resolve, reject := args[0], args[1]
		go func() {
			value, err := fn()
			if err != nil {
				reject.Invoke(js.Global().Get("Error").New(err.Error()))
				return
			}
			resolve.Invoke(value)
		}()
		return nil
	})
	return js.Global().Get("Promise").New(executor)
}

// rejected is a promise that has already failed with err.
func rejected(err error) js.Value {
	return promise(func() (any, error) { return nil, err })
}

// await blocks until a JavaScript promise settles or ctx is done.
func await(ctx context.Context, value js.Value) (js.Value, error) {
	type settled struct {
		value js.Value
		err   error
	}
	done := make(chan settled, 1)

	onResolve := js.FuncOf(func(this js.Value, args []js.Value) any {
		done <- settled{value: args[0]}
		return nil
	})
	defer onResolve.Release()

	onReject := js.FuncOf(func(this js.Value, args []js.Value) any {
		done <- settled{err: fmt.Errorf("rejected: %s", args[0].Call("toString").String())}
		return nil
	})
	defer onReject.Release()

	// Promise.resolve takes a plain value as well as a promise, so a
	// handler that is not async still works.
	js.Global().Get("Promise").Call("resolve", value).Call("then", onResolve, onReject)

	select {
	case s := <-done:
		return s.value, s.err
	case <-ctx.Done():
		return js.Undefined(), ctx.Err()
	}
}

// bytesToJS copies bytes into a new Uint8Array.
func bytesToJS(b []byte) js.Value {
	array := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(array, b)
	return array
}

// bytesFromJS copies a Uint8Array's bytes out.
func bytesFromJS(array js.Value) []byte {
	b := make([]byte, array.Get("length").Int())
	js.CopyBytesToGo(b, array)
	return b
}
