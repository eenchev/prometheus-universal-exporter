// What the Collectors page's playground makes of a value picked in a JSON
// answer (Pick values): the jq expressions that read it, the labels that tell
// its series apart, the series it gives, and the rule in the collector's
// YAML. None of it touches an element of the page; picklib_test.go runs it
// under Node, and the rules it writes through the exporter's own transform.
//
// A path is the list of the keys and indexes from the top of the answer to
// the value picked. A level of it repeats where a list, or an object whose
// entries are alike, holds more like the value: the rule then makes a series
// for each entry, or for the one picked.

const pickObject = (value) => value !== null && typeof value === "object" && !Array.isArray(value);
const pickKind = (value) => value === null ? "null" : Array.isArray(value) ? "array" : typeof value;
const pickScalar = (value) => ["string", "number", "boolean"].includes(typeof value);
const pickDate = /^\d{4}-\d\d-\d\d$/;
const pickTime = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d([.,]\d+)?(Z|[+-]\d\d:\d\d)$/;
const pickNumber = /^\s*[+-]?(\d+\.?\d*|\.\d+)(e[+-]?\d+)?\s*$/i;

// pickAt is the value at path, undefined where the answer has none.
function pickAt(root, path) {
  let value = root;
  for (const key of path) {
    if (value === null || typeof value !== "object" || !Object.hasOwn(value, key)) return undefined;
    value = value[key];
  }
  return value;
}

// pickReads says how a value is read as a metric's: "number", "time" and
// "date" by a time_format, "text" as the label of a series of 1, or "" for
// one that no rule reads.
function pickReads(value) {
  if (typeof value === "number" || typeof value === "boolean") return "number";
  if (typeof value !== "string" || value.trim() === "") return "";
  if (pickNumber.test(value)) return "number";
  // One that only looks like a time, as 0000-00-00 does, is a text.
  if (!Number.isNaN(Date.parse(value.replace(",", ".")))) {
    if (pickTime.test(value)) return "time";
    if (pickDate.test(value)) return "date";
  }
  return "text";
}

// pickReaches is whether a value like the one picked is at rest below value,
// any entry of a list standing for the one picked.
function pickReaches(value, rest) {
  for (let i = 0; i < rest.length; i++) {
    if (Array.isArray(value)) return value.some((item) => pickReaches(item, rest.slice(i + 1)));
    if (!pickObject(value) || !Object.hasOwn(value, rest[i])) return false;
    value = value[rest[i]];
  }
  return pickScalar(value);
}

// pickLevels are the levels of path that repeat: at, the place in path of
// the entry's key; map, whether it is an object's; count, how many entries;
// and every, whether a series for each is what is offered first, as it is
// for a list alone: an object's keys mostly name different things.
function pickLevels(root, path) {
  const levels = [];
  let value = root;
  path.forEach((key, at) => {
    if (Array.isArray(value)) {
      levels.push({ at, map: false, count: value.length, every: true });
    } else {
      const entries = Object.values(value), kind = pickKind(value[key]), rest = path.slice(at + 1);
      const alike = entries.length > 1 && entries.every((entry) => pickKind(entry) === kind) && entries.filter((entry) => pickReaches(entry, rest)).length > 1;
      if (alike && (rest.length > 0 || kind === "number")) levels.push({ at, map: true, count: entries.length, every: false });
    }
    value = value[key];
  });
  return levels;
}

// jq's path of key below base, "" being the document itself.
const pickPlainKey = /^[A-Za-z_][A-Za-z0-9_]*$/;
function pickJoin(base, key) {
  if (typeof key === "number") return (base || ".") + "[" + key + "]";
  return pickPlainKey.test(key) ? base + "." + key : (base || ".") + "[" + JSON.stringify(key) + "]";
}
const pickPath = (base, path) => path.reduce(pickJoin, base) || ".";

// pickWords is a key as the words of a metric's or a label's name.
const pickWords = (key) => String(key).replace(/([a-z0-9])([A-Z])/g, "$1_$2").replace(/([A-Z]+)([A-Z][a-z])/g, "$1_$2").toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^_+|_+$/g, "");
const pickSingular = (word) => /ies$/.test(word) && word.length > 4 ? word.slice(0, -3) + "y" : /(ss|x|ch|sh)es$/.test(word) ? word.slice(0, -2) : /[^suia]s$/.test(word) || /as$/.test(word) ? word.slice(0, -1) : word;
// What the entries of the level at are called: the nearest key above it.
function pickEntry(path, at) {
  for (let i = at - 1; i >= 0; i--) if (typeof path[i] === "string") return pickSingular(pickWords(path[i]));
  return "";
}

