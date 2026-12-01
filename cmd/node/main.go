//go:build js

// Command node builds internal/node for WebAssembly and exposes a small JS API.
//
// It defines a single global function, tabnetStart(config), which returns a
// Promise resolving to a running node handle:
//
//	const node = await tabnetStart({
//	  controlURL, authKey, hostname,
//	  onStatus(json) { ... },              // called when node/peer state changes
//	  async onRequest(request) { ... },    // handles incoming peer HTTP requests
//	});
//	const response = await node.fetch(url, { method, headers, body });
//
// Requests have the shape { method, path, query, headers, body, from }, where
// from is the sender's WhoIs identity. Responses have { status, headers, body }.
// Bodies are Uint8Arrays.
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
	"tailscale.com/ipn"

	"github.com/fzakaria/tabnet/internal/node"
)

const (
	// stateDir is passed to tsnet. web/tabnet.js stubs fs.stat for this path.
	stateDir = "/tabnet"

	// maxBody caps buffered request and response bodies in tab memory.
	maxBody = 32 << 20

	// fetchTimeout bounds a single outbound peer request.
	fetchTimeout = 60 * time.Second

	// handlerTimeout bounds how long a JS route handler may take to respond.
	handlerTimeout = 60 * time.Second

	// plainSchemePrefix identifies a local dev server running without TLS.
	plainSchemePrefix = "http://"

	// derpPlainKnob instructs Tailscale's DERP client to dial ws:// instead of wss://.
	derpPlainKnob = "TS_DEBUG_USE_DERP_HTTP"
)

func main() {
	js.Global().Set("tabnetStart", js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) != 1 {
			return rejected(errors.New("tabnetStart expects one config object"))
		}
		return promise(func() (any, error) { return start(args[0]) })
	}))

	// Keep the Go runtime alive so exported JS callbacks remain callable.
	select {}
}

// pageStorage is the page's storage for the node's state: a JavaScript
// object with get, set and remove, over the tab's session storage
// (web/tabnet.js).
type pageStorage struct {
	object js.Value
}

func (p pageStorage) Get(key string) (string, bool) {
	// The page answers null for a key that is not there.
	value := p.object.Call("get", key)
	if value.Type() != js.TypeString {
		return "", false
	}
	return value.String(), true
}

func (p pageStorage) Set(key, value string) { p.object.Call("set", key, value) }

func (p pageStorage) Remove(key string) { p.object.Call("remove", key) }

// start joins the tailnet using config and returns the JS node handle.
func start(config js.Value) (any, error) {
	controlURL := config.Get("controlURL").String()

	if strings.HasPrefix(controlURL, plainSchemePrefix) {
		envknob.Setenv(derpPlainKnob, "true")
	}

	// Rewrite DERP latency probes to match controlURL's scheme and port.
	probes, err := node.ProbeTransport(controlURL, http.DefaultTransport)
	if err != nil {
		return nil, err
	}
	http.DefaultClient.Transport = probes

	logf := func(format string, args ...any) {}
	if config.Get("verbose").Truthy() {
		logf = func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
	}

	// The page may give the node somewhere to keep its state, so that a
	// reload of the tab comes back as the same node. Without it every
	// start is a new node.
	var store ipn.StateStore
	if storage := config.Get("store"); storage.Type() == js.TypeObject {
		store = node.NewStore(pageStorage{storage})
	}

	n, err := node.Start(context.Background(), node.Config{
		ControlURL: controlURL,
		AuthKey:    config.Get("authKey").String(),
		Hostname:   config.Get("hostname").String(),
		Dir:        stateDir,
		Store:      store,
		Logf:       logf,
	})
	if err != nil {
		return nil, err
	}

	onRequest := config.Get("onRequest")
	go func() {
		err := n.Serve(func(w http.ResponseWriter, r *http.Request, from node.Identity) {
			serve(onRequest, w, r, from)
		})
		if err != nil {
			fmt.Printf("tabnet: serve: %v\n", err)
		}
	}()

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
				return rejected(errors.New("fetch requires a URL"))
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

// serve forwards an incoming peer request to the JS onRequest callback and
// writes its response back to w.
func serve(onRequest js.Value, w http.ResponseWriter, r *http.Request, from node.Identity) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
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
		http.Error(w, "handler failed", http.StatusInternalServerError)
		return
	}

	// Set headers before WriteHeader.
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

// fetch performs an HTTP request to a peer and returns { status, headers, body }.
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

	// Read maxBody+1 bytes to detect responses exceeding maxBody.
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(responseBody) > maxBody {
		return nil, errors.New("response body too large")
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

// promise runs fn in a goroutine and returns a JS Promise for its result.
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

// rejected returns an immediately rejected JS Promise with err.
func rejected(err error) js.Value {
	return promise(func() (any, error) { return nil, err })
}

// await blocks until a JS value or Promise settles, or until ctx is canceled.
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

	// Promise.resolve wraps plain values so synchronous handlers work too.
	js.Global().Get("Promise").Call("resolve", value).Call("then", onResolve, onReject)

	select {
	case s := <-done:
		return s.value, s.err
	case <-ctx.Done():
		return js.Undefined(), ctx.Err()
	}
}

// bytesToJS copies a Go byte slice into a new JS Uint8Array.
func bytesToJS(b []byte) js.Value {
	array := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(array, b)
	return array
}

// bytesFromJS copies a JS Uint8Array into a Go byte slice.
func bytesFromJS(array js.Value) []byte {
	b := make([]byte, array.Get("length").Int())
	js.CopyBytesToGo(b, array)
	return b
}
