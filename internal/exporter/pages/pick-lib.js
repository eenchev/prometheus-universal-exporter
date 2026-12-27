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
const pickNumber = /^\s*([+-]?(\d+\.?\d*|\.\d+)(e[+-]?\d+)?|[+-]?inf(inity)?|nan)\s*$/i;
// pickNumeric is a number, or a text of one, as a sample's value is written.
const pickNumeric = (value) => /^\s*nan/i.test(value) ? "NaN" : /^\s*[+-]?inf/i.test(value) ? (/^\s*-/.test(value) ? "-Inf" : "+Inf") : String(Number(value));

// pickHas is whether value may have key: a list an index, an object a name,
// and a text an index too, which is a character of it to the exporter's jq.
const pickHas = (value, key) => typeof key === "number" ? Array.isArray(value) || typeof value === "string" : pickObject(value);
// pickAt is the value at path, undefined where the answer has none.
function pickAt(root, path) {
  let value = root;
  for (const key of path) {
    if (!pickHas(value, key)) return undefined;
    if (typeof value === "string") value = [...value];
    if (!Object.hasOwn(value, key)) return undefined;
    value = value[key];
  }
  return value;
}

// pickReads says how a value is read as a metric's: "number", "time" and
// "date" by a time_format, "text" as the label of a series of 1, or "" for
// one that no rule reads.
function pickReads(value) {
  // One past a 64-bit float's range, 1e400, is no number to the exporter.
  if (typeof value === "number") return Number.isFinite(value) ? "number" : "";
  if (typeof value === "boolean") return "number";
  if (typeof value !== "string" || value.trim() === "") return "";
  if (pickNumber.test(value)) return /n/i.test(value) || Number.isFinite(Number(value)) ? "number" : "text";
  // One that only looks like a time, as 0000-00-00 does, is a text.
  if (pickRealDay(value) && !Number.isNaN(Date.parse(value.replace(",", ".")))) {
    if (pickTime.test(value)) return "time";
    if (pickDate.test(value)) return "date";
  }
  return "text";
}
// pickRealDay is whether a text starts with a day there is, at an hour there
// is: Date.parse takes February 30 for March 2, and 24:00 for the next day.
function pickRealDay(value) {
  const day = Date.parse(value.slice(0, 10) + "T00:00:00Z");
  return !Number.isNaN(day) && new Date(day).toISOString().slice(0, 10) === value.slice(0, 10) && value.slice(10, 13) !== "T24";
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
// for a list, and for an object whose keys are codes or ids, such as "200"
// and "404": the keys of another mostly name different things.
function pickLevels(root, path) {
  const levels = [];
  let value = root;
  path.forEach((key, at) => {
    if (Array.isArray(value)) {
      levels.push({ at, map: false, count: value.length, every: true });
    } else {
      const entries = Object.values(value), kind = pickKind(value[key]), rest = path.slice(at + 1), coded = pickCoded(Object.keys(value), rest.length > 0);
      const alike = coded || entries.length > 1 && entries.filter((entry) => pickReaches(entry, rest)).length > 1;
      if (alike && entries.every((entry) => pickKind(entry) === kind) && (rest.length > 0 || kind === "number" || coded)) levels.push({ at, map: true, count: entries.length, every: coded });
    }
    value = value[key];
  });
  return levels;
}

// pickCoded is whether an object's keys are codes or ids, each of one more
// thing of a kind: numbers, codes that start with one (5xx), UUIDs and
// hashes, and, where the entries are objects or lists, names alike but for
// their numbers (web-1, web-2). Dates and Unix times are none: a label of
// them makes new series for ever.
const pickHash = /^([0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|(?=.*\d)[0-9a-f]{12,})$/i;
function pickCoded(keys, deep) {
  if (keys.length === 0 || keys.some((key) => /^\d{4}-\d\d/.test(key) || /^1\d{9}(\d{3})?$/.test(key))) return false;
  return keys.every((key) => /^\d/.test(key) || pickHash.test(key)) || (deep && keys.length > 1 && keys.every((key) => /\d/.test(key)) && new Set(keys.map((key) => key.replace(/\d+/g, "0"))).size === 1);
}

// jq's path of key below base, "" being the document itself.
const pickPlainKey = /^[A-Za-z_][A-Za-z0-9_]*$/;
function pickJoin(base, key) {
  if (typeof key === "number") return (base || ".") + "[" + key + "]";
  return pickPlainKey.test(key) ? base + "." + key : (base || ".") + "[" + JSON.stringify(key) + "]";
}
const pickPath = (base, path) => path.reduce(pickJoin, base) || ".";
// pickPassing is pickPath as read from each of values: a key that some of them
// is of the wrong kind for, as a number between objects is, has a "?", without
// which jq fails there, and with it every entry after.
function pickPassing(base, path, values) {
  return path.reduce((text, key) => {
    const odd = values.some((value) => value !== null && value !== undefined && !pickHas(value, key));
    values = values.map((value) => pickAt(value, [key]));
    return pickJoin(text, key) + (odd ? "?" : "");
  }, base) || ".";
}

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
  if (text) used.add(pickTextName(path, every));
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
    const holder = pickAt(root, path.slice(0, level.at));
    // The keys of by_status are each a status, and "200" and "5xx" codes.
    const entry = level.map && Object.keys(holder).every((key) => /^[1-5](\d\d|xx)$/i.test(key)) ? "code" : pickEntry(path, level.at).replace(level.map ? /^by_(?=.)/ : /^$/, "");
    if (level.map) add(i, true, [], entry, true);
    const items = Object.values(holder), below = path.slice(level.at + 1), picked = pickAt(root, path.slice(0, level.at + 1));
    const fields = pickFields(picked).filter((field) => JSON.stringify(field) !== JSON.stringify(below) && !pickIsJSON(pickAt(picked, field)));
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
// A text that holds JSON, as an event's data, names nothing.
const pickIsJSON = (value) => typeof value === "string" && /^\s*[{[]/.test(value) && /[}\]]\s*$/.test(value);
const pickLabelName = (name) => /^[a-z_]/.test(name) ? name : "_" + name;
// The label a picked text goes in: its key's name, or that of its list, and
// value where every key is read, each a label itself.
const pickTextName = (path, every) => every.some((level) => level.map && level.at === path.length - 1) ? "value" : pickLabelName((typeof path[path.length - 1] === "string" ? pickWords(path[path.length - 1]) : pickEntry(path, path.length)) || "value");

// pickName is a name for the metric of the value at path: the entry it is of
// and its key, such as room_celsius of .rooms[].celsius. most is how many of
// the path's keys go in it.
function pickName(path, every, reads, counter, most = 3) {
  const keys = [];
  path.forEach((key, at) => {
    const level = every.find((l) => l.at === at);
    if (typeof key !== "string" || (level && level.map)) return;
    keys.push(every.some((l) => l.at > at && !path.slice(at + 1, l.at).some((k) => typeof k === "string")) ? pickSingular(pickWords(key)) : pickWords(key));
  });
  const words = [];
  for (const key of keys.slice(-most)) if (key !== "" && key !== words[words.length - 1]) words.push(key);
  let name = words.join("_") || "value";
  if (!/^[a-z_]/.test(name)) name = "_" + name;
  if (reads === "time" || reads === "date") return /_timestamp_seconds$/.test(name) ? name : name.replace(/_(timestamp|time|date)$/, "") + "_timestamp_seconds";
  if (reads === "text") return /_info$/.test(name) ? name : name + "_info";
  return counter && !/_total$/.test(name) ? name + "_total" : name;
}

// pickFreeName is pickName's name, or a longer one where another metric,
// one of taken, has it.
function pickFreeName(source, taken, path, every, reads, counter) {
  const short = source.name(path, every, reads, counter), long = source.name(path, every, reads, counter, 100);
  for (const name of [short, long]) if (!taken.has(name)) return name;
  for (let i = 2; ; i++) if (!taken.has(long + "_" + i)) return long + "_" + i;
}

// pickCounter is whether the value at path is taken for a counter: one whose
// own key, above the codes it is by, ends in total.
function pickCounter(path, every) {
  const own = path.filter((key, at) => typeof key === "string" && !every.some((level) => level.at === at)).pop();
  return /(^|_)total$/.test(pickWords(own || ""));
}

// pickTellApart chooses more of labels, while the ones chosen leave two
// series alike, until all are told apart. Where no field does, the choice
// stays as it was.
function pickTellApart(source, path, every, labels) {
  const ruleNow = () => source.rule(path, { every, labels: labels.filter((label) => label.chosen), name: "x", type: "gauge", description: "" });
  const more = labels.filter((label) => !label.chosen && label.level >= 0);
  // A picked text may change, so what tells its series apart without it is
  // better.
  for (const alike of [() => { const rule = ruleNow(); return rule.close ?? rule.same; }, () => ruleNow().same]) {
    if (more.length === 0 || !alike()) return labels;
    for (const label of more) {
      label.chosen = true;
      if (!alike()) return labels;
    }
    for (const label of more) label.chosen = false;
  }
  return labels;
}

// pickPattern is the path that the metric reads, null standing for every
// entry of a level.
const pickPattern = (path, every) => path.map((key, at) => every.some((level) => level.at === at) ? null : key);
// pickShownPath writes a pattern as jq does, with [] for every entry.
const pickShownPath = (pattern) => pattern.reduce((text, key) => key === null ? (text || ".") + "[]" : pickJoin(text, key), "") || ".";
const pickFits = (pattern, path) => pattern.length === path.length && pattern.every((key, at) => key === null || key === path[at]);
// pickDefault is what is offered first for the value at path of source
// (pick-formats.js, whose pickTree is that of a JSON document), and what
// several values added at once each become: its levels, labels, type and name,
// beside read, the collector's rules (pickRead), and taken, more names in use.
function pickDefault(source, path, read, taken = []) {
  const reads = pickReads(source.at(path)), levels = source.levels(path);
  let every = levels.filter((level) => level.every);
  const labelled = () => pickTellApart(source, path, every, source.labels(path, every, reads === "text"));
  let labels = labelled();
  // Entries of a document or a text that no label tells apart may have
  // little in common, and those of a list of numbers have no label to choose:
  // the one picked is offered alone.
  while ((source.kind !== "tree" || labels.every((label) => label.level < 0)) && every.length > 0 && source.rule(path, { every, labels: labels.filter((label) => label.chosen), name: "x", type: "gauge", description: "" }).same) {
    every.pop().every = false;
    every = levels.filter((level) => level.every);
    labels = labelled();
  }
  const counter = reads === "number" && source.counter(path, every);
  return { path, reads, levels, labels, type: counter ? "counter" : "gauge", name: pickFreeName(source, pickTaken(read, source.pattern(path, every), taken), path, every, reads, counter) };
}
// pickTaken are the names that a metric of pattern cannot have: the others'.
// The name of a rule that reads the very same is offered again, to be said to
// be there already.
const pickTaken = (read, pattern, more = []) => new Set([...more, ...read.filter((rule) => JSON.stringify(rule.path) !== JSON.stringify(pattern)).map((rule) => rule.name)]);

// pickRule is the rule for the value at path of root. pick is what was
// chosen: every, the levels that make a series an entry, name, type,
// description and labels, those of pickLabels to write. Beside the rule it
// answers the series the answer gives: samples, each its labels and its
// value; missing, how many entries have no value; unread, how many have one
// that is not read like the one picked; and same, whether two series have the same labels.
function pickRule(root, path, pick) {
  const every = pick.every, reads = pickReads(pickAt(root, path)), text = reads === "text";
  const wanted = pick.labels, last = every.length - 1;
  const between = (i) => path.slice(i < 0 ? 0 : every[i].at + 1, i < last ? every[i + 1].at : path.length);
  const keyed = every.map((level, i) => wanted.some((label) => label.key && label.level === i));
  // An entry above the innermost is bound to a variable where a label reads
  // it, and handed on beside the innermost.
  const parents = every.map((level, i) => i < last && wanted.some((label) => label.level === i));
  const variable = (i) => "parent" + (parents.slice(0, i).filter(Boolean).length || "");
  // entries are those of each level in the answer, and holds, whether what
  // holds them is there for every entry above; where not, it is passed over.
  const entries = [], holds = [];
  const above = (i) => i < 0 ? [root] : entries[i];
  every.forEach((level, i) => {
    const holders = above(i - 1).map((entry) => pickAt(entry, between(i - 1)));
    const held = holders.filter((holder) => holder !== null && typeof holder === "object");
    holds.push(held.length === holders.length);
    entries.push(held.flatMap((holder) => Object.values(holder)));
  });
  let items = "", here = "";
  every.forEach((level, i) => {
    const holder = pickPassing(here, between(i - 1), above(i - 1)), passed = holds[i] ? "" : "?";
    here = keyed[i] ? (holder === "." ? "" : holder + " | ") + "to_entries" + passed + "[]" : holder + "[]" + passed;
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
    return pickPassing(base + (keyed[label.level] ? ".value" : ""), label.path, entries[label.level]);
  };
  const value = pickPassing(inner, between(last), above(last));
  const textName = text ? pickTextName(path, every) : "";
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
    let whole = true;
    for (const label of wanted) {
      const at = label.level < 0 ? pickAt(root, label.path) : label.key ? holders[label.level].key : pickAt(holders[label.level].entry, label.path);
      if (pickScalar(at) && at !== "") given[label.name] = String(at);
      // An object or a list is no label's value: the exporter leaves the series out.
      if (at !== null && typeof at === "object") whole = false;
    }
    if (found === undefined || found === null || found === "") { missing++; return; }
    if (!whole || (text ? !pickScalar(found) : pickReads(found) !== reads)) { unread++; return; }
    if (text) given[textName] = String(found);
    const identity = JSON.stringify(Object.entries(given).sort());
    if (seen.has(identity)) same = true;
    seen.add(identity);
    samples.push({ labels: given, value: text ? "1" : reads === "number" ? pickNumeric(found) : String(Date.parse(String(found).replace(",", ".")) / 1000) });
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

// pickYAML writes text as a YAML string, plain where it is read as that. Only
// a double-quoted one holds a line break as it is.
function pickYAML(text) {
  if (/[\x00-\x1f\x7f-\x9f\u2028\u2029\ufeff]/.test(text)) return JSON.stringify(text).replace(/[\x7f-\x9f\u2028\u2029\ufeff]/g, (c) => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
  if (/^[A-Za-z_$./][^:#'"\\\n]*$/.test(text) && !/\s$/.test(text) && !/^(true|false|yes|no|on|off|y|n|null)$/i.test(text) && !/^\.(inf|nan)$/i.test(text)) return text;
  return "'" + text.replaceAll("'", "''") + "'";
}

// pickRules finds the metrics of a collector's YAML as it is written: the
// line of the key, from, the line after its last rule, to, the column of its
// rules' dashes, or an error for one written otherwise than as a block.
// from is -1 where there is no such key.
function pickRules(lines) {
  let top = -1, from = -1;
  if (/^\s*(-\s+)?\{/.test(lines.find((line) => !/^\s*(#|---\s*$|$)/.test(line)) || "")) return { error: "The collector is written in braces. Write it as a block to add metrics to it here." };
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
// pickScalarText is the text of a YAML scalar written on one line, undefined for
// one written otherwise.
function pickScalarText(text) {
  const single = /^'((?:[^']|'')*)'\s*(#.*)?$/.exec(text), double = /^("(?:[^"\\]|\\.)*")\s*(#.*)?$/.exec(text);
  if (single) return single[1].replaceAll("''", "'");
  if (double) { try { return JSON.parse(double[1]); } catch (error) { return undefined; } }
  return /^['"|>&*![{]/.test(text) ? undefined : text.replace(/(^|\s)#.*$/, "").trim();
}
const pickKeyLine = /^(\s*(?:-\s+)*)(["']?)([A-Za-z_][\w-]*)\2\s*:(?:\s+(.*)|$)/;
// pickRead reads the rules of a collector's YAML as far as picking needs:
// each its name, the path it reads as pickPattern has it, or null for one it
// cannot tell, as source reads it, and same, a text two rules share where the exporter takes them
// for the same rule.
function pickRead(yaml, source) {
  const lines = yaml.split(/\r?\n/), at = pickRules(lines), rules = [];
  if (at.error || at.from < 0) return rules;
  // A mapping's keys, at one column, each with its own lines below it.
  const fields = (from, to) => {
    const found = {}, column = (pickKeyLine.exec(lines[from]) || ["", ""])[1].length;
    let key = "";
    for (let i = from; i < to; i++) {
      if (lines[i].trim() === "" || /^\s*#/.test(lines[i])) continue;
      const own = pickKeyLine.exec(lines[i]);
      if (own && own[1].length === column) found[key = own[3]] = { text: (own[4] || "").trim(), from: i + 1, to: i + 1 };
      else if (key !== "") found[key].to = i + 1;
    }
    return found;
  };
  const items = (from, to) => {
    const starts = [];
    let dash = -1;
    for (let i = from; i < to; i++) {
      const own = /^(\s*)-(\s|$)/.exec(lines[i]);
      if (own && (dash < 0 || own[1].length === dash)) { dash = own[1].length; starts.push(i); }
    }
    return starts.map((start, i) => fields(start, i + 1 < starts.length ? starts[i + 1] : to));
  };
  const textOf = (field) => {
    if (!field) return "";
    const below = lines.slice(field.from, field.to).filter((line) => line.trim() !== "").map((line) => line.trim()).join("\n");
    if (below === "") return pickScalarText(field.text) ?? field.text;
    return /^[|>][+-]?$/.test(field.text) ? below : field.text + "\n" + below;
  };
  for (const rule of items(at.from + 1, at.to)) {
    const labels = rule.labels ? items(rule.labels.from, rule.labels.to).map((label) => Object.fromEntries(Object.entries(label).map(([key, field]) => [key, textOf(field)]))) : [];
    const [name, text, expression] = [rule.name, rule.items, rule.expression].map(textOf);
    rules.push({
      name, path: source ? source.read(text, expression, labels) : null,
      same: JSON.stringify([name, text, expression, ...["time_format", "labels_from", "value_map"].map((key) => textOf(rule[key])), labels.length === 0 ? textOf(rule.labels) : labels.map((label) => JSON.stringify(Object.entries(label).sort())).sort()]),
    });
  }
  return rules;
}

// pickReadPath is the path that a rule's items and expression read, null
// standing for every entry, or null where they are more than a path. A rule
// whose value is 1 reads the text in the last of its labels.
function pickReadPath(items, expression, labels) {
  // The keys at the start of a jq text, and what is after them.
  const keysOf = (text) => {
    const keys = [], key = /^(?:\.([A-Za-z_]\w*)|\.?\[("(?:[^"\\]|\\.)*"|\d+)?\]|\.(?![\w.[]))\??/;
    for (let m; (m = key.exec(text)); text = text.slice(m[0].length)) if (m[1] !== undefined) keys.push(m[1]); else if (m[0][0] === "[" || m[0][1] === "[") keys.push(m[2] === undefined ? null : JSON.parse(m[2]));
    return { keys, rest: text };
  };
  // An entry of to_entries is its .key and its .value.
  const below = (base, keys) => !base ? null : !base.keyed ? { path: [...base.path, ...keys] } : keys.length === 0 ? base : keys[0] === "value" ? { path: [...base.path, ...keys.slice(1)] } : null;
  const root = { path: [] }, bound = { root };
  let here = root, handed = false;
  const from = (text) => {
    const own = /^\$(\w+)/.exec(text), base = own ? bound[own[1]] : here;
    const { keys, rest } = keysOf(own ? text.slice(own[0].length) : text);
    if (!own && keys.length === 0 && text[0] !== ".") return { at: null, rest };
    if (handed && !own) return { at: keys[0] === "item" ? below(here, keys.slice(1)) : below(bound[keys[0]], keys.slice(1)), rest };
    return { at: below(base, keys), rest };
  };
  if (items !== "") {
    for (const part of items.split(/ \| (?=(?:[^"]*"[^"]*")*[^"]*$)/)) {
      const [, text, name] = /^(.*?)(?: as \$(\w+))?$/s.exec(part.trim());
      if (/^to_entries\??\[\]$/.test(text)) here = below(here, [null]) && { path: [...here.path, null], keyed: true };
      else if (/^\{item: \.,/.test(text)) handed = true;
      else {
        const { at, rest } = from(text);
        if (rest !== "") return null;
        here = at;
      }
      if (!here) return null;
      if (name) bound[name] = here;
    }
  }
  const text = /^1$|^if .* then 1 else null end$/s.test(expression);
  if (text && labels.length === 0) return null;
  const { at, rest } = from(text ? labels[labels.length - 1].expression || "" : expression);
  // What is made of the value after it is read, as in .bytes / 1024.
  return at && !at.keyed && /^(\s*$|\s*(\/\/|[*/+-]|\|)\s)/.test(rest) ? at.path : null;
}
// pickSame is whether the rule, its lines, is one of read, the collector's
// rules: two the same fail the collector.
function pickSame(read, rule) {
  const [own] = pickRead("metrics:\n" + rule.join("\n") + "\n");
  return read.some((other) => other.same === own.same);
}

// pickField finds a key of the collector, or one of its block above it, that
// has a value of one line: line, its place, or -1 where there is none; after,
// the line one would be put after; column, where; and value. It is null where
// the YAML is written otherwise.
function pickField(lines, above, key) {
  const columnOf = (i) => { const own = /^\s*(?:-\s+)?/.exec(lines[i])[0]; return own.length; };
  const blank = (i) => lines[i].trim() === "" || /^\s*(#|---\s*$)/.test(lines[i]);
  let from = 0, to = lines.length, column = -1, after = -1;
  const find = (name) => {
    for (let i = from; i < to; i++) {
      if (blank(i)) continue;
      if (column < 0) column = columnOf(i);
      const own = pickKeyLine.exec(lines[i]);
      if (columnOf(i) === column && own && own[3] === name) return { line: i, text: (own[4] || "").trim() };
    }
    return null;
  };
  const endOf = (line) => { let end = line + 1; while (end < to && (blank(end) || columnOf(end) > column)) end++; return end; };
  if (above !== "") {
    const block = find(above);
    if (!block || block.text.replace(/^#.*$/, "") !== "") return null;
    [from, to, after, column] = [block.line + 1, endOf(block.line), block.line, -1];
    const parent = columnOf(block.line);
    const type = find("type");
    if (column < 0) column = parent + 2;
    if (type) after = type.line;
  }
  const own = find(key);
  if (!own) return { line: -1, after, column: Math.max(column, 0), value: "" };
  const value = pickScalarText(own.text);
  for (let i = own.line + 1; i < endOf(own.line); i++) if (!blank(i)) return null;
  return value === undefined ? null : { line: own.line, after, column, value };
}
const pickGet = (yaml, above, key) => { const at = pickField(yaml.split(/\r?\n/), above, key); return at && at.value; };
// pickSet is the YAML with the key's value set, or taken out where it is
// empty; the rest of the YAML stays as it is.
function pickSet(yaml, above, key, value) {
  const lines = yaml.split(/\r?\n/), at = pickField(lines, above, key);
  if (!at) return yaml;
  if (at.line < 0) {
    if (value !== "") lines.splice(at.after + 1, 0, " ".repeat(at.column) + key + ": " + pickYAML(value));
  } else if (value === "" && !/^\s*-/.test(lines[at.line])) lines.splice(at.line, 1);
  else lines[at.line] = lines[at.line].slice(0, pickKeyLine.exec(lines[at.line])[1].length) + key + ": " + pickYAML(value);
  return lines.join("\n");
}
// pickFile is the YAML of a collector as a file of collectors has it.
function pickFile(yaml) {
  const lines = yaml.replace(/\s+$/, "").split(/\r?\n/).filter((line) => !/^(---|\.\.\.)\s*$/.test(line));
  const first = lines.findIndex((line) => line.trim() !== "" && !/^\s*#/.test(line));
  return "collectors:\n" + lines.map((line, i) => line.trim() === "" ? "" : (i === first && !/^\s*-\s/.test(line) ? "  - " : /^\s*-\s/.test(lines[first] || "") ? "  " : "    ") + line).join("\n") + "\n";
}
