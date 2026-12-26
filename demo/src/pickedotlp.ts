// The OTLP part of an answer that picked.ts works out: what the exporter
// would send of the run's series, logs and trace. What does not depend on
// the collector, such as the resource, the settings and the times, is that of
// the recorded run of the playground's example.

export interface OTLPSeries {
  name: string;
  type: string;
  description: string;
  labels: [string, string][];
  value: number;
  /** The value as the exposition writes it. */
  text: string;
}

export interface OTLPRun {
  collector: string;
  series: OTLPSeries[];
  bytes: number;
  /** Why the run failed, or "". */
  failed: string;
  verdict: string;
  /** The records of the run's log after its first, each its level, its message and its attributes. */
  logs: { level: "WARN" | "ERROR"; message: string; attributes: [string, string][] }[];
  /** The notes of the stages, by the stages' names. */
  notes: Record<string, string | undefined>;
}

interface Attribute {
  key: string;
  value: string;
}
type Fields = Record<string, unknown>;
interface Span {
  name: string;
  attributes: Attribute[];
  [key: string]: unknown;
}
interface SentSpan {
  name: string;
  spanId: string;
  startTimeUnixNano: string;
  endTimeUnixNano: string;
  [key: string]: unknown;
}

/** The recorded run's OTLP part, as far as it is read here. */
export interface OTLPExample {
  resource: Attribute[];
  scope: unknown;
  help: string[];
  body: string;
  logs: { records: ({ time: string; attributes: Attribute[] } & Fields)[]; body: string; notes?: string[] } & Fields;
  traces: { took: string; threshold: string; spans: Span[]; body: string } & Fields;
  [key: string]: unknown;
}

const LINK =
  "would link to the trace and the span of the OTLP tab's spans, with the sampled flag, if the trace were exported; a run's never is, and its record carries no ids";
const CUMULATIVE =
  "A counter's sum, a histogram or a summary starts at its point's own time, as in its series' first export. A later export keeps the start it remembers, which a run neither reads nor changes.";
const SEVERITY = { WARN: 13, ERROR: 17 };
const COUNTED = ["series", "response.bytes", "http.response.status_code", "failures"];

const pretty = (value: unknown): string => JSON.stringify(value, null, 2);
const sent = (attributes: Attribute[]) =>
  attributes.map(({ key, value }) => ({ key, value: key === "cache.hit" ? { boolValue: value === "true" } : COUNTED.includes(key) ? { intValue: value } : { stringValue: value } }));
const compared = (a: string, b: string): number => (a < b ? -1 : a > b ? 1 : 0);

