// The recorded answers of the demo (docs/DEMO.md). The recorder
// (record/record.ts) writes each answer with its times as tokens relative to
// the moment it got the answer, and the addresses of the four instances as
// tokens of the demo's own paths. The Worker replaces the tokens, so the
// times are now and the links stay on the demo.

/** An instance of the demo: its path on the demo, and where CI runs it. */
export interface Instance {
  id: string;
  /** The name on the demo's top bar, and the shorter one on a phone. */
  label: string;
  short: string;
  /** Where the recorder reaches the instance. */
  origin: string;
  /** Other origins of the instance in the answers, such as the exporters' --allocator.url. */
  aliases?: readonly string[];
}

export const INSTANCES: readonly Instance[] = [
  // The exporters reach the allocator as pue-allocator, a name of both
  // instances (demo/start.sh); its links go to the leader.
  { id: "allocator", label: "Target Allocator Leader", short: "TA Leader", origin: "http://127.0.0.1:8090", aliases: ["http://pue-allocator:8090"] },
  { id: "allocator-follower", label: "Target Allocator Follower", short: "TA Follower", origin: "http://127.0.0.2:8090" },
  { id: "exporter-1", label: "Exporter 1", short: "Exporter 1", origin: "http://127.0.0.1:8181" },
  { id: "exporter-2", label: "Exporter 2", short: "Exporter 2", origin: "http://127.0.0.1:8182" },
];

/** The instance of an origin, its own or one of its aliases. */
export function instanceAt(origin: string): Instance | undefined {
  return INSTANCES.find((i) => i.origin === origin || (i.aliases ?? []).includes(origin));
}

/** The instance whose demo path starts pathname, with the rest of the path. */
export function instanceOf(pathname: string): { instance: Instance; rest: string } | undefined {
  for (const instance of INSTANCES) {
    const base = "/" + instance.id;
    if (pathname === base || pathname.startsWith(base + "/")) {
      return { instance, rest: pathname.slice(base.length) || "/" };
    }
  }
  return undefined;
}

// Query parameters that do not change an answer's data. ?refresh= only sets
// the auto-refresh of a page: one recording serves every interval, and
// withRefresh writes the asked one into the page.
const IGNORED = new Set(["refresh"]);

/**
 * The key of a request: method, path, sorted query, and a hash of the body.
 * The times in a body do not count: a run on a pasted answer, such as one
 * whose values a visitor picks, sends the answer's times, which the Worker
 * moved to now.
 */
export async function requestKey(method: string, url: URL, body: string): Promise<string> {
  const q = [...url.searchParams.entries()]
    .filter(([k]) => !IGNORED.has(k))
    .sort(([a, av], [b, bv]) => (a < b ? -1 : a > b ? 1 : av < bv ? -1 : av > bv ? 1 : 0));
  const query = new URLSearchParams(q).toString();
  let key = `${method} ${url.pathname}${query ? "?" + query : ""}`;
  if (body !== "") {
    key += " #" + (await sha256(untimed(body))).slice(0, 16);
  }
  return key;
}