// The fields that mostly name a thing, best first.
const pickIdentity = ["name", "id", "uuid", "key", "hostname", "host", "title", "slug", "code", "serial", "address", "ip", "device", "label", "path", "url", "region", "type"];
const pickRank = (key) => { const at = pickIdentity.indexOf(pickWords(key)); return at < 0 ? pickIdentity.length : at; };
const pickCounted = /(^|_)(name|id|uuid|key|code|port|index|number|no|slot|unit|shard|partition|version|zone|serial)$/;
// A number, written as text too, names a thing only under such a key.
const pickNaming = (field, value) => typeof value === "boolean" || (typeof value === "number" && Number.isInteger(value) && pickCounted.test(pickWords(field)))
  || (typeof value === "string" && value !== "" && value.length <= 128 && !pickTime.test(value) && (!pickNumber.test(value) || pickCounted.test(pickWords(field))));
// pickFields are the fields of an entry that can be labels: its own and
// those one object down, as an entry's metadata.name is.
function pickFields(value) {
  const fields = [];
  if (!pickObject(value)) return fields;
  for (const [key, inner] of Object.entries(value)) {
    if (pickNaming(key, inner)) fields.push([key]);
    else if (pickObject(inner)) for (const [below, leaf] of Object.entries(inner)) if (pickNaming(below, leaf)) fields.push([key, below]);
  }
  return fields;
}

// pickLabels are the labels offered for the value at path, with the levels
// that every says make a series an entry: each its id, what it is read from
// (level, the place in every, or -1 for the whole document; key, an object's
// own key; path, the field below), a name, and whether it is chosen at
// first. Of each level that is the first field that tells its entries apart.
const pickLabelLimit = 16;
function pickLabels(root, path, every, text) {
  const labels = [], used = new Set(["__name__", "le", "quantile", "job", "instance"]);
  if (text) used.add(pickTextName(path));
  const add = (level, key, field, entry, chosen) => {
    const last = field.length === 0 ? "" : pickWords(field[field.length - 1]);
    const general = key || ["name", "key", "title"].includes(last) || last === "";
    const names = [general && entry !== "" ? entry : last || "key", ...(entry !== "" && last !== "" ? [entry + "_" + last] : []), pickWords([entry, ...field].join("_")) || "key"].map(pickLabelName);
    let name = (last === "id" && entry !== "" ? names[1] : names.find((n) => !used.has(n))) || names[0];
    for (let i = 2, base = name; used.has(name); i++) name = base + "_" + i;
    used.add(name);
    labels.push({ id: level + (key ? " key" : " " + JSON.stringify(field)), level, key, path: field, name, chosen });
  };
  every.forEach((level, i) => {
    const holder = pickAt(root, path.slice(0, level.at)), entry = pickEntry(path, level.at);
    if (level.map) add(i, true, [], entry, true);
    const items = Object.values(holder), below = path.slice(level.at + 1), picked = pickAt(root, path.slice(0, level.at + 1));
    const fields = pickFields(picked).filter((field) => JSON.stringify(field) !== JSON.stringify(below));
    const tells = (field) => {
      const values = items.map((item) => pickAt(item, field));
      return values.every(pickScalar) && new Set(values.map(String)).size === values.length;
    };
    fields.sort((a, b) => pickRank(a[a.length - 1]) - pickRank(b[b.length - 1]) || a.length - b.length);
    const first = level.map ? undefined : fields.find((field) => tells(field) && typeof pickAt(picked, field) !== "boolean" && (items.length > 1 || pickRank(field[field.length - 1]) < pickIdentity.length));
    for (const field of fields) add(i, false, field, entry, field === first);
  });
  const above = every.length === 0 ? path.slice(0, -1) : [];
  for (let i = above.length; i >= 0; i--) {
    const at = above.slice(0, i);
    if (!pickObject(pickAt(root, at))) continue;
    for (const [key, value] of Object.entries(pickAt(root, at))) {
      const field = [...at, key];
      if (typeof value === "string" && pickNaming(key, value) && JSON.stringify(field) !== JSON.stringify(path)) add(-1, false, field, pickEntry(field, field.length - 1), false);
    }
  }
  const chosen = labels.filter((label) => label.chosen);
  return [...chosen, ...labels.filter((label) => !label.chosen).slice(0, Math.max(0, pickLabelLimit - chosen.length))];
}
const pickLabelName = (name) => /^[a-z_]/.test(name) ? name : "_" + name;
// The label a picked text goes in: its key's name, or that of its list.
const pickTextName = (path) => pickLabelName((typeof path[path.length - 1] === "string" ? pickWords(path[path.length - 1]) : pickEntry(path, path.length)) || "value");

