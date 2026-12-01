// Browser wrapper around the cmd/node WebAssembly binary:
//
//   network.route("POST", "/chat/message", (request) => ...)
//   await network.fetch(peer, "/chat/message", { json: ... })
//   request.from.login  // verified sender identity from WhoIs
//
// Loads node.wasm, requests a preauth key from /api/join, and bridges the
// Wasm callbacks into HTTP-style routes and status events.

// Required custom header on state-changing API requests (CSRF guard).
const GUARD_HEADERS = { "X-Tabnet": "1" };

// Wasm binary URL and dummy state directory path (matches cmd/node stateDir).
const NODE_URL = "/node.wasm";
const STATE_DIR = "/tabnet";

// POSIX mode bits for a 0700 directory (S_IFDIR | 0700).
const DIRECTORY_MODE = 0o040000 | 0o700;

// Timeout and poll interval while waiting for Wasm to register tabnetStart.
const ENTRY_TIMEOUT_MS = 10_000;
const ENTRY_POLL_MS = 20;

const HTTP_OK = 200;
const HTTP_NOT_FOUND = 404;
const HTTP_ERROR = 500;

const encoder = new TextEncoder();
const decoder = new TextDecoder();

// Fetch current session state: { doors, login, name, build }.
// login is empty when signed out; build is empty outside Nix builds.
export async function getSession() {
  const response = await fetch("/api/session");
  return response.json();
}

// Clear the session cookie.
export async function signOut() {
  await fetch("/api/sign-out", { method: "POST", headers: GUARD_HEADERS });
}

// Decode a request or response body as UTF-8 text.
export function bodyText(message) {
  return decoder.decode(message.body);
}

// Parse a request or response body as JSON.
export function bodyJSON(message) {
  return JSON.parse(bodyText(message));
}

// Stub fs.stat/fs.lstat so tsnet sees STATE_DIR as an existing directory.
// wasm_exec.js fails all FS calls by default; tsnet checks its state dir on
// startup even when using an in-memory store.
function provideStateDir() {
  const fs = globalThis.fs;

  const notFound = () => {
    const error = new Error("no such file");
    error.code = "ENOENT";
    return error;
  };

  // Minimal stat object matching what Go's syscall/fs layer reads.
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

// Instantiate and start node.wasm once; resolves when tabnetStart is defined.
let nodeLoading = null;
function loadNode() {
  if (nodeLoading) {
    return nodeLoading;
  }

  nodeLoading = (async () => {
    provideStateDir();

    const go = new globalThis.Go();
    const result = await WebAssembly.instantiateStreaming(fetch(NODE_URL), go.importObject);

    // go.run() never resolves because cmd/node blocks in select{}.
    go.run(result.instance);

    const deadline = Date.now() + ENTRY_TIMEOUT_MS;
    while (typeof globalThis.tabnetStart !== "function") {
      if (Date.now() > deadline) {
        throw new Error("Wasm node failed to initialize");
      }
      await new Promise((resolve) => setTimeout(resolve, ENTRY_POLL_MS));
    }
  })();

  return nodeLoading;
}

// Normalize a route handler's return value into { status, headers, body }.
// Accepts null/undefined, string, Uint8Array, full response object, or JSON value.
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

// Tailnet node wrapper for a single browser tab. Dispatches "status" events
// whenever node state or peer membership changes.
export class Network extends EventTarget {
  // Handle returned by tabnetStart: { fetch, close }.
  #node = null;

  // Route handlers keyed by "METHOD /path".
  #routes = new Map();

  // Latest status snapshot: { state, self, peers }.
  status = { state: "", self: null, peers: [] };

  // Login assigned to this tab by the server.
  login = "";

  // Request a preauth key, load node.wasm, and join the tailnet.
  async join(progress = () => {}) {
    progress("Requesting auth key...");
    const response = await fetch("/api/join", { method: "POST", headers: GUARD_HEADERS });
    if (!response.ok) {
      throw new Error((await response.text()).trim());
    }
    const key = await response.json();
    this.login = key.login;

    progress("Loading WebAssembly node (~8 MB)...");
    await loadNode();

    progress("Joining tailnet...");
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

  // Currently online peer tabs.
  get peers() {
    return (this.status.peers ?? []).filter((peer) => peer.online);
  }

  // Register a handler for an incoming peer request. request.from contains
  // the verified sender identity: { login, name, node, addr }.
  route(method, path, handler) {
    this.#routes.set(`${method} ${path}`, handler);
  }

  // Dispatch an incoming peer request to the matching route handler.
  async #serve(request) {
    const handler = this.#routes.get(`${request.method} ${request.path}`);
    if (!handler) {
      return { status: HTTP_NOT_FOUND, headers: {}, body: encoder.encode("not found") };
    }

    try {
      return toResponse(await handler(request));
    } catch (error) {
      console.error("tabnet: route handler error:", error);
      return { status: HTTP_ERROR, headers: {}, body: encoder.encode("internal error") };
    }
  }

  // Send an HTTP request to a peer tab over WireGuard.
  // init accepts method, headers, and either body (string/Uint8Array) or json.
  // Resolves to { ok, status, headers, body }.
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

  // Send the same request to every online peer, ignoring individual failures
  // (e.g., peers that closed their tab mid-request).
  async broadcast(path, init = {}) {
    const requests = this.peers.map((peer) => this.fetch(peer, path, init).catch(() => null));
    return Promise.all(requests);
  }
}