export async function sha256(text: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/** One recorded request: its answer files, one per frame. */
export interface Route {
  files: string[];
  status: number;
  type: string;
}

/** What the recorder writes for the Worker. */
export interface Manifest {
  /** How long one frame lasts. The frames of a route play in a loop. */
  frameMs: number;
  /** When the recording was made, as an ISO 8601 time. */
  recorded: string;
  routes: Record<string, Route>;
  /** The key of each exporter's run of the playground's example, by the instance's id. */
  examples?: Record<string, string>;
}

/** The file of the frame that plays at the time now. */
export function frameAt(files: readonly string[], now: number, frameMs: number): string | undefined {
  return files[Math.floor(now / frameMs) % files.length];
}

// --- tokens ---
// @@T<ms>@@         an ISO 8601 time in whole seconds, UTC
// @@F<ms>@@         an ISO 8601 time with a fraction, UTC
// @@H<ms>@@         an HTTP date, as in a Date header
// @@C<ms>@@         an ISO 8601 time in the compact form, UTC (20261223T152000Z)
// @@Us<s><frac>@@   Unix seconds, written as an integer, with its fraction if any
// @@Ue<s>@@         Unix seconds as Go writes a float in exponent form (1.7978436e+09)
// @@Um<ms>@@, @@Uu<us>@@, @@Un<ns>@@   Unix milliseconds, microseconds, nanoseconds
// @@O@@             the origin of the demo, so links to another instance stay on it
// Each offset is from the whole second the answer was recorded in, in the
// unit of its form. Every time of an answer moves by the same whole number
// of seconds, so its times agree with one another as they did when it was
// recorded, whatever form each is written in: an ISO time in a page, the
// same time as Unix seconds in a series, as nanoseconds in its OTLP points.

const ISO = /\b(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?Z/g;
// A Unix time in seconds (an integer, with or without a fraction, or in
// exponent form), milliseconds, microseconds or nanoseconds, standing alone.
const UNIX = /(?<![\w.@+-])(?:(\d{10})(\.\d+)?|(\d\.\d+e\+09)|(\d{13})|(\d{16})|(\d{19}))(?![\w.@])/g;
// An HTTP date, and the compact form of an ISO time, which the names of the
// shop's dispatch runs are.
const HTTP_DATE = /\b(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d\d [A-Z][a-z]{2} \d{4} \d\d:\d\d:\d\d GMT\b/g;
const COMPACT = /\b(\d{4})(\d\d)(\d\d)T(\d\d)(\d\d)(\d\d)Z\b/g;
const DAY_MS = 86_400_000;
const DAY_S = 86_400;

/** A request's body with each of its times, in any form, replaced by one word. */
function untimed(body: string): string {
  return [ISO, HTTP_DATE, COMPACT, UNIX].reduce((text, form) => text.replace(form, "@@time@@"), body);
}

/** The whole second of a time in milliseconds, in seconds. */
const secondOf = (ms: number): number => Math.floor(ms / 1000);

/** A number of seconds as Go writes a float64 of 1e9 or more: shortest digits, exponent form. */
function goExponent(seconds: number): string {
  return seconds.toExponential().replace(/e\+(\d)$/, "e+0$1");
}

/**
 * Replaces the times near recordedAt and the origins of the instances in an
 * answer with tokens. An origin becomes the demo's path of its instance.
 */
export function tokenize(text: string, recordedAt: number): string {
  const base = secondOf(recordedAt);
  let out = text.replace(ISO, (match: string, _s: string, fraction: string | undefined) => {
    const ms = Date.parse(match);
    if (Number.isNaN(ms) || Math.abs(ms - recordedAt) > 30 * DAY_MS) {
      return match;
    }
    return `@@${fraction ? "F" : "T"}${ms - base * 1000}@@`;
  });
  const moved = (kind: string, match: string, ms: number) =>
    Number.isNaN(ms) || Math.abs(ms - recordedAt) > 30 * DAY_MS ? match : `@@${kind}${ms - base * 1000}@@`;
  out = out.replace(HTTP_DATE, (match) => moved("H", match, Date.parse(match)));
  out = out.replace(COMPACT, (match: string, y: string, mo: string, d: string, h: string, mi: string, s: string) =>
    moved("C", match, Date.parse(`${y}-${mo}-${d}T${h}:${mi}:${s}Z`)),
  );
  out = out.replace(UNIX, (match: string, s?: string, frac?: string, e?: string, ms?: string, us?: string, ns?: string) => {
    const near = (seconds: number) => Math.abs(seconds - base) <= 30 * DAY_S;
    if (s !== undefined) {
      return near(Number(s)) ? `@@Us${Number(s) - base}${frac ?? ""}@@` : match;
    }
    if (e !== undefined) {
      return near(Number(e)) ? `@@Ue${Number(e) - base}@@` : match;
    }
    const [digits, unit, kind] = ms !== undefined ? [ms, 1_000n, "m"] : us !== undefined ? [us!, 1_000_000n, "u"] : [ns!, 1_000_000_000n, "n"];
    const off = BigInt(digits) - BigInt(base) * unit;
    return near(Number(BigInt(digits) / unit)) ? `@@U${kind}${off}@@` : match;
  });
  for (const instance of INSTANCES) {
    for (const origin of [instance.origin, ...(instance.aliases ?? [])]) {
      out = out.split(origin).join("@@O@@/" + instance.id);
    }
  }
  return out;
}

const TOKEN = /@@([TFHC])(-?\d+)@@/g;
const UNIX_TOKEN = /@@U(s|e|m|u|n)(-?[\d.e+-]+?)(\.\d+)?@@/g;
const UNITS: Record<string, bigint> = { m: 1_000n, u: 1_000_000n, n: 1_000_000_000n };

/** Replaces the tokens of a recorded answer: times relative to now, the demo's origin. */
export function detokenize(text: string, now: number, origin: string): string {
  const base = secondOf(now);
  return text
    .replace(TOKEN, (_m, kind: string, off: string) => {
      const at = new Date(base * 1000 + Number(off));
      if (kind === "H") return at.toUTCString();
      const iso = at.toISOString();
      if (kind === "C") return iso.replace(/[-:]|\.\d+/g, "");
      return kind === "F" ? iso : iso.replace(/\.\d+Z$/, "Z");
    })
    .replace(UNIX_TOKEN, (_m, kind: string, off: string, frac: string | undefined) => {
      switch (kind) {
        case "s":
          return String(base + Number(off)) + (frac ?? "");
        case "e":
          return goExponent(base + Number(off + (frac ?? "")));
        default:
          return String(BigInt(base) * UNITS[kind]! + BigInt(off));
      }
    })
    .split("@@O@@")
    .join(origin);
}

const REFRESH_SELECT = /(<select name="refresh" id="refresh-every">)([\s\S]*?)(<\/select>)/;
const NOSCRIPT_REFRESH = /\n?<noscript><meta http-equiv="refresh" content="\d+"><\/noscript>/;

/**
 * Writes the auto-refresh the visitor asked for with ?refresh= into a
 * recorded page, as the instance would have rendered it: that option
 * selected (the page's script refreshes by it), the form's hidden copies
 * and the meta refresh without JavaScript. A page without the choice, or an
 * interval it does not offer, is left as recorded.
 */
export function withRefresh(html: string, url: URL): string {
  const asked = url.searchParams.get("refresh");
  const select = REFRESH_SELECT.exec(html);
  if (asked === null || !/^[0-9a-z]+$/.test(asked) || !select) return html;
  const options = (select[2] ?? "").replace(/ selected>/g, ">");
  const option = new RegExp(`<option value="${asked}" data-seconds="(\\d+)">`).exec(options);
  if (!option) return html;
  const chosen = options.replace(option[0], option[0].replace(/>$/, " selected>"));
  let out = html.replace(REFRESH_SELECT, (_m, open: string, _o: string, close: string) => open + chosen + close);
  out = out.replace(/(<input type="hidden" name="refresh" value=")[^"]*(">)/g, `$1${asked}$2`);
  out = out.replace(NOSCRIPT_REFRESH, "");
  const seconds = Number(option[1]);
  if (seconds > 0) out = out.replace("</head>", `<noscript><meta http-equiv="refresh" content="${seconds}"></noscript>\n</head>`);
  return out;
}
