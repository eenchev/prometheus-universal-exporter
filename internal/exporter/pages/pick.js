// Pick values: the playground's pasted body as a tree, whose values are
// buttons. One pressed opens a form below the tree with the metric it would
// make — its name, type, description, whether it is of every entry of a list
// or of one, and its labels — and the series it gives, all worked out in the
// page (pick-lib.js) without a run. Add metric writes the rule after the
// others in the editor. A run's answer comes here by its own button, as the
// pasted body, so what is fetched and what is pasted are picked from alike.
// What the body holds is put in with textContent alone.
let picked = null, pickedBody = null, pickRoot;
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
  if (!picking) return;
  let refusal = pickRefusal();
  const body = $("body").value;
  if (refusal === "" && body !== pickedBody) {
    closePick();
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
  $("pick-note").textContent = refusal || "Press a value to make a metric of it.";
  $("pick-tree").hidden = refusal !== "";
  $("pick-form").hidden = refusal !== "" || picked === null;
  if (picked) drawPick();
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
  picked = { path, button, reads, levels: pickLevels(pickRoot, path), labels: [], named: false, described: false };
  $("pick-type").value = /(^|_)total$/.test(pickWords(path.filter((key) => typeof key === "string").pop() || "")) && reads === "number" ? "counter" : "gauge";
  $("pick-type").dispatchEvent(new Event("change"));
  $("pick-type-part").hidden = reads !== "number";
  $("pick-done").hidden = true;
  for (const other of $("pick-tree").querySelectorAll('.jv-pick[tabindex="0"]')) other.tabIndex = -1;
  button.tabIndex = 0;
  drawLevels();
  relevel();
  const form = $("pick-form");
  form.hidden = false;
  form.scrollIntoView({ block: form.offsetHeight > innerHeight * 0.6 ? "start" : "nearest", behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
}
function closePick() {
  picked = null;
  $("pick-form").hidden = true;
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
  picked.labels = pickLabels(pickRoot, picked.path, pickEvery(), picked.reads === "text");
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
  if (!picked.named) $("pick-name").value = pickName(picked.path, pickEvery(), picked.reads, $("pick-type").value === "counter");
  if (!picked.described) $("pick-description").value = "Read from " + path;
  const rule = pickRuleNow(), name = $("pick-name").value.trim();
  const textOf = (sample) => {
    const labels = Object.entries(sample.labels).map(([key, value]) => key + "=" + JSON.stringify(value)).join(",");
    return name + (labels === "" ? "" : "{" + labels + "}") + " " + sample.value;
  };
  const more = rule.samples.length - pickShown;
  $("pick-preview").textContent = rule.samples.slice(0, pickShown).map(textOf).join("\n") + (more > 0 ? "\n… and " + more + " more" : "");
  // What stops the metric, and what is only to be known of it.
  const wrong = !/^[a-zA-Z_:][a-zA-Z0-9_:]*$/.test(name) ? "A metric's name has letters, digits, _ and : alone, and starts with no digit."
    : rule.same ? "Two series would have the same labels: choose a label that tells them apart." : "";
  const said = [];
  if (rule.unread > 0) said.push(rule.unread + " of the values " + (rule.unread === 1 ? "is" : "are") + " not read like the one picked, so " + (rule.unread === 1 ? "it gives" : "they give") + " no series.");
  if (rule.missing > 0) said.push(rule.missing + (rule.missing === 1 ? " entry has" : " entries have") + " no value, so the rule is not required to give one.");
  if (wrong === "" && pickHasMetric(written, name)) said.push("The collector has a metric of this name already; the two rules make one metric.");
  $("pick-problem").textContent = wrong || said.join(" ");
  $("pick-problem").hidden = $("pick-problem").textContent === "";
  $("pick-problem").classList.toggle("wrong", wrong !== "");
  $("pick-name").setAttribute("aria-invalid", String(wrong !== "" && !rule.same));
  $("pick-add").disabled = wrong !== "";
}
// markPicked marks the value picked and, of those the tree has drawn, the
// others the metric reads.
function markPicked() {
  const every = picked ? new Set(pickEvery().map((level) => level.at)) : null;
  for (const button of $("pick-tree").querySelectorAll(".jv-pick")) {
    const own = picked !== null && button === picked.button;
    button.setAttribute("aria-pressed", String(own));
    let alike = false;
    if (picked && !own && every.size > 0) {
      const path = jsonPathOf(button.closest(".jv-line"));
      alike = path.length === picked.path.length && path.every((key, at) => every.has(at) || key === picked.path[at]);
    }
    button.classList.toggle("jv-alike", alike);
  }
}
$("pick-tree").addEventListener("click", (event) => {
  const line = event.target.closest(".jv-line"), button = line && line.querySelector(":scope > .jv-pick");
  // Text being selected is not a press.
  if (button && (event.target.closest(".jv-pick") || String(getSelection()) === "")) openPick(button);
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
const pickStart = "name: my_collector\nrequest:\n  type: http\ntransform:\n  type: jq\n";
let beforePick = "", afterPick = "";
$("pick-form").addEventListener("submit", (event) => {
  event.preventDefault();
  if (!picked || $("pick-add").disabled) return;
  // The example's own metric reads the example's answer alone.
  const example = written === $("collector").dataset.example && $("body").value !== $("body").dataset.example;
  const start = written.trim() === "" ? pickStart : example ? pickWithoutRules(written) : written;
  const put = pickInsert(start, pickRuleNow().lines);
  if (put.error) {
    $("pick-problem").textContent = put.error;
    $("pick-problem").classList.add("wrong");
    $("pick-problem").hidden = false;
    return;
  }
  beforePick = written;
  const button = picked.button, name = $("pick-name").value.trim();
  writePlayground(put.yaml, put.from, put.to);
  afterPick = written;
  closePick();
  $("pick-done-text").textContent = "Added " + name + (example ? ", in place of the example's metric" : "") + ".";
  $("pick-show").hidden = $("pick-undo").hidden = false;
  $("pick-done").hidden = false;
  $("pick-done").scrollIntoView({ block: "nearest" });
  button.focus({ preventScroll: true });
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
showPicker();