/** The otlp of the answer, or null where the example's is not what is read here. */
export function otlpOf(run: OTLPRun, example: OTLPExample): unknown {
  const metrics = JSON.parse(example.body) as { resourceMetrics: { resource: unknown; scopeMetrics: { scope: unknown; metrics: { gauge: { dataPoints: { timeUnixNano: string }[] } }[] }[] }[] };
  const trace = JSON.parse(example.traces.body) as { resourceSpans: { resource: unknown; scopeSpans: { scope: unknown; spans: SentSpan[] }[] }[] };
  const resource = metrics.resourceMetrics[0]!.resource, scope = metrics.resourceMetrics[0]!.scopeMetrics[0]!.scope;
  const at = metrics.resourceMetrics[0]!.scopeMetrics[0]!.metrics[0]!.gauge.dataPoints[0]!.timeUnixNano;
  const spans = trace.resourceSpans[0]!.scopeSpans[0]!.spans;

  const points = run.series
    .map((one) => ({ ...one, attributes: [["collector", run.collector] as [string, string], ...one.labels].sort(([a], [b]) => compared(a, b)).map(([key, value]) => ({ key, value })) }))
    .sort((a, b) => compared(a.name, b.name) || compared(pointKey(a.attributes), pointKey(b.attributes)));
  const point = (one: (typeof points)[number]) => ({
    attributes: sent(one.attributes).map(({ key }, i) => ({ key, value: { stringValue: one.attributes[i]!.value } })),
    ...(one.type === "counter" ? { startTimeUnixNano: at } : {}),
    timeUnixNano: at,
    asDouble: one.value,
  });
  const families = [...new Set(points.map((one) => one.name))].map((name) => {
    const own = points.filter((one) => one.name === name), data = { dataPoints: own.map(point) }, first = own[0]!;
    const described = first.description === "" ? {} : { description: first.description };
    return { name, ...described, ...(first.type === "counter" ? { sum: { ...data, aggregationTemporality: 2, isMonotonic: true } } : { gauge: data }) };
  });

  const failed = run.failed !== "";
  const spanOf = (name: string) => spans.find((span) => span.name === (name === "" ? spans[0]!.name : name))!;
  const time = example.logs.records[0]!.time, second = String(BigInt(Date.parse(time)) * 1_000_000n);
  const { records: before, notes: silent, body: _logs, ...logs } = example.logs;
  const records = run.logs.map((one) => ({
    time, severity_number: SEVERITY[one.level], severity_text: one.level, body: one.message, attributes: one.attributes.map(([key, value]) => ({ key, value })), exported: true,
    trace_id: String(spans[0]!["traceId"]), span_id: spanOf(one.level === "ERROR" ? "validation" : "transform").spanId, link: LINK,
  }));
  const logged = { resourceLogs: [{ resource, scopeLogs: [{ scope, logRecords: records.map((one) => ({
    timeUnixNano: second, observedTimeUnixNano: second, severityNumber: one.severity_number, severityText: one.severity_text, body: { stringValue: one.body }, attributes: sent(one.attributes),
  })) }] }] };

  // The first span is the probe's, and each other one a stage's.
  const attributesOf = (span: Span, i: number): Attribute[] => {
    if (i > 0) {
      const note = failed && span.name === "validation" ? undefined : run.notes[span.name];
      return [{ key: "stage.outcome", value: failed && span.name === "validation" ? "failed" : "ok" }, ...(note === undefined ? [] : [{ key: "stage.note", value: note }])];
    }
    const own: Record<string, string> = { collector: run.collector, series: String(run.series.length), "response.bytes": String(run.bytes), "http.response.status_code": failed ? "502" : "200" };
    return [...span.attributes.filter(({ key }) => !failed || key !== "sampling.reason").map(({ key, value }) => ({ key, value: own[key] ?? value })), ...(failed ? [{ key: "error.type", value: "502" }, { key: "sampling.reason", value: "error" }] : [])];
  };
  const problemOf = (span: Span, i: number) => (failed && i === 0 ? run.verdict : failed && span.name === "validation" ? run.failed : "");
  const shown = example.traces.spans.map((span, i) => {
    const { attributes: _was, name, ...rest } = span, problem = problemOf(span, i);
    return { name: i === 0 ? "probe " + run.collector : name, ...rest, ...(problem === "" ? {} : { status: "ERROR: " + problem }), attributes: attributesOf(span, i) };
  });
  const traced = spans.map((span, i) => {
    const own = shown[i]!, problem = problemOf(example.traces.spans[i]!, i);
    return { ...span, ...(failed ? { traceState: undefined } : {}), name: own.name, attributes: sent(own.attributes), ...(problem === "" ? {} : { status: { message: problem, code: 2 } }) };
  });
  const { failed: _failed, exported, reason, why, spans: _spans, help, body: _body, ...settings } = example.traces;
  const judged = failed
    ? { failed: true, exported: true, reason: "error", why: `it failed, and otlp.traces.errors exports every failed trace; it took ${settings.took}, under otlp.traces.threshold ${settings.threshold}` }
    : { failed: false, exported, ...(reason === undefined ? {} : { reason }), why };

  const { points: _points, notes: _notes, help: pointHelp, body: _sent, logs: _l, traces: _t, ...shared } = example;
  return {
    ...shared,
    points: points.length === 0 ? null : points.map((one) => ({
      prometheus: one.name, name: one.name, kind: one.type === "counter" ? "sum (cumulative, monotonic)" : "gauge", attributes: one.attributes, value: one.text, notes: ["attribute collector added (otlp.probe_attributes)"],
    })),
    ...(points.length === 0 ? { notes: ["The run gave no series a probe would answer: a probe would queue nothing for the export."] } : {}),
    help: [...(points.some((one) => one.type === "counter") ? [CUMULATIVE] : []), ...pointHelp.filter((line) => points.length > 0 || !/^(Points|Only this)/.test(line))],
    body: points.length === 0 ? '{"resourceMetrics": []}' : pretty({ resourceMetrics: [{ resource, scopeMetrics: [{ scope, metrics: families }] }] }),
    logs: { level: logs["level"], records: [{ ...before[0]!, attributes: before[0]!.attributes.map((one) => (one.key === "collector" ? { ...one, value: run.collector } : one)) }, ...records], ...(records.length === 0 ? { notes: silent } : {}), help: logs["help"], body: records.length === 0 ? '{"resourceLogs": []}' : pretty(logged) },
    traces: { ...settings, ...judged, spans: shown, help, body: pretty({ resourceSpans: [{ resource: trace.resourceSpans[0]!.resource, scopeSpans: [{ scope: trace.resourceSpans[0]!.scopeSpans[0]!.scope, spans: traced }] }] }) },
  };
}

const pointKey = (attributes: Attribute[]): string => attributes.map(({ key, value }) => key + "\u0000" + value).join("\u0001");
