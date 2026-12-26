import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { REFUSED_HEADER } from "../src/frame";
import { handle, resetManifest } from "../src/handler";
import { goFloat, pickedRun } from "../src/picked";

// That the answers are the exporter's own is checked where there is one:
// the recorder compares them (record/compare.ts).

/** The exporter's run of the playground's example, as a recording has it. */
const example = JSON.parse(readFileSync(fileURLToPath(new URL("example-run.json", import.meta.url).href), "utf8")) as { otlp: { help: string[] } };
const HEAD = "name: example\nrequest:\n  type: http\ndecoder:\n  type: json\ntransform:\n  type: jq\nmetrics:\n";
const ROOMS = `${HEAD}  - name: room_celsius
    description: Read from .rooms[].celsius
    type: gauge
    items: .rooms[]
    expression: .celsius
    labels:
      - name: room
        expression: .name
`;
const BODY = `{"rooms": [{"name": "kitchen", "celsius": 21.5}, {"name": "attic", "celsius": 17}]}\n`;

const requestOf = (collector: string, body = BODY, more = {}) => JSON.stringify({ collector, body, content_type: "application/json", status: 200, headers: {}, params: {}, ...more });
interface Answer {
  ok: boolean;
  verdict: string;
  series: string;
  error?: string;
  report: string;
  report_series?: boolean;
  lint?: { rule: string }[];
  notes: string[];
}
function run(collector: string, body?: string): Answer {
  const answer = pickedRun(requestOf(collector, body), null);
  if (answer === null) throw new Error("no answer");
  return JSON.parse(answer.body) as Answer;
}

describe("a run of what is picked from an answer", () => {
  it("has a series for every item", () => {
    const answer = run(ROOMS);
    expect(answer.verdict).toBe("200 with 2 series");
    expect(answer.series).toBe('# HELP room_celsius Read from .rooms[].celsius\n# TYPE room_celsius gauge\nroom_celsius{room="kitchen"} 21.5\nroom_celsius{room="attic"} 17\n');
    expect(answer.report).toContain("    room_celsius: 2\n");
    expect(answer.report_series).toBe(true);
  });
  it("has one item alone, without a label, beside the others", () => {
    const answer = run(ROOMS + "  - name: attic_total\n    type: counter\n    expression: .rooms[1].celsius\n");
    expect(answer.series).toContain('room_celsius{room="attic"} 17\n# TYPE attic_total counter\nattic_total 17\n');
    expect(answer.lint?.map((one) => one.rule)).toEqual(["missing-help"]);
  });
  it("reads an answer the visitor changed", () => {
    expect(run(ROOMS, BODY.replace("attic", "cellar").replace("17", "-3")).series).toContain('{room="cellar"} -3');
    const missing = run(ROOMS, `{"rooms": [{"name": "kitchen"}, {"name": "attic", "celsius": "n/a"}]}`);
    expect(missing.verdict).toBe("200 with 0 series");
    expect(missing.notes[1]).toContain('failures=2 error="metric \\"room_celsius\\" value is missing for item 0"');
    expect(missing.report).toContain("Rules that gave no series: room_celsius");
  });
  it("reads keys, texts and times", () => {
    const body = `{"by_code": {"404": 3, "200": true}, "at": "2026-10-03T09:00:00.25Z", "day": "2026-10-03", "hosts": {"b 1": [{"id": 1, "state": "up"}], "a": [{"id": 1, "state": ""}]}}`;
    const answer = run(`${HEAD}  - name: codes
    description: 'It''s by code'
    type: gauge
    items: .by_code | to_entries[]
    expression: .value
    labels:
      - name: code
        expression: .key
  - name: at
    description: "A \\"time\\"" # quoted
    type: gauge
    expression: .at
    time_format: rfc3339
  - name: day
    description: A day
    type: gauge
    expression: .day
    time_format: "2006-01-02"
  - name: state_info
    description: A text
    type: gauge
    items: '.hosts | to_entries[] as $parent | $parent.value[] | {item: ., parent: $parent}'
    expression: 'if (.item.state // "") != "" then 1 else null end'
    required: false
    labels:
      - name: host
        expression: .parent.key
      - name: day
        expression: $root.nothing
      - name: state
        expression: .item["state"]
`, body);
    expect(answer.series.split("\n").filter((line) => !line.startsWith("#"))).toEqual(['codes{code="200"} 1', 'codes{code="404"} 3', "at 1.79101800025e+09", "day 1.7909856e+09", 'state_info{host="b 1",state="up"} 1', ""]);
  });
  it("says what fails the collector or its series", () => {
    const one = "  - name: one\n    type: gauge\n    expression: .rooms[0].celsius\n";
    const duplicate = run(HEAD + one + one.replace("[0]", "[1]"));
    expect([duplicate.ok, duplicate.verdict]).toEqual([false, '502: collector example validation failed: duplicate metric series "one" without labels']);
    expect(pickedRun(requestOf(HEAD + one + one), null)?.status).toBe(422);
    expect(run(HEAD + one + one.replace("[0]", "[1]").replace("gauge", "counter")).error).toContain("declared as both gauge and counter");
  });
  it("advises on a name", () => {
    const named = (name: string, type: string) => run(ROOMS.replace("room_celsius", name).replace("gauge", type)).lint?.map((one) => one.rule);
    expect(named("room_celsius", "counter")).toEqual(["counter-total"]);
    expect(named("room_total", "gauge")).toEqual(["counter-total"]);
    expect(named("Room:gauge_gauge", "gauge")).toEqual(["name-style", "name-style", "name-style"]);
  });
  it("is left to the exporter where it holds more than the page writes", () => {
    const others: [string, string?, object?][] = [
      [ROOMS, "not JSON"], [ROOMS, "{}"], [ROOMS, `{"rooms": [{"celsius": 12345678901234567890}]}`], [ROOMS, `{"rooms": [{"name": {}, "celsius": 1}]}`],
      [ROOMS, `{"rooms": [{"name": "2026-10-03", "celsius": 1}]}`], [ROOMS, `{"rooms": [{"celsius": {}}]}`], [ROOMS, `{"rooms": [{"celsius": "NaN"}]}`], [ROOMS, BODY + "\t"],
      [ROOMS, BODY, { status: 500 }], [ROOMS, BODY, { headers: { a: "b" } }], [ROOMS, BODY, { target: "x" }], [ROOMS, BODY, { content_type: "text/plain" }],
      [ROOMS.replace("expression: .celsius", "expression: .celsius | length")], [ROOMS.replace("expression: .celsius", "expression: .celsius * 2")], [ROOMS.replace(".name", "$other.name")], [ROOMS.replace("  type: jq", "  type: python")],
      [ROOMS.replace("    type: gauge", "    type: gauge\n    scale: 2")], [ROOMS.replace("    type: gauge", "    type: [gauge]")], [ROOMS.replace("metrics:", "metrics: []\nother:")], [ROOMS.replace("room\n", "le: x\n")],
      [ROOMS.replace("room_celsius", "room-celsius")], [ROOMS.replace("name: room\n", "name: ro-om\n")], ["\tname: x"], [""], ["name: x\nname: y\n"], [ROOMS + "metrics\n"], [ROOMS.replace("type: http", "type: http\n  path: /{{x}}")],
      [ROOMS.replace("room_celsius", "total_rooms").replace("gauge", "counter")],
    ];
    for (const [collector, body, more] of others) expect(pickedRun(requestOf(collector, body, more), null), JSON.stringify([collector, body, more])).toBeNull();
    expect(pickedRun("no", null)).toBeNull();
  });
  it("comes from the exporters' playground alone", async () => {
    resetManifest();
    const deps = { asset: async (path: string) => new Response(path === "/snap/run.txt" ? JSON.stringify(example) : JSON.stringify({ frameMs: 1, recorded: "", routes: { run: { files: ["run.txt"], status: 200, type: "" } }, examples: { "exporter-1": "run" } })), now: () => 0 };
    const post = (path: string, body: string) => handle(new Request("https://pue.example" + path, { method: "POST", body }), deps);
    const answer = await post("/exporter-1/debug/run", requestOf(ROOMS));
    const made = (await answer.json()) as Answer & { otlp: OTLP };
    expect([answer.status, made.verdict, made.otlp.points?.length]).toEqual([200, "200 with 2 series", 2]);
    expect(await (await post("/exporter-2/debug/run", requestOf(ROOMS))).json()).not.toHaveProperty("otlp");
    for (const refused of [await post("/allocator/debug/run", requestOf(ROOMS)), await post("/exporter-1/debug/run", "{}")]) expect(refused.headers.get(REFUSED_HEADER)).toBe("1");
  });
});

