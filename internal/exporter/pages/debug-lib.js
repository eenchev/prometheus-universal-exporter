// The Collectors page's helpers that touch no element of the page: reading what
// the exporter's endpoints answer, the series table's rows and its CSV, a
// run's requests as a timeline, and the state of the runs. The page places
// them in its script (@@debugLib@@), and debuglib_test.go runs them under
// Node with the cases the page depends on.

// AnswerError is an answer of one of the exporter's endpoints that the page
// cannot use: one that is not the JSON the page asked for, as a proxy, a
// sign-in page or a server error in front of the exporter answers, or JSON
// with a status that is no success and no error of the exporter's.
class AnswerError extends Error {
  constructor(message, status) {
    super(message);
    this.name = "AnswerError";
    this.status = status;
  }
}

// answerExcerptLimit bounds the text of an answer that an AnswerError
// quotes: enough to recognise a sign-in page or a proxy's error, never a
// whole page in the status line.
const answerExcerptLimit = 240;

// excerptOf is text, as an answer of type had it, made fit to quote: an
// HTML page's text without its markup, comments, scripts and styles (the
// patterns spell no comment's opening, which the page's own script may
// not hold), every run of
// white space one space, cut at answerExcerptLimit.
function excerptOf(text, type) {
  let shown = String(text || "");
  if (/html/i.test(type || "") || /^\s*</.test(shown)) {
    shown = shown.replace(/<(script|style)\b[\s\S]*?<\/\1\s*>/gi, " ").replace(/<!-{2}[\s\S]*?-{2}>/g, " ").replace(/<[^>]*>/g, " ")
      .replace(/&nbsp;/g, " ").replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&quot;/g, "\"").replace(/&#0*39;/g, "'").replace(/&amp;/g, "&");
  }
  shown = shown.replace(/\s+/g, " ").trim();
  return shown.length > answerExcerptLimit ? shown.slice(0, answerExcerptLimit) + "…" : shown;
}

// answerHint says what usually stands behind a status the exporter itself
// does not answer the page with.
function answerHint(status) {
  if (status === 401 || status === 403 || status === 407) return "; a proxy or a sign-in in front of the exporter may have refused it, or web.basic_auth asks for a password the browser does not have";
  if (status === 404) return "; the exporter serves this only with web.ui.debug on, under the address the page was opened at";
  if (status === 502 || status === 503 || status === 504) return "; a proxy in front of the exporter may not have reached it";
  return "";
}

// answerOf reads response, an answer of the exporter's endpoint what, as
// the JSON object the page asked for. One with a status that is no success
// is returned too when it carries the exporter's own error, which the page
// shows. Anything else is an AnswerError that says the status, the type and
// a bounded excerpt of the text, never a parser's complaint about the
// first character of an HTML page.
async function answerOf(response, what) {
  const type = response.headers.get("Content-Type") || "";
  const said = response.status + (response.statusText ? " " + response.statusText : "");
  let text;
  try {
    text = await response.text();
  } catch (error) {
    if (error && error.name === "AbortError") throw error;
    throw new AnswerError(what + " answered " + said + ", and its answer broke off: " + error.message, response.status);
  }
  if (/^application\/([\w.+-]+\+)?json\s*(;|$)/i.test(type.trim())) {
    let answer;
    try {
      answer = JSON.parse(text);
    } catch (error) {
      const excerpt = excerptOf(text, type);
      throw new AnswerError(what + " answered " + said + " with JSON that could not be read (" + error.message + ")" + (excerpt ? ": " + excerpt : ""), response.status);
    }
    const object = answer !== null && typeof answer === "object" && !Array.isArray(answer);
    if (object && (response.ok || (typeof answer.error === "string" && answer.error !== ""))) return answer;
    throw new AnswerError(what + " answered " + said + (object ? "" : " with JSON that is no object") + answerHint(response.status), response.status);
  }
  const excerpt = excerptOf(text, type);
  const kind = type === "" ? "no Content-Type" : type.split(";")[0].trim();
  throw new AnswerError(what + " answered " + said + " with " + kind + ", not the JSON the page asks for" + answerHint(response.status) + (excerpt ? ": " + excerpt : ""), response.status);
}