// pickName is a name for the metric of the value at path: the entry it is of
// and its key, such as room_celsius of .rooms[].celsius.
function pickName(path, every, reads, counter) {
  const keys = [];
  path.forEach((key, at) => {
    const level = every.find((l) => l.at === at);
    if (typeof key !== "string" || (level && level.map)) return;
    keys.push(every.some((l) => l.at > at && !path.slice(at + 1, l.at).some((k) => typeof k === "string")) ? pickSingular(pickWords(key)) : pickWords(key));
  });
  const words = [];
  for (const key of keys.slice(-3)) if (key !== "" && key !== words[words.length - 1]) words.push(key);
  let name = words.join("_") || "value";
  if (!/^[a-z_]/.test(name)) name = "_" + name;
  if (reads === "time" || reads === "date") return /_timestamp_seconds$/.test(name) ? name : name.replace(/_(timestamp|time|date)$/, "") + "_timestamp_seconds";
  if (reads === "text") return /_info$/.test(name) ? name : name + "_info";
  return counter && !/_total$/.test(name) ? name + "_total" : name;
}

// pickRule is the rule for the value at path of root. pick is what was
// chosen: every, the levels that make a series an entry, name, type,
// description and labels, those of pickLabels to write. Beside the rule it
// answers the series the answer gives: samples, each its labels and its
// value; missing, how many entries have no value; unread, how many have one
// that is no number; and same, whether two series have the same labels.
function pickRule(root, path, pick) {
  const every = pick.every, reads = pickReads(pickAt(root, path)), text = reads === "text";
  const wanted = pick.labels, last = every.length - 1;
  const between = (i) => path.slice(i < 0 ? 0 : every[i].at + 1, i < last ? every[i + 1].at : path.length);
  const keyed = every.map((level, i) => wanted.some((label) => label.key && label.level === i));
  // An entry above the innermost is bound to a variable where a label reads
  // it, and handed on beside the innermost.
  const parents = every.map((level, i) => i < last && wanted.some((label) => label.level === i));
  const variable = (i) => "parent" + (parents.slice(0, i).filter(Boolean).length || "");
  // absent are the levels whose list some entry above lacks, passed over.
  const absent = every.map(() => false);
  const look = (i, below) => {
    if (i > last) return;
    const holder = pickAt(below, between(i - 1));
    if (holder === null || typeof holder !== "object") { absent[i] = true; return; }
    for (const entry of Object.values(holder)) look(i + 1, entry);
  };
  look(0, root);
  let items = "", here = "";
  every.forEach((level, i) => {
    const holder = between(i - 1).reduce(pickJoin, here);
    here = (keyed[i] ? (holder === "" ? "" : holder + " | ") + "to_entries[]" : (holder || ".") + "[]") + (absent[i] ? "?" : "");
    if (parents[i]) {
      items += here + " as $" + variable(i) + " | ";
      here = "$" + variable(i) + (keyed[i] ? ".value" : "");
    }
  });
  const handed = parents.some(Boolean);
  if (every.length > 0) items += here + (handed ? " | {item: ., " + every.map((level, i) => i).filter((i) => parents[i]).map((i) => variable(i) + ": $" + variable(i)).join(", ") + "}" : "");
  const inner = (handed ? ".item" : "") + (last >= 0 && keyed[last] ? ".value" : "");
  const expressionOf = (label) => {
    if (label.level < 0) return pickPath(every.length > 0 ? "$root" : "", label.path);
    const base = label.level === last ? (handed ? ".item" : "") : "." + variable(label.level);
    if (label.key) return base + ".key";
    return pickPath(base + (keyed[label.level] ? ".value" : ""), label.path);
  };
  const value = pickPath(inner, between(last));
  const textName = text ? pickTextName(path) : "";
  const labels = wanted.map((label) => ({ name: label.name, expression: expressionOf(label) }));
  if (text) labels.push({ name: textName, expression: value });

  // The series, read from the answer as the rule reads it.
  const samples = [], seen = new Set();
  let missing = 0, unread = 0, same = false;
  const walk = (i, holders, below) => {
    if (i <= last) {
      const holder = pickAt(below, between(i - 1));
      if (holder === null || typeof holder !== "object") return;
      for (const [key, entry] of Object.entries(holder)) walk(i + 1, [...holders, { key, entry }], entry);
      return;
    }
    const found = pickAt(below, between(last)), given = {};
    for (const label of wanted) {
      const at = label.level < 0 ? pickAt(root, label.path) : label.key ? holders[label.level].key : pickAt(holders[label.level].entry, label.path);
      if (pickScalar(at) && at !== "") given[label.name] = String(at);
    }
    if (found === undefined || found === null || found === "") { missing++; return; }
    if (text) given[textName] = String(found);
    else if (pickReads(found) !== reads) { unread++; return; }
    const identity = JSON.stringify(Object.entries(given).sort());
    if (seen.has(identity)) same = true;
    seen.add(identity);
    samples.push({ labels: given, value: text ? "1" : reads === "number" ? String(Number(found)) : String(Date.parse(String(found).replace(",", ".")) / 1000) });
  };
  walk(0, [], root);

  const lines = ["- name: " + pickYAML(pick.name)];
  if (pick.description !== "") lines.push("  description: " + pickYAML(pick.description));
  lines.push("  type: " + pick.type);
  if (items !== "") lines.push("  items: " + pickYAML(items));
  // A text's series is there for an entry that has the text alone.
  lines.push("  expression: " + (text ? (missing > 0 ? pickYAML("if (" + value + ' // "") != "" then 1 else null end') : "1") : pickYAML(value)));
  if (reads === "time") lines.push("  time_format: rfc3339");
  if (reads === "date") lines.push('  time_format: "2006-01-02"');
  if (missing > 0) lines.push("  required: false");
  if (labels.length > 0) lines.push("  labels:");
  for (const label of labels) lines.push("    - name: " + pickYAML(label.name), "      expression: " + pickYAML(label.expression));
  return { lines, items, value, samples, missing, unread, same };
}

