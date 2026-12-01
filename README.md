<p align="center">
  <img src="docs/img/mark.svg" width="64" height="64" alt="" />
</p>

<h1 align="center">tabnet</h1>

<p align="center">
  <b>A private network whose members are browser tabs.</b>
</p>

<p align="center">
  <a href="#what-a-visitor-does">What a visitor does</a> ·
  <a href="#write-an-app">Write an app</a> ·
  <a href="#how-it-works">How it works</a> ·
  <a href="#run-your-own">Run your own</a> ·
  <a href="#hacking">Hacking</a> ·
  <a href="docs/design.md">Design</a>
</p>

<p align="center">
  <a href="https://tabnet.exe.xyz">tabnet.exe.xyz</a>
</p>

<p align="center">
  <a href="https://github.com/fzakaria/tabnet/actions/workflows/ci.yml"><img src="https://github.com/fzakaria/tabnet/actions/workflows/ci.yml/badge.svg?branch=main" alt="ci" /></a>
</p>

tabnet is a website where you sign in once, at the door, and your
browser tab becomes a node of a private network. The tab can make
requests to the other tabs and it can serve them. Every request a tab
receives comes with the name its sender signed in with, reported by the
network and not by the sender, so nothing on the network has a login
page of its own.

Nobody installs anything. The node is [Tailscale]'s client compiled to
WebAssembly, the network is a [headscale] one, and the traffic between
tabs is WireGuard carried over WebSockets by a relay that cannot read
it.

## What a visitor does

1. Open the site and sign in: with GitHub, or with exe.dev where the
   site runs there, or with either where the site offers both.
2. The page loads the node, about 8 MB, and joins. It then shows the
   tab's address on the network and everyone else whose tab is open.
3. Use the apps. Each one is a few routes served from the tab and a few
   requests to other tabs:

| app   | what it is                                                        |
| ----- | ----------------------------------------------------------------- |
| Pages | every member serves one page from their tab, which greets whoever |
|       | fetches it by name                                                |
| Chat  | a message goes from your tab to every open tab                    |
| Drop  | a file offered to one member, which leaves your tab if they       |
|       | accept                                                            |
| Board | a drawing made of the strokes each tab keeps and tells the others |

4. Close the tab to leave. The node is gone from the network about a
   minute later, and what the tab was serving goes with it.

## Write an app

An app is JavaScript in the page. The network gives it three things
([web/tabnet.js](web/tabnet.js)):

```js
// Serve. `request.from` is who sent the request, as the network
// reports it. The sender cannot choose it.
network.route("POST", "/chat/message", (request) => {
  show(request.from.login, bodyJSON(request).text);
});

// Fetch from another tab.
await network.fetch(peer, "/chat/message", { json: { text: "hello" } });

// See who is here.
network.peers; // [{ login, node, addr, online }]
```

That is all of Chat apart from its limits and its drawing
([web/chat.js](web/chat.js)). There is no account table, no session and
no token in it.

## How it works

1. One program, the gate, is the whole network's public side. It serves
   the page, and behind the same address it forwards the node protocol
   to headscale and relays the nodes' traffic.
2. A visitor signs in at the gate's door. The gate makes a headscale
   user of that name if there is none, and gives the tab a single-use
   key for one ephemeral node of that user.
3. The page starts the node with the key. The node holds one WebSocket
   to headscale, for the list of members, and one to the relay, for
   packets. A browser has no UDP, so two tabs never connect directly.
4. A request from one tab to another is HTTP inside WireGuard inside
   the relay's WebSocket. The serving tab asks its own node who owns
   the source address, and hands the request to the page with the
   answer attached.

[docs/design.md](docs/design.md) has the details, what was measured,
and what is wrong with it.

## Run your own

On any x86-64 Linux machine with systemd and root:

```console
$ nix run github:fzakaria/tabnet#deploy -- <ssh host> <public address>
```

That copies the gate and headscale over and starts the gate, which
serves on port 8000. Put HTTPS in front of the port and open the
address. On [exe.dev], whose proxy is the HTTPS:

```console
$ ssh exe.dev new --name tabnet
$ ssh exe.dev share port tabnet 8000
$ ssh exe.dev share set-public tabnet
$ nix run github:fzakaria/tabnet#deploy -- tabnet.exe.xyz https://tabnet.exe.xyz
```

| variable             | what it sets                                   |
| -------------------- | ---------------------------------------------- |
| `DOOR`               | how visitors sign in: `exe`, `github`, or both |
|                      | as `github,exe`; `exe` unless named            |
| `MAX_NODES`          | the most tabs on the network at once, 200      |
| `MAX_NODES_PER_USER` | the most tabs of one visitor at once, 4        |

The `exe` door trusts the identity headers exe.dev's proxy adds, so it
is only for a machine nothing reaches except through that proxy. The
`github` door needs an OAuth app whose redirect URI is
`<public address>/door/github/callback`, and its two secrets in
`/etc/tabnet/github.env` on the machine:

```
GITHUB_CLIENT_ID=...
GITHUB_CLIENT_SECRET=...
```

## Hacking

```console
$ nix run .#dev      # the network on this machine, at http://localhost:8080
$ nix build          # the gate, one static file with the site inside
$ nix flake check    # the tests, and the bundle a deploy copies
$ nix fmt            # before committing
$ nix run .#icons    # the icons again, after web/mark.svg changes
```

`nix run .#dev` has a door that believes any name, and it refuses to
start anywhere but on a loopback address. Open the page in two browser
profiles, or in one ordinary window and one private one, to be two
people.

Without Nix, with Go and headscale on `PATH`:

```console
$ ./tools/build-node.sh   # the node, into web/
$ go test ./...
$ go run ./cmd/tabnet
```

## Credits

The node is [Tailscale]'s client, the coordination server is
[headscale], and the relay is Tailscale's DERP server. Each of them
supported browsers before this project asked: tabnet is those three
pieces behind one address, a door in front, and a page that calls the
node `route` and `fetch`.

## License

MIT, please see [LICENSE](LICENSE).

[Tailscale]: https://github.com/tailscale/tailscale
[headscale]: https://github.com/juanfont/headscale
[exe.dev]: https://exe.dev
