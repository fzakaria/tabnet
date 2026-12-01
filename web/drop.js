// Drop: pull-based file transfer between two tabs.
//
// Transfers happen in two steps: the sender posts metadata (id, name, size)
// without sending file bytes. If the receiver accepts, their tab fetches the
// file back from the sender, so a tab never buffers unsolicited files.
//
//   sender                                  receiver
//   POST /drop/offer {id, name, size}  ──►  show pending offer
//                    ◄──  POST /drop/take {id}       accepted; response is file bytes
//                    ◄──  POST /drop/decline {id}    declined
//   POST /drop/withdraw {id}           ──►  sender canceled offer
//
// Both sides verify request.from.addr against the offer's peer address so a
// third party who guesses or sees an offer ID can't claim or cancel it.

import { bodyJSON } from "./tabnet.js";

const OFFER_PATH = "/drop/offer";
const TAKE_PATH = "/drop/take";
const DECLINE_PATH = "/drop/decline";
const WITHDRAW_PATH = "/drop/withdraw";

// Limits: max file size, max pending incoming offers (total and per sender),
// max received files buffered in memory, and max concurrent outgoing offers.
const MAX_FILE_BYTES = 16 * 1024 * 1024;
const MAX_OFFERS = 8;
const MAX_OFFERS_PER_SENDER = 2;
const MAX_HELD = 8;
const MAX_OUTGOING = 8;

const MAX_ID_LENGTH = 64;
const MAX_NAME_LENGTH = 120;
const DEFAULT_NAME = "file";
const DEFAULT_TYPE = "application/octet-stream";

const HTTP_BAD_REQUEST = 400;
const HTTP_NOT_FOUND = 404;
const HTTP_TOO_LARGE = 413;
const HTTP_TOO_MANY = 429;

const BYTES_PER_KB = 1024;
const BYTES_PER_MB = 1024 * 1024;

// Outgoing offer states.
const Outgoing = Object.freeze({
  WAITING: "waiting",
  TAKEN: "taken",
  DECLINED: "declined",
  LEFT: "left",
});

// Status text shown for outgoing offers.
const OUTGOING_TEXT = Object.freeze({
  [Outgoing.WAITING]: "waiting for acceptance",
  [Outgoing.TAKEN]: "accepted and sent",
  [Outgoing.DECLINED]: "declined",
  [Outgoing.LEFT]: "recipient disconnected",
});

// Incoming offer states.
const Incoming = Object.freeze({
  OFFERED: "offered",
  RECEIVING: "receiving",
});

// Format byte count for display.
function formatSize(bytes) {
  if (bytes >= BYTES_PER_MB) {
    return `${(bytes / BYTES_PER_MB).toFixed(1)} MB`;
  }
  if (bytes >= BYTES_PER_KB) {
    return `${Math.ceil(bytes / BYTES_PER_KB)} KB`;
  }
  return `${bytes} bytes`;
}

// Sanitize a peer-supplied filename: strip path separators and control chars,
// and clamp length.
function cleanName(raw) {
  if (typeof raw !== "string") {
    return DEFAULT_NAME;
  }

  const name = raw.replaceAll(/[\\/\u0000-\u001f]/g, "_").slice(0, MAX_NAME_LENGTH);
  return name === "" ? DEFAULT_NAME : name;
}

// Parse JSON request body into a plain object, returning {} on invalid JSON.
function readObject(request) {
  try {
    const value = bodyJSON(request);
    return typeof value === "object" && value !== null ? value : {};
  } catch {
    return {};
  }
}

// Validate a peer-supplied offer ID.
function isId(value) {
  return typeof value === "string" && value.length > 0 && value.length <= MAX_ID_LENGTH;
}

// Display label for a peer; include node name if the user has multiple tabs.
function labelOf(peer) {
  return peer.login === peer.node ? peer.login : `${peer.login} (${peer.node})`;
}

// Create a list row action button.
function makeButton(text, className, onClick) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = className;
  button.textContent = text;
  button.addEventListener("click", onClick);
  return button;
}

// Create a list item with a text label and trailing action buttons.
function makeRow(text, buttons) {
  const item = document.createElement("li");

  const label = document.createElement("span");
  label.className = "file";
  label.textContent = text;

  item.append(label, ...buttons);
  return item;
}

