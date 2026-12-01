// Board: a drawing every open tab shares.
//
// Each tab is the keeper of the strokes its own member drew. A new
// stroke is sent to every tab, and a tab that has just opened asks each
// of the others for theirs. A stroke is attributed to whoever the
// network says sent it or served it, so nobody can draw as someone else.

import { bodyJSON } from "./tabnet.js";

const STROKE_PATH = "/board/stroke";
const STROKES_PATH = "/board/strokes";
const CLEAR_PATH = "/board/clear";

// The limits on what one member may put on the board.
const MAX_POINTS_PER_STROKE = 400;
const MAX_STROKES_PER_MEMBER = 200;

// A point is kept as whole numbers of canvas pixels.
const LINE_WIDTH = 3;

const HTTP_BAD_REQUEST = 400;

// The colors members draw in. A member's color is chosen by their login,
// so every tab draws the same member in the same color.
const COLORS = ["#0b6e4f", "#c2410c", "#1d4ed8", "#a21caf", "#b45309", "#0e7490", "#be123c"];

function colorOf(login) {
  let hash = 0;
  for (const char of login) {
    hash = (hash * 31 + char.codePointAt(0)) >>> 0;
  }
  return COLORS[hash % COLORS.length];
}

// A stroke from a stranger, checked: a list of [x, y] pairs of numbers
// on the canvas, and not too many of them. Returns null if it is not.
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

  // Every member's strokes, by login. This tab's own are under its own
  // login, and are the ones it serves.
  const strokes = new Map();

  // Draws the whole board from `strokes`.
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

    // Who has drawn, each beside their color.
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

  // Adds strokes to a member's, within the member's limit.
  const add = (login, list) => {
    const kept = (strokes.get(login) ?? []).concat(list).slice(-MAX_STROKES_PER_MEMBER);
    strokes.set(login, kept);
    draw();
  };

  // A stroke another member just drew.
  network.route("POST", STROKE_PATH, (request) => {
    const points = checkStroke(bodyJSON(request).points, canvas);
    if (!points) {
      return { status: HTTP_BAD_REQUEST, body: "not a stroke" };
    }

    add(request.from.login, [points]);
    return null;
  });

  // This tab's own strokes, for a tab that has just opened.
  network.route("GET", STROKES_PATH, () => ({ strokes: strokes.get(network.login) ?? [] }));

  // Another member removed their strokes.
  network.route("POST", CLEAR_PATH, (request) => {
    strokes.delete(request.from.login);
    draw();
    return null;
  });

  // Asks a member's tab for the strokes it keeps. What comes back is
  // that member's, whatever it says, because their tab served it. A
  // member with two tabs has two keepers, so the answers are added up.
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
        // Their tab closed, or is not serving yet: the next status
        // change asks again.
        asked.delete(peer.addr);
      }
    }
  };
  network.addEventListener("status", askPeers);
  askPeers();

  // Drawing: a stroke is the pointer's path from press to release.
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

    // The stroke in progress is drawn over the board as it grows.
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
