<p align="center">
  <img src="docs/img/mark.svg" width="64" height="64" alt="" />
</p>

<h1 align="center">tabnet</h1>

<p align="center">
  <b>A private network of browser tabs.</b>
</p>

<p align="center">
  <a href="#how-to-use-it">How to use it</a> ·
  <a href="#writing-an-app">Writing an app</a> ·
  <a href="#how-it-works">How it works</a> ·
  <a href="#self-hosting">Self-hosting</a> ·
  <a href="#development">Development</a> ·
  <a href="docs/design.md">Design</a>
</p>

<p align="center">
  <a href="https://tabnet.exe.xyz">tabnet.exe.xyz</a>
</p>

<p align="center">
  <a href="https://github.com/fzakaria/tabnet/actions/workflows/ci.yml"><img src="https://github.com/fzakaria/tabnet/actions/workflows/ci.yml/badge.svg?branch=main" alt="ci" /></a>
</p>

tabnet turns each browser tab into a Tailscale node. Sign in once and your tab
joins a private [headscale] tailnet where it can send HTTP requests to other
open tabs and serve requests back. Every incoming request carries the sender's
verified login from the network layer, so apps running inside the tailnet don't
need their own auth, sessions, or tokens.

Nothing is installed locally. Each tab runs [Tailscale]'s `tsnet` compiled to
WebAssembly, connected to a [headscale] coordination server, with WireGuard
traffic tunneled over WebSockets through a DERP relay that can't decrypt it.

## How to use it

1. Open the site and sign in with GitHub or exe.dev (whichever the server has
   enabled).
2. The page downloads the WebAssembly node (~8 MB gzipped) and joins the
   tailnet. Once connected, you'll see your tab's IP and everyone else who's
   online.
3. Try the built-in apps. Each one is a handful of HTTP routes served from the
   tab plus requests to peers:

| App   | Description                                                             |
| ----- | ----------------------------------------------------------------------- |
| Pages | Each tab serves an HTML page that can greet whoever loads it by name.   |
| Chat  | Sends each message from your tab to every other open tab.               |
| Drop  | Offer a file to a peer; their tab fetches it from yours if they accept. |
| Board | Shared canvas where each tab stores and serves its own drawing strokes. |

4. Close the tab to disconnect. Headscale removes the ephemeral node about a
   minute later, and anything the tab was serving disappears with it.

## Writing an app

Apps are plain JavaScript using the `Network` wrapper in
[web/tabnet.js](web/tabnet.js):

```js
// Handle requests from peers. `request.from` is populated by the network
// layer (WhoIs) and can't be spoofed by the caller.
network.route("POST", "/chat/message", (request) => {
  show(request.from.login, bodyJSON(request).text);
});

// Send a request to another tab.
await network.fetch(peer, "/chat/message", { json: { text: "hello" } });

// List online peers.
network.peers; // [{ login, node, addr, online }]
```

Aside from rate limiting and DOM rendering, that's all of Chat
([web/chat.js](web/chat.js)): no user table, no sessions, and no tokens.

## How it works

1. A single binary (`cmd/tabnet`, called the gate) handles the public origin. It
   serves the web UI, proxies Tailscale's control protocol to a child
   `headscale` process, and runs an embedded DERP relay.
2. When you sign in, the gate creates a headscale user for your login if needed
   and mints a single-use ephemeral preauth key.
3. The browser starts the WebAssembly node with that key. The node opens two
   WebSockets to the gate: one to headscale for peer discovery, and one to the
   DERP relay for WireGuard packets. Because browsers can't use UDP, tabs never
   connect directly.
4. Peer-to-peer requests are plain HTTP inside WireGuard inside the relay
   WebSocket. When a tab receives a request, its node runs `WhoIs` on the source
   IP and attaches the verified identity before calling the JS route handler.

See [docs/design.md](docs/design.md) for architecture details, benchmarks, and
known limitations.

## Self-hosting

On any x86-64 Linux host with systemd and root access:

```console
$ nix run github:fzakaria/tabnet#deploy -- <ssh host> <public url>
```

This copies `tabnet` and a static `headscale` binary to `/opt/tabnet` and starts
a systemd service listening on port 8000. Put an HTTPS reverse proxy in front of
it. On [exe.dev], the built-in proxy handles HTTPS:

```console
$ ssh exe.dev new --name tabnet
$ ssh exe.dev share port tabnet 8000
$ ssh exe.dev share set-public tabnet
$ nix run github:fzakaria/tabnet#deploy -- tabnet.exe.xyz https://tabnet.exe.xyz
```

| Variable             | Description                                                     |
| -------------------- | --------------------------------------------------------------- |
| `DOOR`               | Auth methods: `exe`, `github`, or `github,exe` (default: `exe`) |
| `MAX_NODES`          | Max concurrent online tabs across the network (default: `200`)  |
| `MAX_NODES_PER_USER` | Max concurrent online tabs per user (default: `4`)              |

The `exe` auth method trusts the identity headers injected by exe.dev's proxy,
so only enable it when port 8000 isn't directly reachable. The `github` method
requires a GitHub OAuth app with callback URL
`<public url>/door/github/callback` and credentials in `/etc/tabnet/github.env`:

```
GITHUB_CLIENT_ID=...
GITHUB_CLIENT_SECRET=...
```

## Development

```console
$ nix run .#dev      # run locally at http://localhost:8080
$ nix build          # build static tabnet binary with embedded web assets
$ nix flake check    # run tests and build the deploy bundle
$ nix fmt            # format Go, JS, HTML, CSS, Markdown, and Nix
$ nix run .#icons    # regenerate PNG icons and the link preview card from web/mark.svg
$ go run -tags ts_omit_logtail ./tools/load --help   # the load test in docs/design.md
```

`nix run .#dev` enables the `dev` login form, which accepts any username and
refuses to start on non-loopback addresses. Open the page in two browser
profiles, or a normal window and a private window, to test with two users.

Without Nix (requires `go` and `headscale` on `PATH`):

```console
$ ./tools/build-node.sh   # build web/node.wasm.gz and copy wasm_exec.js
$ go test ./...
$ go run ./cmd/tabnet
```

## Credits

Built on [Tailscale] (`tsnet`), [headscale], and Tailscale's DERP server, all of
which already had browser/WebAssembly support. tabnet puts them behind one
origin with an auth front end and a small `route`/`fetch` API for browser apps.

The sign-in buttons show GitHub's mark and exe.dev's pufferfish
(`web/door-exe.png`). Both belong to their owners and are not under this
repository's license.

## License

MIT. See [LICENSE](LICENSE).

[Tailscale]: https://github.com/tailscale/tailscale
[headscale]: https://github.com/juanfont/headscale
[exe.dev]: https://exe.dev