export function mountDrop(network, badge) {
  const form = document.getElementById("drop-form");
  const to = document.getElementById("drop-to");
  const fileInput = document.getElementById("drop-file");
  const result = document.getElementById("drop-result");
  const offerList = document.getElementById("offers");
  const offersEmpty = document.getElementById("offers-empty");
  const inbox = document.getElementById("inbox");
  const inboxEmpty = document.getElementById("inbox-empty");
  const outgoingList = document.getElementById("outgoing");
  const outgoingEmpty = document.getElementById("outgoing-empty");

  // Pending incoming offers (metadata only): { id, from, addr, name, size, state }.
  let offers = [];

  // Accepted files held in memory: { from, name, bytes }.
  let held = [];

  // Outgoing offers keyed by ID: { id, file, addr, to, state }.
  const outgoing = new Map();

  // Accept an offer by fetching the file from the sender's tab.
  const accept = async (offer) => {
    if (held.length >= MAX_HELD) {
      result.textContent = "Save or discard a received file first (inbox is full).";
      return;
    }

    offer.state = Incoming.RECEIVING;
    drawOffers();

    try {
      const response = await network.fetch({ addr: offer.addr }, TAKE_PATH, {
        json: { id: offer.id },
      });
      if (!response.ok) {
        throw new Error("offer is no longer available");
      }

      // Verify received byte count matches the advertised offer size.
      if (response.body.length !== offer.size) {
        throw new Error("file size did not match offer");
      }

      held.push({ from: offer.from, name: offer.name, bytes: response.body });
      result.textContent = `Received ${offer.name} from ${offer.from}.`;
    } catch (error) {
      result.textContent = `Could not receive ${offer.name} from ${offer.from}: ${error.message}.`;
    }

    offers = offers.filter((other) => other !== offer);
    drawOffers();
    drawInbox();
  };

  // Decline an offer and notify the sender.
  const decline = (offer) => {
    offers = offers.filter((other) => other !== offer);
    drawOffers();

    // Ignore errors if the sender already closed their tab.
    network.fetch({ addr: offer.addr }, DECLINE_PATH, { json: { id: offer.id } }).catch(() => {});
  };

  // Render pending incoming offers.
  const drawOffers = () => {
    offerList.replaceChildren();
    offersEmpty.hidden = offers.length > 0;

    for (const offer of offers) {
      const text = `${offer.name} (${formatSize(offer.size)}) from ${offer.from}`;

      if (offer.state === Incoming.RECEIVING) {
        offerList.append(makeRow(`${text}: receiving...`, []));
        continue;
      }

      offerList.append(
        makeRow(text, [
          makeButton("Accept", "", () => accept(offer)),
          makeButton("Decline", "quiet", () => decline(offer)),
        ]),
      );
    }
  };

  // Render received files held in memory.
  const drawInbox = () => {
    inbox.replaceChildren();
    inboxEmpty.hidden = held.length > 0;

    for (const file of held) {
      const save = makeButton("Save", "", () => {
        // Force download as application/octet-stream instead of rendering inline.
        const url = URL.createObjectURL(new Blob([file.bytes], { type: DEFAULT_TYPE }));
        const link = document.createElement("a");
        link.href = url;
        link.download = file.name;
        link.click();
        URL.revokeObjectURL(url);
      });

      const discard = makeButton("Discard", "quiet", () => {
        held = held.filter((other) => other !== file);
        drawInbox();
      });

      const text = `${file.name} (${formatSize(file.bytes.length)}) from ${file.from}`;
      inbox.append(makeRow(text, [save, discard]));
    }
  };

  // Cancel an outgoing offer and notify the receiver.
  const withdraw = (offer) => {
    outgoing.delete(offer.id);
    drawOutgoing();

    // Ignore errors if the receiver already closed their tab.
    network.fetch({ addr: offer.addr }, WITHDRAW_PATH, { json: { id: offer.id } }).catch(() => {});
  };

  // Render outgoing offers.
  const drawOutgoing = () => {
    outgoingList.replaceChildren();
    outgoingEmpty.hidden = outgoing.size > 0;

    for (const offer of outgoing.values()) {
      const size = formatSize(offer.file.size);
      const text = `${offer.file.name} (${size}) to ${offer.to}: ${OUTGOING_TEXT[offer.state]}`;

      // Waiting offers can be withdrawn; completed ones can be cleared from the list.
      const button =
        offer.state === Outgoing.WAITING
          ? makeButton("Withdraw", "quiet", () => withdraw(offer))
          : makeButton("Clear", "quiet", () => {
              outgoing.delete(offer.id);
              drawOutgoing();
            });

      outgoingList.append(makeRow(text, [button]));
    }
  };

  // Refresh recipient dropdown as peers join and leave.
  const drawRecipients = () => {
    const chosen = to.value;
    to.replaceChildren();

    for (const peer of network.peers) {
      const option = document.createElement("option");
      option.value = peer.addr;
      option.textContent = labelOf(peer);
      to.append(option);
    }
    to.value = chosen;
    if (to.selectedIndex < 0 && to.options.length > 0) {
      to.selectedIndex = 0;
    }
  };

  // Clean up offers tied to peers that have gone offline.
  const dropClosedTabs = () => {
    const open = new Set(network.peers.map((peer) => peer.addr));

    const before = offers.length;
    offers = offers.filter((offer) => open.has(offer.addr));
    if (offers.length !== before) {
      drawOffers();
    }

    let changed = false;
    for (const offer of outgoing.values()) {
      if (offer.state !== Outgoing.WAITING || open.has(offer.addr)) {
        continue;
      }
      offer.state = Outgoing.LEFT;
      changed = true;
    }
    if (changed) {
      drawOutgoing();
    }
  };

  network.addEventListener("status", () => {
    drawRecipients();
    dropClosedTabs();
  });
  drawRecipients();

  // Receive an incoming file offer.
  network.route("POST", OFFER_PATH, (request) => {
    const { id, name, size } = readObject(request);
    const { login, addr } = request.from;

    if (!isId(id) || !Number.isInteger(size) || size <= 0) {
      return { status: HTTP_BAD_REQUEST, body: "invalid offer" };
    }
    if (size > MAX_FILE_BYTES) {
      return { status: HTTP_TOO_LARGE, body: "file exceeds size limit" };
    }

    const fromSender = offers.filter((offer) => offer.from === login).length;
    if (offers.length >= MAX_OFFERS || fromSender >= MAX_OFFERS_PER_SENDER) {
      return { status: HTTP_TOO_MANY, body: "recipient has too many pending offers" };
    }

    offers.push({
      id,
      from: login,
      addr,
      name: cleanName(name),
      size,
      state: Incoming.OFFERED,
    });
    drawOffers();
    badge.bump();
    return null;
  });

  // Handle offer withdrawal from the sender.
  network.route("POST", WITHDRAW_PATH, (request) => {
    const { id } = readObject(request);

    // Only the original sender may withdraw, and not once transfer is in progress.
    offers = offers.filter((offer) => {
      const isTheirs = offer.id === id && offer.addr === request.from.addr;
      return !isTheirs || offer.state === Incoming.RECEIVING;
    });
    drawOffers();
    return null;
  });

  // Look up a waiting outgoing offer matching both ID and recipient address.
  const waitingOfferFor = (request) => {
    const { id } = readObject(request);
    const offer = outgoing.get(id);

    if (!offer || offer.addr !== request.from.addr || offer.state !== Outgoing.WAITING) {
      return null;
    }
    return offer;
  };

  // Serve file bytes when the recipient accepts.
  network.route("POST", TAKE_PATH, async (request) => {
    const offer = waitingOfferFor(request);
    if (!offer) {
      return { status: HTTP_NOT_FOUND, body: "offer not found" };
    }

    // Mark taken before awaiting arrayBuffer() to prevent duplicate downloads.
    offer.state = Outgoing.TAKEN;
    drawOutgoing();

    return new Uint8Array(await offer.file.arrayBuffer());
  });

  // Handle rejection from the recipient.
  network.route("POST", DECLINE_PATH, (request) => {
    const offer = waitingOfferFor(request);
    if (!offer) {
      return { status: HTTP_NOT_FOUND, body: "offer not found" };
    }

    offer.state = Outgoing.DECLINED;
    drawOutgoing();
    return null;
  });

  // Submit a new outgoing file offer.
  form.addEventListener("submit", async (event) => {
    event.preventDefault();

    const file = fileInput.files[0];
    const peer = network.peers.find((candidate) => candidate.addr === to.value);
    if (!file || !peer) {
      result.textContent = "Select a recipient and a file.";
      return;
    }
    if (file.size === 0) {
      result.textContent = "Cannot send an empty file.";
      return;
    }
    if (file.size > MAX_FILE_BYTES) {
      result.textContent = `File is ${formatSize(file.size)} (limit is ${formatSize(MAX_FILE_BYTES)}).`;
      return;
    }
    if (outgoing.size >= MAX_OUTGOING) {
      result.textContent = "Withdraw or clear an existing offer first.";
      return;
    }

    // Record the offer before sending so a fast /drop/take isn't rejected.
    const offer = {
      id: crypto.randomUUID(),
      file,
      addr: peer.addr,
      to: labelOf(peer),
      state: Outgoing.WAITING,
    };
    outgoing.set(offer.id, offer);
    drawOutgoing();

    try {
      const response = await network.fetch(peer, OFFER_PATH, {
        json: { id: offer.id, name: file.name, size: file.size },
      });
      if (!response.ok) {
        throw new Error(new TextDecoder().decode(response.body));
      }

      result.textContent = `Offered ${file.name} to ${offer.to}.`;
      form.reset();
      drawRecipients();
    } catch (error) {
      outgoing.delete(offer.id);
      drawOutgoing();
      result.textContent = `Could not offer ${file.name} to ${offer.to}: ${error.message}.`;
    }
  });

  drawOffers();
  drawInbox();
  drawOutgoing();
}
