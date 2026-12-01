# Design

tabnet runs as a single server binary (`cmd/tabnet`, the gate) that supervises
`headscale` as a child process. This doc covers how a browser tab joins the
tailnet, where request identity comes from, performance measurements, and known
limitations.

## Architecture

```
server                                          browser
┌────────────────────────────────────┐          ┌──────────────────────────┐
│ tabnet (cmd/tabnet), single origin │          │ tab                      │
│                                    │  HTTPS   │                          │
│   /            web UI, node.wasm   │◄────────►│  web UI (web/)           │
│   /door/...    auth                │          │   └ apps: route, fetch   │
│   /api/join    issue preauth key   │          │                          │
│                                    │ WebSocket│  Wasm node (cmd/node):   │
│   /ts2021 ──► headscale (child,    │◄────────►│   Tailscale tsnet        │
│               loopback only)       │          │                          │
│   /derp       DERP relay           │◄────────►│                          │
└────────────────────────────────────┘ WebSocket└──────────────────────────┘
```

Everything a tab talks to lives behind one origin. That keeps browser fetches
same-origin (headscale's `/key` endpoint doesn't send CORS headers) and works on
hosts that expose only a single public HTTPS port, like exe.dev.

## Authentication (doors)

A `Door` (`internal/gate/door.go`) authenticates users. A gate can enable one or
more doors:

- `github`: standard GitHub OAuth web flow with no scopes; uses the GitHub login
  as the identity.
- `exe`: reads the identity headers added by exe.dev's reverse proxy,
  redirecting through `/__exe.dev/login` first if they aren't present. Uses the
  email address as the identity. Only safe when all traffic goes through
  exe.dev's proxy.
- `dev`: accepts any typed username. Refuses to initialize for non-loopback
  URLs.

Multiple doors must never collide on usernames. `exe` logins always contain `@`
and `github` logins never do, and each door rejects identities shaped like the
other.

After sign-in, the gate stores the identity in an HMAC-signed cookie instead of
keeping server-side session state.

## Joining the tailnet

When the page posts to `/api/join`, the gate (`internal/gate/gate.go`):

1. Maps the login to a valid headscale username. Headscale requires at least 2
   characters starting with an ASCII letter, so logins like `0day` are prefixed
   as `x.0day`. Raw logins starting with `x.` are rejected so escaped names can't
   collide with real ones.
2. Counts online nodes and rejects the request if the global or per-user limit
   is reached.
3. Creates the headscale user if it doesn't exist and mints a single-use,
   ephemeral preauth key valid for 2 minutes.

The page passes that key to the WebAssembly node (`web/tabnet.js`, `cmd/node`).
Tailscale's `tsnet` compiles to `GOOS=js GOARCH=wasm` without patches, with
three small workarounds:

- `tsnet` stats its state directory on startup even when using an in-memory
  store. Go's default browser FS (`wasm_exec.js`) fails every call, so
  `web/tabnet.js` stubs `stat`/`lstat` for `/tabnet`.
- The Wasm binary is built with `-tags ts_omit_logtail` so `tsnet` doesn't try
  to write log files or upload logs to Tailscale.
- Browser nodes probe DERP latency via `https://<host>/derp/probe`, ignoring
  custom ports and plain `http://`. In local dev this fails and triggers CSP
  errors, so `internal/node/probe.go` rewrites `/derp/` probe requests to match
  the control URL's scheme and host.

Node keys are generated in tab memory and never persisted. Reloading the tab
creates a new node with a new tailnet IP.

## Request identity

When Bob's tab fetches from Alice's tab, it sends plain HTTP to Alice's tailnet
IP on port 80. Underneath, WireGuard encrypts packets between the two nodes'
keys. Alice's node only accepts packets from Bob's IP if they were encrypted
with the key headscale published for that IP, and headscale tied that key to the
user the gate created when Bob signed in.

