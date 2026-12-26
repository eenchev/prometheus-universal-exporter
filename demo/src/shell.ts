// The demo's own page (docs/DEMO.md): the demo bar, a top bar that switches
// between the Target Allocator's leader and follower and the two exporters, and the page of the
// instance chosen, embedded below them. The pages of the instances are the
// recorded ones, unchanged but for the frame script (frame.ts).

import { INSTANCES } from "./snapshot";

export const SHELL_CSS_PATH = "/__demo/shell.css";
export const SHELL_JS_PATH = "/__demo/shell.js";

/** The page an instance opens with, when the address names none. */
export const START_PAGES: Record<string, string> = {
  // The allocator's page has no auto-refresh unless its URL asks for one.
  allocator: "/allocator/?refresh=30s",
  "allocator-follower": "/allocator-follower/?refresh=30s",
  "exporter-1": "/exporter-1/",
  "exporter-2": "/exporter-2/",
};

/**
 * The playground, at the values of its example's answer: the demo's bar links
 * to it, as nothing else there says that a collector can be built by clicking.
 */
export const PICK_PAGE = "/exporter-1/collectors?playground=1#body-heading";

/** The project's logo (docs/logo.svg), the tab's icon, as the instances' pages have it. */
export const ICON = "data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHZpZXdCb3g9IjQgOSA3MiA1MCIgd2lkdGg9IjcyIiBoZWlnaHQ9IjUwIiByb2xlPSJpbWciIGFyaWEtbGFiZWw9InByb21ldGhldXMtdW5pdmVyc2FsLWV4cG9ydGVyIj4KICA8dGl0bGU+cHJvbWV0aGV1cy11bml2ZXJzYWwtZXhwb3J0ZXI8L3RpdGxlPgogIDxkZXNjPkEgc3RydWN0dXJlZCByZXNwb25zZSwgaW4gYnJhY2VzLCBiZWNvbWluZyBtZXRyaWMgYmFycy48L2Rlc2M+CiAgPGcgZmlsbD0ibm9uZSIgc3Ryb2tlPSIjNzY4MzkwIiBzdHJva2Utd2lkdGg9IjQiIHN0cm9rZS1saW5lY2FwPSJyb3VuZCIgc3Ryb2tlLWxpbmVqb2luPSJyb3VuZCI+CiAgICA8cGF0aCBkPSJNMjAgMTRjLTUgMC02IDMtNiA3djZjMCA0LTIgNi01IDcgMyAxIDUgMyA1IDd2NmMwIDQgMSA3IDYgNyIvPgogICAgPHBhdGggZD0iTTYwIDE0YzUgMCA2IDMgNiA3djZjMCA0IDIgNiA1IDctMyAxLTUgMy01IDd2NmMwIDQtMSA3LTYgNyIvPgogIDwvZz4KICA8ZyBmaWxsPSIjZTA4MjNkIj4KICAgIDxyZWN0IHg9IjI2IiB5PSIzNiIgd2lkdGg9IjgiIGhlaWdodD0iMTQiIHJ4PSIyIi8+CiAgICA8cmVjdCB4PSIzNiIgeT0iMjgiIHdpZHRoPSI4IiBoZWlnaHQ9IjIyIiByeD0iMiIvPgogICAgPHJlY3QgeD0iNDYiIHk9IjIwIiB3aWR0aD0iOCIgaGVpZ2h0PSIzMCIgcng9IjIiLz4KICA8L2c+Cjwvc3ZnPgo=";

export const DEMO_TEXT = "Shows a recording of synthetic data.";
export const DEMO_MORE = "Changes are not possible here.";

function escape(s: string): string {
  return s.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
}

