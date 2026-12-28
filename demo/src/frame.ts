// The script and style sheet the Worker adds to each recorded page of an
// instance (docs/DEMO.md). The pages are otherwise the instances' own.
//
// The script shows a notice for 5 seconds each time the demo refuses a
// change or a run it has no recording of (it wraps fetch, and never changes
// a request or an answer), and refuses a form that would post. It fills the
// target of each probe form with the target the recording probed, so Probe
// shows a recorded answer at once, and offers in a rule's Explain form the
// endpoints the recording explained, as it offers metric types where a page
// takes one. A form that opens a page, Explain, Identify metric source and
// Search all, opens it only when it was recorded: otherwise the page stays,
// with the notice. The playground opens on Pick values, which works in the page
// alone. Edit a copy only shows the notice, as an edited copy of a
// collector could not run. And it opens the links that leave the
// demo, such as the documentation, in a new tab, as a site that forbids
// being framed would not open in the demo's frame.

export const FRAME_JS_PATH = "/__demo/frame.js";
export const FRAME_CSS_PATH = "/__demo/frame.css";
/** The header of a refused answer (handler.ts), on which the page shows the notice. */
export const REFUSED_HEADER = "X-Demo-Refused";
/** The start of the refusal's text, by which the script finds it in a page. */
export const RECORDED_START = "This is a recorded demo";
const REPO = "https://github.com/eenchev/prometheus-universal-exporter#readme";

/** The targets the recording probed, by collector (record/record.ts fills them in too). */
export const PROBE_TARGETS: Record<string, string> = {
  shop_json: "http://127.0.0.1:8190",
  shop_json_flaky: "http://127.0.0.1:8190",
  inventory_csv: "http://127.0.0.1:8190",
  node_metrics: "http://127.0.0.1:8191",
  pg_jobs: "127.0.0.1:55432",
  pg_orders: "127.0.0.1:55432",
  payments_xml: "http://127.0.0.1:8190",
  status_html: "http://127.0.0.1:8190",
  warehouse_telemetry: "http://127.0.0.1:8190",
  checkout_log: "http://127.0.0.1:8190",
  session_cache: "127.0.0.1:11211",
  stock_forecast: "http://127.0.0.1:8190",
  catalog_mongodb: "127.0.0.1:57017",
  mysql_fulfilment: "127.0.0.1:53306",
  mysql_carriers: "127.0.0.1:53306",
  dispatch_textfile: "sofia.prom",
  dispatch_api: "http://127.0.0.1:8190",
  carrier_handovers: "http://127.0.0.1:8190",
  redis_server: "127.0.0.1:56379",
  dispatch_queue_redis: "127.0.0.1:56379",
  stock_counts_s3: "shop-reports",
  backup_s3: "shop-reports",
  cold_room_modbus: "modbus://127.0.0.1:5020/1",
  dock_sensors_mqtt: "mqtt://127.0.0.1:1883",
  packing_line_opcua: "opc.tcp://127.0.0.1:4841",
  gcp_monitoring: "projects/shop-prod",
  gcp_load_balancer: "projects/shop-prod",
};

/**
 * The collectors of whose answers the recording picked each metric, in a copy
 * of each: JSON, CSV, XML, HTML and the rows of a query.
 */
export const PICKED_COLLECTORS = ["shop_json", "inventory_csv", "payments_xml", "status_html", "pg_jobs"];

const pod = (app: string, port: number): string => `shop/${app}-0/00000000-0000-4000-8000-00000000${port}`;

/**
 * The endpoints of each discovery rule's observers that the recording
 * explained, one the rule makes a target of first (record/record.ts).
 */
export const EXPLAIN_ENDPOINTS: Record<string, string[]> = {
  webnode: ["127.0.0.1:8191", "127.0.0.1:8192", "127.0.0.1:8193", "127.0.0.1:8194"],
  k8spod: [pod("indexer", 8200), pod("mailer", 8199), pod("catalog", 8197), pod("cart", 8198)],
};

