// The answer of a run that the playground's Pick values wrote, for the runs
// the recording has not: what is picked, and how, makes more collectors than
// can be recorded. The Worker reads the rules as the exporter does and writes
// the answer a debug run gives (internal/exporter/debugpage.go). It knows the
// YAML and the jq that Pick values writes and nothing more: for a collector
// with anything else, an answer that is not JSON, or one it cannot be sure
// of, it has no answer, and the demo refuses the run as before. The recorder
// compares its answers with the exporter's own (record/compare.ts), so a
// change of either that parts them fails the recording.

import { type OTLPExample, type OTLPRun, otlpOf } from "./pickedotlp";

type Value = null | boolean | number | string | Value[] | { [key: string]: Value };
type Tree = string | Tree[] | { [key: string]: Tree };

interface Rule {
  name: string;
  description: string;
  type: string;
  items: string;
  expression: string;
  timeFormat: string;
  required: boolean;
  labels: { name: string; expression: string }[];
}

interface Series {
  name: string;
  type: string;
  description: string;
  labels: [string, string][];
  value: number;
}

interface Finding {
  collector: string;
  rule: string;
  metric: string;
  message: string;
}

/** Unknown is anything the exporter may answer otherwise than this file would. */
class Unknown extends Error {}

const RESPONSE_LIMIT = 10485760;
const LONGEST_LINE = 1000;
const NAME = /^[a-zA-Z_:][a-zA-Z0-9_:]*$/;
const LABEL = /^[a-zA-Z_][a-zA-Z0-9_]*$/;

/** Refused is a collector that the exporter does not load, and why. */
class Refused extends Error {}

/**
 * The answer of a playground run, its body as JSON, or null for a run that
 * needs the exporter. example is the recorded answer of the playground's
 * example, or null: how long the run took and its OTLP part are made after
 * those of it.
 */
export function pickedRun(body: string, example: string | null): { status: number; body: string } | null {
  try {
    return { status: 200, body: JSON.stringify(answer(JSON.parse(body) as Record<string, unknown>, example === null ? {} : (JSON.parse(example) as Example))) };
  } catch (error) {
    if (error instanceof Refused) return { status: 422, body: JSON.stringify({ ok: false, series: "", error: error.message }) };
    if (error instanceof Unknown || error instanceof SyntaxError) return null;
    throw error;
  }
}

interface Example {
  stages?: { stage: string; took: string; duration_ms?: number }[];
  otlp?: OTLPExample;
}