/** The demo's page. The script chooses the instance from the address. */
export function shellHTML(): string {
  const tabs = INSTANCES.map(
    (i) =>
      `<a class="pue-tab" role="tab" href="#${escape(START_PAGES[i.id] ?? "/" + i.id + "/")}" data-instance="${escape(i.id)}">` +
      `<span class="pue-long">${escape(i.label)}</span><span class="pue-short">${escape(i.short)}</span></a>`,
  ).join("");
  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Prometheus Universal Exporter · Demo</title>
<meta name="description" content="A recorded demo of the web pages of Prometheus Universal Exporter and its Target Allocator, with synthetic data.">
<link rel="icon" type="image/svg+xml" href="${ICON}">
<link rel="stylesheet" href="${SHELL_CSS_PATH}">
<script src="${SHELL_JS_PATH}" defer></script>
</head>
<body>
<div class="pue-demo-bar" role="status"><span class="pue-demo-text"><b>DEMO</b> ${DEMO_TEXT} <span class="pue-demo-more">${DEMO_MORE} </span><b class="pue-demo-more">DEMO</b></span></div>
<nav class="pue-switch" aria-label="Switch instance">
<span class="pue-switch-label" aria-hidden="true">Switch instance</span>
<div class="pue-tabs" role="tablist">${tabs}</div>
<a class="pue-try" href="#${escape(PICK_PAGE)}" title="Press the values of an answer, and the page writes the metrics"><span class="pue-long">Build a collector by clicking</span><span class="pue-short">Build by clicking</span></a>
<a class="pue-repo" href="https://github.com/eenchev/prometheus-universal-exporter#readme" target="_blank" rel="noopener"><span class="pue-long">Run it yourself</span><span class="pue-short">GitHub</span></a>
</nav>
<iframe class="pue-frame" name="instance" title="The page of the instance chosen"></iframe>
<noscript><p class="pue-noscript">The demo needs JavaScript. The pages are also at <a href="/allocator/">/allocator/</a>, <a href="/allocator-follower/">/allocator-follower/</a>, <a href="/exporter-1/">/exporter-1/</a> and <a href="/exporter-2/">/exporter-2/</a>.</p></noscript>
</body>
</html>
`;
}

// The bar is a soft orange, with faint stripes at both ends, as the
// OTEL SwissKnife demo's. The page's background follows the exporter's
// colours (internal/pagekit LightColours and DarkColours), in the theme the
// pages keep in localStorage, or else the system's; the switcher keeps the
// demo's amber, so it does not pass for part of the product.
const STRIPES = "repeating-linear-gradient(-45deg, #e8b25a 0 6px, #f2c57a 6px 12px)";

export const SHELL_CSS = `:root {
  color-scheme: light;
  --bg: #f6f6f4; --surface-1: #ffffff; --surface-2: #f0f0ee; --border: #e2e2df;
  --text-primary: #191919; --text-secondary: #5c5c5c; --accent: #1a64c0;
}
@media (prefers-color-scheme: dark) {
  :root:not([data-theme="light"]) {
    color-scheme: dark;
    --bg: #111111; --surface-1: #191919; --surface-2: #222222; --border: #2e2e2e;
    --text-primary: #efefef; --text-secondary: #9c9c9c; --accent: #338ced;
  }
}
:root[data-theme="dark"] {
  color-scheme: dark;
  --bg: #111111; --surface-1: #191919; --surface-2: #222222; --border: #2e2e2e;
  --text-primary: #efefef; --text-secondary: #9c9c9c; --accent: #338ced;
}
* { box-sizing: border-box; }
html, body { height: 100%; margin: 0; overscroll-behavior: none; }
/* The part of the screen that is seen now: a phone's browser bars come and
   go, and 100% stays at the height with them shown, which leaves an empty
   band below the page once they are gone. */
@supports (height: 100dvh) { html, body { height: 100dvh; } }
body {
  display: flex;
  flex-direction: column;
  background: var(--bg);
  color: var(--text-primary);
  font: 14px/1.4 Inter, system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
}
.pue-demo-bar {
  flex: none;
  height: 22px;
  display: flex;
  align-items: center;
  gap: 16px;
  overflow: hidden;
  white-space: nowrap;
  font: 500 12px/22px system-ui, sans-serif;
  color: #4a3206;
  background: #f2c57a;
}
.pue-demo-bar::before,
.pue-demo-bar::after {
  content: "";
  flex: 1 1 0;
  min-width: 24px;
  align-self: stretch;
  background: ${STRIPES};
}
.pue-demo-text {
  flex: none;
  max-width: calc(100% - 96px);
  overflow: hidden;
  text-overflow: ellipsis;
}
.pue-demo-text b { font-weight: 700; letter-spacing: 0.06em; }
/* The switcher is the demo's, not the product's: it wears the demo bar's
   amber in both themes, and says what it is. */
.pue-switch {
  flex: none;
  display: flex;
  align-items: center;
  gap: 12px;
  height: 40px;
  padding: 0 16px;
  color: #4a3206;
  background: #fbe6c2;
  border-bottom: 1px solid #d9a04a;
  box-shadow: 0 1px 0 rgb(74 50 6 / 8%);
}
:root[data-theme="dark"] .pue-switch {
  color: #f2c57a;
  background: #2b2010;
  border-bottom-color: #8a6420;
}
@media (prefers-color-scheme: dark) {
  :root:not([data-theme="light"]) .pue-switch {
    color: #f2c57a;
    background: #2b2010;
    border-bottom-color: #8a6420;
  }
}
.pue-switch-label {
  flex: none;
  font: 700 11px/1 system-ui, sans-serif;
  letter-spacing: 0.08em;
  text-transform: uppercase;
  opacity: 0.8;
}
.pue-try, .pue-repo {
  display: flex;
  align-items: center;
  color: inherit;
  font-size: 13px;
  text-decoration: underline;
  text-underline-offset: 2px;
  white-space: nowrap;
}
.pue-try { margin-left: auto; font-weight: 600; }
.pue-tabs {
  display: flex;
  gap: 4px;
}
.pue-tab {
  padding: 3px 12px;
  border: 1px solid currentColor;
  border-radius: 999px;
  color: inherit;
  font-size: 13px;
  text-decoration: none;
  white-space: nowrap;
}
.pue-tab:hover { background: rgb(217 160 74 / 25%); }
.pue-tab[aria-selected="true"] {
  color: #fbe6c2;
  background: #4a3206;
  border-color: #4a3206;
  font-weight: 600;
}
:root[data-theme="dark"] .pue-tab[aria-selected="true"] {
  color: #2b2010; background: #f2c57a; border-color: #f2c57a;
}
@media (prefers-color-scheme: dark) {
  :root:not([data-theme="light"]) .pue-tab[aria-selected="true"] {
    color: #2b2010; background: #f2c57a; border-color: #f2c57a;
  }
}
.pue-tab:focus-visible, .pue-try:focus-visible, .pue-repo:focus-visible {
  outline: 2px solid currentColor;
  outline-offset: 2px;
}
.pue-short { display: none; }
.pue-frame {
  flex: 1 1 auto;
  width: 100%;
  min-height: 0;
  border: 0;
  background: var(--bg);
}
.pue-noscript { padding: 16px; }
/* A phone or a narrow window shows the short texts, so nothing is cut:
   the four long names and the two links need about 1000 pixels. */
@media (max-width: 1040px) {
  .pue-switch { gap: 8px; padding: 0 8px; }
  .pue-switch-label { display: none; }
  .pue-long { display: none; }
  .pue-short { display: inline; }
  .pue-tab { padding: 3px 9px; }
}
/* A phone has the link to the playground in a row of its own. */
@media (max-width: 600px) {
  .pue-demo-more { display: none; }
  .pue-switch { flex-wrap: wrap; row-gap: 0; height: auto; padding-bottom: 2px; }
  .pue-tabs { padding: 6px 0 2px; }
  .pue-try { order: 1; flex: 1 0 100%; margin: 0; justify-content: center; line-height: 28px; }
  .pue-try .pue-long { display: inline; }
  .pue-try .pue-short { display: none; }
  .pue-repo { margin-left: auto; }
}
@media (max-width: 400px) {
  .pue-repo { display: none; }
  .pue-switch { justify-content: center; }
  .pue-tabs { gap: 6px; }
}
@media (max-width: 340px) {
  .pue-tab { padding: 3px 6px; font-size: 12px; }
}
`;

// The script of the demo's page. The address's fragment names the page of
// an instance, such as #/exporter-1/collectors, so a link or a reload opens
// it again; each instance keeps the last page opened in it, so switching
// back returns there. The theme follows the pages' choice, which they keep
// in localStorage under "theme" (pagekit.ThemeStorageKey).
export const SHELL_JS = `(() => {
  const START = ${JSON.stringify(START_PAGES)};
  const frame = document.querySelector(".pue-frame");
  const tabs = [...document.querySelectorAll(".pue-tab")];
  const last = {};
  function theme() {
    let t = null;
    try { t = localStorage.getItem("theme"); } catch (e) { /* the system's, then */ }
    if (t === "light" || t === "dark") document.documentElement.dataset.theme = t;
    else delete document.documentElement.dataset.theme;
  }
  theme();
  addEventListener("storage", theme);
  function instanceOf(path) {
    const id = (path.split("/")[1] || "");
    return Object.prototype.hasOwnProperty.call(START, id) ? id : "";
  }
  function wanted() {
    let path = location.hash.slice(1);
    if (!path.startsWith("/")) {
      // An address some app escaped whole.
      try { path = decodeURIComponent(path); } catch (e) { path = ""; }
    }
    return path.startsWith("/") && instanceOf(path) ? path : START.allocator;
  }
  function mark(id) {
    for (const tab of tabs) {
      const on = tab.dataset.instance === id;
      tab.setAttribute("aria-selected", on ? "true" : "false");
      tab.tabIndex = on ? 0 : -1;
    }
  }
  function here() {
    try {
      const l = frame.contentWindow.location;
      return l.pathname + l.search + l.hash;
    } catch (e) {
      return "";
    }
  }
  function open(path) {
    if (here() === path) return;
    mark(instanceOf(path));
    frame.contentWindow.location.replace(path);
  }
  // Takes the page the frame shows into the address. A tab returns to the
  // last page of its instance, but not to a text, such as the self-metrics,
  // or to a page not recorded: neither has a link back.
  function follow() {
    const path = here();
    const id = instanceOf(path);
    if (!id) return;
    const page = frame.contentDocument;
    if (page && page.contentType === "text/html" && !(page.body && page.body.classList.contains("pue-demo-missing"))) last[id] = path;
    mark(id);
    document.title = (page && page.title || "Prometheus Universal Exporter") + " · Demo";
    if (location.hash.slice(1) !== path) history.replaceState(null, "", "#" + path);
  }
  frame.addEventListener("load", follow);
  // A page that changes its own address without a load, as the Collectors
  // page does for the collector opened, says so (frame.ts).
  addEventListener("pue-demo-moved", follow);
  for (const tab of tabs) {
    tab.addEventListener("click", (event) => {
      event.preventDefault();
      const id = tab.dataset.instance;
      // The tab of the page shown goes to the instance's first page.
      let path = last[id] || START[id];
      if (here() === path) path = START[id];
      if (here() === path) return;
      history.pushState(null, "", "#" + path);
      open(path);
    });
    tab.addEventListener("keydown", (event) => {
      const i = tabs.indexOf(tab);
      const to = event.key === "ArrowRight" ? tabs[(i + 1) % tabs.length] : event.key === "ArrowLeft" ? tabs[(i + tabs.length - 1) % tabs.length] : null;
      if (to) { event.preventDefault(); to.focus(); to.click(); }
    });
  }
  addEventListener("hashchange", () => open(wanted()));
  addEventListener("popstate", () => open(wanted()));
  const first = wanted();
  mark(instanceOf(first));
  frame.src = first;
})();
`;
