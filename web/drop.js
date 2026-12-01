// Drop: a file from one tab to another, if the other tab's member wants
// the file.
//
// A drop has two halves. The sender's tab offers a name and a size, and
// sends no bytes. The receiving tab shows the offer, and if its member
// accepts, fetches the file back from the sender's tab. A tab therefore
// never holds a file its member did not ask for.
//
//   sender's tab                            receiver's tab
//   POST /drop/offer {id, name, size}  ──►  lists the offer
//                    ◄──  POST /drop/take {id}       accepted: the answer
//                                                    is the file
//                    ◄──  POST /drop/decline {id}    declined
//   POST /drop/withdraw {id}           ──►  the sender took the offer back
//
// Both tabs check the address a request came from against the address
// the offer was made to or from, so a third member who learns an offer's
// id can neither take the file nor cancel the offer.

import { bodyJSON } from "./tabnet.js";

const OFFER_PATH = "/drop/offer";
const TAKE_PATH = "/drop/take";
const DECLINE_PATH = "/drop/decline";
const WITHDRAW_PATH = "/drop/withdraw";

// The limits: one file's size, how many offers a tab lists and how many
// of those may be from one sender, how many accepted files a tab holds,
// and how many offers a tab may have out at once.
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

// Where an offer this tab made stands.
const Outgoing = Object.freeze({
  WAITING: "waiting",
  TAKEN: "taken",
  DECLINED: "declined",
  LEFT: "left",
});

// What the sender is told about each.
const OUTGOING_TEXT = Object.freeze({
  [Outgoing.WAITING]: "waiting for them to accept",
  [Outgoing.TAKEN]: "accepted and sent",
  [Outgoing.DECLINED]: "declined",
  [Outgoing.LEFT]: "their tab closed",
});

// Where an offer made to this tab stands.
const Incoming = Object.freeze({
  OFFERED: "offered",
  RECEIVING: "receiving",
});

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
  if (typeof raw !== "string") {
    return DEFAULT_NAME;
  }

  const name = raw.replaceAll(/[\\/\u0000-\u001f]/g, "_").slice(0, MAX_NAME_LENGTH);
  return name === "" ? DEFAULT_NAME : name;
}

// A request's body as an object, or an empty object if the body is not
// JSON or not an object. Every field is then checked where it is used.
function readObject(request) {
  try {
    const value = bodyJSON(request);
    return typeof value === "object" && value !== null ? value : {};
  } catch {
    return {};
  }
}

// Whether a stranger's offer id is one this tab will keep.
function isId(value) {
  return typeof value === "string" && value.length > 0 && value.length <= MAX_ID_LENGTH;
}

// A member as the lists name one: the login, and the tab's own name
// where the member has several tabs.
function labelOf(peer) {
  return peer.login === peer.node ? peer.login : `${peer.login} (${peer.node})`;
}

// A button for one row of a list.
function makeButton(text, className, onClick) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = className;
  button.textContent = text;
  button.addEventListener("click", onClick);
  return button;
}