function answer(run: Record<string, unknown>, example: Example): unknown {
  const { collector, body, content_type: type, status } = run;
  const empty = (value: unknown) => value === undefined || (typeof value === "object" && value !== null && Object.keys(value).length === 0);
  const known = ["collector", "body", "content_type", "status", "headers", "params"];
  if (typeof collector !== "string" || typeof body !== "string" || Object.keys(run).some((key) => !known.includes(key))) throw new Unknown();
  if (type !== "application/json" || (status !== 200 && status !== 0) || !empty(run["headers"]) || !empty(run["params"])) throw new Unknown();
  const { name, rules } = collectorOf(collector);
  const root = documentOf(body);

  const lint: Finding[] = [];
  const series: Series[] = [];
  const failed: { name: string; count: number; missing: number; first: string }[] = [];
  for (const rule of rules) {
    const failures = read(rule, root, series);
    if (failures.length === 0) continue;
    const missing = failures.filter((failure) => failure.missing).length;
    failed.push({ name: rule.name, count: failures.length, missing, first: failures[0]!.message });
  }
  // The page shows as many at once, and the lint counts a label's values.
  if (series.length > 100) throw new Unknown();
  const families = [...new Set(rules.map((rule) => rule.name))].map((family) => {
    const own = rules.filter((rule) => rule.name === family);
    return { ...own[0]!, helped: own.some((rule) => rule.description !== ""), series: series.filter((one) => one.name === family) };
  });
  for (const family of families) lint.push(...advice(name, family));

  const seen = new Set<string>();
  let duplicate = "";
  for (const one of series) {
    const labels = exposedLabels(one.labels);
    if (seen.has(one.name + labels) && duplicate === "") duplicate = `duplicate metric series "${one.name}" ${labels === "" ? "without labels" : "with labels " + exposedLabels(one.labels, ", ").slice(1, -1)}`;
    seen.add(one.name + labels);
  }
  // OTLP has no counter that is below 0.
  if (example.otlp !== undefined && series.some((one) => one.type === "counter" && one.value < 0)) throw new Unknown();
  const text = duplicate !== "" ? "" : families.filter((family) => family.series.length > 0).map(exposed).join("");

  const recorded = example.stages?.find((stage) => stage.stage === "transform");
  const took = recorded?.took ?? "1ms", ms = recorded?.duration_ms ?? 1;
  const count = plural(series.length);
  const verdict = duplicate === "" ? "200 with " + count : `502: collector ${name} validation failed: ${duplicate}`;
  const bytes = new TextEncoder().encode(body).length;
  const size = `Size ${bytes} bytes, ${((100 * bytes) / RESPONSE_LIMIT).toFixed(0)}% of the response limit, ${RESPONSE_LIMIT} bytes`;
  const stages = [
    { stage: "http", outcome: "ok", took: "0s", note: `pasted, status 200, ${bytes} bytes; nothing was sent`, start_ms: 0, duration_ms: 0 },
    { stage: "decode", outcome: "ok", took: "0s", note: "json", start_ms: 0, duration_ms: 0 },
    { stage: "transform", outcome: "ok", took, note: count, start_ms: 0, duration_ms: ms },
    { stage: "validation", outcome: duplicate === "" ? "ok" : "failed", took: "0s", ...(duplicate === "" ? {} : { note: duplicate }), start_ms: ms, duration_ms: 0 },
  ];
  const logs: OTLPRun["logs"] = [];
  const notes = [`level=DEBUG msg="jq transform memory" collector=${name} held_bytes=0 limit_bytes=268435456`];
  for (const one of failed) {
    logs.push({ level: "WARN", message: "metric extraction failed", attributes: [["collector", name], ["target", ""], ["metric", one.name], ["error_mode", "log"], ["failures", String(one.count)], ["error", one.first]] });
  }
  if (duplicate !== "") logs.push({ level: "ERROR", message: "debug run failed", attributes: [["collector", name], ["target", ""], ["stage", "validation"], ["error", duplicate]] });
  for (const log of logs) {
    notes.push(`level=${log.level} msg="${log.message}" ` + log.attributes.map(([key, value]) => `${key}=${key === "error" || value === "" ? quoted(value) : value}`).join(" "));
  }

  const silent = families.filter((family) => family.series.length === 0).map((family) => family.name);
  const report = [
    `Debug run of edited collector "${name}", on a pasted response`,
    `Took ${took}. A probe would have answered ${verdict}.`,
    "A debug run puts nothing in force, skips the response cache, shares no trip, records no self-metric but http_exporter_debug_runs_total and exports nothing over OTLP.",
    "", "Requests", "  none sent",
    "", "Response", "  Status 200 OK", "  " + size, "  Headers", "    Content-Type: application/json",
    `  Body: ${bytes} bytes`, ...body.replace(/\n+$/, "").split("\n").map((line) => "    " + line),
    "", "Stages", ...stages.map((one) => (`  ${one.stage.padEnd(12)} ${one.outcome.padEnd(8)} ${one.took.padStart(10)}` + ("note" in one ? "  " + one.note : ""))),
    "", "Transform", "  jq transform of a json response",
    ...(series.length === 0 ? ["  no series"] : ["  Series by metric", ...families.filter((family) => family.series.length > 0).map((family) => `    ${family.name}: ${family.series.length}`)]),
    ...(silent.length === 0 ? [] : ["  Rules that gave no series: " + silent.join(", ")]),
    ...(failed.length === 0 ? [] : ["  Rules that carried on without some series", ...failed.map((one) => `    ${one.name}: ${one.count} failed${one.missing > 0 ? `, ${one.missing} of them missing values` : ""}; first: ${one.first}`)]),
    "", "Logs", ...notes.map((note) => "  " + note),
    "", "Lint", ...(lint.length === 0 ? ["  none"] : lint.map((one) => `  [${one.rule}] metric "${one.metric}": ${one.message}`)),
    "", "Metrics a probe would have served", ...(text === "" ? ["  none"] : []), "",
  ].join("\n");
  return {
    ok: duplicate === "",
    verdict,
    series: text,
    response: { status: "200 OK", headers: ["Content-Type: application/json"], body_bytes: bytes, size, body },
    stages,
    notes,
    ...(lint.length === 0 ? {} : { lint }),
    report,
    ...(text === "" ? {} : { report_series: true }),
    ...(example.otlp === undefined ? {} : { otlp: otlpOf({
      collector: name, bytes, failed: duplicate, verdict, logs,
      series: duplicate !== "" ? [] : series.map((one) => ({ ...one, text: goFloat(one.value) })),
      notes: Object.fromEntries(stages.map((stage) => [stage.stage, "note" in stage ? stage.note : undefined])),
    }, example.otlp) }),
  };
}

