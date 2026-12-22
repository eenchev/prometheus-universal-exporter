// The script and style sheet the Worker adds to each recorded page of an
// instance (docs/DEMO.md). The pages are otherwise the instances' own.
//
// The script shows a notice for 5 seconds each time the demo refuses a
// change or a run it has no recording of (it wraps fetch, and never changes
// a request or an answer), and refuses a form that would post. It fills the
// target of each probe form with the target the recording probed, so Probe
// shows a recorded answer at once. And it opens the links that leave the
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
  let notice, text, timer;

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
    if (refused) show();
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

  // Each collector opened gets the target the recording probed it with.
  let filled;
  function fill() {
    const c = document.getElementById("configured");
    const t = document.getElementById("target");
    if (!c || !t || c.value === filled) return;
    filled = c.value;
    const v = TARGETS[c.value];
    if (v && !t.value) t.value = v;
  }

  function links() {
    for (const a of document.querySelectorAll("a[href]")) {
      if (a.origin !== location.origin) {
        a.target = "_blank";
        a.rel = "noopener";
      }
    }
  }

  function start() {
    fill();
    links();
    tidy();
    new MutationObserver(() => {
      fill();
      tidy();
      links();
    }).observe(document.body, { subtree: true, childList: true, characterData: true });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", start);
  else start();
})();
`;

export const FRAME_CSS = `.pue-demo-pending {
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
