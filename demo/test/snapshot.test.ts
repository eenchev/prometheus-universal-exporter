import { describe, expect, it } from "vitest";
import { detokenize, frameAt, instanceOf, requestKey, tokenize, withRefresh } from "../src/snapshot";

describe("requestKey", () => {
  it("sorts the query and leaves out ?refresh=", async () => {
    const a = await requestKey("GET", new URL("http://x/exporter-1/static-targets/status?refresh=30s&format=fragment&a=1"), "");
    const b = await requestKey("GET", new URL("http://x/exporter-1/static-targets/status?a=1&format=fragment"), "");
    expect(a).toBe(b);
    expect(a).toBe("GET /exporter-1/static-targets/status?a=1&format=fragment");
  });
  it("adds a hash of the body", async () => {
    const a = await requestKey("POST", new URL("http://x/exporter-1/debug/run"), '{"mode":"paste"}');
    const b = await requestKey("POST", new URL("http://x/exporter-1/debug/run"), '{"mode":"fetch"}');
    expect(a).toMatch(/^POST \/exporter-1\/debug\/run #[0-9a-f]{16}$/);
    expect(a).not.toBe(b);
  });
  it("leaves out the times in the body, and nothing else", async () => {
    const run = (at: string, orders: number) =>
      requestKey("POST", new URL("http://x/exporter-1/debug/run"), JSON.stringify({ body: JSON.stringify({ updated_at: at, orders }) }));
    const a = await run("2026-12-20T19:20:25Z", 7);
    expect(await run("2027-01-01T00:00:00Z", 7)).toBe(a);
    expect(await run("2027-01-01T00:00:00Z", 8)).not.toBe(a);
  });
});

describe("instanceOf", () => {
  it("finds the instance and the rest of the path", () => {
    expect(instanceOf("/exporter-2/collectors")).toMatchObject({ instance: { id: "exporter-2" }, rest: "/collectors" });
    expect(instanceOf("/allocator")).toMatchObject({ instance: { id: "allocator" }, rest: "/" });
    expect(instanceOf("/allocatorx/")).toBeUndefined();
    expect(instanceOf("/")).toBeUndefined();
  });
});

describe("tokens", () => {
  const at = Date.parse("2026-12-20T19:20:30Z");
  it("moves the times to now and keeps their form", () => {
    const text = 'datetime="2026-12-20T19:20:25Z" x="2026-12-20T19:20:31.250Z" old="2020-01-01T00:00:00Z"';
    const t = tokenize(text, at);
    expect(t).toBe('datetime="@@T-5000@@" x="@@F1250@@" old="2020-01-01T00:00:00Z"');
    const now = Date.parse("2027-01-01T00:00:00Z");
    expect(detokenize(t, now, "https://demo")).toBe('datetime="2026-12-31T23:59:55Z" x="2027-01-01T00:00:01.250Z" old="2020-01-01T00:00:00Z"');
  });
  it("moves HTTP dates and compact ISO times, and leaves old ones", () => {
    const text = 'Date: Sun, 20 Dec 2026 19:20:25 GMT\n{"id":"20261220T192000Z"} /runs/20261220T192000Z/x Last-Modified: Wed, 01 Jan 2020 00:00:00 GMT';
    const t = tokenize(text, at);
    expect(t).toBe('Date: @@H-5000@@\n{"id":"@@C-30000@@"} /runs/@@C-30000@@/x Last-Modified: Wed, 01 Jan 2020 00:00:00 GMT');
    expect(detokenize(t, Date.parse("2027-01-01T00:00:00Z"), "https://demo")).toBe(
      'Date: Thu, 31 Dec 2026 23:59:55 GMT\n{"id":"20261231T235930Z"} /runs/20261231T235930Z/x Last-Modified: Wed, 01 Jan 2020 00:00:00 GMT',
    );
  });
  it("moves Unix times in every form by the same whole seconds as the ISO ones", () => {
    const rec = Date.parse("2026-12-20T19:20:30.400Z");
    const s = Date.parse("2026-12-20T19:20:00Z") / 1000;
    const text = [
      "iso=2026-12-20T19:20:00Z",
      `int=${s}`,
      `frac=${s}.546`,
      "exp=1.7977944e+09",
      "expfrac=1.7977944123456788e+09",
      `ms=${s}250`,
      `us=${s}250001`,
      `ns="${s}250000123"`,
      "count=1234567890123 old=1500000000 id=a1797794400 v=1797794400x n=17977944001",
    ].join(" ");
    const t = tokenize(text, rec);
    expect(t.split("count=")[0]).not.toContain(String(s));
    const now = Date.parse("2027-01-01T00:00:00.900Z");
    const shift = Date.parse("2027-01-01T00:00:00Z") / 1000 - Date.parse("2026-12-20T19:20:30Z") / 1000;
    const n = s + shift;
    expect(detokenize(t, now, "https://demo")).toBe(
      [
        "iso=" + new Date(n * 1000).toISOString().replace(".000Z", "Z"),
        `int=${n}`,
        `frac=${n}.546`,
        `exp=${(1797794400 + shift).toExponential().replace("e+9", "e+09")}`,
        `expfrac=${(1797794412.3456788 + shift).toExponential().replace("e+9", "e+09")}`,
        `ms=${n}250`,
        `us=${n}250001`,
        `ns="${n}250000123"`,
        "count=1234567890123 old=1500000000 id=a1797794400 v=1797794400x n=17977944001",
      ].join(" "),
    );
  });
  it("puts the demo's paths in place of the instances' addresses", () => {
    const t = tokenize('<a href="http://127.0.0.1:8090/?member=exporter-1">at http://127.0.0.1:8182</a>', at);
    expect(detokenize(t, at, "https://pue.example")).toBe('<a href="https://pue.example/allocator/?member=exporter-1">at https://pue.example/exporter-2</a>');
  });
  it("puts the follower's path in place of its address, and the leader's in place of the exporters' allocator URL", () => {
    const t = tokenize('<a href="http://127.0.0.2:8090/">f</a> <a href="http://pue-allocator:8090/?member=exporter-2">its view</a>', at);
    expect(detokenize(t, at, "https://pue.example")).toBe('<a href="https://pue.example/allocator-follower/">f</a> <a href="https://pue.example/allocator/?member=exporter-2">its view</a>');
  });
});

describe("frameAt", () => {
  it("plays the frames in a loop", () => {
    const files = ["a", "b", "c"];
    expect(frameAt(files, 0, 5000)).toBe("a");
    expect(frameAt(files, 5000, 5000)).toBe("b");
    expect(frameAt(files, 15000, 5000)).toBe("a");
  });
});

describe("withRefresh", () => {
  const page =
    '<head>\n<noscript><meta http-equiv="refresh" content="30"></noscript>\n</head><form><select name="refresh" id="refresh-every">' +
    '<option value="off" data-seconds="0">Off</option><option value="30s" data-seconds="30" selected>30s</option><option value="1m" data-seconds="60">1m</option>' +
    '</select><input type="hidden" name="refresh" value="30s"></form>';
  it("selects the asked interval, as the instance renders it", () => {
    const out = withRefresh(page, new URL("http://x/allocator/?member=a&refresh=1m"));
    expect(out).toContain('<option value="1m" data-seconds="60" selected>');
    expect(out).toContain('<option value="30s" data-seconds="30">');
    expect(out).toContain('<input type="hidden" name="refresh" value="1m">');
    expect(out).toContain('<noscript><meta http-equiv="refresh" content="60"></noscript>\n</head>');
    expect(out.match(/http-equiv/g)).toHaveLength(1);
  });
  it("takes the meta refresh out for Off", () => {
    const out = withRefresh(page, new URL("http://x/allocator/?refresh=off"));
    expect(out).toContain('<option value="off" data-seconds="0" selected>');
    expect(out).not.toContain("http-equiv");
  });
  it("leaves the page as recorded without ?refresh= or for an interval it does not offer", () => {
    expect(withRefresh(page, new URL("http://x/allocator/"))).toBe(page);
    expect(withRefresh(page, new URL("http://x/allocator/?refresh=7s"))).toBe(page);
    expect(withRefresh(page, new URL('http://x/allocator/?refresh=30s"><b'))).toBe(page);
  });
});