/** The Explain box's own example, which no observer has: the recording explains it too. */
export const EXAMPLE_ENDPOINT = "10.0.0.5:9100";

/**
 * The metrics the recording looked up in "Identify metric source": a few, of
 * different request types, as each is a page of every frame. The first four
 * are exported by a JSON API, a database, Redis and a Python script; the
 * nodes name theirs themselves, so only they may have the fifth; the last is
 * a Google Cloud metric type, whose shard cannot read it.
 */
export const READ_METRICS: string[] = [
  "shop_orders_total",
  "app_orders_total",
  "redis_connected_clients",
  "shop_stock_hours_left",
  "fake_node_cpu_ratio",
  "logging.googleapis.com/user/checkout_errors",
];

/** The last line of that list, which cannot be chosen. */
export const READ_NOTE = "The rest are not available in the demo";

/**
 * The metric types the recording debugged alone: those of the shop's Google
 * Cloud project, first the one that its shard cannot read, and one that no
 * target reads.
 */
export const READ_TYPES: string[] = [
  "logging.googleapis.com/user/checkout_errors",
  "pubsub.googleapis.com/subscription/num_undelivered_messages",
  "pubsub.googleapis.com/subscription/oldest_unacked_message_age",
  "kubernetes.io/container/cpu/core_usage_time",
  "kubernetes.io/container/restart_count",
  "loadbalancing.googleapis.com/https/request_count",
  "loadbalancing.googleapis.com/https/total_latencies",
  "compute.googleapis.com/instance/cpu/utilization",
];

export const FRAME_TAGS = `<link rel="stylesheet" href="${FRAME_CSS_PATH}"><script src="${FRAME_JS_PATH}"></script>`;

/** withFrame adds the demo's script and style sheet to a recorded page. */
export function withFrame(html: string): string {
  const i = html.indexOf("</head>");
  return i < 0 ? FRAME_TAGS + html : html.slice(0, i) + FRAME_TAGS + html.slice(i);
}

