// The network, as the page's scripts use it. An app needs three things
// and this module is those three:
//
//   network.route("POST", "/chat/message", (request) => ...)   serve
//   await network.fetch(peer, "/chat/message", { json: ... })  fetch
//   request.from.login                                         who sent it
//
// The node itself is cmd/node, compiled to WebAssembly. This module
// loads it, joins with a key from the gate, and turns its two callbacks
// into routes and events.

// The header the gate wants on every request that changes something.
const GUARD_HEADERS = { "X-Tabnet": "1" };

// Where the node is fetched from, and the directory the node is told is
// its own (cmd/node's stateDir).
const NODE_URL = "/node.wasm";
const STATE_DIR = "/tabnet";

// What stat() says a directory is: the file type bits of a mode.
const DIRECTORY_MODE = 0o040000 | 0o700;

// How long to wait for the node's program to define its entry point, and
// how often to look.
const ENTRY_TIMEOUT_MS = 10_000;
const ENTRY_POLL_MS = 20;

const HTTP_OK = 200;
const HTTP_NOT_FOUND = 404;
const HTTP_ERROR = 500;

const encoder = new TextEncoder();
const decoder = new TextDecoder();

// Who the gate says the visitor is, and which build the gate is:
// { doors, login, name, build }, with an empty login when nobody is
// signed in and an empty build when the gate was built outside Nix.
export async function getSession() {
  const response = await fetch("/api/session");
  return response.json();
}

// Ends the visitor's session at the gate.
export async function signOut() {
  await fetch("/api/sign-out", { method: "POST", headers: GUARD_HEADERS });
}

// The text of a request's or a response's body.
export function bodyText(message) {
  return decoder.decode(message.body);
}

// A request's or a response's body, parsed as JSON.
export function bodyJSON(message) {
  return JSON.parse(bodyText(message));
}

// Gives Go's runtime the one directory tsnet asks for. Go's loader
// (wasm_exec.js) has a file system in which every call fails; tsnet
// checks that its state directory exists before it starts, although
// the node keeps its state in memory and writes no file.
function provideStateDir() {
  const fs = globalThis.fs;

  const notFound = () => {
    const error = new Error("no such file");
    error.code = "ENOENT";
    return error;
  };

  // Every field Go reads from a stat result.
  const directory = {
    dev: 0,
    ino: 0,
    mode: DIRECTORY_MODE,
    nlink: 1,
    uid: 0,
    gid: 0,
    rdev: 0,
    size: 0,
    blksize: 0,
    blocks: 0,
    atimeMs: 0,
    mtimeMs: 0,
    ctimeMs: 0,
    isDirectory: () => true,
  };

  const stat = (path, callback) => {
    if (path === STATE_DIR) {
      callback(null, directory);
      return;
    }
    callback(notFound());
  };

  fs.stat = stat;
  fs.lstat = stat;
}

// Loads the node's program and runs it, once. Resolves when the program
// has defined its entry point, tabnetStart.
let nodeLoading = null;
function loadNode() {
  if (nodeLoading) {
    return nodeLoading;
  }

  nodeLoading = (async () => {
    provideStateDir();

    const go = new globalThis.Go();
    const result = await WebAssembly.instantiateStreaming(fetch(NODE_URL), go.importObject);

    // The program never returns: it stays to answer calls.
    go.run(result.instance);

    const deadline = Date.now() + ENTRY_TIMEOUT_MS;
    while (typeof globalThis.tabnetStart !== "function") {
      if (Date.now() > deadline) {
        throw new Error("the node did not start");
      }
      await new Promise((resolve) => setTimeout(resolve, ENTRY_POLL_MS));
    }
  })();

  return nodeLoading;
}

