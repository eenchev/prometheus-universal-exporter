// Pick values: the playground's pasted body as a tree, whose values are
// buttons. One pressed opens a form below the tree with the metric it would
// make — its name, type, description, whether it is of every entry of a list
// or of one, and its labels — and the series it gives, all worked out in the
// page (pick-lib.js) without a run. Add metric writes the rule after the
// others in the editor. A run's answer comes here by its own button, as the
// pasted body, so what is fetched and what is pasted are picked from alike.
// What the body holds is put in with textContent alone.
// Pick several, on, has a press tick a value instead, and one button adds the
// metrics of those ticked, each as the form would first offer it. A value
// that the collector's rules read already is marked in the tree. The last
// step names the collector and its path, and copies the YAML.
let picked = null, pickedBody = null, pickRoot;
// The values ticked, by the path their metrics read.
const ticked = new Map();
// The rules of the YAML written, read again when it changes.
let pickRulesRead = [], pickRulesOf = null;
function pickWritten() {
  const text = pickBase();
  if (text !== pickRulesOf) { pickRulesRead = pickRead(text); pickRulesOf = text; }
  return pickRulesRead;
}
// pickBase is the YAML a metric is added to. The example's own metric reads
// the example's answer alone, so it goes when another is picked from.
const pickOverExample = (yaml = written) => yaml === $("collector").dataset.example && $("body").value !== $("body").dataset.example;
const pickBase = (yaml = written) => yaml.trim() === "" ? pickStart : pickOverExample(yaml) ? pickWithoutRules(yaml) : yaml;
const pickStart = "name: my_collector\nrequest:\n  type: http\ntransform:\n  type: jq\n";
const pickSeveral = () => $("pick-several").checked;
const pickView = () => document.querySelector('input[name="body-view"]:checked').value;
// pickRefusal says why no value can be picked now, or "".
function pickRefusal() {
  const transform = typeWrittenIn(written, "transform"), decoder = typeWrittenIn(written, "decoder");
  if (stepNamesOf(written).length > 0) return "This collector makes a chain of requests, whose rules read the answer the chain makes. Write them in the YAML.";
  if (written.trim() !== "" && transform !== "jq" && transform !== "yq") return "A picked value is read with jq" + (transform === "" ? ", and this collector sets no transform.type. Set it to jq." : ", and this collector's transform is " + transform + ".");
  if (!["", "json", "yaml"].includes(decoder)) return "Values are picked from JSON, and this collector's decoder is " + decoder + ".";
  if ($("body").value.trim() === "") return "Paste a JSON body under Text, then pick its values here.";
  return "";
}
function showPicker() {
  const playground = $("configured").value === "", picking = playground && pickView() === "pick";
  $("body-views").hidden = !playground;
  $("body").hidden = picking;
  $("pick-part").hidden = !picking;
  orderPanels();
  if (!picking) return;
  let refusal = pickRefusal();
  const body = $("body").value;
  if (refusal === "" && body !== pickedBody) {
    closePick();
    ticked.clear();
    $("pick-done").hidden = true;
    pickedBody = null;
    try {
      pickRoot = JSON.parse(body);
      pickedBody = body;
      jsonView($("pick-tree"), body, pickLeaf);
      const first = $("pick-tree").querySelector(".jv-pick");
      if (first) first.tabIndex = 0;
    } catch (error) {
      refusal = "The body is not JSON: " + error.message;
    }
  }
  $("pick-note").textContent = refusal || (pickSeveral() ? "Press each value to add." : "Press a value to make a metric of it.");
  $("pick-several-part").hidden = refusal !== "";
  $("pick-tree").hidden = refusal !== "";
  $("pick-form").hidden = refusal !== "" || picked === null;
  if (picked) drawPick();
  drawTicked(refusal !== "");
  markPicked();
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
// The path with [] where the metric is of every entry, as jq writes it.
const pickShownPath = () => picked.path.reduce((text, key, at) => picked.levels.some((l) => l.every && l.at === at) ? (text || ".") + "[]" : pickJoin(text, key), "") || ".";
function openPick(button) {
  const path = jsonPathOf(button.closest(".jv-line")), reads = pickReads(pickAt(pickRoot, path));
  if (reads === "") return;
  const first = pickDefault(pickRoot, path, pickWritten());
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
  drawFinish(pickedBody === null);
  markPicked();
}
// A choice a level: a series for every entry, or the one picked alone.
function drawLevels() {
  $("pick-levels").replaceChildren(...picked.levels.map((level, i) => {
    const part = document.createElement("div"), title = document.createElement("div"), modes = document.createElement("div");
    const key = picked.path[level.at], holder = pickPath("", picked.path.slice(0, level.at));
    title.className = "kv-title";
    title.textContent = "Series of " + (holder === "." ? "the answer" : holder);
    modes.className = "modes";
    modes.setAttribute("role", "radiogroup");
    modes.setAttribute("aria-label", title.textContent);
    for (const every of [true, false]) {
      const label = document.createElement("label"), radio = document.createElement("input");
      radio.type = "radio";
      radio.name = "pick-level-" + i;
      radio.checked = level.every === every;
      radio.addEventListener("change", () => { level.every = every; relevel(); });
      label.append(radio, every ? "Every " + (level.map ? "key" : "item") + " (" + level.count + ")" : "Only " + (level.map ? key : "item " + (key + 1)));
      modes.append(label);
    }
    part.append(title, modes);
    return part;
  }));
}
const pickEvery = () => picked.levels.filter((level) => level.every);
// relevel offers the labels of the levels chosen, and draws the rest.
function relevel() {
  picked.labels = pickTellApart(pickRoot, picked.path, pickEvery(), pickLabels(pickRoot, picked.path, pickEvery(), picked.reads === "text"));
  $("pick-labels").replaceChildren(...picked.labels.map((label) => {
    const chip = document.createElement("label"), box = document.createElement("input"), text = document.createElement("span"), name = document.createElement("b");
    box.type = "checkbox";
    box.checked = label.chosen;
    box.addEventListener("change", () => { label.chosen = box.checked; drawPick(); });
    name.textContent = label.name;
    const level = pickEvery()[label.level];
    const value = label.level < 0 ? pickAt(pickRoot, label.path) : label.key ? picked.path[level.at] : pickAt(pickRoot, [...picked.path.slice(0, level.at + 1), ...label.path]);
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
  return pickRule(pickRoot, picked.path, {
    every: pickEvery(), labels: picked.labels.filter((label) => label.chosen), name: $("pick-name").value.trim(),
    type: picked.reads === "number" ? $("pick-type").value : "gauge", description: $("pick-description").value.trim(),
  });
}
const pickShown = 5;
function drawPick() {
  const path = pickShownPath();
  $("pick-path").textContent = path;
  const read = pickWritten(), pattern = pickPattern(picked.path, pickEvery());
  if (!picked.named) $("pick-name").value = pickFreeName(pickTaken(read, pattern), picked.path, pickEvery(), picked.reads, $("pick-type").value === "counter");
  if (!picked.described) $("pick-description").value = "Read from " + path;
  const rule = pickRuleNow(), name = $("pick-name").value.trim();
  const textOf = (sample) => {
    const labels = Object.entries(sample.labels).map(([key, value]) => key + "=" + JSON.stringify(value)).join(",");
    return name + (labels === "" ? "" : "{" + labels + "}") + " " + sample.value;
  };
  const more = rule.samples.length - pickShown;
  $("pick-preview").textContent = rule.samples.slice(0, pickShown).map(textOf).join("\n") + (more > 0 ? "\n… and " + more + " more" : "");
  // What stops the metric, and what is only to be known of it.
  const there = pickSame(read, rule.lines), by = read.filter((other) => pickFitsAlike(other.path, pattern)).map((other) => other.name);
  const wrong = pickNameWrong(name)
    || (there ? "Already added: " + name + " reads this value." : "") || (rule.same ? "Two series would have the same labels: choose a label that tells them apart." : "");
  const said = [];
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
  const chosen = pickSeveral() ? [...ticked.values()].map((tick) => ({ own: tick.path, pattern: tick.pattern })) : picked ? [{ own: picked.path, pattern: pickPattern(picked.path, pickEvery()) }] : [];
  for (const button of $("pick-tree").querySelectorAll(".jv-pick")) {
    const path = jsonPathOf(button.closest(".jv-line")), by = chosen.find((one) => pickFits(one.pattern, path));
    const own = by !== undefined && pickFits(by.own, path), names = added.filter((rule) => pickFits(rule.path, path)).map((rule) => rule.name);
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
  const path = jsonPathOf(button.closest(".jv-line"));
  $("pick-done").hidden = true;
  reachPick(button);
  const at = [...ticked].find(([, tick]) => pickFits(tick.pattern, path));
  if (at) ticked.delete(at[0]);
  else {
    const tick = pickDefault(pickRoot, path, pickWritten(), [...ticked.values()].map((other) => other.name));
    tick.pattern = pickPattern(path, tick.levels.filter((level) => level.every));
    ticked.set(JSON.stringify(tick.pattern), tick);
  }
  drawTicked(false);
  markPicked();
}
const tickRule = (tick) => pickRule(pickRoot, tick.path, { every: tick.levels.filter((level) => level.every), labels: tick.labels.filter((label) => label.chosen), name: tick.name, type: tick.type, description: "Read from " + tickShown(tick) });
const tickShown = (tick) => tick.pattern.reduce((text, key) => key === null ? (text || ".") + "[]" : pickJoin(text, key), "") || ".";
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
  const line = event.target.closest(".jv-line"), button = line && line.querySelector(":scope > .jv-pick");
  // Text being selected is not a press.
  if (button && (event.target.closest(".jv-pick") || String(getSelection()) === "")) (pickSeveral() ? tickPick : openPick)(button);
});
// One value is reached by Tab; the arrows, Home and End go on to the others
// in sight.
$("pick-tree").addEventListener("keydown", (event) => {
  const at = event.target.closest(".jv-pick");
  if (!at || event.altKey || event.ctrlKey || event.metaKey || !["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
  event.preventDefault();
  const all = [...$("pick-tree").querySelectorAll(".jv-pick")].filter((button) => !button.closest(".jv-closed > .jv-kids")), i = all.indexOf(at);
  const next = all[{ ArrowDown: Math.min(all.length - 1, i + 1), ArrowUp: Math.max(0, i - 1), Home: 0, End: all.length - 1 }[event.key]];
  at.tabIndex = -1;
  next.tabIndex = 0;
  next.focus();
});
for (const radio of document.querySelectorAll('input[name="body-view"]')) radio.addEventListener("change", showPicker);
$("pick-close").addEventListener("click", () => { const button = picked.button; closePick(); button.focus({ preventScroll: true }); });
$("pick-name").addEventListener("input", () => { picked.named = $("pick-name").value !== ""; if (picked.named) drawPick(); else $("pick-add").disabled = true; });
$("pick-description").addEventListener("input", () => { picked.described = true; });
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
// JSON pasted as the whole body is shown to pick from at once.
$("body").addEventListener("paste", () => wait(0).then(() => {
  const body = $("body").value;
  if (pickView() === "pick" || pickRefusal() !== "") return;
  try { if (typeof JSON.parse(body) !== "object") return; } catch (error) { return; }
  document.querySelector('input[name="body-view"][value="pick"]').checked = true;
  showPicker();
  checkStale();
  const first = $("pick-tree").querySelector(".jv-pick");
  if (first) first.focus({ preventScroll: true });
  $("body-heading").scrollIntoView({ block: "nearest" });
}));
// The example's answer is only there to be replaced: it is selected whole.
$("body").addEventListener("focus", () => { if ($("body").value === $("body").dataset.example) requestAnimationFrame(() => $("body").select()); });
// A run's answer as the pasted body to pick from: the playground's own, or a
// configured collector's, which a copy of the collector then reads.
function showPickAnswer() {
  const button = $("pick-answer"), shown = result.answer.response, body = bodyOf(result.answer);
  let why = "";
  if (body === null) why = "The response is not text";
  else if (shown.body_cut) why = "The response is too long to be shown whole";
  else if (result.answer.chain) why = "The response is a chain's";
  else {
    try { JSON.parse(body); } catch (error) { why = "The response is not JSON"; }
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
  $("content-type").value = "application/json";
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