// readQuoted reads the quoted text of line that begins at its quote at,
// its escapes undone as the text format writes them (\\, \" and \n), and
// returns it and where it ends.
function readQuoted(line, at) {
  let out = "";
  for (let i = at + 1; i < line.length; i++) {
    const c = line[i];
    if (c === "\\" && i + 1 < line.length) {
      i++;
      out += line[i] === "n" ? "\n" : line[i];
    } else if (c === "\"") {
      return [out, i + 1];
    } else {
      out += c;
    }
  }
  return [out, line.length];
}

// samplesOf reads the series of text, the Prometheus text a run answered
// (debugExposition), as the series table's rows, each:
//
//   - name: the sample's name, with a histogram's or summary's suffix;
//   - metric: the metric it is of, as its TYPE line names it, which the
//     lint's findings name too;
//   - type: that TYPE line's type;
//   - labels: its labels, a bucket's le and a quantile's quantile among
//     them, undefined for none;
//   - value: as the text writes it, NaN, +Inf and a count's whole number
//     included.
//
// A name that is not classic is read in Prometheus 3's quoted syntax, as
// the text writes it, inside the braces: {"http.server.duration",le="1"}.
// A timestamp after the value is left out, as the table shows none.
//
// The series of a large run come a page at a time, each page whole lines
// (debugseries.go). at carries the metric and type of the last TYPE line
// read from one page to the next, so a page that begins among a metric's
// samples reads them as the metric's; it is left as the text leaves it.
function samplesOf(text, at = { metric: "", type: "untyped" }) {
  const out = [];
  let { metric, type } = at;
  for (const line of String(text || "").split("\n")) {
    if (line === "") continue;
    if (line.startsWith("#")) {
      if (!line.startsWith("# TYPE ")) continue;
      let rest = line.slice(7), name;
      if (rest.startsWith("\"")) {
        let end;
        [name, end] = readQuoted(rest, 0);
        rest = rest.slice(end);
      } else {
        const space = rest.indexOf(" ");
        name = space < 0 ? rest : rest.slice(0, space);
        rest = space < 0 ? "" : rest.slice(space);
      }
      metric = name;
      type = rest.trim() || "untyped";
      continue;
    }
    let i = 0, name = "", labels;
    while (i < line.length && line[i] !== "{" && line[i] !== " ") i++;
    name = line.slice(0, i);
    if (line[i] === "{") {
      i++;
      let first = true;
      while (i < line.length && line[i] !== "}") {
        if (line[i] === ",") { i++; continue; }
        let key;
        if (line[i] === "\"") {
          [key, i] = readQuoted(line, i);
        } else {
          const start = i;
          while (i < line.length && line[i] !== "=" && line[i] !== "," && line[i] !== "}") i++;
          key = line.slice(start, i);
        }
        if (line[i] === "=" && line[i + 1] === "\"") {
          let value;
          [value, i] = readQuoted(line, i + 1);
          if (!labels) labels = {};
          labels[key] = value;
        } else if (first && name === "") {
          name = key;
        }
        first = false;
      }
      i++;
    }
    const value = line.slice(i).trim().split(" ")[0];
    out.push({ name, metric, type, labels, value });
  }
  at.metric = metric;
  at.type = type;
  return out;
}

// sizeText is a number of bytes as the page says it: 512 bytes, 1.4 kB,
// 23.4 MB.
function sizeText(bytes) {
  if (bytes < 1000) return bytes + (bytes === 1 ? " byte" : " bytes");
  if (bytes < 1e6) return (bytes / 1e3).toFixed(1) + " kB";
  return (bytes / 1e6).toFixed(1) + " MB";
}

