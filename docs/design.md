# Design

tabnet is one program, the gate, with headscale as its child. This says
how a tab becomes a node, where the names on requests come from, what
was measured, and what is wrong with it.

## The pieces

```
the network's machine                           a browser
┌────────────────────────────────────┐          ┌──────────────────────────┐
│ the gate (cmd/tabnet), one address │          │ tab                      │
│                                    │  HTTPS   │                          │
│   /            the page, the node  │◄────────►│  the page (web/)         │
│   /door/...    the sign-in         │          │   └ apps: route, fetch   │
│   /api/join    a key for one node  │          │                          │
│                                    │ WebSocket│  the node (cmd/node):    │
│   /ts2021 ──► headscale (child,    │◄────────►│   Tailscale's client as  │
│               on loopback)         │          │   WebAssembly            │
│   /derp       the relay            │◄────────►│                          │
└────────────────────────────────────┘ WebSocket└──────────────────────────┘
```

Everything a tab talks to is behind the gate's one address. That keeps
the page's requests same-origin, which headscale's key endpoint needs
because it sends no CORS headers, and it fits a host that gives a
machine one public HTTPS port, as exe.dev does.

## The door

A door (`internal/gate/door.go`) proves who a visitor is. A gate has
one door or several, and there are three kinds:

- `github` is OAuth's web flow with no scopes. The identity is the
  account's login.
- `exe` reads the two headers exe.dev's proxy adds for a visitor who
  has signed in at exe.dev, sending the visitor there first if the
  headers are missing. The identity is the email address. The door is
  safe only where every request comes through that proxy.
- `dev` takes whatever name is typed, and refuses to be constructed for
  a public address.

Two doors must not give two people one login. An `exe` login is always
an email address and a `github` login never has an `@`, and each door
refuses an identity of the other's shape.

After the door, the gate holds the identity in a signed cookie. It
keeps no table of sessions.

## A tab becomes a node

The page posts to `/api/join`. The gate (`internal/gate/gate.go`):

1. turns the login into a headscale user name. Headscale wants a letter
   first and two characters at least, so `0day` becomes `x.0day`. No
   door yields a login beginning with `x.`, so the escaped name cannot
   be somebody's real one;
2. counts the nodes that are online, and refuses past the limit for the
   network or for this visitor;
3. makes the user if headscale has none, and asks headscale for a key:
   single-use, ephemeral, good for two minutes.

The page hands the key to the node (`web/tabnet.js`, `cmd/node`). The
node is `tsnet`, which compiles for `GOOS=js` unchanged. Three things
had to be arranged around it:

- tsnet checks that its state directory exists before it starts,
  although an ephemeral node with an in-memory store writes nothing. Go
  in a browser has a file system where every call fails, so the page
  gives it one directory.
- The build has the tag `ts_omit_logtail`. Without it tsnet wants log
  files, and uploads the node's log to Tailscale.
- A node in a browser times the relay by asking
  `https://<host>/derp/probe`, whatever port and scheme the relay has.
  A gate on a port of a developer's machine is not there, so the node's
  program sends those requests to the gate's own address
  (`internal/node/probe.go`).

The node's key is made in the tab and lives in the tab's memory. A
reload is a new node with a new address.

## Where the name on a request comes from

A request from Bob's tab to Alice's is plain HTTP to Alice's address on
the network, port 80. Underneath, it is WireGuard between the two nodes'
keys. Alice's node accepts a packet from Bob's address only if it was
encrypted with the key headscale lists for that address, and headscale
lists that key under the user the gate created when Bob signed in.

So when Alice's node asks itself who owns the source address (`WhoIs`),
the answer is the login Bob proved at the door. `cmd/node` attaches it
to the request as `from` before the page's handler runs. Bob's page has
no way to set it.

What this rests on:

- **The gate.** Whoever runs the gate can make a key for any name. The
  network's names are exactly as good as its operator and its door.
- **Headscale.** It tells each node which key belongs to which user.
  Tailscale has Tailnet Lock for not having to trust the coordination
  server; tabnet does not use it.