// One row of a list: a label, then its buttons.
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

  // The offers made to this tab: { id, from, addr, name, size, state }.
  // An offer holds no bytes.
  let offers = [];

  // The files this tab's member accepted: { from, name, bytes }.
  let held = [];

  // The offers this tab made, by id: { id, file, addr, to, state }.
  const outgoing = new Map();

  // Accepts an offer: fetches the file from the sender's tab and holds
  // the file for the member to save.
  const accept = async (offer) => {
    if (held.length >= MAX_HELD) {
      result.textContent = "Save or discard a received file first: this tab holds no more.";
      return;
    }

    offer.state = Incoming.RECEIVING;
    drawOffers();

    try {
      const response = await network.fetch({ addr: offer.addr }, TAKE_PATH, {
        json: { id: offer.id },
      });
      if (!response.ok) {
        throw new Error("the offer is gone");
      }

      // The sender said how large the file is before the member chose.
      if (response.body.length !== offer.size) {
        throw new Error("the file is not the size that was offered");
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

  // Declines an offer and tells the sender's tab.
  const decline = (offer) => {
    offers = offers.filter((other) => other !== offer);
    drawOffers();

    // A sender whose tab has closed has nothing to be told.
    network.fetch({ addr: offer.addr }, DECLINE_PATH, { json: { id: offer.id } }).catch(() => {});
  };

  // Draws the offers made to this tab.
  const drawOffers = () => {
    offerList.replaceChildren();
    offersEmpty.hidden = offers.length > 0;

    for (const offer of offers) {
      const text = `${offer.name} (${formatSize(offer.size)}) from ${offer.from}`;

      if (offer.state === Incoming.RECEIVING) {
        offerList.append(makeRow(`${text}: receiving`, []));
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

  // Draws the files this tab holds.
  const drawInbox = () => {
    inbox.replaceChildren();
    inboxEmpty.hidden = held.length > 0;

    for (const file of held) {
      const save = makeButton("Save", "", () => {
        // The browser is handed plain bytes and a download, never
        // something to render.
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

  // Takes back an offer this tab made and tells the receiving tab.
  const withdraw = (offer) => {
    outgoing.delete(offer.id);
    drawOutgoing();

    // A receiver whose tab has closed has nothing to be told.
    network.fetch({ addr: offer.addr }, WITHDRAW_PATH, { json: { id: offer.id } }).catch(() => {});
  };

  // Draws the offers this tab made.
  const drawOutgoing = () => {
    outgoingList.replaceChildren();
    outgoingEmpty.hidden = outgoing.size > 0;

    for (const offer of outgoing.values()) {
      const size = formatSize(offer.file.size);
      const text = `${offer.file.name} (${size}) to ${offer.to}: ${OUTGOING_TEXT[offer.state]}`;

      // An offer still waiting can be taken back; a settled one is only
      // a line to clear.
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

  // The choice of who to offer to, redrawn as members come and go.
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

  // Settles the offers of tabs that have closed: an offer from a closed
  // tab cannot be accepted, and an offer to one will never be answered.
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

  // Another tab offers this tab a file.
  network.route("POST", OFFER_PATH, (request) => {
    const { id, name, size } = readObject(request);
    const { login, addr } = request.from;

    if (!isId(id) || !Number.isInteger(size) || size <= 0) {
      return { status: HTTP_BAD_REQUEST, body: "not an offer" };
    }
    if (size > MAX_FILE_BYTES) {
      return { status: HTTP_TOO_LARGE, body: "the file is too large" };
    }

    const fromSender = offers.filter((offer) => offer.from === login).length;
    if (offers.length >= MAX_OFFERS || fromSender >= MAX_OFFERS_PER_SENDER) {
      return { status: HTTP_TOO_MANY, body: "they have too many offers waiting" };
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

  // The sender's tab takes an offer back.
  network.route("POST", WITHDRAW_PATH, (request) => {
    const { id } = readObject(request);

    // Only the tab that made an offer may take the offer back, and not
    // while the file is on its way.
    offers = offers.filter((offer) => {
      const isTheirs = offer.id === id && offer.addr === request.from.addr;
      return !isTheirs || offer.state === Incoming.RECEIVING;
    });
    drawOffers();
    return null;
  });

  // The offer a request names, if this tab made that offer to the tab
  // the request came from and the offer is still waiting.
  const waitingOfferFor = (request) => {
    const { id } = readObject(request);
    const offer = outgoing.get(id);

    if (!offer || offer.addr !== request.from.addr || offer.state !== Outgoing.WAITING) {
      return null;
    }
    return offer;
  };

  // The receiving tab's member accepted: the answer is the file.
  network.route("POST", TAKE_PATH, async (request) => {
    const offer = waitingOfferFor(request);
    if (!offer) {
      return { status: HTTP_NOT_FOUND, body: "no such offer" };
    }

    // Settled before the file is read, so that a second request for the
    // same offer finds nothing waiting.
    offer.state = Outgoing.TAKEN;
    drawOutgoing();

    return new Uint8Array(await offer.file.arrayBuffer());
  });

  // The receiving tab's member declined.
  network.route("POST", DECLINE_PATH, (request) => {
    const offer = waitingOfferFor(request);
    if (!offer) {
      return { status: HTTP_NOT_FOUND, body: "no such offer" };
    }

    offer.state = Outgoing.DECLINED;
    drawOutgoing();
    return null;
  });

  // Offers the chosen file to the chosen member.
  form.addEventListener("submit", async (event) => {
    event.preventDefault();

    const file = fileInput.files[0];
    const peer = network.peers.find((candidate) => candidate.addr === to.value);
    if (!file || !peer) {
      result.textContent = "Pick a member and a file.";
      return;
    }
    if (file.size === 0) {
      result.textContent = "That file is empty.";
      return;
    }
    if (file.size > MAX_FILE_BYTES) {
      result.textContent = `That file is ${formatSize(file.size)}; the limit is ${formatSize(MAX_FILE_BYTES)}.`;
      return;
    }
    if (outgoing.size >= MAX_OUTGOING) {
      result.textContent = "Withdraw or clear one of your offers first.";
      return;
    }

    // Listed before the offer is sent: the receiving tab may answer
    // before the offer's own request returns.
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
