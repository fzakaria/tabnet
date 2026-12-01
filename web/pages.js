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

// What a viewer is told about a fetched page that shows less than its
// member wrote, since the frame itself says nothing.
const SCRIPTS_REMARK = "its scripts were not run";
const EMPTY_REMARK = "it has nothing to show";

// The elements that never show as text, and the ones that show without
// any.
const UNSHOWN_ELEMENTS = "script, style, template";
const PICTURE_ELEMENTS = "img, svg, hr";

// What a viewer should be told about a fetched page, as the end of the
// line above the frame: whether scripts were left out, and whether what
// is left shows nothing. The page is parsed apart from the document, so
// nothing in the page runs or loads.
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
    const html = render(source.value, network.login, network.login);
    show(`your page, as you would see it${remarksOn(html)}`, html);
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
      const html = bodyText(response);
      show(`${peer.login}'s page, served from their tab${remarksOn(html)}`, html);
    } catch (error) {
      show(`${peer.login}'s page`, `<p>Their tab did not answer: ${escapeHTML(error.message)}</p>`);
    }
  });
}
