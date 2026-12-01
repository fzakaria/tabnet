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
  // The node's state goes too: the next sign-in may be as someone else.
  forgetNode();
  await fetch("/api/sign-out", { method: "POST", headers: GUARD_HEADERS });
}

// Where the node's state is kept: the tab's session storage, which
// survives a reload and is emptied when the tab closes. A reloaded tab
// then comes back as the node it was, with the same address, and a closed
// tab still leaves the network.
//
// Every key of the node's state starts with NODE_PREFIX and then the
// login, so that one visitor's node is never started as another's.
const NODE_PREFIX = "tabnet.node.";

// The key under which a tab keeps its own id, and the start of the name
// of the lock a tab holds on that id for as long as the tab is open.
const TAB_ID_KEY = "tabnet.tab";
const TAB_LOCK_PREFIX = "tabnet-tab-";

// How often, and how many times, a tab asks for the lock on its id before
// taking another tab to hold it. A reload asks while the page before it
// may not have let go yet.
const TAB_LOCK_ATTEMPTS = 10;
const TAB_LOCK_RETRY_MS = 100;

// Removes every node's state from the tab.
function forgetNode() {
  const keys = [];
  for (let index = 0; index < sessionStorage.length; index++) {
    keys.push(sessionStorage.key(index));
  }

  for (const key of keys) {
    if (key.startsWith(NODE_PREFIX)) {
      sessionStorage.removeItem(key);
    }
  }
}

// The storage the node is given for a login's state: get, set and remove
// over the tab's session storage (cmd/node's pageStorage).
function nodeStorage(login) {
  const prefix = `${NODE_PREFIX}${login}.`;

  return {
    get: (key) => sessionStorage.getItem(prefix + key),
    set: (key, value) => sessionStorage.setItem(prefix + key, value),
    remove: (key) => sessionStorage.removeItem(prefix + key),
  };
}

// Whether the tab has a node's state for a login.
function hasNode(login) {
  const prefix = `${NODE_PREFIX}${login}.`;

  for (let index = 0; index < sessionStorage.length; index++) {
    if (sessionStorage.key(index).startsWith(prefix)) {
      return true;
    }
  }
  return false;
}

// Asks once for the lock on a tab id, and keeps the lock until the tab
// goes if it is given. Resolves to whether it was given.
function lockTab(id) {
  return new Promise((resolve) => {
    navigator.locks.request(TAB_LOCK_PREFIX + id, { ifAvailable: true }, (lock) => {
      resolve(lock !== null);
      if (lock === null) {
        return undefined;
      }

      // A lock is held for as long as this promise is pending, which is
      // until the page is gone.
      return new Promise(() => {});
    });
  });
}

// Makes sure the node's state in this tab is this tab's alone.
//
// "Duplicate tab" copies session storage, the node's state with it, and
// two tabs running one node would take each other's place on the network
// in turn. Each tab holds a lock named after an id it keeps in session
// storage. A tab that finds its id locked by another tab is a copy, so it
// forgets the copied state and joins as a new node.
async function claimTab() {
  // Without locks a copy cannot be told from a reload. The state is kept:
  // reloads are common and duplicated tabs are not.
  if (!navigator.locks) {
    return;
  }

  let id = sessionStorage.getItem(TAB_ID_KEY);
  if (id) {
    for (let attempt = 0; attempt < TAB_LOCK_ATTEMPTS; attempt++) {
      if (await lockTab(id)) {
        return;
      }
      await new Promise((resolve) => setTimeout(resolve, TAB_LOCK_RETRY_MS));
    }

    // Another tab has held the id all this time: this tab is its copy.
    forgetNode();
  }

  id = crypto.randomUUID();
  sessionStorage.setItem(TAB_ID_KEY, id);
  await lockTab(id);
}

// Decode a request or response body as UTF-8 text.
export function bodyText(message) {
  return decoder.decode(message.body);
}

// Parse a request or response body as JSON.
export function bodyJSON(message) {
  return JSON.parse(bodyText(message));
}

// An IPv4 address as one number, for putting addresses in order.
function addressNumber(addr) {
  return addr.split(".").reduce((number, part) => number * 256 + Number(part), 0);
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
    await claimTab();
    const config = {
      controlURL: key.controlURL,
      authKey: key.authKey,
      hostname: key.hostname,
      store: nodeStorage(key.login),
      onStatus: (json) => {
        this.status = JSON.parse(json);
        this.dispatchEvent(new Event("status"));
      },
      onRequest: (request) => this.#serve(request),
    };

    // A tab that was here before starts as the node it was. If the state
    // it kept no longer starts a node, the tab joins as a new one.
    const wasHere = hasNode(key.login);
    try {
      this.#node = await globalThis.tabnetStart(config);
    } catch (error) {
      if (!wasHere) {
        throw error;
      }
      console.warn("tabnet: the kept node did not start, joining as a new one:", error);
      forgetNode();
      this.#node = await globalThis.tabnetStart(config);
    }
  }

  // Currently online peer tabs.
  get peers() {
    return (this.status.peers ?? []).filter((peer) => peer.online);
  }

  // The name a tab is listed under: the member's login, and a number
  // beside it only while the member has several tabs open.
  //
  // The number is the tab's place among that member's tabs in order of
  // address. Every tab sees the same addresses, so every tab gives a tab
  // the same number, and a tab calls itself what the others call it. The
  // name headscale gave the node is not shown: headscale numbers a node
  // once, when the node joins, so a tab kept its "-1" after the tab it was
  // told apart from had closed.
  label(member) {
    const own = this.status.self ? [this.status.self] : [];
    const tabs = [...own, ...this.peers]
      .filter((tab) => tab.login === member.login)
      .sort((left, right) => addressNumber(left.addr) - addressNumber(right.addr));

    const place = tabs.findIndex((tab) => tab.addr === member.addr);
    if (tabs.length <= 1 || place < 0) {
      return member.login;
    }
    return `${member.login} (tab ${place + 1})`;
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
