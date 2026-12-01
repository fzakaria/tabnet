// Page entry point: shows sign-in doors until authenticated, then joins the
// tailnet, renders online peers, and mounts the built-in apps.

import { Network, getSession, labelOf, signOut } from "./tabnet.js";
import { mountPages } from "./pages.js";
import { mountChat } from "./chat.js";
import { mountDrop } from "./drop.js";
import { mountBoard } from "./board.js";

const PING_PATH = "/ping";

// Interval for measuring peer RTT.
const PING_INTERVAL_MS = 10_000;

const RUNNING_STATE = "Running";

// What the picked member is when the member is this tab itself. Every
// other pick is a peer's address, which is never this word.
const OWN_TAB = "own";

// DOM element ID for each door kind.
const DOOR_ELEMENTS = { dev: "door-dev", github: "door-github", exe: "door-exe" };

// Unread counter badge for inactive app tabs.
function makeBadge(element, app, isShown) {
  let count = 0;

  return {
    bump() {
      if (isShown(app)) {
        return;
      }
      count++;
      element.textContent = String(count);
      element.hidden = false;
    },
    clear() {
      count = 0;
      element.hidden = true;
    },
  };
}

// Show enabled sign-in controls in the order returned by the server.
function showDoors(kinds) {
  document.getElementById("door").hidden = false;
  const doors = document.getElementById("doors");

  for (const kind of kinds) {
    const element = document.getElementById(DOOR_ELEMENTS[kind]);
    if (!element) {
      continue;
    }

    // Re-appending moves existing DOM nodes into the server's preferred order.
    doors.append(element);
    element.hidden = false;
  }
}

// Join the network and mount the main UI.
async function showNetwork(session) {
  document.getElementById("network").hidden = false;
  document.getElementById("visitor").hidden = false;
  document.getElementById("visitor-login").textContent = session.login;

  document.getElementById("sign-out").addEventListener("click", async () => {
    await signOut();
    location.reload();
  });

  const status = document.getElementById("status");
  const network = new Network();

  try {
    await network.join((step) => {
      status.textContent = step;
    });
  } catch (error) {
    status.textContent = `Could not join: ${error.message}`;
    status.classList.add("failed");
    return;
  }

  // App tab switcher.
  const tabs = [...document.querySelectorAll("#tabs [data-app]")];
  let shownApp = "pages";
  const isShown = (app) => app === shownApp;

  const badges = {
    chat: makeBadge(document.getElementById("chat-badge"), "chat", isShown),
    drop: makeBadge(document.getElementById("drop-badge"), "drop", isShown),
  };

  const showApp = (app) => {
    shownApp = app;
    for (const tab of tabs) {
      const selected = tab.dataset.app === app;
      tab.setAttribute("aria-selected", String(selected));
      document.getElementById(`app-${tab.dataset.app}`).hidden = !selected;
    }
    badges[app]?.clear();
  };
  for (const tab of tabs) {
    tab.addEventListener("click", () => showApp(tab.dataset.app));
  }

  // Online peer list. Clicking a peer dispatches a "pick" event for Pages,
  // and clicking this tab's own row dispatches "pick-own".
  const members = new EventTarget();
  const list = document.getElementById("members");
  const latencies = new Map();
  let picked = "";

  // What this tab is listed as, which is what the other tabs list it as.
  // Until the node has reported its own name, that is the login alone.
  const ownLabel = () => {
    const self = network.status.self;
    return self?.node ? labelOf(self) : network.login;
  };

  const drawMembers = () => {
    const peers = network.peers;
    list.replaceChildren();

    // List current tab first. Clicking the row shows this tab's own page
    // the way its member sees the page.
    const self = document.createElement("li");
    self.className = picked === OWN_TAB ? "own selected" : "own";
    self.append(ownLabel());
    const you = document.createElement("span");
    you.className = "self";
    you.textContent = "you";
    self.append(you);
    self.addEventListener("click", () => {
      picked = OWN_TAB;
      drawMembers();
      showApp("pages");
      members.dispatchEvent(new Event("pick-own"));
    });
    list.append(self);

    for (const peer of peers) {
      const item = document.createElement("li");
      item.className = peer.addr === picked ? "peer selected" : "peer";

      // Show node hostname when a user has multiple tabs open.
      item.append(labelOf(peer));

      const latency = document.createElement("span");
      latency.className = "latency";
      latency.textContent = latencies.has(peer.addr) ? `${latencies.get(peer.addr)} ms` : "";
      item.append(latency);

      item.addEventListener("click", () => {
        picked = peer.addr;
        drawMembers();
        showApp("pages");
        members.dispatchEvent(new CustomEvent("pick", { detail: peer }));
      });
      list.append(item);
    }

    document.getElementById("member-count").textContent = `(${peers.length + 1})`;
    document.getElementById("alone").hidden = peers.length > 0;

    const address = network.status.self?.addr ?? "";
    status.textContent =
      network.status.state === RUNNING_STATE
        ? `Connected as ${ownLabel()} at ${address}`
        : `Node status: ${network.status.state.toLowerCase()}`;
  };
  network.addEventListener("status", drawMembers);
  drawMembers();

  // Periodic RTT ping to each online peer.
  network.route("GET", PING_PATH, () => null);
  const ping = async () => {
    for (const peer of network.peers) {
      const started = performance.now();
      try {
        await network.fetch(peer, PING_PATH);
        latencies.set(peer.addr, Math.round(performance.now() - started));
      } catch {
        latencies.delete(peer.addr);
      }
    }
    drawMembers();
  };
  setInterval(ping, PING_INTERVAL_MS);
  network.addEventListener("status", ping, { once: true });

  mountPages(network, members);
  mountChat(network, badges.chat);
  mountDrop(network, badges.drop);
  mountBoard(network);
}

// Display the Nix store path in the footer when running a Nix build.
function showBuild(build) {
  if (!build) {
    return;
  }

  const line = document.getElementById("build");
  line.querySelector("code").textContent = build;
  line.hidden = false;
}

const session = await getSession();
showBuild(session.build);
if (session.login) {
  showNetwork(session);
} else {
  showDoors(session.doors);
}