export const FRAME_JS = `(() => {
  const HEADER = ${JSON.stringify(REFUSED_HEADER)};
  const MARK = ${JSON.stringify(RECORDED_START)};
  const TARGETS = ${JSON.stringify(PROBE_TARGETS)};
  const ENDPOINTS = ${JSON.stringify(EXPLAIN_ENDPOINTS)};
  const TYPES = ${JSON.stringify(READ_TYPES)};
  const METRICS = ${JSON.stringify(READ_METRICS)};
  const NOTE = ${JSON.stringify(READ_NOTE)};
  const EXAMPLE = ${JSON.stringify(EXAMPLE_ENDPOINT)};
  let notice, text, timer;

  // The page of a request that is not in the recording has the theme the
  // pages keep in localStorage, as they do.
  function missing() {
    if (!document.body.classList.contains("pue-demo-missing")) return;
    let t = null;
    try { t = localStorage.getItem("theme"); } catch (e) { /* the system's, then */ }
    if (t === "light" || t === "dark") document.documentElement.dataset.theme = t;
  }

  // One notice for the whole page: a new refusal replaces its text and
  // restarts its timer, so refusals never stack.
  function show(what) {
    if (!notice) {
      notice = document.createElement("div");
      notice.className = "pue-demo-notice";
      notice.setAttribute("role", "status");
      text = document.createElement("span");
      const close = document.createElement("button");
      close.type = "button";
      close.className = "pue-demo-close";
      close.setAttribute("aria-label", "Close");
      close.title = "Close";
      const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
      svg.setAttribute("viewBox", "0 0 12 12");
      svg.setAttribute("aria-hidden", "true");
      const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
      path.setAttribute("d", "M2 2l8 8M10 2l-8 8");
      svg.append(path);
      close.append(svg);
      close.addEventListener("click", hide);
      notice.append(text, close);
      document.body.append(notice);
    }
    text.textContent = "";
    const b = document.createElement("b");
    b.textContent = "Not available in the demo. ";
    const a = document.createElement("a");
    a.href = ${JSON.stringify(REPO)};
    a.target = "_blank";
    a.rel = "noopener";
    a.textContent = "Run it yourself";
    text.append(b, (what || "This is a recording, so changes and new runs are not possible here.") + " ", a, ".");
    notice.hidden = false;
    clearTimeout(timer);
    timer = setTimeout(hide, 5000);
  }
  function hide() {
    clearTimeout(timer);
    if (notice) notice.hidden = true;
  }
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && notice && !notice.hidden) hide();
  });

  // A probe's answer shows only once it is in: one the demo refuses keeps
  // it hidden, so the page does not grow and shrink again.
  const pending = new Set();
  function settle(refused) {
    for (const el of pending) {
      if (refused) el.hidden = true;
      el.classList.remove("pue-demo-pending");
    }
    pending.clear();
  }
  // What the demo does of a request of the playground that it refuses: a run,
  // whose metrics the visitor may have picked, or an answer of another format
  // to pick from.
  function ownRun(args) {
    const c = document.getElementById("configured"), path = new URL(args[0] instanceof Request ? args[0].url : args[0], document.baseURI).pathname;
    if (path.endsWith("/debug/decode")) return "The demo reads JSON and text that you paste. Choose another format while the example is there, and it shows the example in it.";
    if (path.endsWith("/debug/run") && c !== null && c.value === "") return "The demo runs what you pick from JSON in the playground, and from other formats and in a copy of a collector one metric at a time. What a metric gives shows as you pick it.";
  }
  const fetch0 = window.fetch;
  window.fetch = async (...args) => {
    let res;
    const answer = document.getElementById("probe-answer");
    if (answer && new URL(args[0] instanceof Request ? args[0].url : args[0], document.baseURI).pathname.endsWith("/probe")) {
      answer.classList.add("pue-demo-pending");
      pending.add(answer);
    }
    try {
      res = await fetch0(...args);
    } catch (err) {
      settle(false);
      throw err;
    }
    const refused = Boolean(res.headers.get(HEADER));
    settle(refused);
    const only = document.getElementById("only");
    if (refused && only && only.value.trim() !== "") show("The recording has the metric types that the box suggests.");
    else if (refused) show(ownRun(args));
    return res;
  };

  // The page writes a refused answer into its own result areas too: hide
  // those, and keep the collectors page's status line at its last real text,
  // not at the "Probing…" of the request refused.
  const last = new WeakMap();
  function tidy() {
    for (const el of document.querySelectorAll("#probe-answer, #otlp-test-result")) {
      if ((el.textContent || "").includes(MARK)) el.hidden = true;
    }
    const line = document.getElementById("status-line");
    if (line) {
      if ((line.textContent || "").includes(MARK)) {
        const was = last.get(line);
        if (was) {
          line.textContent = was[0];
          line.className = was[1];
        }
      } else if (!(line.textContent || "").trimEnd().endsWith("…")) {
        last.set(line, [line.textContent, line.className]);
      }
    }
  }

  document.addEventListener(
    "submit",
    (e) => {
      const form = e.target;
      if (form instanceof HTMLFormElement && form.method.toLowerCase() === "post") {
        e.preventDefault();
        e.stopImmediatePropagation();
        show();
      }
    },
    true,
  );

  // A form that opens a page: the page it would open is asked for first, and
  // one that was not recorded leaves the visitor where they are, with the
  // notice. The page's own handler of Search all opens its page at once, so
  // this one takes its place. Find the exporter's shows the answer without
  // loading the page, so a metric that was recorded is left to it, by
  // submitting the form once more.
  let recorded = null;
  document.addEventListener(
    "submit",
    async (e) => {
      const form = e.target;
      if (!(form instanceof HTMLFormElement) || !form.matches("form.explain, form#filter")) return;
      if (form === recorded) {
        recorded = null;
        return;
      }
      e.preventDefault();
      e.stopImmediatePropagation();
      const url = new URL(form.getAttribute("action") || "", location.href);
      url.search = "";
      for (const [name, value] of new FormData(form)) {
        if (value.trim() !== "") url.searchParams.append(name, value.trim());
      }
      const res = await fetch0(url, { method: "HEAD", cache: "no-store" }).catch(() => null);
      if (res && res.ok && form.matches(".reads")) {
        // A refresh meanwhile has made the form anew.
        recorded = form.isConnected ? form : document.querySelector("form.reads");
        if (recorded) recorded.requestSubmit();
      } else if (res && res.ok) {
        location.assign(url);
      } else if (form.id === "filter") {
        show("The filter has already narrowed the rows below; Search all would ask the allocator.");
      } else if (form.matches(".reads")) {
        show("The recording has the metric types of the list alone.");
      } else {
        show("The recording explains the endpoints of the list alone.");
      }
    },
    true,
  );

  // suggest has a box suggest what the recording has.
  function suggest(box, id, known) {
    let list = document.getElementById(id);
    if (!list) {
      list = document.createElement("datalist");
      list.id = id;
      list.append(...known.map((v) => new Option(v, v)));
      document.body.append(list);
    }
    box.setAttribute("list", id);
  }

  // choose puts a list of what the recording has in the place of a box, and
  // starts it with the first. A box that suggests them would show none: a
  // browser suggests only what holds the text in the box, which is filled.
  // The box stays, hidden, with the value chosen, as the page reads it and
  // keeps it over a refresh. The page draws the list as its others (Select).
  // note, when given, is a last line that cannot be chosen.
  function choose(box, known, note) {
    if (box.style.display === "none") return;
    if (!box.value) box.value = known[0];
    const list = document.createElement("select");
    list.className = "pue-demo-choice";
    const values = known.includes(box.value) ? known : [box.value, ...known];
    list.append(...values.map((v) => new Option(v, v, v === box.value, v === box.value)));
    if (note) {
      const last = new Option(note, "");
      last.disabled = true;
      list.append(last);
    }
    list.addEventListener("change", () => { box.value = list.value; });
    box.style.display = "none";
    list.setAttribute("aria-label", box.closest("label").textContent.trim());
    // After the box: a refresh keeps the form's boxes by their order, and the
    // drawn list has one of its own.
    box.after(list);
  }

  // The boxes of a metric, "Identify metric source", and of a metric type, the
  // Collectors page's "to debug alone", which starts empty.
  function types() {
    for (const box of document.querySelectorAll('form.reads input[name="reads"]')) choose(box, METRICS, NOTE);
    const only = document.getElementById("only");
    if (only && !only.hasAttribute("list")) suggest(only, "pue-demo-types", TYPES);
  }

  // A rule's Explain form offers the endpoints the recording explained, and
  // the example that no observer has.
  function explain() {
    for (const form of document.querySelectorAll("form.explain:not(.reads)")) {
      const box = form.elements.endpoint;
      const rule = form.elements.rule || form.elements.job;
      const known = rule && Object.hasOwn(ENDPOINTS, rule.value) ? ENDPOINTS[rule.value] : [];
      if (box && known.length > 0) choose(box, [...known, EXAMPLE]);
    }
  }

  // Edit a copy never makes its copy: the page's own handler does not get
  // the click, by mouse, touch or keyboard.
  document.addEventListener(
    "click",
    (e) => {
      if (!(e.target instanceof Element) || !e.target.closest("#edit-copy")) return;
      e.preventDefault();
      e.stopImmediatePropagation();
      show("The demo cannot run an edited copy of a collector.");
    },
    true,
  );

  // Each collector opened gets the target the recording probed it with, told
  // to the page as typed, so its Copy as buttons offer the probe.
  let filled;
  function fill() {
    const c = document.getElementById("configured");
    const t = document.getElementById("target");
    if (!c || !t || c.value === filled) return;
    filled = c.value;
    const v = TARGETS[c.value];
    if (!v || t.value) return;
    t.value = v;
    t.dispatchEvent(new Event("input", { bubbles: true }));
  }

  // The playground shows its answer's values to pick from when it first
  // opens; Text is beside it, and stays chosen once a visitor chooses it.
  let offered = false;
  function offerPick() {
    const c = document.getElementById("configured");
    const pick = document.querySelector('input[name="body-view"][value="pick"]');
    if (offered || !c || c.value !== "" || !pick) return;
    offered = true;
    if (!pick.checked) pick.click();
  }

  function links() {
    for (const a of document.querySelectorAll("a[href]")) {
      if (a.origin !== location.origin) {
        a.target = "_blank";
        a.rel = "noopener";
      }
    }
  }

  // The demo's page keeps the address of the page in the frame: a page that
  // changes it without a load tells it so, once it has changed its title too.
  function moved() {
    if (parent !== window) setTimeout(() => parent.dispatchEvent(new Event("pue-demo-moved")));
  }
  for (const name of ["pushState", "replaceState"]) {
    const change = history[name];
    history[name] = function (...args) {
      change.apply(this, args);
      moved();
    };
  }
  addEventListener("popstate", moved);
  addEventListener("hashchange", moved);

  function start() {
    missing();
    fill();
    offerPick();
    explain();
    types();
    links();
    tidy();
    new MutationObserver(() => {
      fill();
      offerPick();
      explain();
      types();
      tidy();
      links();
    }).observe(document.body, { subtree: true, childList: true, characterData: true });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", start);
  else start();
})();
`;

