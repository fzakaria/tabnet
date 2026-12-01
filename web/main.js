// The page: the door until the visitor has signed in, and the network
// after. The apps are in their own files; this one starts the node,
// draws who is online and switches between the apps.

import { Network, getSession, signOut } from "./tabnet.js";
import { mountPages } from "./pages.js";
import { mountChat } from "./chat.js";
import { mountDrop } from "./drop.js";
import { mountBoard } from "./board.js";

const PING_PATH = "/ping";

// How often each member's round trip is timed.
const PING_INTERVAL_MS = 10_000;

const RUNNING_STATE = "Running";

// The element that holds a door of each kind the gate may have.
const DOOR_ELEMENTS = { dev: "door-dev", github: "door-github", exe: "door-exe" };

// A count on an app's tab of what arrived while another app was shown.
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

// Shows the gate's doors: the sign-in control of each kind the gate has,
// in the order the gate names them.
function showDoors(kinds) {
  const door = document.getElementById("door");
  door.hidden = false;

  for (const kind of kinds) {
    const element = document.getElementById(DOOR_ELEMENTS[kind]);
    if (!element) {
      continue;
    }

    // Appending an element that is already in the page moves the
    // element, so the controls end up in the gate's order.
    door.append(element);
    element.hidden = false;
  }
}

// Shows the network and starts everything on it.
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

  // The apps' tabs.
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

  // Who is online. Picking a member fires "pick" on this target, which
  // the Pages app listens for.
  const members = new EventTarget();
  const list = document.getElementById("members");
  const latencies = new Map();
  let picked = "";

  const drawMembers = () => {
    const peers = network.peers;
    list.replaceChildren();

    // This tab first.
    const self = document.createElement("li");
    self.append(network.login);
    const you = document.createElement("span");
    you.className = "self";
    you.textContent = "you";
    self.append(you);
    list.append(self);

    for (const peer of peers) {
      const item = document.createElement("li");
      item.className = peer.addr === picked ? "peer selected" : "peer";

      // A member with several tabs is listed once per tab, so the tab's
      // own name is shown where it differs from the login.
      item.append(peer.login === peer.node ? peer.login : `${peer.login} (${peer.node})`);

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
        ? `Your tab is ${address} on the network, as ${network.login}.`
        : `The node is ${network.status.state.toLowerCase()}.`;
  };
  network.addEventListener("status", drawMembers);
  drawMembers();

  // The round trip to each member, through the relay and back.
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

// Shows which build of the gate is serving, at the foot of the page. A
// gate built outside Nix names no build, and the line stays hidden.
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
