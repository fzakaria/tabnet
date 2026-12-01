// Chat: broadcasts messages directly to all open tabs.
//
// No server storage or history. Sender names come from request.from.login
// (verified by WhoIs) rather than the message payload.

import { bodyJSON } from "./tabnet.js";

const MESSAGE_PATH = "/chat/message";

// Message length cap and scrollback limit.
const MAX_MESSAGE_LENGTH = 500;
const MAX_MESSAGES_SHOWN = 200;

// Minimum interval between messages from the same sender.
const MIN_INTERVAL_MS = 300;

const HTTP_BAD_REQUEST = 400;
const HTTP_TOO_MANY = 429;

export function mountChat(network, badge) {
  const list = document.getElementById("messages");
  const form = document.getElementById("chat-form");
  const input = document.getElementById("chat-text");

  // Last message timestamp per sender login.
  const lastSent = new Map();

  // Append a message and scroll to the bottom.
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

  // Receive a message from a peer tab.
  network.route("POST", MESSAGE_PATH, (request) => {
    const login = request.from.login;

    const now = Date.now();
    if (now - (lastSent.get(login) ?? 0) < MIN_INTERVAL_MS) {
      return { status: HTTP_TOO_MANY, body: "rate limited" };
    }
    lastSent.set(login, now);

    const text = bodyJSON(request).text;
    if (typeof text !== "string" || text.length === 0 || text.length > MAX_MESSAGE_LENGTH) {
      return { status: HTTP_BAD_REQUEST, body: "invalid message" };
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