const plural = (count: number): string => count + " series";
const quoted = (text: string): string => JSON.stringify(text);

/** The document the rules read: JSON whose numbers a double holds as written. */
function documentOf(body: string): Value {
  const root = JSON.parse(body) as Value;
  // Control characters are shown otherwise, and a long line is cut.
  if (/[\u0000-\u0009\u000b-\u001f\u007f-\u009f\u2028\u2029\ufeff]/.test(body) || body.split("\n").some((line) => line.length > LONGEST_LINE)) throw new Unknown();
  const check = (value: Value): void => {
    if (typeof value === "number" && Math.abs(value) > Number.MAX_SAFE_INTEGER) throw new Unknown();
    if (value !== null && typeof value === "object") Object.values(value).forEach(check);
  };
  check(root);
  return root;
}

// --- the collector's YAML ---

function collectorOf(yaml: string): { name: string; rules: Rule[] } {
  const top = mapping(parse(yaml), ["name", "request", "decoder", "transform", "metrics"]);
  const request = mapping(top["request"] ?? {}, ["type", "path"]);
  const decoder = mapping(top["decoder"], ["type"]);
  const transform = mapping(top["transform"], ["type"]);
  const name = scalar(top["name"]);
  if (!LABEL.test(name) || scalar(request["type"] ?? "http") !== "http" || scalar(decoder["type"]) !== "json" || scalar(transform["type"]) !== "jq") throw new Unknown();
  // A path is read by the page alone: a pasted answer sends no request.
  if (request["path"] !== undefined && !/^\/[\w./-]*$/.test(scalar(request["path"]))) throw new Unknown();
  if (!Array.isArray(top["metrics"]) || top["metrics"].length === 0) throw new Unknown();
  const rules = top["metrics"].map((entry): Rule => {
    const rule = mapping(entry, ["name", "description", "type", "items", "expression", "time_format", "required", "labels"]);
    const labels = rule["labels"] ?? [];
    if (!Array.isArray(labels)) throw new Unknown();
    const out: Rule = {
      name: scalar(rule["name"]),
      description: scalar(rule["description"] ?? ""),
      type: scalar(rule["type"]),
      items: scalar(rule["items"] ?? ""),
      expression: scalar(rule["expression"]),
      timeFormat: scalar(rule["time_format"] ?? ""),
      required: { true: true, false: false }[scalar(rule["required"] ?? "true")] ?? fail(),
      labels: labels.map((label) => {
        const own = mapping(label, ["name", "expression"]);
        return { name: scalar(own["name"]), expression: scalar(own["expression"]) };
      }),
    };
    if (!NAME.test(out.name) || !["gauge", "counter"].includes(out.type) || !["", "rfc3339", "2006-01-02"].includes(out.timeFormat)) throw new Unknown();
    if (out.labels.some((label) => !LABEL.test(label.name) || label.name.startsWith("__") || label.name === "collector") || new Set(out.labels.map((label) => label.name)).size < out.labels.length) throw new Unknown();
    return out;
  });
  const alike = new Map<string, number>();
  rules.forEach((rule, i) => {
    const key = JSON.stringify([rule.name, rule.expression, rule.items, rule.timeFormat, rule.labels.map((label) => JSON.stringify(label)).sort()]);
    const first = alike.get(key);
    if (first !== undefined) {
      throw new Refused(`collector "${name}" metrics rule ${first + 1} and rule ${i + 1} are the same rule of metric "${rule.name}": alike in name, expression, items and labels, each makes every series the other makes, and a scrape that has a series twice fails, as a duplicate metric series; take one of the two out, or tell their series apart by a label, as with a static label that has another value in each`);
    }
    alike.set(key, i);
  });
  for (const rule of rules) {
    const first = rules.find((other) => other.name === rule.name)!;
    if (first.type !== rule.type) {
      throw new Refused(`collector "${name}" metric "${rule.name}" is declared as both ${first.type} and ${rule.type}; the rules of one metric name make one family, which has one type, so every scrape would fail validation; give them the same type or different names`);
    }
  }
  return { name, rules };
}