When Alice's node runs `WhoIs` on the source address, it gets Bob's login.
`cmd/node` attaches that as `request.from` before invoking the JS route handler.
Bob's tab can't forge it.

Trust boundaries:

- **The gate:** whoever operates the gate can mint keys for any user, so
  identities are only as trustworthy as the operator and enabled doors.
- **Headscale:** maps node public keys to users. tabnet does not use Tailnet
  Lock.

## Relay

Browsers have no UDP sockets and can't accept inbound connections, so direct
peer-to-peer WireGuard connections never happen. All packets flow through the
embedded DERP server (`internal/relay`) over WebSockets.

The relay sees source/destination node keys and byte counts, not payloads. It
verifies connecting nodes against headscale's `/verify` endpoint and refuses
unknown nodes. Tailscale's public DERP servers are disabled; the DERP map lists
only the gate itself.

## Apps

Each built-in app (`web/*.js`) exercises a different communication pattern on
top of `route` and `fetch`:

- **Pages**: simple request/response personalized by `request.from.login`.
- **Chat**: fan-out broadcast to all online tabs, with no history.
- **Drop**: two-step pull transfer. The sender posts metadata (`id`, `name`,
  `size`); only if the recipient accepts does their tab fetch the bytes back
  from the sender. Both sides validate `request.from.addr` against the offer so
  third parties can't claim or cancel someone else's transfer.
- **Board**: distributed state. Each tab stores its own strokes and serves them
  on `GET /board/strokes` when new tabs join. Attribution comes from the
  serving/sending tab's identity.

All incoming data is treated as untrusted. Apps enforce size, count, and rate
limits, render text via `textContent`, and display fetched pages inside a
sandboxed `iframe` with a strict `default-src 'none'` CSP.

## Measurements

Local loopback (16-core desktop, two headless Chromium instances, gate on
localhost):

- Wasm binary: 37 MB uncompressed, 8.4 MB gzipped.
- `GET /ping` round trip via DERP: 3–4 ms.
- 300 KB file transfer via Drop: under 4 s.
- `TestTwoNodes` (real headscale + two nodes + relayed fetch): 5–11 s, mostly
  node registration.

Deployed on `tabnet.exe.xyz` (2-vCPU exe.dev VM, two headless Chromium instances
on one desktop):

- exe.dev's proxy forwards both the headscale and DERP WebSockets. Both tabs
  joined in ~5 s from page load.
- `GET /ping` round trip: 81 ms.
- 2 MB file transfer via Drop: ~7 s.
- Idle server RSS (gate + headscale, 0 tabs): 28 MB.

Maximum concurrent tab capacity has not been benchmarked.

## Known limitations

- **O(n²) peer updates.** Headscale pushes the full peer list and every change
  to every node. `MAX_NODES` defaults to 200 as a conservative cap. Scaling
  further would require a coordination server with scoped peer visibility.
- **Shared global identity.** Every online user sees everyone else's login (or
  email address with the `exe` door) across all apps.
- **Node keys live in page memory.** Any XSS vulnerability would let injected
  script act as the signed-in node; the page's CSP is the main defense.
- **All traffic is relayed.** Every byte goes through the single gate server,
  which pays the bandwidth cost and is the throughput bottleneck.
- **No persistence.** Closing a tab drops its page, received files, and board
  strokes. That's by design, though it rules out persistent apps.
- **Main-thread execution.** The Wasm node (WireGuard + netstack TCP) runs on
  the page's main thread, so large transfers can cause UI jank.
- **32 MB body cap, no streaming.** Request and response bodies are buffered in
  memory across the Go/JS boundary.
- **`tsnet.Server.Close` hangs in relay-only mode** outside the browser
  (tailscale v1.106.1). `TestTwoNodes` leaves its test nodes open until process
  exit; in browsers, closing the tab tears everything down.
- **Limited live auth testing.** The `exe` door hasn't been exercised through a
  live exe.dev proxy login yet (deployment testing used locally minted session
  cookies), and the `github` door has only been tested against a mock OAuth
  server.
