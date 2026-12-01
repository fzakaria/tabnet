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

- `tsnet` stats its state directory on startup even when its state is kept
  elsewhere. Go's default browser FS (`wasm_exec.js`) fails every call, so
  `web/tabnet.js` stubs `stat`/`lstat` for `/tabnet`.
- The Wasm binary is built with `-tags ts_omit_logtail` so `tsnet` doesn't try
  to write log files or upload logs to Tailscale.
- Browser nodes probe DERP latency via `https://<host>/derp/probe`, ignoring
  custom ports and plain `http://`. In local dev this fails and triggers CSP
  errors, so `internal/node/probe.go` rewrites `/derp/` probe requests to match
  the control URL's scheme and host.

### A reload is the same node

Node keys are generated in the tab, and the node's state is kept in the tab's
`sessionStorage` (`web/tabnet.js`, `internal/node/store.go`). Session storage
survives a reload and is emptied when the tab closes, so:

- a reloaded tab comes back as the node it was, with the same tailnet IP and
  the same name, in about 2 s where a first join takes about 5;
- a closed tab still leaves the network. Headscale removes its node about a
  minute later, since the preauth key is for an ephemeral node;
- a tab that comes back after its node was removed joins as a new node. The
  gate hands every page load a fresh key for that case.

The state is kept per login and cleared on sign-out. "Duplicate tab" copies
session storage, and two tabs running one node would take each other's place
in turn. Each tab therefore holds a Web Lock named after an id in its session
storage, and a tab that finds its id locked by another tab forgets the copied
state and joins as a new node.

A node with kept state does not tell headscale's client that it is ephemeral.
The client logs an ephemeral node out when the node is closed, which would
throw the node's place away.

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

### How many tabs

`tools/load` joins nodes to a local gate in steps and samples what the gate and
headscale use. The nodes are ordinary ones in one process, relay-only as a tab
is. The run below was on a Ryzen 7 7840U on 2026-11-30, and its rows are in
[load-2026-11-30.csv](load-2026-11-30.csv).

| nodes | CPU for one more join | headscale RSS | gate RSS | idle, both |
| ----- | --------------------- | ------------- | -------- | ---------- |
| 25    | 0.36 s                | 87 MB         | 39 MB    | 0.002 core |
| 50    | 0.45 s                | 131 MB        | 44 MB    | 0.003 core |
| 100   | 0.68 s                | 310 MB        | 54 MB    | 0.004 core |
| 200   | 1.86 s                | 814 MB        | 72 MB    | 0.006 core |
| 300   | 4.10 s                | 729 MB        | 93 MB    | 0.006 core |
| 400   | 7.04 s                | 1,556 MB      | 115 MB   | 0.008 core |

- **A join costs CPU that grows with the square of the network.** The six rows
  fit `0.29 s + 0.042 ms × nodes²` to within 12%. Headscale recomputes the map
  for every node on every change, as its FAQ says. Nearly all of the CPU is
  headscale's: at 400 nodes headscale had used 492 CPU seconds and the gate 15.
- **An idle network costs almost nothing**, and a request between two nodes
  took the same 0.5 ms at every size. Churn is what costs.
- **Memory is not the limit** on a machine with 8 GB.
- **A join takes 5.5 s of wall time at every size.** Most of that is a wait
  inside Tailscale's client, not load. It was not looked into.

Extrapolated from the fit, for the 2-CPU machine the site runs on. If every
visitor stays 5 minutes, a network of N tabs sees N/300 joins a second and as
many leaves. Two cores are full at about 190 tabs if a leave costs what a join
does, and at about 230 if a leave is free. With 2-minute visits the numbers
are 135 and 165, and with 10-minute visits 240 and 300. The default
`MAX_NODES` of 200 is therefore near the edge and not a cautious guess.
Past it, headscale's queue of maps grows faster than headscale empties it. At
1,000 nodes the fit puts one join at 42 CPU seconds.

What the extrapolation rests on, none of it measured:

- that a leave costs about what a join does. The tool cannot close a node
  (see `tsnet.Server.Close` below);
- that the machine's cores are as fast as the desktop's;
- that a tab keeps up. A tab's node is the same program as WebAssembly on the
  page's one thread, and at N tabs with 5-minute visits it is sent N/150 map
  changes a second.

## Known limitations

- **O(n²) peer updates.** Headscale pushes the full peer list and every change
  to every node. `MAX_NODES` defaults to 200, which the load test above puts
  near what two cores hold. Scaling further would require a coordination
  server with scoped peer visibility.
- **Shared global identity.** Every online user sees everyone else's login (or
  email address with the `exe` door) across all apps.
- **Node keys live in the tab's session storage.** Any XSS vulnerability would
  let injected script read them and act as the signed-in node; the page's CSP
  is the main defense. The browser may also write session storage to disk to
  restore a session.
- **A reload at the tab limit can be refused.** A visitor with
  `MAX_NODES_PER_USER` tabs open who reloads one is asked for a key like any
  page load, and the gate may still count the reloading tab's node as online
  and answer 429. A second reload a few seconds later gets through.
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
