// Pages: every member serves one page from their tab.
//
// The page is made for whoever asks. The network says who that is, so
// "hello {{visitor}}" needs no login on the serving side and no claim
// from the asking side.

import { bodyText } from "./tabnet.js";

const PAGE_PATH = "/pages/home";

// Where a visitor's own page is kept between visits.
const STORAGE_KEY = "tabnet.page";

// The largest page a member serves or a viewer shows.
const MAX_PAGE_BYTES = 64 * 1024;

const VISITOR_PLACEHOLDER = "{{visitor}}";
const ME_PLACEHOLDER = "{{me}}";

const DEFAULT_PAGE = `<h1>Hi, I'm {{me}}.</h1>
<p>Hello <b>{{visitor}}</b>. You are reading this from my browser tab.</p>
<p>I never asked who you are. The network told me.</p>`;

// What a fetched page may do inside its frame: style itself, and
// nothing else. The frame's sandbox already stops scripts; the policy
// also stops the page from loading anything, which would tell a third
// party who is looking.
const FRAME_POLICY =
  "<meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; style-src 'unsafe-inline'; img-src data:\">";

const FRAME_STYLE =
  "<style>body{font:16px/1.5 system-ui,sans-serif;margin:1rem;color:#1b1f24}</style>";

// A name, safe to put into HTML.
function escapeHTML(text) {
  return text
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");
}

// A page's source with the two names filled in.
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
  const frame = document.getElementById("page-frame");

  source.value = localStorage.getItem(STORAGE_KEY) ?? DEFAULT_PAGE;

  // Shows a page's HTML in the frame, under a line saying whose it is.
  const show = (heading, html) => {
    title.textContent = heading;
    frame.srcdoc = FRAME_POLICY + FRAME_STYLE + html;
    viewer.hidden = false;
  };

  // The page, served: made for the member who asks.
  network.route("GET", PAGE_PATH, (request) => ({
    status: 200,
    headers: { "content-type": "text/html; charset=utf-8" },
    body: render(source.value, network.login, request.from.login),
  }));

  document.getElementById("page-save").addEventListener("click", () => {
    if (source.value.length > MAX_PAGE_BYTES) {
      saved.textContent = "Too long to save.";
      return;
    }
    localStorage.setItem(STORAGE_KEY, source.value);
    saved.textContent = "Saved. Visitors get the new page from now on.";
  });

  document.getElementById("page-preview").addEventListener("click", () => {
    show("your page, as you would see it", render(source.value, network.login, network.login));
  });

  // Picking a member fetches their page.
  members.addEventListener("pick", async (event) => {
    const peer = event.detail;
    show(`${peer.login}'s page`, "<p>Fetching.</p>");

    try {
      const response = await network.fetch(peer, PAGE_PATH);
      if (!response.ok) {
        show(`${peer.login}'s page`, `<p>Their tab answered ${response.status}.</p>`);
        return;
      }
      if (response.body.length > MAX_PAGE_BYTES) {
        show(`${peer.login}'s page`, "<p>Their page is too long to show.</p>");
        return;
      }
      show(`${peer.login}'s page, served from their tab`, bodyText(response));
    } catch (error) {
      show(`${peer.login}'s page`, `<p>Their tab did not answer: ${escapeHTML(error.message)}</p>`);
    }
  });
}
