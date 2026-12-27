import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { pickedRun } from "../src/picked";

// compare checks the answers that the Worker works out for the playground
// (src/picked.ts) against the exporter's own: every value of a few answers,
// picked in each way the page offers, by the page's own code
// (internal/exporter/pages/pick-lib.js and pick-formats.js), alone and one after the other.

const LIB = ["pick-lib.js", "pick-formats.js"].map((file) => readFileSync(join(dirname(fileURLToPath(import.meta.url)), "../../internal/exporter/pages", file), "utf8")).join("\n");
const PICKS = `${LIB}
return (yaml, body, example) => {
  const root = JSON.parse(body), source = pickTree(root), paths = [], out = [];
  const walk = (value, path) => {
    if (value !== null && typeof value === "object") for (const [key, inner] of Object.entries(value)) walk(inner, [...path, Array.isArray(value) ? Number(key) : key]);
    else if (pickReads(value) !== "") paths.push(path);
  };
  walk(root, []);
  let all = pickWithoutRules(yaml);
  for (const path of paths) {
    const first = pickDefault(source, path, pickRead(all, source));
    for (let chosen = 0; chosen < 1 << first.levels.length; chosen++) {
      const every = first.levels.filter((level, i) => chosen & (1 << i)), labels = pickLabels(root, path, every, first.reads === "text").slice(0, 4);
      for (let given = 0; given < 1 << labels.length; given++) {
        const type = first.reads === "number" && given % 2 === 1 ? "counter" : "gauge";
        const pick = { every, labels: labels.filter((label, i) => given & (1 << i)), name: pickName(path, every, first.reads, chosen === 1 && given % 5 < 3) + ["", "", "", "_Up", ":x_" + type][given % 5], type, description: given === 2 ? "" : "It's " + JSON.stringify(path) };
        out.push(pickInsert(yaml, pickRule(root, path, pick).lines).yaml, pickInsert(pickWithoutRules(yaml), pickRule(root, path, pick).lines).yaml);
      }
    }
    const rule = pickRule(root, path, { every: first.levels.filter((level) => level.every), labels: first.labels.filter((label) => label.chosen), name: first.name, type: first.type, description: "Read" });
    if (!pickSame(pickRead(all, source), rule.lines)) all = pickInsert(all, rule.lines).yaml;
  }
  // Two rules of one metric, which make it together, or fail the collector.
  const named = (path, change) => pickRule(root, path, { every: [], labels: [], name: "one", type: "gauge", description: "Of " + path.join(" "), ...change }).lines;
  const labelled = (path) => ({ labels: pickLabels(root, path, [], false).filter((label) => label.name === "room") });
  const [a, b] = [["rooms", 0, "celsius"], ["rooms", 1, "celsius"]];
  if (pickReads(pickAt(root, b)) !== "") for (const [first, second] of [[named(a, labelled(a)), named(b, labelled(b))], [named(a, { ...labelled(a), description: "" }), named(b)], [named(a), named(b)], [named(a), named(b, { type: "counter" })], [named(a), named(a, { description: "" })]]) {
    out.push(pickInsert(pickInsert(yaml, first).yaml, second).yaml);
  }
  return [...out, all, pickSet(pickSet(all, "", "name", "my_rooms"), "request", "path", "/rooms")];
};`;

const BODIES = [
  `{"rooms": [{"name": "kitchen", "celsius": 21.5}, {"name": "hall"}, {"name": "attic \\"up\\" \\\\", "celsius": -17}, {"name": "", "celsius": 1234567.5}]}\n`,
  `{"rooms": [{"name": "kitchen", "celsius": "n/a"}, {"name": "attic", "celsius": "17"}, {"name": "attic", "celsius": 0.00001}]}`,
  `{"rooms": [{"name": "kitchen", "celsius": 21.5}], "site": "sofia", "at": "2026-10-03T09:00:00.25Z", "day": "2026-10-03",\n "regions": [{"name": "eu", "hosts": [{"id": 1, "up": true}, {"id": 2, "up": false}]}, {"name": "us", "hosts": [{"id": 1, "up": true}]}], "by_code": {"404": 3, "200": 900000}, "zones": {"b 1": {"load": 0.5}, "a 2": {"load": 1000000}}}`,
  // Entries that lack what others have, or are of another kind.
  `[{"n": "a", "v": {"x1": 1, "x2": 3}}, {"n": "b"}, null, 5, {"n": "c", "v": {"x1": 2, "x2": 5}}, {"n": "d", "v": 7}]`,
  `{"rooms": ["all", {"name": "kitchen", "at": {"celsius": 21.5}}, {"name": "attic", "at": "n/a"}, [{"celsius": 3}]]}`,
];