function fail(): never {
  throw new Unknown();
}

function mapping(tree: Tree | undefined, keys: string[]): { [key: string]: Tree } {
  if (tree === undefined || typeof tree === "string" || Array.isArray(tree) || Object.keys(tree).some((key) => !keys.includes(key))) throw new Unknown();
  return tree;
}

function scalar(tree: Tree | undefined): string {
  return typeof tree === "string" ? tree : fail();
}

/** The YAML of blocks and one-line scalars, which is what the page writes. */
function parse(yaml: string): Tree {
  const lines: { indent: number; text: string }[] = [];
  for (const line of yaml.split("\n")) {
    const text = line.trimStart();
    if (text === "" || text.startsWith("#")) continue;
    let indent = line.length - text.length;
    if (/^\t/.test(line)) throw new Unknown();
    // The first key of a list's entry is a line of its own.
    const item = /^-(\s+)(?=\S)/.exec(text);
    if (item) {
      lines.push({ indent, text: "-" });
      indent += item[0].length;
    }
    lines.push({ indent, text: item ? text.slice(item[0].length) : text });
  }
  let at = 0;
  const block = (indent: number): Tree => {
    if (lines[at]!.text === "-") {
      const list: Tree[] = [];
      while (at < lines.length && lines[at]!.indent === indent && lines[at]!.text === "-") {
        at++;
        if (at >= lines.length || lines[at]!.indent <= indent) throw new Unknown();
        list.push(block(lines[at]!.indent));
      }
      return list;
    }
    const map: { [key: string]: Tree } = Object.create(null) as { [key: string]: Tree };
    while (at < lines.length && lines[at]!.indent === indent && lines[at]!.text !== "-") {
      const own = /^([a-z_]+):(?:\s+(.*))?$/.exec(lines[at]!.text);
      if (!own || own[1]! in map) throw new Unknown();
      at++;
      const text = (own[2] ?? "").trim();
      if (text !== "" && !text.startsWith("#")) map[own[1]!] = scalarText(text);
      // A list may start at the column of its key.
      else if (at < lines.length && (lines[at]!.indent > indent || (lines[at]!.indent === indent && lines[at]!.text === "-"))) map[own[1]!] = block(lines[at]!.indent);
      else throw new Unknown();
    }
    return map;
  };
  if (lines.length === 0) throw new Unknown();
  const tree = block(lines[0]!.indent);
  return at === lines.length ? tree : fail();
}