## The relay

Browsers have no UDP and cannot accept connections, so the usual
Tailscale path, two nodes finding each other directly, never happens.
Every packet goes through the relay (`internal/relay`), which is
Tailscale's DERP server reached over a WebSocket.

The relay sees which node sends to which and how many bytes. It does
not see content: packets are encrypted between the nodes. It asks
headscale about each node that connects and carries nothing for a node
headscale does not know.

No relay of Tailscale's is used. Headscale's relay map names one
region, the gate.

## The apps

An app registers routes and makes requests (`web/tabnet.js`). The four
on the site were written to different shapes of the same idea:

- **Pages** is request and response. The response depends on who asks.
- **Chat** is one tab telling all the others. Nobody holds the history.
- **Drop** is an offer and then a fetch in the other direction. The
  sender's tab offers a name and a size. If the receiving member
  accepts, their tab fetches the file from the sender's tab, so a tab
  never holds a file its member did not ask for. Each tab checks the
  address a request came from against the offer.
- **Board** is state spread over the tabs: each keeps its own member's
  strokes, and a new tab asks every other for theirs. A stroke fetched
  from Alice's tab is Alice's because her tab served it.

Everything a tab receives is a stranger's. The apps bound what they
accept (message length and rate, file size and count, points per
stroke), write names and text with `textContent`, and show a fetched
page in a sandboxed frame under a policy that loads nothing.

## Measured

On one machine, a 16-core desktop, with two headless Chromium browsers
and the gate on loopback. None of this says anything about a real
network.

- The node is 37 MB of WebAssembly, 8.4 MB compressed, which is what a
  visitor downloads.
- A round trip between two tabs, `GET /ping` through the relay and
  back, took 3 to 4 ms.
- A 300 KB file went from one tab to the other in under 4 s. The time
  was not measured more closely than that.
- The test that joins two nodes to a real headscale and fetches across
  the relay takes 5 to 11 s, most of it the two joins.

On the deployment at tabnet.exe.xyz, an exe.dev machine with 2 CPUs,
with two headless Chromium browsers on one desktop:

- exe.dev's proxy carries both WebSockets, the one to headscale and the
  one to the relay. Two tabs joined about 5 s after their pages opened.
- A round trip between the two tabs took 81 ms.
- A 2 MB file went from one tab to the other in about 7 s.
- The gate and headscale together held 28 MB of memory with nobody
  joined.

How many tabs one gate holds has not been measured.

## What is wrong with it

- **Every node learns of every other.** Headscale sends each node the
  full list of members and every change to it, so the work grows with
  the square of the count. `MAX_NODES` is 200 for that reason, and the
  number is a guess. A large network needs a coordination server that
  shows a node only the members it talks to.
- **Every member sees every other's login**, and with the `exe` door,
  their email address. One name is shown to every app. A network for
  strangers would want a different name per app.
- **The node's key is in the page.** A script injected into the page
  could use the node as its member. The page's content policy allows no
  script but the site's own, and that policy is the only thing in the
  way.
- **Every byte is relayed**, through the gate's one machine, which pays
  for the bandwidth and is the bottleneck.
- **Nothing persists.** A tab that closes takes its page, its inbox and
  its strokes with it. That is the design, and it rules out anything
  that has to be there tomorrow.
- **The node runs on the page's main thread.** WireGuard and a TCP
  stack share it with the page, and a large transfer makes the page
  stutter.
- **A request or a response is at most 32 MB**, held whole in memory on
  both sides. There is no streaming across the boundary between the
  node and the page.
- **Closing a node hangs** when the node is set to use the relay only,
  outside a browser (tailscale v1.106.1). The test leaves its nodes
  open for that reason. In a browser, closing the tab is the close.
- **Two of the doors have not met the real thing.** The `exe` door has
  not been used with a sign-in through exe.dev's proxy: the check of
  the deployment below signed its two tabs in with sessions made on the
  machine. The `github` door has only met a fake GitHub in its test.