/** The answer without what differs from one run to the next: how long it took, when, what jq held and the trace's ids. */
function settled(text: string): string[] {
  const fixed = text.replace(/held_bytes=\d+/g, "held_bytes=0").replace(/(Took |it took |"took":")[\d.]+[mµn]?s/g, "$11ms").replace(/randomness 0x[0-9a-f]+/g, "randomness 0x0")
    .replace(/(  (?:http|decode|transform|validation) +(?:ok|failed))( +[\d.]+[mµn]?s)/g, (_m, stage: string, took: string) => stage + "1ms".padStart(took.length));
  const varies = /^(time|span_id|trace_id|spanId|traceId|parentSpanId|start_ms|duration_ms|.*TimeUnixNano|timeUnixNano)$/;
  // What the OTLP tab shows as JSON is compared as what it says.
  const plain = (key: string, value: unknown): unknown => {
    if (key === "traceState") return undefined;
    if (varies.test(key)) return typeof value;
    if (key === "body" && typeof value === "string" && value.startsWith('{') && value.includes('"resource')) return JSON.parse(value, plain);
    if (value !== null && typeof value === "object" && "key" in value && value.key === "held_bytes") return "held_bytes";
    // A trace that did not fail is sampled by its id, or not.
    if (key === "traces" && value !== null && typeof value === "object" && "failed" in value && value.failed === false) return { ...value, exported: undefined, reason: undefined, why: undefined };
    if (key === "attributes" && Array.isArray(value)) return value.filter((one) => !(/"sampling.reason"/.test(JSON.stringify(one)) && !/"error"/.test(JSON.stringify(one))));
    return value;
  };
  return JSON.stringify(JSON.parse(fixed, plain), null, 1).replaceAll("\\n", "\n").split("\n");
}

/** Compares the answers for the example of the playground of the exporter at base, and answers how many it compared. */
export async function compare(base: string, yaml: string, body: string): Promise<number> {
  const picks = new Function(PICKS)() as (yaml: string, body: string) => string[];
  const runOf = (collector: string, pasted: string) => JSON.stringify({ collector, body: pasted, content_type: "application/json", status: 200, headers: {}, params: {} });
  const ask = (run: string) => fetch(new URL("debug/run", base), { method: "POST", headers: { "Content-Type": "application/json", "X-Debug-Run": "run" }, body: run });
  const example = await (await ask(runOf(yaml, body))).text();
  let compared = 0;
  let unknown = 0;
  for (const pasted of [body, ...BODIES]) {
    for (const collector of picks(yaml, pasted)) {
      const run = runOf(collector, pasted), res = await ask(run), real = await res.text(), own = pickedRun(run, example);
      // An example whose picks the Worker cannot answer is what this is for.
      if (own === null && pasted === body) throw new Error(`the demo has no answer for a picked run:\n${collector}`);
      if (own === null) {
        unknown++;
        continue;
      }
      compared++;
      const a = settled(own.body), b = settled(real);
      if (own.status !== res.status) throw new Error(`the demo answers ${own.status}, the exporter ${res.status}, to:\n${collector}`);
      const at = Array.from({ length: Math.max(a.length, b.length) }, (_, i) => i).find((i) => a[i] !== b[i]);
      if (at !== undefined) throw new Error(`the demo answers a picked run otherwise than the exporter:\n${collector}\n${pasted}\ndemo: ${a[at]}\nexporter: ${b[at]}`);
    }
  }
  if (compared < unknown) throw new Error(`the demo has no answer for ${unknown} of ${compared + unknown} picked runs`);
  return compared;
}