// csvCell is one cell of the CSV, as RFC 4180 writes it: in double quotes,
// each of its double quotes doubled, when it holds a comma, a quote, a line
// break or a blank at either end. A cell of a target's text that a
// spreadsheet would take for a formula, one that begins with =, +, -, @, a
// tab or a carriage return, is written after a single quote (asText), so
// that opening the file runs nothing a target wrote.
function csvCell(text, asText) {
  let cell = String(text);
  if (asText && /^[=+\-@\t\r]/.test(cell)) cell = "'" + cell;
  return /[",\r\n]|^\s|\s$/.test(cell) ? "\"" + cell.replaceAll("\"", "\"\"") + "\"" : cell;
}

// csvOf is the series table's rows as CSV: a header of name, each label
// name and value and type, then a line for each row of rows, a label a row
// lacks empty. Lines end in CRLF, and the text begins with a byte order
// mark, so a spreadsheet reads it as UTF-8. A value is written as the text
// writes it, NaN and ±Inf included, and never taken for a formula: the
// exporter writes it.
function csvOf(rows, labelNames) {
  const lines = [["name", ...labelNames, "value", "type"].map((cell) => csvCell(cell, true)).join(",")];
  for (const row of rows) {
    const cells = [csvCell(row.name, true)];
    for (const name of labelNames) cells.push(csvCell((row.labels && row.labels[name]) || "", true));
    cells.push(csvCell(row.value, false), csvCell(row.type, true));
    lines.push(cells.join(","));
  }
  return "﻿" + lines.join("\r\n") + "\r\n";
}

// waterfallPhases are the phases an HTTP request is timed by, as $timings
// names them, in the order they happen; first_byte runs from the request's
// start to the answer's first byte, so it is shown as a mark, not a span.
const waterfallPhases = ["dns", "connect", "tls"];

// missingPhases says why an HTTP request has no time for a phase, a text
// for each reason: timed is the names of the phases it has, ended whether
// it failed or was cancelled. An answered request that made no connection
// was sent on one still open from before; one that did make a connection
// looked no name up when its target is an address. It says nothing for the
// other types, whose connections have phases of their own.
function missingPhases(url, timed, ended) {
  if (!/^https?:\/\//i.test(url || "")) return [];
  const tls = /^https:/i.test(url);
  const phases = tls ? waterfallPhases : waterfallPhases.filter((name) => name !== "tls");
  const last = phases.findLastIndex((name) => timed.has(name));
  if (!timed.has("first_byte")) {
    if (!ended) return [last < 0 ? "phases not timed" : "first byte not timed"];
    return [last < 0 ? "ended before any phase finished" : "ended before " + (phases[last + 1] || "first byte")];
  }
  if (!timed.has("connect")) return ["reused an open connection, so no " + (tls ? "dns, connect or tls" : "dns or connect")];
  const said = [];
  if (!timed.has("dns")) said.push(hostIsAddress(url) ? "no dns: the target is an IP address" : "no dns lookup");
  if (tls && !timed.has("tls")) said.push("tls not timed");
  return said;
}

// hostIsAddress says whether url's host is an IP address, not a name.
function hostIsAddress(url) {
  try {
    const host = new URL(url).hostname;
    return host.startsWith("[") || /^\d+(\.\d+){3}$/.test(host);
  } catch (error) {
    return false;
  }
}

// waterfallOf lays a run's requests out on one time axis, from the run's
// start (debugShownRequest): each request sent a row, from its start to
// its end, with the phases it timed and the moment of its first byte; the
// time between one request's end and the next one's start a row of its own,
// which says what the trip waited for when the request before says
// (wait). A phase the request did not have is never drawn as 0: missing says
// why it has none (missingPhases). A request that was never sent is a row
// with no bar. The run's stages follow the requests, each a row. The stage
// that made the requests is no row of its own beside a single one, whose row
// carries it (stage); beside several it goes first, as their sum. end is
// where the axis ends, the last moment it shows.
function waterfallOf(requests, stages) {
  const rows = [];
  let end = 0, last = null;
  for (const request of requests || []) {
    const sent = typeof request.start_ms === "number" && typeof request.duration_ms === "number";
    const phases = [], timed = new Set();
    let firstByte = null;
    for (const phase of request.phases || []) {
      timed.add(phase.name);
      if (phase.name === "first_byte") firstByte = phase.end_ms;
      else phases.push({ name: phase.name, start: phase.start_ms, end: phase.end_ms });
      end = Math.max(end, phase.end_ms);
    }
    if (!sent) {
      rows.push({ kind: "request", request, sent: false, phases, firstByte, missing: [] });
      continue;
    }
    const start = request.start_ms, stop = request.start_ms + request.duration_ms;
    if (last && start - last.stop >= 0.5) {
      rows.push({ kind: "gap", start: last.stop, end: start, wait: last.request.wait || "" });
    }
    const missing = missingPhases(request.url, timed, Boolean(request.failed || request.cancelled));
    rows.push({ kind: "request", request, sent: true, start, end: stop, phases, firstByte, missing });
    end = Math.max(end, stop);
    // A gap is time no request was in flight: requests sent at once, as a
    // chain's fan-out sends them, may end in another order than they are
    // listed, so the next gap begins at the latest end so far.
    if (!last || stop >= last.stop) last = { request, stop };
  }
  const sent = rows.filter((row) => row.kind === "request" && row.sent);
  for (const stage of stages || []) {
    const row = { kind: "stage", stage, start: stage.start_ms, end: stage.start_ms + stage.duration_ms };
    end = Math.max(end, row.end);
    if (!stage.fetch || sent.length === 0) rows.push(row);
    else if (sent.length === 1) sent[0].stage = stage;
    else rows.unshift(row);
  }
  return { end, rows };
}

// RunState is the page's runs: the one in progress, which a new run or
// Cancel aborts, and the inputs of the result shown (key, a text that is
// the same for the same inputs), which the result is stale against once
// they change. A run that ends without an answer, failed, timed out or
// cancelled, leaves the result shown as it was.
class RunState {
  constructor() {
    this.running = null;
    this.shown = null;
  }
  // start begins a run of inputs, whose key it is, aborting the one in
  // progress, and returns it: its controller, whose signal the run's fetch
  // takes, and when it began.
  start(key, inputs) {
    if (this.running) this.running.controller.abort(new DOMException("A new run took its place", "AbortError"));
    const task = { key, inputs, controller: new AbortController(), cancelled: false, startedAt: new Date() };
    this.running = task;
    return task;
  }
  // cancel aborts the run in progress, as Cancel does; false when there is
  // none.
  cancel() {
    if (!this.running) return false;
    this.running.cancelled = true;
    this.running.controller.abort(new DOMException("Cancelled", "AbortError"));
    return true;
  }
  // drop aborts the run in progress for something else that takes its place,
  // as a probe does, so that its end says nothing.
  drop() {
    const task = this.running;
    this.running = null;
    if (task) task.controller.abort(new DOMException("A probe took its place", "AbortError"));
  }
  // end says how the run task ended, error being why it got no answer: "answered"
  // (its result is shown, refused or not), "cancelled", "superseded" by a
  // newer run, whose own end says what is shown, or "failed". Only an
  // answer replaces the result shown, and its inputs.
  end(task, error) {
    if (this.running !== task) return "superseded";
    this.running = null;
    if (error) return task.cancelled ? "cancelled" : "failed";
    this.shown = { key: task.key, inputs: task.inputs, at: task.startedAt };
    return "answered";
  }
  // stale says the result shown was made of other inputs than key.
  stale(key) {
    return this.shown !== null && this.shown.key !== key;
  }
}

// stableKey is value as text whose object keys are in order, so the same
// inputs give the same key however they were put together.
function stableKey(value) {
  if (Array.isArray(value)) return "[" + value.map(stableKey).join(",") + "]";
  if (value && typeof value === "object") return "{" + Object.keys(value).sort().map((key) => JSON.stringify(key) + ":" + stableKey(value[key])).join(",") + "}";
  return JSON.stringify(value === undefined ? null : value);
}
