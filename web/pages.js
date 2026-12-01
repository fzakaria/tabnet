// Pages: each tab serves a personalized HTML page.
//
// {{visitor}} is filled in from request.from.login (verified via WhoIs), so
// pages can greet visitors without any client-side auth or self-reported name.

import { bodyText } from "./tabnet.js";

const PAGE_PATH = "/pages/home";

// localStorage key for persisting the user's page template.
const STORAGE_KEY = "tabnet.page";

// Maximum HTML size to save or render.
const MAX_PAGE_BYTES = 64 * 1024;

const VISITOR_PLACEHOLDER = "{{visitor}}";
const ME_PLACEHOLDER = "{{me}}";

const DEFAULT_PAGE = `<h1>Hi, I'm {{me}}.</h1>
<p>Hello <b>{{visitor}}</b>. You're loading this page directly from my browser tab.</p>
<p>Your username came from the network layer, not from a form or cookie.</p>`;

// CSP injected into the viewer iframe. The sandbox attribute already blocks
// scripts; this also blocks external subresources so a peer's HTML can't phone
// home when viewed.
const FRAME_POLICY =
  "<meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; style-src 'unsafe-inline'; img-src data:\">";

const FRAME_STYLE =
  "<style>body{font:16px/1.5 system-ui,sans-serif;margin:1rem;color:#1b1f24}</style>";

// Notices appended to the viewer title when content was stripped or empty.
const SCRIPTS_REMARK = "scripts blocked";
const EMPTY_REMARK = "nothing to display";

// Elements that don't produce visible text vs. non-text visible elements.
const UNSHOWN_ELEMENTS = "script, style, template";
const PICTURE_ELEMENTS = "img, svg, hr";

// Inspect fetched HTML offline (via DOMParser, so nothing executes or loads)
// and return a parenthetical note if scripts were present or the body is empty.
function remarksOn(html) {
  const parsed = new DOMParser().parseFromString(html, "text/html");
  const remarks = [];

  if (parsed.querySelector("script")) {
    remarks.push(SCRIPTS_REMARK);
  }

  for (const element of parsed.querySelectorAll(UNSHOWN_ELEMENTS)) {
    element.remove();
  }
  const hasText = parsed.body.textContent.trim() !== "";
  const hasPicture = parsed.body.querySelector(PICTURE_ELEMENTS) !== null;
  if (!hasText && !hasPicture) {
    remarks.push(EMPTY_REMARK);
  }

  return remarks.length === 0 ? "" : ` (${remarks.join("; ")})`;
}

// Escape text for safe HTML interpolation.
function escapeHTML(text) {
  return text
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");
}

// Substitute {{me}} and {{visitor}} placeholders with escaped logins.
function render(source, me, visitor) {
  return source
    .replaceAll(ME_PLACEHOLDER, escapeHTML(me))
    .replaceAll(VISITOR_PLACEHOLDER, escapeHTML(visitor));
}

export function mountPages(network, members) {
  const source = document.getElementById("page-source");
  const saved = document.getElementById("page-saved");
  const viewer = document.getElementById("page-viewer");
  const title = document.getElementById("page-title");
  let frame = document.getElementById("page-frame");

  source.value = localStorage.getItem(STORAGE_KEY) ?? DEFAULT_PAGE;

  // Render HTML inside a sandboxed iframe with a header label.
  //
  // Each call puts a new iframe in place of the last one. Chromium draws a
  // sandboxed iframe in a process of its own, and an iframe given a second
  // document kept showing the first: "Loading ..." stayed on screen after
  // the page had arrived, until the pointer moved over the iframe.
  const show = (heading, html) => {
    title.textContent = heading;

    const fresh = document.createElement("iframe");
    fresh.id = frame.id;
    fresh.title = frame.title;
    fresh.setAttribute("sandbox", "");
    fresh.srcdoc = FRAME_POLICY + FRAME_STYLE + html;

    frame.replaceWith(fresh);
    frame = fresh;
    viewer.hidden = false;
  };

  // Serve this tab's page, personalized for the requesting peer.
  network.route("GET", PAGE_PATH, (request) => ({
    status: 200,
    headers: { "content-type": "text/html; charset=utf-8" },
    body: render(source.value, network.login, request.from.login),
  }));

  document.getElementById("page-save").addEventListener("click", () => {
    if (source.value.length > MAX_PAGE_BYTES) {
      saved.textContent = "Page exceeds the 64 KB limit.";
      return;
    }
    localStorage.setItem(STORAGE_KEY, source.value);
    saved.textContent = "Saved.";
  });

  // Show this tab's own page when its member picks their own name. The
  // page is rendered here and not fetched: the visitor is the member.
  members.addEventListener("pick-own", () => {
    const html = render(source.value, network.login, network.login);
    show(`Your page, as you see it${remarksOn(html)}`, html);
  });

  // Fetch a peer's page when selected from the online list.
  members.addEventListener("pick", async (event) => {
    const peer = event.detail;
    show(`${peer.login}'s page`, "<p>Loading...</p>");

    try {
      const response = await network.fetch(peer, PAGE_PATH);
      if (!response.ok) {
        show(`${peer.login}'s page`, `<p>Peer returned HTTP ${response.status}.</p>`);
        return;
      }
      if (response.body.length > MAX_PAGE_BYTES) {
        show(`${peer.login}'s page`, "<p>Page exceeds the 64 KB limit.</p>");
        return;
      }
      const html = bodyText(response);
      show(`${peer.login}'s page${remarksOn(html)}`, html);
    } catch (error) {
      show(`${peer.login}'s page`, `<p>Request failed: ${escapeHTML(error.message)}</p>`);
    }
  });
}
