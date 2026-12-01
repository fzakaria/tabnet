// Chat: a message goes from one tab to every tab that is open.
//
// There is no server and no history. The name beside a message is the
// one the network reported for its sender; the sender does not put a
// name in the message at all.

import { bodyJSON } from "./tabnet.js";

const MESSAGE_PATH = "/chat/message";

// The longest message, and how many the page keeps on screen.
const MAX_MESSAGE_LENGTH = 500;
const MAX_MESSAGES_SHOWN = 200;

// The least time between two messages from one member. A message sooner
// than that is refused.
const MIN_INTERVAL_MS = 300;

const HTTP_BAD_REQUEST = 400;
const HTTP_TOO_MANY = 429;

export function mountChat(network, badge) {
  const list = document.getElementById("messages");
  const form = document.getElementById("chat-form");
  const input = document.getElementById("chat-text");

  // When each member last sent a message, by login.
  const lastSent = new Map();

  // Adds a message to the list, and keeps the list scrolled to its end.
  const append = (who, text, mine) => {
    const item = document.createElement("li");
    if (mine) {
      item.className = "mine";
    }

    const name = document.createElement("span");
    name.className = "who";
    name.textContent = who;

    item.append(name, document.createTextNode(text));
    list.append(item);

    while (list.children.length > MAX_MESSAGES_SHOWN) {
      list.firstElementChild.remove();
    }
    list.scrollTop = list.scrollHeight;
  };

  // A message from another tab.
  network.route("POST", MESSAGE_PATH, (request) => {
    const login = request.from.login;

    const now = Date.now();
    if (now - (lastSent.get(login) ?? 0) < MIN_INTERVAL_MS) {
      return { status: HTTP_TOO_MANY, body: "slow down" };
    }
    lastSent.set(login, now);

    const text = bodyJSON(request).text;
    if (typeof text !== "string" || text.length === 0 || text.length > MAX_MESSAGE_LENGTH) {
      return { status: HTTP_BAD_REQUEST, body: "not a message" };
    }

    append(login, text, false);
    badge.bump();
    return null;
  });

  form.addEventListener("submit", (event) => {
    event.preventDefault();

    const text = input.value.trim();
    if (text === "") {
      return;
    }
    input.value = "";

    append(network.login, text, true);
    network.broadcast(MESSAGE_PATH, { json: { text } });
  });
}