// A handler's return value as the { status, headers, body } the node
// writes. A handler may return a string, a Uint8Array, nothing at all,
// a whole response, or any other value, which is sent as JSON.
function toResponse(value) {
  if (value === undefined || value === null) {
    return { status: HTTP_OK, headers: {}, body: new Uint8Array() };
  }
  if (typeof value === "string") {
    return {
      status: HTTP_OK,
      headers: { "content-type": "text/plain; charset=utf-8" },
      body: encoder.encode(value),
    };
  }
  if (value instanceof Uint8Array) {
    return { status: HTTP_OK, headers: {}, body: value };
  }

  const isWholeResponse = typeof value.status === "number" && "body" in value;
  if (isWholeResponse) {
    const body = typeof value.body === "string" ? encoder.encode(value.body) : value.body;
    return { status: value.status, headers: value.headers ?? {}, body };
  }

  return {
    status: HTTP_OK,
    headers: { "content-type": "application/json" },
    body: encoder.encode(JSON.stringify(value)),
  };
}

// One tab's membership of the network. It fires "status" each time the
// tab's view of the network changes.
export class Network extends EventTarget {
  // The node's own object: { fetch, close }.
  #node = null;

  // Handlers by "METHOD /path".
  #routes = new Map();

  // The node's last report: { state, self, peers }.
  status = { state: "", self: null, peers: [] };

  // The login the network reports for this tab.
  login = "";

  // Joins: asks the gate for a key, loads the node and starts it. The
  // progress callback is told what is happening, for the page to show.
  async join(progress = () => {}) {
    progress("Asking the gate for a key.");
    const response = await fetch("/api/join", { method: "POST", headers: GUARD_HEADERS });
    if (!response.ok) {
      throw new Error((await response.text()).trim());
    }
    const key = await response.json();
    this.login = key.login;

    progress("Loading the node, about 8 MB.");
    await loadNode();

    progress("Joining the network.");
    this.#node = await globalThis.tabnetStart({
      controlURL: key.controlURL,
      authKey: key.authKey,
      hostname: key.hostname,
      onStatus: (json) => {
        this.status = JSON.parse(json);
        this.dispatchEvent(new Event("status"));
      },
      onRequest: (request) => this.#serve(request),
    });
  }

  // The other tabs that are open now.
  get peers() {
    return (this.status.peers ?? []).filter((peer) => peer.online);
  }

  // Serves a method and path. The handler gets the request, whose
  // `from` is the sender's identity as the network reports it:
  // { login, name, node, addr }.
  route(method, path, handler) {
    this.#routes.set(`${method} ${path}`, handler);
  }

  // Answers one peer's request with the route that matches.
  async #serve(request) {
    const handler = this.#routes.get(`${request.method} ${request.path}`);
    if (!handler) {
      return { status: HTTP_NOT_FOUND, headers: {}, body: encoder.encode("no such path") };
    }

    try {
      return toResponse(await handler(request));
    } catch (error) {
      console.error("tabnet: a handler failed:", error);
      return { status: HTTP_ERROR, headers: {}, body: encoder.encode("the handler failed") };
    }
  }

  // Makes a request to a peer. `init` may have a method, headers, and
  // either a body (a string or a Uint8Array) or `json`, a value to send
  // as JSON. Resolves to { ok, status, headers, body }.
  async fetch(peer, path, init = {}) {
    const headers = { ...(init.headers ?? {}) };
    let body = init.body;

    if (init.json !== undefined) {
      body = JSON.stringify(init.json);
      headers["content-type"] = "application/json";
    }
    if (typeof body === "string") {
      body = encoder.encode(body);
    }

    const method = init.method ?? (body ? "POST" : "GET");
    const response = await this.#node.fetch(`http://${peer.addr}${path}`, {
      method,
      headers,
      body,
    });

    response.ok = response.status >= HTTP_OK && response.status < 300;
    return response;
  }

  // Makes the same request to every peer, and resolves when each has
  // answered or failed. A peer that fails is skipped: tabs close.
  async broadcast(path, init = {}) {
    const requests = this.peers.map((peer) => this.fetch(peer, path, init).catch(() => null));
    return Promise.all(requests);
  }
}
