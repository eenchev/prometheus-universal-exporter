// Pick values: the playground's pasted body as a tree, a table or its lines,
// whose values are buttons. One pressed opens a form below the tree with the metric it would
// make — its name, type, description, whether it is of every entry of a list
// or of one, and its labels — and the series it gives, all worked out in the
// page (pick-lib.js, and pick-formats.js for what is not JSON) without a run.
// What the page does not read itself, the exporter decodes (/debug/decode). Add metric writes the rule after the
// others in the editor. A run's answer comes here by its own button, as the
// pasted body, so what is fetched and what is pasted are picked from alike.
// What the body holds is put in with textContent alone.
// Pick several, on, has a press tick a value instead, and one button adds the
// metrics of those ticked, each as the form would first offer it. A value
// that the collector's rules read already is marked in the tree. The last
// step names the collector and its path, and copies the YAML.
let picked = null, pickSource = null;
// What pickSource is made of, as pickPlan has it, and what the exporter
// answered of what it was asked last.
let pickedKey = "", pickAsked = { key: "" };
// The path of each button of what is not a tree of jsonView's.
const pickPlaced = new WeakMap();
const pickPathOf = (button) => pickPlaced.get(button) || jsonPathOf(button.closest(".jv-line"));
// The values ticked, by the path their metrics read.
const ticked = new Map();
// The rules of the YAML written, read again when it changes.
let pickRulesRead = [], pickRulesOf = null, pickRulesFrom = null;
function pickWritten() {
  const text = pickBase();
  if (text !== pickRulesOf || pickSource !== pickRulesFrom) { pickRulesRead = pickRead(text, pickSource); pickRulesOf = text; pickRulesFrom = pickSource; }
  return pickRulesRead;
}
// pickBase is the YAML a metric is added to. The example's own metric reads
// the example's answer alone, so it goes when another is picked from.
const pickOverExample = (yaml = written) => yaml === $("collector").dataset.example && $("body").value !== $("body").dataset.example;
const pickBase = (yaml = written) => yaml.trim() === "" ? pickStart : pickOverExample(yaml) ? pickWithoutRules(yaml) : yaml;
const pickStart = "name: my_collector\nrequest:\n  type: http\ntransform:\n  type: jq\n";
const pickSeveral = () => $("pick-several").checked;
const pickView = () => document.querySelector('input[name="body-view"]:checked').value;
// pickPlan is how the body is shown to pick from: refusal, why it is not;
// or key, what the source is of, and source, which makes it, or ask, what the
// exporter is asked to decode.
function pickPlan(yaml, body) {
  const transform = typeWrittenIn(yaml, "transform"), decoder = typeWrittenIn(yaml, "decoder").replace(/^auto$/, "");
  const reads = { jq: "tree", yq: "tree", csv: "table", xpath: "markup", css: "markup", regex: "text" }[transform];
  if (stepNamesOf(yaml).length > 0) return { refusal: "This collector makes a chain of requests, whose rules read the answer the chain makes. Write them in the YAML." };
  if (transform === "prometheus") return { refusal: "Prometheus text has its metrics' names and labels already: Run gives them all, with no rules." };
  if (yaml.trim() !== "" && !reads) return { refusal: "A picked value is read with jq, csv, xpath, css or regex" + (transform === "" ? ", and this collector sets no transform.type. Choose a format." : ", and this collector's transform is " + transform + ".") };
  if (decoder === "protobuf" || decoder === "binary") return { refusal: "A " + decoder + " answer is bytes, which cannot be pasted as text." };
  if (body.trim() === "") return { refusal: "Paste an answer under Text, then pick its values here." };
  const key = JSON.stringify([transform, decoder, body]);
  if ((reads || "tree") === "tree" && ["", "json"].includes(decoder)) {
    try {
      const root = JSON.parse(body);
      return { key, source: () => ({ ...pickTree(root), text: body }) };
    } catch (error) {
      if (decoder === "json") return { refusal: "The body is not JSON: " + error.message };
    }
  }
  if (reads === "text" && ["", "text"].includes(decoder)) return { key, source: () => pickText(body) };
  // A database's rows are pasted as the JSON a run shows of them.
  if (reads === "table") {
    const rows = pickRows(body);
    if (rows) return { key, source: () => rows };
    if (typeWrittenIn(yaml, "request") === "sql") return { refusal: "The rows of a query are pasted as JSON, a list of objects: [{\"column\": 1}]." };
  }
  return { key: key + pickBlockOf(yaml, "decoder") + pickBlockOf(yaml, "transform"), ask: { collector: yaml, body, content_type: readerForm().content_type ? $("content-type").value : "" }, transform };
}
// pickBlockOf is the lines of a block of the collector.
function pickBlockOf(yaml, name) {
  const lines = yaml.split(/\r?\n/), from = lines.findIndex((line) => new RegExp("^\\s*(-\\s+)?" + name + "\\s*:").test(line));
  if (from < 0) return "";
  const to = lines.findIndex((line, i) => i > from && /^\s*[\w-]+\s*:/.test(line) && line.search(/\S/) <= lines[from].replace(/-/, " ").search(/\S/));
  return lines.slice(from, to < 0 ? undefined : to).join("\n");
}
// pickAsk has the exporter decode the body as the collector would, and shows
// what comes back, if it is still what is asked for.
async function pickAsk(plan) {
  const asked = pickAsked = { key: plan.key };
  let answer;
  try {
    const response = await fetch(new URL("debug/decode", document.baseURI), {
      method: "POST", headers: { "Content-Type": "application/json", "X-Debug-Run": "decode" },
      body: JSON.stringify(plan.ask), cache: "no-store", credentials: "same-origin",
    });
    answer = await answerOf(response, "Reading the body");
  } catch (error) {
    answer = { error: error.message };
  }
  if (pickAsked !== asked) return;
  asked.error = answer.error || "";
  if (asked.error === "") {
    if (answer.table) asked.source = pickTable(answer.table.columns, answer.table.rows);
    else if (answer.markup) asked.source = pickMarkup(answer.markup, answer.decoder === "html", plan.transform);
    else if (answer.document !== undefined && answer.document !== null && typeof answer.document === "object") asked.source = { ...pickTree(answer.document), text: JSON.stringify(answer.document) };
    else asked.error = "The body holds no values to pick as " + answer.decoder + ".";
  }
  // What only looked like YAML is text.
  if (asked.error !== "" && pickGuessed === $("body").value) { pickGuessed = null; writeFormat(pickDetect($("body").value, true)); }
  showPicker();
}
// The collector has no rules yet, so its format follows what is pasted,
// until one is chosen for the body.
const pickOpenBase = () => written === $("collector").dataset.example ? pickWithoutRules(written) : pickBase();
const pickIsExample = (body) => body === $("body").dataset.example || Object.values(pickExamples).includes(body);
const pickOpen = () => pickRules(pickOpenBase().split(/\r?\n/)).error === undefined && pickRead(pickOpenBase()).length === 0 && typeWrittenIn(written, "request") !== "sql" && stepNamesOf(written).length === 0;
let pickFollowed = null, pickGuessed = null;
function followFormat() {
  const body = $("body").value;
  if (body === pickFollowed || pickIsExample(body) || body.trim() === "" || !pickOpen()) return;
  pickFollowed = body;
  const found = pickDetect(body), now = pickFormatOf(typeWrittenIn(written, "transform"), typeWrittenIn(written, "decoder"));
  if ((found.format === now && now !== "csv") || (now === "html-css" && found.format === "html")) return;
  pickGuessed = found.format === "yaml" ? body : null;
  writeFormat(found);
}
const pickTypes = { json: "application/json", yaml: "application/yaml", ndjson: "application/x-ndjson", csv: "text/csv", xml: "application/xml", html: "text/html", "html-css": "text/html", text: "text/plain", logfmt: "text/plain", ini: "text/plain", toml: "application/toml", sse: "text/event-stream", prometheus: "text/plain" };
function writeFormat(found) {
  const yaml = pickAsFormat(pickOpenBase(), found);
  if (yaml !== written) writePlayground(yaml, 0, -1);
  if (Object.values(pickTypes).includes($("content-type").value)) $("content-type").value = pickTypes[found.format];
}
function showFormat() {
  const select = $("pick-format"), open = pickOpen(), now = pickOverExample() ? "json" : pickFormatOf(typeWrittenIn(written, "transform"), typeWrittenIn(written, "decoder"));
  $("pick-format-part").hidden = !open || $("body").value.trim() === "";
  if (select.options.length === 0) select.append(...Object.entries(pickFormats).map(([value, format]) => new Option(format.name, value)));
  if (select.value === now) return;
  select.value = now;
  select.dispatchEvent(new Event("change"));
}
$("pick-format").addEventListener("change", () => {
  const format = $("pick-format").value;
  if (format === "" || $("pick-format-part").hidden || format === (pickOverExample() ? "json" : pickFormatOf(typeWrittenIn(written, "transform"), typeWrittenIn(written, "decoder")))) return;
  // The example is shown in the format chosen; an answer of one's own stays.
  const example = pickIsExample($("body").value);
  if (example) $("body").value = pickExamples[format] || $("body").dataset.example;
  const body = pickFollowed = $("body").value;
  pickGuessed = null;
  const found = pickDetect(body);
  if (example && format === "json" && written === pickAsFormat(pickWithoutRules($("collector").dataset.example), { format: pickFormatOf(typeWrittenIn(written, "transform"), typeWrittenIn(written, "decoder")) })) writePlayground($("collector").dataset.example, 0, -1);
  else writeFormat(found.format === format ? found : { format });
  showPicker();
  checkStale();
});
function showPicker() {
  const playground = $("configured").value === "", picking = playground && pickView() === "pick";
  $("body-views").hidden = !playground;
  $("body").hidden = picking;
  $("pick-part").hidden = !picking;
  orderPanels();
  if (!picking) return;
  followFormat();
  showFormat();
  const plan = pickPlan(pickBase(), $("body").value);
  let refusal = plan.refusal || "", waiting = false;
  if (refusal === "" && plan.key !== pickedKey) {
    closePick();
    ticked.clear();
    $("pick-done").hidden = true;
    pickedKey = "";
    if (plan.ask && pickAsked.key !== plan.key) pickAsk(plan);
    if (plan.ask && pickAsked.error === undefined) waiting = true;
    else if (plan.ask && pickAsked.error !== "") refusal = "The body is not read: " + pickAsked.error + ".";
    else {
      pickSource = plan.ask ? pickAsked.source : plan.source();
      pickedKey = plan.key;
      drawSource();
      const first = $("pick-tree").querySelector(".jv-pick");
      if (first) first.tabIndex = 0;
    }
  }
  const away = refusal !== "" || waiting;
  $("pick-note").textContent = refusal || (waiting ? "Reading the body…" : pickSeveral() ? "Press each value to add." : "Press a value to make a metric of it.") + (away ? "" : pickCut);
  $("pick-several-part").hidden = away;
  $("pick-tree").hidden = away;
  $("pick-form").hidden = away || picked === null;
  if (picked) drawPick();
  drawTicked(away);
  markPicked();
}
// drawSource shows the source: a tree of JSON, a table, the elements of a
// document, or lines. pickCut says what of it is left out.
let pickCut = "";
const pickRowsShown = 200, pickLinesShown = 1000;
function drawSource() {
  const box = $("pick-tree"), of = pickSource;
  pickCut = "";
  box.classList.toggle("pick-in-line", of.kind !== "tree");
  box.classList.toggle("pick-table-box", of.kind === "table");
  if (of.kind === "tree") { jsonView(box, of.text, pickLeaf); return; }
  jsonFolds(box);
  jsonRuns.delete(box);
  if (of.kind === "table") {
    const table = document.createElement("table"), head = document.createElement("tr"), body = document.createElement("tbody");
    table.id = "pick-table";
    head.append(...of.columns.map((name) => { const th = document.createElement("th"); th.scope = "col"; th.textContent = name; return th; }));
    body.append(...of.rows.slice(0, pickRowsShown).map((row, i) => {
      const line = document.createElement("tr");
      line.append(...of.columns.map((name, j) => { const cell = document.createElement("td"), text = row[j] ?? ""; if (text !== "") cell.append(pickButton(text, [i, j])); return cell; }));
      return line;
    }));
    const top = document.createElement("thead");
    top.append(head);
    table.append(top, body);
    box.replaceChildren(table);
    if (of.rows.length > pickRowsShown) pickCut = " The first " + pickRowsShown + " of " + of.rows.length + " rows are in the table; a metric reads them all.";
  } else if (of.kind === "markup") {
    const doc = document.createElement("div"), open = of.root.all.length <= 3000 ? Infinity : 6;
    doc.className = "jv-doc";
    doc.append(...of.root.nodes.map((node) => markupNode(node, 0, open)));
    box.replaceChildren(doc);
  } else {
    box.replaceChildren(...of.lines.slice(0, pickLinesShown).map((line, i) => {
      const own = document.createElement("div");
      own.className = "jv-line";
      let at = 0;
      of.words[i].forEach((word, j) => {
        if (!of.offers(i, j)) return;
        const start = word.start + word.before.length;
        own.append(line.slice(at, start), pickButton(word.core, [i, start]));
        at = start + word.core.length;
      });
      own.append(line.slice(at));
      if (line === "") own.append("\u00a0");
      return own;
    }));
    if (of.lines.length > pickLinesShown) pickCut = " The first " + pickLinesShown + " of " + of.lines.length + " lines are shown; a metric reads them all.";
  }
}
function pickButton(text, path) {
  const kind = pickReads(text), button = document.createElement("button");
  if (kind === "") return document.createTextNode(text);
  button.type = "button";
  button.className = "jv-pick";
  button.tabIndex = -1;
  button.setAttribute("aria-pressed", "false");
  button.append(jsonSpan(kind === "number" ? "jv-number" : "jv-string", text));
  pickPlaced.set(button, path);
  return button;
}
// markupNode is an element as its tags and what is between them, on one line
// where that is a text alone, and otherwise as a node that folds.
function markupNode(node, depth, open) {
  const line = document.createElement("div");
  line.className = "jv-line";
  if (typeof node === "string") { line.append(jsonSpan("jv-hint", node.trim())); return line; }
  const tag = node.tag.replace(/^\*\[local-name\(\)='|'\]$/g, "");
  line.append(jsonSpan("jv-punct", "<"), jsonSpan("jv-key", tag));
  for (const [name, value] of node.attributes) line.append(" ", jsonSpan("jv-summary", name + "="), jsonSpan("jv-punct", '"'), pickSource.offers(node, name) ? pickButton(value, [node.id, name]) : jsonSpan("jv-summary", value), jsonSpan("jv-punct", '"'));
  const end = jsonSpan("jv-punct", "</" + tag + ">");
  if (node.nodes.length === 0) { line.append(jsonSpan("jv-punct", "/>")); return line; }
  line.append(jsonSpan("jv-punct", ">"));
  if (node.kids.length === 0) {
    const text = node.nodes.join("");
    line.append(pickSource.offers(node, "") ? pickButton(text.trim(), [node.id, ""]) : jsonSpan("jv-hint", text.trim()), end);
    return line;
  }
  const whole = document.createElement("div"), kids = document.createElement("div"), tail = document.createElement("div"), toggle = document.createElement("button"), fold = jsonSpan("jv-fold", "");
  whole.className = "jv-node";
  kids.className = "jv-kids";
  tail.className = "jv-line jv-tail";
  toggle.type = "button";
  toggle.className = "jv-toggle";
  toggle.setAttribute("aria-label", tag);
  fold.append(jsonSpan("jv-punct", "…</" + tag + ">"));
  line.prepend(toggle);
  line.append(fold);
  tail.append(end);
  whole.append(line, kids, tail);
  // Its own text beside elements that have none is one value.
  const own = pickSource.offers(node, "");
  const entries = own ? [[null, node]] : node.nodes.map((inner) => [null, inner]);
  const make = own ? () => { const only = document.createElement("div"); only.className = "jv-line"; only.append(pickButton(pickSource.at([node.id, ""]), [node.id, ""])); return only; } : (inner) => markupNode(inner, depth + 1, open);
  jsonNodes.set(whole, { node: whole, entries, depth, kids, toggle, make, made: 0, built: false, failed: false, growing: false });
  jsonSet(whole, depth <= open);
  return whole;
}
function pickLeaf(value) {
  const shown = jsonLeaf(value);
  if (pickReads(value instanceof JSONNumber ? 0 : value) === "") return shown;
  const button = document.createElement("button");
  button.type = "button";
  button.className = "jv-pick";
  button.tabIndex = -1;
  button.setAttribute("aria-pressed", "false");
  button.append(shown);
  return button;
}
function openPick(button) {
  const path = pickPathOf(button), reads = pickReads(pickSource.at(path));
  if (reads === "") return;
  const first = pickDefault(pickSource, path, pickWritten());
  picked = { path, button, reads, levels: first.levels, labels: [], named: false, described: false };
  $("pick-type").value = first.type;
  $("pick-type").dispatchEvent(new Event("change"));
  $("pick-type-part").hidden = reads !== "number";
  $("pick-done").hidden = true;
  reachPick(button);
  drawLevels();
  relevel();
  const form = $("pick-form");
  form.hidden = false;
  drawFinish(false);
  form.scrollIntoView({ block: form.offsetHeight > innerHeight * 0.6 ? "start" : "nearest", behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
}
// reachPick makes button the tree's Tab stop.
function reachPick(button) {
  for (const other of $("pick-tree").querySelectorAll('.jv-pick[tabindex="0"]')) other.tabIndex = -1;
  button.tabIndex = 0;
}
function closePick() {
  picked = null;
  $("pick-form").hidden = true;
  drawFinish(pickedKey === "");
  markPicked();
}
// A choice a level: a series for every entry, or the one picked alone.
function drawLevels() {
  $("pick-levels").replaceChildren(...picked.levels.map((level, i) => {
    const part = document.createElement("div"), title = document.createElement("div"), modes = document.createElement("div");
    const said = pickSource.title(picked.path, level);
    title.className = "kv-title";
    title.textContent = said.title;
    modes.className = "modes";
    modes.setAttribute("role", "radiogroup");
    modes.setAttribute("aria-label", title.textContent);
    for (const every of [true, false]) {
      const label = document.createElement("label"), radio = document.createElement("input");
      radio.type = "radio";
      radio.name = "pick-level-" + i;
      radio.checked = level.every === every;
      radio.addEventListener("change", () => { level.every = every; relevel(); });
      label.append(radio, every ? said.every : said.only);
      modes.append(label);
    }
    part.append(title, modes);
    return part;
  }));
}
const pickEvery = () => picked.levels.filter((level) => level.every);
// relevel offers the labels of the levels chosen, and draws the rest.
function relevel() {
  picked.labels = pickTellApart(pickSource, picked.path, pickEvery(), pickSource.labels(picked.path, pickEvery(), picked.reads === "text"));
  $("pick-labels").replaceChildren(...picked.labels.map((label) => {
    const chip = document.createElement("label"), box = document.createElement("input"), text = document.createElement("span"), name = document.createElement("b");
    box.type = "checkbox";
    box.checked = label.chosen;
    box.addEventListener("change", () => { label.chosen = box.checked; drawPick(); });
    name.textContent = label.name;
    const value = pickSource.valueOf(picked.path, pickEvery(), label);
    text.append(name, " " + value);
    text.title = label.name + " = " + value;
    chip.append(box, text);
    return chip;
  }));
  $("pick-labels-part").hidden = picked.labels.length === 0;
  drawPick();
  markPicked();
}
function pickRuleNow() {
  return pickSource.rule(picked.path, {
    every: pickEvery(), labels: picked.labels.filter((label) => label.chosen), name: $("pick-name").value.trim(),
    type: picked.reads === "number" ? $("pick-type").value : "gauge", description: $("pick-description").value.trim(),
  });
}
const pickShown = 5;
function drawPick() {
  const read = pickWritten(), pattern = pickSource.pattern(picked.path, pickEvery()), path = pickSource.shown(picked.path, pickEvery());
  $("pick-path").textContent = path;
  if (!picked.named) $("pick-name").value = pickFreeName(pickSource, pickTaken(read, pattern), picked.path, pickEvery(), picked.reads, $("pick-type").value === "counter");
  if (!picked.described) $("pick-description").value = "Read from " + path;
  const rule = pickRuleNow(), name = $("pick-name").value.trim();
  const textOf = (sample) => {
    const labels = Object.entries(sample.labels).sort(([a], [b]) => (a < b ? -1 : 1)).map(([key, value]) => key + "=" + JSON.stringify(value)).join(",");
    return name + "{" + labels + "} " + sample.value;
  };
  const more = rule.samples.length - pickShown;
  // As a probe serves it, but for the braces of a series without labels.
  const said = [], help = $("pick-description").value.trim(), type = picked.reads === "number" ? $("pick-type").value : "gauge";
  const head = (help === "" ? "" : "# HELP " + name + " " + help.replaceAll("\\", "\\\\") + "\n") + "# TYPE " + name + " " + type + "\n";
  $("pick-preview").textContent = (rule.samples.length === 0 ? "" : head) + rule.samples.slice(0, pickShown).map(textOf).join("\n") + (more > 0 ? "\n… and " + more + " more" : "");
  // What stops the metric, and what is only to be known of it.
  const there = pickSame(read, rule.lines), by = read.filter((other) => pickFitsAlike(other.path, pattern)).map((other) => other.name);
  const wrong = pickNameWrong(name)
    || (there ? "Already added: " + name + " reads this value." : "") || (rule.same ? "Two series would have the same labels: " + (picked.labels.some((label) => label.level >= 0) ? "choose a label that tells them apart." : "nothing tells them apart, so choose the one picked alone.") : "");
  if (rule.unread > 0) said.push(rule.unread + " of the values " + (rule.unread === 1 ? "is" : "are") + " not read like the one picked, so " + (rule.unread === 1 ? "it gives" : "they give") + " no series.");
  if (rule.missing > 0) said.push(rule.missing + (rule.missing === 1 ? " entry has" : " entries have") + " no value, so the rule is not required to give one.");
  if (wrong === "" && read.some((other) => other.name === name)) said.push("The collector has a metric of this name already; the two rules make one metric.");
  else if (wrong === "" && by.length > 0) said.push("Already read by " + by.join(" and ") + ". This adds a second metric of it.");
  $("pick-problem").textContent = wrong || said.join(" ");
  $("pick-problem").hidden = $("pick-problem").textContent === "";
  $("pick-problem").classList.toggle("wrong", wrong !== "" && !there);
  $("pick-name").setAttribute("aria-invalid", String(pickNameWrong(name) !== ""));
  $("pick-add").disabled = wrong !== "";
}
const pickNameWrong = (name) => /^[a-zA-Z_:][a-zA-Z0-9_:]*$/.test(name) ? "" : "A metric's name has letters, digits, _ and : alone, and starts with no digit.";
const pickFitsAlike = (one, other) => one !== null && JSON.stringify(one) === JSON.stringify(other);
// markPicked marks the value picked, or those ticked, and, of those the tree
// has drawn, the others their metrics read; and the values that the
// collector's rules read already.
function markPicked() {
  const added = pickWritten().filter((rule) => rule.path !== null);
  const chosen = pickSeveral() ? [...ticked.values()].map((tick) => ({ own: tick.path, pattern: tick.pattern })) : picked ? [{ own: picked.path, pattern: pickSource.pattern(picked.path, pickEvery()) }] : [];
  for (const button of $("pick-tree").querySelectorAll(".jv-pick")) {
    const path = pickPathOf(button), by = chosen.find((one) => pickSource.fits(one.pattern, path));
    const own = by !== undefined && pickFits(by.own, path), names = added.filter((rule) => pickSource.fits(rule.path, path)).map((rule) => rule.name);
    button.setAttribute("aria-pressed", String(own));
    button.classList.toggle("jv-alike", by !== undefined && !own);
    button.classList.toggle("jv-added", names.length > 0);
    button.title = names.length > 0 ? "In " + names.join(", ") : "";
  }
}
// The entries of a node are made when it opens.
let markSoon = 0;
new MutationObserver(() => { if (!markSoon) markSoon = requestAnimationFrame(() => { markSoon = 0; markPicked(); }); }).observe($("pick-tree"), { childList: true, subtree: true });
// tickPick ticks a value to add, or unticks the one whose metric reads it.
function tickPick(button) {
  const path = pickPathOf(button);
  $("pick-done").hidden = true;
  reachPick(button);
  const at = [...ticked].find(([, tick]) => pickSource.fits(tick.pattern, path));
  if (at) ticked.delete(at[0]);
  else {
    const tick = pickDefault(pickSource, path, pickWritten(), [...ticked.values()].map((other) => other.name));
    tick.pattern = pickSource.pattern(path, tick.levels.filter((level) => level.every));
    ticked.set(JSON.stringify(tick.pattern), tick);
  }
  drawTicked(false);
  markPicked();
}
const tickRule = (tick) => pickSource.rule(tick.path, { every: tick.levels.filter((level) => level.every), labels: tick.labels.filter((label) => label.chosen), name: tick.name, type: tick.type, description: "Read from " + tickShown(tick) });
const tickShown = (tick) => pickSource.shown(tick.path, tick.levels.filter((level) => level.every));
// drawTicked lists the metrics of the values ticked, whose names can be
// written there, each with what stops it.
function drawTicked(refused) {
  const form = $("pick-list-form");
  form.hidden = refused || !pickSeveral() || ticked.size === 0;
  drawFinish(refused);
  if (form.hidden) { $("pick-list").replaceChildren(); return; }
  const rows = new Map([...$("pick-list").children].map((row) => [row.dataset.of, row]));
  $("pick-list").replaceChildren(...[...ticked].map(([key, tick]) => {
    if (rows.has(key)) return rows.get(key);
    const row = document.createElement("li"), head = document.createElement("div"), name = document.createElement("input"), out = document.createElement("button"), about = document.createElement("div"), path = document.createElement("code");
    row.dataset.of = key;
    head.className = "pick-head";
    about.className = "note";
    name.type = "text";
    name.spellcheck = false;
    name.autocapitalize = "off";
    name.value = tick.name;
    name.setAttribute("aria-label", "Name of the metric of " + tickShown(tick));
    name.addEventListener("input", () => { tick.name = name.value.trim(); checkTicked(); });
    out.type = "button";
    out.className = "icon-btn";
    out.textContent = "×";
    out.setAttribute("aria-label", "Leave out " + tickShown(tick));
    out.addEventListener("click", () => {
      const next = row.nextElementSibling || row.previousElementSibling;
      ticked.delete(key);
      drawTicked(false);
      markPicked();
      (next ? next.querySelector("button") : $("pick-tree").querySelector('.jv-pick[tabindex="0"]')).focus({ preventScroll: true });
    });
    path.textContent = tickShown(tick);
    about.append(path, document.createElement("span"));
    head.append(name, out);
    row.append(head, about);
    return row;
  }));
  checkTicked();
}
function checkTicked() {
  const read = pickWritten(), names = [...ticked.values()].map((tick) => tick.name);
  let stopped = false;
  for (const row of $("pick-list").children) {
    const tick = ticked.get(row.dataset.of), rule = tickRule(tick), said = row.querySelector(".note > span"), count = rule.samples.length;
    const unnamed = pickNameWrong(tick.name) || (names.filter((name) => name === tick.name).length > 1 ? "Two of these metrics have this name." : "");
    const wrong = unnamed || (pickSame(read, rule.lines) ? "Already added." : rule.same ? "Two of its series would have the same labels: add it by itself, to choose its labels." : "");
    if (wrong !== "") stopped = true;
    said.textContent = " " + (wrong || count + " series");
    said.classList.toggle("wrong", wrong !== "");
    row.querySelector("input").setAttribute("aria-invalid", String(unnamed !== ""));
  }
  $("pick-list-add").textContent = "Add " + ticked.size + (ticked.size === 1 ? " metric" : " metrics");
  $("pick-list-add").disabled = stopped;
}
$("pick-several").addEventListener("change", () => {
  // The value the form was open for is the first ticked.
  const button = picked && picked.button;
  closePick();
  ticked.clear();
  showPicker();
  if (button && pickSeveral()) tickPick(button);
});
$("pick-tree").addEventListener("click", (event) => {
  // A line, or a cell, of one value is pressed anywhere.
  const line = event.target.closest(".jv-line, td"), all = line ? line.querySelectorAll(":scope > .jv-pick") : [], button = event.target.closest(".jv-pick") || (all.length === 1 && !event.target.closest(".jv-toggle, .jv-fold") ? all[0] : null);
  // Text being selected is not a press.
  if (button && (event.target.closest(".jv-pick") || String(getSelection()) === "")) (pickSeveral() ? tickPick : openPick)(button);
});
// One value is reached by Tab; the arrows, Home and End go on to the others
// in sight.
$("pick-tree").addEventListener("keydown", (event) => {
  const at = event.target.closest(".jv-pick");
  if (!at || event.altKey || event.ctrlKey || event.metaKey || !["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
  event.preventDefault();
  const all = [...$("pick-tree").querySelectorAll(".jv-pick")].filter((button) => !button.closest(".jv-closed > .jv-kids, [data-beyond]")), i = all.indexOf(at);
  const next = all[{ ArrowDown: Math.min(all.length - 1, i + 1), ArrowUp: Math.max(0, i - 1), Home: 0, End: all.length - 1 }[event.key]];
  at.tabIndex = -1;
  next.tabIndex = 0;
  next.focus();
});
for (const radio of document.querySelectorAll('input[name="body-view"]')) radio.addEventListener("change", showPicker);
$("pick-close").addEventListener("click", () => { const button = picked.button; closePick(); button.focus({ preventScroll: true }); });
$("pick-name").addEventListener("input", () => { picked.named = $("pick-name").value !== ""; if (picked.named) drawPick(); else $("pick-add").disabled = true; });
$("pick-description").addEventListener("input", () => { picked.described = true; drawPick(); });
$("pick-type").addEventListener("change", () => { if (picked && !$("pick-form").hidden) drawPick(); });
// writePlayground puts text in the editor as the playground, as an edit of
// it does, and marks the lines from to to as added.
function writePlayground(text, from, to) {
  setEditor(text);
  editorArea.dispatchEvent(new Event("input", { bubbles: true }));
  added = [];
  for (let n = from; n <= to; n++) added.push(n);
  drawEditor();
  if (from > 0) showAdded();
}
function showAdded() {
  if (added.length === 0) return;
  scroller().scrollTop = Math.max(0, rowTop(rowOf[added[0] - 1]) - 2 * editorLine());
  followScroll();
}
let beforePick = "", afterPick = "";
// addPicked writes the rules after the collector's others, as one change that
// Undo takes back, and answers what stops it, or "".
function addPicked(rules, names) {
  const example = pickOverExample();
  let yaml = pickBase(), from = 0, to = 0;
  for (const rule of rules) {
    const put = pickInsert(yaml, rule);
    if (put.error) return put.error;
    yaml = put.yaml;
    from = from || put.from;
    to = put.to;
  }
  beforePick = written;
  writePlayground(yaml, from, to);
  afterPick = written;
  $("pick-done-text").textContent = "Added " + (names.length > 3 ? names.length + " metrics" : names.join(", ")) + (example ? ", in place of the example's metric" : "") + ".";
  $("pick-show").hidden = $("pick-undo").hidden = false;
  $("pick-done").hidden = false;
  return "";
}
$("pick-form").addEventListener("submit", (event) => {
  event.preventDefault();
  if (!picked || $("pick-add").disabled) return;
  const button = picked.button, error = addPicked([pickRuleNow().lines], [$("pick-name").value.trim()]);
  if (error !== "") {
    $("pick-problem").textContent = error;
    $("pick-problem").classList.add("wrong");
    $("pick-problem").hidden = false;
    return;
  }
  closePick();
  $("pick-done").scrollIntoView({ block: "nearest" });
  button.focus({ preventScroll: true });
});
$("pick-list-form").addEventListener("submit", (event) => {
  event.preventDefault();
  if (ticked.size === 0 || $("pick-list-add").disabled) return;
  const ticks = [...ticked.values()], error = addPicked(ticks.map((tick) => tickRule(tick).lines), ticks.map((tick) => tick.name));
  if (error !== "") { $("pick-note").textContent = error; return; }
  ticked.clear();
  drawTicked(false);
  markPicked();
  $("pick-done").scrollIntoView({ block: "nearest" });
  $("pick-tree").querySelector('.jv-pick[tabindex="0"]').focus({ preventScroll: true });
});
$("pick-show").addEventListener("click", () => {
  editorBox.scrollIntoView({ block: "center", behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
  showAdded();
});
$("pick-undo").addEventListener("click", () => {
  const undone = written === afterPick;
  if (undone) writePlayground(beforePick, 0, -1);
  $("pick-done-text").textContent = undone ? "Taken out again." : "The YAML has changed since: take the metric out there.";
  $("pick-show").hidden = $("pick-undo").hidden = true;
});
// The last step: the collector's name and path, written into the YAML as they
// are typed, and the YAML to copy, as a file of collectors has it. It is
// there once the playground is no longer what it started as.
const finishFields = [["pick-collector", "", "name"], ["pick-request-path", "request", "path"]];
function drawFinish(refused) {
  const copy = configuredYAML.get(copiedFrom), start = copiedFrom === "" ? $("collector").dataset.example : copy && (copy.copy || copy.yaml);
  // Not beside a metric being made, whose form comes first.
  $("pick-finish").hidden = refused || picked !== null || ticked.size > 0 || written === start || pickRead(written).length === 0;
  if ($("pick-finish").hidden) return;
  for (const [id, above, key] of finishFields) {
    const field = $(id), value = pickGet(written, above, key);
    field.disabled = value === null;
    if (field !== document.activeElement) field.value = value === null ? "" : value;
  }
  $("pick-path-part").hidden = !["", "http"].includes(typeWrittenIn(written, "request"));
  checkFinish();
}
function checkFinish() {
  const name = $("pick-collector"), path = $("pick-request-path"), own = name.value.trim();
  const unnamed = !name.disabled && !/^[a-zA-Z_][a-zA-Z0-9_]*$/.test(own) ? "A collector's name has letters, digits and _ alone, and starts with no digit." : "";
  const query = !$("pick-path-part").hidden && /[?#]/.test(path.value) ? "The path holds no query: write that under request.query in the YAML." : "";
  name.setAttribute("aria-invalid", String(unnamed !== ""));
  path.setAttribute("aria-invalid", String(query !== ""));
  $("pick-finish-problem").textContent = unnamed || query;
  $("pick-finish-problem").hidden = unnamed === "" && query === "";
  $("pick-copy").disabled = unnamed !== "" || query !== "";
}
for (const [id, above, key] of finishFields) {
  $(id).addEventListener("input", () => {
    const before = written, value = $(id).value.trim();
    $("pick-copied").textContent = "";
    // A name is never taken out: the YAML keeps the last one.
    if (key !== "name" || value !== "") writePlayground(pickSet(written, above, key, value), 0, -1);
    // The metric added last can still be taken out.
    if (before === afterPick && written !== before) {
      beforePick = pickSet(pickBase(beforePick), above, key, value);
      afterPick = written;
    }
    checkFinish();
  });
}
// An address pasted for the path gives its path: the target has the host.
$("pick-request-path").addEventListener("change", () => {
  const path = $("pick-request-path"), address = /^https?:\/\/[^/?#]*(.*)$/i.exec(path.value.trim());
  if (!address) return;
  path.value = address[1] || "/";
  path.dispatchEvent(new Event("input", { bubbles: true }));
});
$("pick-copy").addEventListener("click", async () => {
  const said = $("pick-copied"), example = pickGet(written, "", "name") === "example";
  said.classList.remove("copied");
  try {
    await navigator.clipboard.writeText(pickFile(written));
    said.textContent = "Copied." + (example ? " It is still named example." : "");
    said.classList.add("copied");
  } catch (error) {
    said.textContent = "The browser does not let the page copy; select the YAML in the editor instead.";
  }
});
// An answer pasted as the whole body is shown to pick from at once. What says
// nothing of its format is text, which stays as it is without a number.
$("body").addEventListener("paste", () => wait(0).then(() => {
  const body = $("body").value;
  if (pickView() === "pick" || body.trim() === "") return;
  if (pickOpen()) {
    const { format } = pickDetect(body);
    if (format === "prometheus") { followFormat(); checkStale(); return; }
    if (format === "text" && !/\d/.test(body)) return;
  } else if (pickPlan(pickBase(), body).refusal) return;
  document.querySelector('input[name="body-view"][value="pick"]').checked = true;
  showPicker();
  checkStale();
  const first = $("pick-tree").querySelector(".jv-pick");
  if (first) first.focus({ preventScroll: true });
  $("body-heading").scrollIntoView({ block: "nearest" });
}));
// The example's answer is only there to be replaced: it is selected whole.
$("body").addEventListener("focus", () => { if (pickIsExample($("body").value)) requestAnimationFrame(() => $("body").select()); });
// A run's answer as the pasted body to pick from: the playground's own, or a
// configured collector's, which a copy of the collector then reads.
function showPickAnswer() {
  const button = $("pick-answer"), shown = result.answer.response, body = bodyOf(result.answer);
  let why = "";
  if (body === null) why = "The response is not text";
  else if (shown.body_cut) why = "The response is too long to be shown whole";
  else if (result.answer.chain) why = "The response is a chain's";
  else {
    // Another format than the playground's collector reads is followed, as one
    // pasted is; a configured collector's own rules read its answer.
    const name = result.inputs.request.configured, copy = name === undefined ? null : configuredYAML.get(name);
    why = copy ? (pickPlan(copy.copy || copy.yaml, body).refusal || "") : pickDetect(body).format === "prometheus" ? "Prometheus text has its metrics' names and labels already" : "";
  }
  button.disabled = why !== "";
  button.title = why;
}
$("pick-answer").addEventListener("click", () => {
  const shown = result.answer.response, name = result.inputs.request.configured;
  if (name !== undefined) { if (!editCopy(name)) return; }
  else if ($("configured").value !== "") { goAt("collectors?playground=1"); ++turn; openCollector(""); }
  choose("paste");
  ownConnection();
  showMode();
  $("body").value = bodyOf(result.answer);
  $("content-type").value = ((shown.headers || []).map((line) => /^content-type:\s*(.*)$/i.exec(line)).find(Boolean) || ["", "application/json"])[1];
  $("status").value = parseInt(shown.status, 10) || 200;
  document.querySelector('input[name="body-view"][value="pick"]').checked = true;
  showPicker();
  checkStale();
  $("body-heading").scrollIntoView({ block: "center" });
  const first = $("pick-tree").querySelector(".jv-pick");
  if (first) first.focus({ preventScroll: true });
});
// In one column the playground has the answer first and its YAML below, as
// what is picked is written there. The panel without the focus is moved, so
// that a phone turned round keeps it.
function orderPanels() {
  const yaml = $("collector-panel"), input = $("response-panel"), grid = yaml.parentElement;
  if (grid.offsetParent === null) return;
  const first = $("configured").value === "" && getComputedStyle(grid).gridTemplateColumns.trim().split(/\s+/).length === 1 ? input : yaml;
  if (grid.firstElementChild === first) return;
  const other = first === input ? yaml : input;
  if (first.contains(document.activeElement)) first.after(other);
  else other.before(first);
}
new ResizeObserver(orderPanels).observe($("collector-panel").parentElement);
showPicker();