function scalarText(text: string): string {
  const single = /^'((?:[^']|'')*)'(?:\s+#.*)?$/.exec(text);
  if (single) return single[1]!.replaceAll("''", "'");
  const double = /^"((?:[^"\\]|\\["\\])*)"(?:\s+#.*)?$/.exec(text);
  if (double) return double[1]!.replace(/\\(.)/g, "$1");
  const plain = text.replace(/\s+#.*$/, "");
  if (/^['"|>&*![\]{}%@`,?-]/.test(plain) || /:(\s|$)/.test(plain) || /^(null|~)$/i.test(plain)) throw new Unknown();
  return plain;
}

// --- the rules ---

interface Failure {
  message: string;
  missing: boolean;
}

/** Adds the series of rule to series, and answers the values that gave none. */
function read(rule: Rule, root: Value, series: Series[]): Failure[] {
  const failures: Failure[] = [];
  const entries = rule.items === "" ? [root] : itemsOf(rule.items, root);
  entries.forEach((entry, i) => {
    const where = `metric "${rule.name}"`;
    const found = expression(rule.expression, entry, root);
    if (found === null || found === "") {
      if (rule.required) failures.push({ message: `${where} value is missing${rule.items === "" ? "" : ` for item ${i}`}`, missing: true });
      return;
    }
    const value = numberOf(found, rule.timeFormat);
    if (value === null) {
      const text = String(found);
      if (typeof found !== "string" || text.length > 64 || !/^[ -~]*$/.test(text) || rule.timeFormat !== "") throw new Unknown();
      failures.push({ message: `${where}${rule.items === "" ? "" : ` item ${i}`}: value ${quoted(text)} is not a number; map text to numbers with value_map`, missing: false });
      return;
    }
    const labels: [string, string][] = [];
    for (const label of rule.labels) {
      const text = expression(label.expression, entry, root);
      if (text !== null && typeof text === "object") throw new Unknown();
      if (typeof text === "number" && !Number.isInteger(text) && Math.abs(text) < 1e-4) throw new Unknown();
      // One that the lint may call unbounded.
      if (/\d{10}|[0-9a-f]{12}|^\d{4}-\d\d-\d\d|@|^\w{3}, \d\d /i.test(String(text))) throw new Unknown();
      if (text !== null && text !== "") labels.push([label.name, String(text)]);
    }
    series.push({ name: rule.name, type: rule.type, description: rule.description, labels, value });
  });
  return failures;
}

const NUMBER = /^[+-]?(\d+\.?\d*|\.\d+)(e[+-]?\d+)?$/i;

function numberOf(value: Value, timeFormat: string): number | null {
  if (timeFormat !== "") {
    if (typeof value !== "string") throw new Unknown();
    const form = timeFormat === "rfc3339" ? /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)$/ : /^(\d{4}-\d\d-\d\d)()()$/;
    const parts = form.exec(value.trim());
    // Date.parse takes February 30 for March 2, and 24:00 for the next day.
    if (parts && (parts[1]!.slice(10, 13) === "T24" || !sameDay(parts[1]!.slice(0, 10)))) throw new Unknown();
    const at = parts ? Date.parse(parts[1]! + parts[3]!) : NaN;
    return Number.isNaN(at) ? null : at / 1000 + Number("0" + (parts![2] || ""));
  }
  if (typeof value === "boolean") return value ? 1 : 0;
  if (typeof value === "number") return value;
  if (typeof value !== "string") throw new Unknown();
  const text = value.trim();
  if (/^[+-]?(nan|inf|infinity)$/i.test(text)) throw new Unknown();
  if (!NUMBER.test(text)) return null;
  // One past a 64-bit float's range fails with an error of its own.
  return Number.isFinite(Number(text)) ? Number(text) : fail();
}

function sameDay(day: string): boolean {
  const at = Date.parse(day + "T00:00:00Z");
  return !Number.isNaN(at) && new Date(at).toISOString().slice(0, 10) === day;
}

/** The value a path of jq reads, or the two expressions of a picked text. */
function expression(text: string, entry: Value, root: Value): Value {
  if (text === "1") return 1;
  const present = /^if \((.+) \/\/ ""\) != "" then 1 else null end$/.exec(text);
  if (present) {
    const value = one(present[1]!, entry, { root });
    return value === null || value === false || value === "" ? null : 1;
  }
  return one(text, entry, { root });
}

type Bound = { [name: string]: Value };

function one(text: string, entry: Value, bound: Bound): Value {
  const values = path(text, entry, bound);
  // A key with a "?" gives nothing where there is none, which reads as null.
  if (values.length === 0 && text.includes("?")) return null;
  return values.length === 1 ? values[0]! : fail();
}

/** The entries that a rule's items gives, in jq's order. */
function itemsOf(text: string, root: Value): Value[] {
  let at: { value: Value; bound: Bound }[] = [{ value: root, bound: { root } }];
  for (const part of text.split(/ \| (?=(?:[^"]*"[^"]*")*[^"]*$)/)) {
    const [, own, name] = /^(.*?)(?: as \$(\w+))?$/.exec(part)!;
    const made = /^\{(.*)\}$/.exec(own!);
    at = at.flatMap(({ value, bound }) => {
      let values: Value[];
      if (made) values = [Object.fromEntries(made[1]!.split(", ").map((field) => {
        const pair = /^(\w+): (\.|\$\w+)$/.exec(field) ?? fail();
        return [pair[1]!, one(pair[2]!, value, bound)];
      }))];
      else values = path(own!, value, bound);
      return values.map((next) => (name === undefined ? { value: next, bound } : { value, bound: { ...bound, [name]: next } }));
    });
  }
  return at.map(({ value }) => value);
}

const keysOf = (value: { [key: string]: Value }): string[] => Object.keys(value).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));

/** The values that a path gives: keys, indexes, [] and to_entries[], each with ? or without. */
function path(text: string, value: Value, bound: Bound): Value[] {
  const start = /^\$(\w+)/.exec(text);
  let values = [value];
  let rest = text;
  if (start) {
    if (!Object.hasOwn(bound, start[1]!)) throw new Unknown();
    values = [bound[start[1]!]!];
    rest = text.slice(start[0].length);
    if (rest === "") return values;
  }
  if (rest === ".") return values;
  const step = /^(?:(to_entries)(?=\??\[\])|\.([A-Za-z_]\w*)|\.?\[("(?:[^"\\]|\\.)*"|\d+)?\])(\?)?/;
  if (!/^[.t]/.test(rest)) throw new Unknown();
  while (rest !== "") {
    const own = step.exec(rest) ?? fail();
    rest = rest.slice(own[0].length);
    const key = own[2] ?? (own[3] === undefined ? undefined : (JSON.parse(own[3]) as string | number));
    values = values.flatMap((holder): Value[] => {
      const map = holder !== null && typeof holder === "object" && !Array.isArray(holder) ? holder : null;
      if (own[1] !== undefined && map) return [keysOf(map).map((k) => ({ key: k, value: map[k]! }))];
      if (key === undefined && own[1] === undefined && Array.isArray(holder)) return holder;
      if (key === undefined && own[1] === undefined && map) return keysOf(map).map((k) => map[k]!);
      if (key !== undefined && holder === null) return [null];
      if (typeof key === "number" && Array.isArray(holder)) return [holder[key] ?? null];
      // An index of a text is a character of it.
      if (typeof key === "number" && typeof holder === "string") return [[...holder][key] ?? null];
      if (typeof key === "string" && map) return [Object.hasOwn(map, key) ? map[key]! : null];
      return own[4] === undefined ? fail() : [];
    });
  }
  return values;
}

// --- what is made of the series ---

function exposedLabels(labels: [string, string][], between = ","): string {
  if (labels.length === 0) return "";
  const escaped = (text: string) => text.replaceAll("\\", "\\\\").replaceAll('"', '\\"').replaceAll("\n", "\\n");
  return "{" + [...labels].sort(([a], [b]) => (a < b ? -1 : 1)).map(([name, value]) => `${name}="${escaped(value)}"`).join(between) + "}";
}

function exposed(family: Rule & { series: Series[] }): string {
  const help = family.description === "" ? "" : `# HELP ${family.name} ${family.description.replaceAll("\\", "\\\\")}\n`;
  return `${help}# TYPE ${family.name} ${family.type}\n` + family.series.map((one) => `${one.name}${exposedLabels(one.labels)} ${goFloat(one.value)}\n`).join("");
}

/** A number as Go writes a float64 in its shortest form (%g). */
export function goFloat(value: number): string {
  if (Object.is(value, -0)) return "-0";
  const [digits, exponent] = value.toExponential().split("e") as [string, string];
  const power = Number(exponent);
  if (value === 0 || (power >= -4 && power < 6)) return String(value);
  return `${digits}e${power < 0 ? "-" : "+"}${String(Math.abs(power)).padStart(2, "0")}`;
}

/**
 * The lint advice that a picked metric may get. A name that a visitor writes
 * may be due more of it than this, such as for a unit in it that is no base
 * unit, which the answer then leaves out (docs/DEMO.md).
 */
function advice(collector: string, { name, type, helped }: { name: string; type: string; helped: boolean }): Finding[] {
  const out: Finding[] = [];
  const add = (rule: string, message: string) => out.push({ collector, rule, metric: name, message });
  if (type === "counter" && !name.endsWith("_total")) {
    // The name to take instead is then more than this one with _total.
    if (/(^|_)total(_|$)/i.test(name)) throw new Unknown();
    add("counter-total", `a counter whose name does not end in _total is written as ${name} in the Prometheus text format and as ${name}_total in OpenMetrics, so its name depends on the format a scraper asks for; name it ${name}_total`);
  }
  if (type === "gauge" && name.endsWith("_total")) {
    add("counter-total", "a gauge whose name ends in _total reads as a counter, and rate() and increase() over it give nonsense where it goes down; drop the suffix, or make it a counter if it only goes up");
  }
  if (/[A-Z]/.test(name)) add("name-style", "the name has capital letters; Prometheus names are written in snake_case, lower-case words between underscores");
  if (name.includes(":")) add("name-style", "the name has a colon, which Prometheus names keep for the series of recording rules; write an underscore");
  if (new RegExp(`_${type}$`).test(name)) {
    add("name-style", `the name ends in the metric's type, ${type}, which its TYPE line says already and which a change of type makes wrong; leave it out`);
  }
  if (!helped) add("missing-help", "the metric has no help text, so whoever finds it in Prometheus or Grafana is not told what it measures; set the rule's description");
  return out;
}