export const FRAME_CSS = `.pue-demo-missing {
  --bg: #f6f6f4; --text-primary: #191919; --text-secondary: #5c5c5c; --accent: #1a64c0;
  color-scheme: light;
  margin: 0;
  padding: 32px;
  color: var(--text-secondary);
  background: var(--bg);
  font: 15px/1.5 Inter, system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
}
@media (prefers-color-scheme: dark) {
  :root:not([data-theme="light"]) .pue-demo-missing {
    --bg: #111111; --text-primary: #efefef; --text-secondary: #9c9c9c; --accent: #338ced;
    color-scheme: dark;
  }
}
:root[data-theme="dark"] .pue-demo-missing {
  --bg: #111111; --text-primary: #efefef; --text-secondary: #9c9c9c; --accent: #338ced;
  color-scheme: dark;
}
.pue-demo-missing h1 {
  margin: 0 0 8px;
  color: var(--text-primary);
  font-size: 18px;
}
form.reads .listbox [role="option"][aria-disabled="true"] {
  margin-top: 4px;
  color: #4a3206;
  background: #f2c57a;
  white-space: normal;
}
/* The button stands beside the list, which is narrower than the box was. */
@media (min-width: 641px) {
  form.reads label:first-of-type:has(.select-wrap) { flex: none; }
}
.pue-demo-missing a {
  color: var(--accent);
}
.pue-demo-pending {
  display: none !important;
}
.pue-demo-notice {
  position: fixed;
  top: 8px;
  left: 50%;
  transform: translateX(-50%);
  z-index: 1000;
  display: flex;
  align-items: center;
  gap: 10px;
  width: max-content;
  max-width: calc(100vw - 24px);
  box-sizing: border-box;
  padding: 8px 8px 8px 14px;
  border-radius: 6px;
  font: 500 13px/18px system-ui, sans-serif;
  color: #4a3206;
  background: #f2c57a;
  box-shadow: 0 6px 20px rgb(0 0 0 / 35%);
}
.pue-demo-notice[hidden] {
  display: none;
}
.pue-demo-notice a {
  color: inherit;
  text-decoration: underline;
}
.pue-demo-close {
  flex: none;
  display: grid;
  place-items: center;
  width: 24px;
  height: 24px;
  margin: -3px 0;
  padding: 0;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: inherit;
  cursor: pointer;
}
.pue-demo-close svg {
  width: 10px;
  height: 10px;
  stroke: currentColor;
  stroke-width: 1.8;
  stroke-linecap: round;
  fill: none;
}
.pue-demo-close:hover {
  background: rgb(74 50 6 / 12%);
}
.pue-demo-close:focus-visible {
  outline: 2px solid #4a3206;
  outline-offset: 1px;
}
`;
