// Drop: a file from one tab to another.
//
// The file is the request's body. The receiving tab holds it in memory,
// labelled with the sender's name as the network reported it, until its
// member saves or discards it.

const FILE_PATH = "/drop/file";

// The header that carries the file's name, percent-encoded.
const NAME_HEADER = "x-file-name";

// The limits: one file's size, how many files a tab holds, and how many
// of those may be from one sender.
const MAX_FILE_BYTES = 16 * 1024 * 1024;
const MAX_HELD = 8;
const MAX_HELD_PER_SENDER = 2;

const MAX_NAME_LENGTH = 120;
const DEFAULT_NAME = "file";
const DEFAULT_TYPE = "application/octet-stream";

const HTTP_TOO_LARGE = 413;
const HTTP_TOO_MANY = 429;

const BYTES_PER_KB = 1024;
const BYTES_PER_MB = 1024 * 1024;

// A size as a person reads one.
function formatSize(bytes) {
  if (bytes >= BYTES_PER_MB) {
    return `${(bytes / BYTES_PER_MB).toFixed(1)} MB`;
  }
  if (bytes >= BYTES_PER_KB) {
    return `${Math.ceil(bytes / BYTES_PER_KB)} KB`;
  }
  return `${bytes} bytes`;
}

// A file name from a stranger, reduced to something safe to show and to
// save under: no path, no control characters, not too long.
function cleanName(raw) {
  let name = DEFAULT_NAME;
  try {
    name = decodeURIComponent(raw ?? "");
  } catch {
    // Not percent-encoding: the default name stands.
  }

  name = name.replaceAll(/[\\/\u0000-\u001f]/g, "_").slice(0, MAX_NAME_LENGTH);
  return name === "" ? DEFAULT_NAME : name;
}

export function mountDrop(network, badge) {
  const form = document.getElementById("drop-form");
  const to = document.getElementById("drop-to");
  const fileInput = document.getElementById("drop-file");
  const result = document.getElementById("drop-result");
  const inbox = document.getElementById("inbox");
  const empty = document.getElementById("inbox-empty");

  // The files this tab holds: { from, name, type, bytes }.
  let held = [];

  // Draws the inbox from `held`.
  const drawInbox = () => {
    inbox.replaceChildren();
    empty.hidden = held.length > 0;

    for (const file of held) {
      const item = document.createElement("li");

      const label = document.createElement("span");
      label.className = "file";
      label.textContent = `${file.name} (${formatSize(file.bytes.length)}) from ${file.from}`;

      const save = document.createElement("button");
      save.type = "button";
      save.textContent = "Save";
      save.addEventListener("click", () => {
        // The type a stranger named is not used: the browser is handed
        // plain bytes and a download, never something to render.
        const url = URL.createObjectURL(new Blob([file.bytes], { type: DEFAULT_TYPE }));
        const link = document.createElement("a");
        link.href = url;
        link.download = file.name;
        link.click();
        URL.revokeObjectURL(url);
      });

      const discard = document.createElement("button");
      discard.type = "button";
      discard.className = "quiet";
      discard.textContent = "Discard";
      discard.addEventListener("click", () => {
        held = held.filter((other) => other !== file);
        drawInbox();
      });

      item.append(label, save, discard);
      inbox.append(item);
    }
  };

  // The choice of who to send to, redrawn as members come and go.
  const drawRecipients = () => {
    const chosen = to.value;
    to.replaceChildren();

    for (const peer of network.peers) {
      const option = document.createElement("option");
      option.value = peer.addr;
      option.textContent = peer.login === peer.node ? peer.login : `${peer.login} (${peer.node})`;
      to.append(option);
    }
    to.value = chosen;
    if (to.selectedIndex < 0 && to.options.length > 0) {
      to.selectedIndex = 0;
    }
  };
  network.addEventListener("status", drawRecipients);
  drawRecipients();

  // A file from another tab.
  network.route("POST", FILE_PATH, (request) => {
    const from = request.from.login;

    if (request.body.length > MAX_FILE_BYTES) {
      return { status: HTTP_TOO_LARGE, body: "the file is too large" };
    }
    const fromSender = held.filter((file) => file.from === from).length;
    if (held.length >= MAX_HELD || fromSender >= MAX_HELD_PER_SENDER) {
      return { status: HTTP_TOO_MANY, body: "their inbox is full" };
    }

    held.push({ from, name: cleanName(request.headers[NAME_HEADER]), bytes: request.body });
    drawInbox();
    badge.bump();
    return null;
  });

  form.addEventListener("submit", async (event) => {
    event.preventDefault();

    const file = fileInput.files[0];
    const peer = network.peers.find((candidate) => candidate.addr === to.value);
    if (!file || !peer) {
      result.textContent = "Pick a member and a file.";
      return;
    }
    if (file.size > MAX_FILE_BYTES) {
      result.textContent = `That file is ${formatSize(file.size)}; the limit is ${formatSize(MAX_FILE_BYTES)}.`;
      return;
    }

    result.textContent = `Sending ${file.name} to ${peer.login}.`;
    try {
      const response = await network.fetch(peer, FILE_PATH, {
        method: "POST",
        headers: { [NAME_HEADER]: encodeURIComponent(file.name) },
        body: new Uint8Array(await file.arrayBuffer()),
      });

      result.textContent = response.ok
        ? `Sent ${file.name} (${formatSize(file.size)}) to ${peer.login}.`
        : `${peer.login}'s tab refused it: ${new TextDecoder().decode(response.body)}.`;
    } catch (error) {
      result.textContent = `${peer.login}'s tab did not answer: ${error.message}`;
    }
  });
}