interface OTLP {
  points: { name: string; kind: string; value: string }[] | null;
  notes?: string[];
  help: string[];
  body: string;
  logs: { records: { body: string }[]; body: string };
  traces: { failed: boolean; exported: boolean; why: string; spans: { name: string; status?: string }[]; body: string };
}

describe("the OTLP part", () => {
  const otlp = (collector: string, body?: string) => (JSON.parse(pickedRun(requestOf(collector, body), JSON.stringify(example))!.body) as { otlp: OTLP }).otlp;
  const total = "  - name: attic_total\n    description: D\n    type: counter\n    expression: .rooms[1].celsius\n";
  it("is what the example's run would export, of the run's own series", () => {
    const made = otlp(ROOMS.replace("name: example", "name: mine") + total);
    expect(made.points?.map(({ name, kind, value }) => [name, kind, value])).toEqual([["attic_total", "sum (cumulative, monotonic)", "17"], ["room_celsius", "gauge", "17"], ["room_celsius", "gauge", "21.5"]]);
    expect(made.help[0]).toContain("A counter's sum");
    expect(JSON.parse(made.body)).toMatchObject({ resourceMetrics: [{ scopeMetrics: [{ metrics: [{ name: "attic_total", sum: { isMonotonic: true } }, { name: "room_celsius" }] }] }] });
    expect(made.traces.spans[0]!.name).toBe("probe mine");
    expect(made.logs.body).toBe('{"resourceLogs": []}');
  });
  it("has what a run logged, and why it failed", () => {
    const missing = otlp(HEAD + total, "{}");
    expect([missing.points, missing.notes?.length, missing.help.length]).toEqual([null, 1, example.otlp.help.length - 2]);
    expect(missing.logs.records.map((one) => one.body)).toEqual(["jq transform memory", "metric extraction failed"]);
    expect(missing.logs.body).toContain('"intValue": "1"');
    const twice = otlp(HEAD + total + total.replace("[1]", "[0]"));
    expect(twice.traces).toMatchObject({ failed: true, exported: true });
    expect(twice.traces.spans.at(-1)?.status).toBe('ERROR: duplicate metric series "attic_total" without labels');
    expect(pickedRun(requestOf(HEAD + total, `{"rooms": [{}, {"celsius": -1}]}`), JSON.stringify(example))).toBeNull();
  });
});

describe("goFloat", () => {
  it("writes a number as Go does", () => {
    expect([0, -0, 21.5, 123456, 1234567, 1e21, 0.0001, 0.00001, -1.5e-7].map(goFloat)).toEqual(["0", "-0", "21.5", "123456", "1.234567e+06", "1e+21", "0.0001", "1e-05", "-1.5e-07"]);
  });
});