// pickYAML writes text as a YAML string, plain where it is read as that.
function pickYAML(text) {
  if (/^[A-Za-z_$.][^:#'"\\\n]*$/.test(text) && !/\s$/.test(text) && !/^(true|false|yes|no|on|off|y|n|null)$/i.test(text) && !/^\.(inf|nan)$/i.test(text)) return text;
  return "'" + text.replaceAll("'", "''") + "'";
}

// pickRules finds the metrics of a collector's YAML as it is written: the
// line of the key, from, the line after its last rule, to, the column of its
// rules' dashes, or an error for one written otherwise than as a block.
// from is -1 where there is no such key.
function pickRules(lines) {
  let top = -1, from = -1;
  for (let i = 0; i < lines.length; i++) {
    const at = /^(\s*(?:-\s+)?)(["']?)([A-Za-z_][\w-]*)\2\s*:(?:\s+(.*)|$)/.exec(lines[i]);
    if (!at || /^\s*#/.test(lines[i])) continue;
    if (top < 0) top = at[1].length;
    if (at[1].length !== top || at[3] !== "metrics") continue;
    const rest = (at[4] || "").replace(/(^|\s)#.*$/, "").trim();
    if (rest !== "" && !/^(\[\s*\]|null|~)$/.test(rest)) return { error: "The collector's metrics are written on one line. Write them as a block to add to them here." };
    from = i;
    break;
  }
  if (top < 0) top = 0;
  if (from < 0) return { top, from, to: lines.length, dash: top + 2 };
  let to = from + 1, dash = -1;
  for (let i = from + 1; i < lines.length; i++) {
    if (lines[i].trim() === "" || /^\s*#/.test(lines[i])) continue;
    const indent = lines[i].length - lines[i].trimStart().length, item = /^\s*-(\s|$)/.test(lines[i]);
    if (dash < 0 && item && indent >= top) dash = indent;
    if (indent < top || (indent === top && !(item && dash === top))) break;
    to = i + 1;
  }
  return { top, from, to, dash: dash < 0 ? top + 2 : dash };
}

// pickInsert puts rule, the lines of a rule, after the collector's others,
// and answers the YAML and the lines, counted from 1, the rule is on.
function pickInsert(yaml, rule) {
  const lines = yaml.replace(/\s+$/, "").split(/\r?\n/), at = pickRules(lines);
  if (at.error) return at;
  if (at.from < 0) {
    lines.push(" ".repeat(at.top) + "metrics:");
    at.to = lines.length;
  } else {
    lines[at.from] = lines[at.from].replace(/:\s*(\[\s*\]|null|~)/, ":");
  }
  lines.splice(at.to, 0, ...rule.map((line) => " ".repeat(at.dash) + line));
  return { yaml: lines.join("\n") + "\n", from: at.to + 1, to: at.to + rule.length };
}

// pickWithoutRules is a collector's YAML without its metrics' rules.
function pickWithoutRules(yaml) {
  const lines = yaml.replace(/\s+$/, "").split(/\r?\n/), at = pickRules(lines);
  if (!at.error && at.from >= 0) lines.splice(at.from + 1, at.to - at.from - 1);
  return lines.join("\n") + "\n";
}
// pickHasMetric is whether a rule of the YAML has the name.
function pickHasMetric(yaml, name) {
  const lines = yaml.split(/\r?\n/), at = pickRules(lines);
  return !at.error && at.from >= 0 && lines.slice(at.from, at.to).some((line) => new RegExp("^\\s{" + at.dash + "}(-\\s+|  )name:\\s*[\"']?" + name + "[\"']?\\s*$").test(line));
}
