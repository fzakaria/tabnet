// Board: shared drawing canvas across all open tabs.
//
// Each tab owns and serves its own user's strokes. New strokes are broadcast
// to online peers, and newly opened tabs pull existing strokes from each peer.
// Stroke ownership is derived from the sending/serving peer's verified login.

import { bodyJSON } from "./tabnet.js";

const STROKE_PATH = "/board/stroke";
const STROKES_PATH = "/board/strokes";
const CLEAR_PATH = "/board/clear";

// Per-user limits to bound memory and rendering work.
const MAX_POINTS_PER_STROKE = 400;
const MAX_STROKES_PER_MEMBER = 200;

const LINE_WIDTH = 3;

const HTTP_BAD_REQUEST = 400;

// Deterministic per-login stroke colors.
const COLORS = ["#0b6e4f", "#c2410c", "#1d4ed8", "#a21caf", "#b45309", "#0e7490", "#be123c"];

function colorOf(login) {
  let hash = 0;
  for (const char of login) {
    hash = (hash * 31 + char.codePointAt(0)) >>> 0;
  }
  return COLORS[hash % COLORS.length];
}

// Validate and clamp a peer-supplied list of [x, y] canvas coordinates.
// Returns null if invalid.
function checkStroke(points, canvas) {
  if (!Array.isArray(points) || points.length === 0 || points.length > MAX_POINTS_PER_STROKE) {
    return null;
  }

  const checked = [];
  for (const point of points) {
    const isPair = Array.isArray(point) && point.length === 2;
    if (!isPair || !Number.isFinite(point[0]) || !Number.isFinite(point[1])) {
      return null;
    }

    const x = Math.min(Math.max(Math.round(point[0]), 0), canvas.width);
    const y = Math.min(Math.max(Math.round(point[1]), 0), canvas.height);
    checked.push([x, y]);
  }
  return checked;
}

export function mountBoard(network) {
  const canvas = document.getElementById("board");
  const legend = document.getElementById("board-legend");
  const context = canvas.getContext("2d");

  // Strokes keyed by login. Local strokes under network.login are served to peers.
  const strokes = new Map();

  // Redraw the full canvas and color legend from `strokes`.
  const draw = () => {
    context.clearRect(0, 0, canvas.width, canvas.height);
    context.lineWidth = LINE_WIDTH;
    context.lineCap = "round";
    context.lineJoin = "round";

    for (const [login, list] of strokes) {
      context.strokeStyle = colorOf(login);

      for (const points of list) {
        context.beginPath();
        context.moveTo(points[0][0], points[0][1]);
        for (const [x, y] of points) {
          context.lineTo(x, y);
        }
        context.stroke();
      }
    }

    legend.replaceChildren();
    for (const [login, list] of strokes) {
      if (list.length === 0) {
        continue;
      }
      const swatch = document.createElement("span");
      swatch.className = "swatch";
      swatch.style.background = colorOf(login);
      legend.append(swatch, document.createTextNode(login));
    }
  };

  // Append strokes for a user, keeping at most MAX_STROKES_PER_MEMBER.
  const add = (login, list) => {
    const kept = (strokes.get(login) ?? []).concat(list).slice(-MAX_STROKES_PER_MEMBER);
    strokes.set(login, kept);
    draw();
  };

  // Receive a newly drawn stroke from a peer.
  network.route("POST", STROKE_PATH, (request) => {
    const points = checkStroke(bodyJSON(request).points, canvas);
    if (!points) {
      return { status: HTTP_BAD_REQUEST, body: "invalid stroke" };
    }

    add(request.from.login, [points]);
    return null;
  });

  // Serve this tab's strokes to newly connected peers.
  network.route("GET", STROKES_PATH, () => ({ strokes: strokes.get(network.login) ?? [] }));

  // Handle a peer clearing their strokes.
  network.route("POST", CLEAR_PATH, (request) => {
    strokes.delete(request.from.login);
    draw();
    return null;
  });

  // Fetch initial strokes from each newly seen peer. Results are attributed to
  // peer.login and merged across multiple tabs belonging to the same user.
  const asked = new Set();
  const askPeers = async () => {
    for (const peer of network.peers) {
      if (asked.has(peer.addr) || peer.login === network.login) {
        continue;
      }
      asked.add(peer.addr);

      try {
        const response = await network.fetch(peer, STROKES_PATH);
        if (!response.ok) {
          continue;
        }

        const list = (bodyJSON(response).strokes ?? [])
          .slice(-MAX_STROKES_PER_MEMBER)
          .map((points) => checkStroke(points, canvas))
          .filter((points) => points !== null);
        add(peer.login, list);
      } catch {
        // Peer may not be serving yet; retry on the next status update.
        asked.delete(peer.addr);
      }
    }
  };
  network.addEventListener("status", askPeers);
  askPeers();

  // Pointer drawing state.
  let current = null;

  const pointOf = (event) => {
    const bounds = canvas.getBoundingClientRect();
    const x = ((event.clientX - bounds.left) / bounds.width) * canvas.width;
    const y = ((event.clientY - bounds.top) / bounds.height) * canvas.height;
    return [Math.round(x), Math.round(y)];
  };

  canvas.addEventListener("pointerdown", (event) => {
    canvas.setPointerCapture(event.pointerId);
    current = [pointOf(event)];
  });

  canvas.addEventListener("pointermove", (event) => {
    if (!current || current.length >= MAX_POINTS_PER_STROKE) {
      return;
    }
    current.push(pointOf(event));

    // Overlay the in-progress stroke on top of committed strokes.
    draw();
    context.strokeStyle = colorOf(network.login);
    context.beginPath();
    context.moveTo(current[0][0], current[0][1]);
    for (const [x, y] of current) {
      context.lineTo(x, y);
    }
    context.stroke();
  });

  const finish = () => {
    if (!current) {
      return;
    }
    const points = current;
    current = null;

    add(network.login, [points]);
    network.broadcast(STROKE_PATH, { json: { points } });
  };
  canvas.addEventListener("pointerup", finish);
  canvas.addEventListener("pointercancel", finish);

  document.getElementById("board-clear").addEventListener("click", () => {
    strokes.delete(network.login);
    draw();
    network.broadcast(CLEAR_PATH, { method: "POST" });
  });
}
