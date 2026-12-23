import { beforeEach, describe, expect, it } from "vitest";
import { FRAME_JS_PATH, REFUSED_HEADER, withFrame } from "../src/frame";
import { type Deps, MANIFEST_PATH, MAX_BODY, handle, resetManifest } from "../src/handler";
import { type Manifest, requestKey } from "../src/snapshot";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { DEMO_MORE, DEMO_TEXT, ICON, SHELL_JS_PATH, shellHTML } from "../src/shell";

const NOW = Date.parse("2026-12-20T20:00:00Z");

async function deps(extra: Record<string, string> = {}): Promise<Deps> {
  const page = '<html><head><title>Status</title></head><body><time datetime="@@T-3000@@"></time><a href="@@O@@/allocator/">a</a></body></html>';
  const manifest: Manifest = {
    frameMs: 5000,
    recorded: "2026-12-20T19:00:00Z",
    routes: {
      [await requestKey("GET", new URL("http://d/exporter-1/static-targets/status"), "")]: { files: ["p1.html", "p2.html"], status: 200, type: "text/html; charset=utf-8" },
      [await requestKey("GET", new URL("http://d/exporter-1/probe?collector=shop_json&target=t"), "")]: { files: ["probe.txt"], status: 200, type: "text/plain" },
      [await requestKey("POST", new URL("http://d/exporter-2/debug/run"), '{"a":1}')]: { files: ["run.txt"], status: 200, type: "application/json" },
      [await requestKey("GET", new URL("http://d/exporter-2/gone"), "")]: { files: ["missing.txt"], status: 200, type: "text/plain" },
    },
  };
  const assets: Record<string, string> = {
    [MANIFEST_PATH]: JSON.stringify(manifest),
    "/snap/p1.html": page,
    "/snap/p2.html": page.replace("Status", "Status 2"),
    "/snap/probe.txt": "shop_orders_total 1",
    "/snap/run.txt": '{"at":"@@T0@@"}',
    ...extra,
  };
  return {
    asset: async (path) => (path in assets ? new Response(assets[path]) : new Response("no", { status: 404 })),
    now: () => NOW,
  };
}

function get(path: string, init?: RequestInit): Request {
  return new Request("https://pue.example" + path, init);
}

beforeEach(() => resetManifest());

describe("the demo's page", () => {
  it("has the demo bar, the tabs and the frame", async () => {
    const res = await handle(get("/"), await deps());
    const html = await res.text();
    expect(res.status).toBe(200);
    expect(html).toContain(DEMO_TEXT);
    expect(html).toContain(DEMO_MORE);
    expect(html).toContain('data-instance="exporter-2"');
    expect(html).toContain("<iframe");
    expect(res.headers.get("Content-Security-Policy")).toContain("frame-src 'self'");
    expect(res.headers.get("X-Frame-Options")).toBe("DENY");
    expect(shellHTML()).toContain(SHELL_JS_PATH);
  });
  it("serves its script and the frame's", async () => {
    const d = await deps();
    expect(await (await handle(get(SHELL_JS_PATH), d)).text()).toContain("pushState");
    const frame = await handle(get(FRAME_JS_PATH), d);
    expect(frame.headers.get("Content-Type")).toContain("javascript");
    const script = await frame.text();
    expect(script).toContain(REFUSED_HEADER);
    expect(script).toContain('closest("#edit-copy")');
  });
  it("answers robots.txt and 404 for the rest", async () => {
    const d = await deps();
    expect(await (await handle(get("/robots.txt"), d)).text()).toContain("Disallow: /");
    expect((await handle(get("/snap/manifest.json"), d)).status).toBe(404);
    expect((await handle(get("/x", { method: "POST", body: "a" }), d)).status).toBe(405);
    expect((await handle(get("/", { method: "PATCH" }), d)).status).toBe(405);
  });
});

describe("the instances' pages", () => {
  it("plays the recorded frames, with times moved to now and the frame script", async () => {
    const res = await handle(get("/exporter-1/static-targets/status?refresh=30s"), await deps());
    const html = await res.text();
    expect(res.headers.get("X-Frame-Options")).toBe("SAMEORIGIN");
    expect(res.headers.get("Content-Security-Policy")).toContain("frame-ancestors 'self'");
    expect(res.headers.get("Cache-Control")).toBe("no-store");
    expect(html).toContain('datetime="2026-12-20T19:59:57Z"');
    expect(html).toContain('href="https://pue.example/allocator/"');
    expect(html).toContain(FRAME_JS_PATH);
    expect(html).toContain("<title>Status</title>");
  });
  it("answers a recorded probe and a recorded run", async () => {
    const d = await deps();
    expect(await (await handle(get("/exporter-1/probe?target=t&collector=shop_json"), d)).text()).toBe("shop_orders_total 1");
    const run = await handle(get("/exporter-2/debug/run", { method: "POST", body: '{"a":1}' }), d);
    expect(await run.json()).toEqual({ at: "2026-12-20T20:00:00Z" });
  });
  it("refuses a run that is not recorded", async () => {
    const res = await handle(get("/exporter-2/debug/run", { method: "POST", body: '{"a":2}' }), await deps());
    expect(res.status).toBe(403);
    expect(res.headers.get(REFUSED_HEADER)).toBe("1");
  });
  it("answers 404 for a page that is not recorded", async () => {
    const d = await deps();
    const res = await handle(get("/exporter-1/nothing", { headers: { "Sec-Fetch-Dest": "iframe" } }), d);
    expect(res.status).toBe(404);
    const page = await res.text();
    expect(page).toContain("not in the demo recording");
    // In the pages' look, and back to the demo's page, not one within its frame.
    expect(page).toContain(FRAME_JS_PATH);
    expect(page).toContain('href="/" target="_top"');
    expect((await handle(get("/exporter-2/gone"), d)).status).toBe(404);
    expect((await handle(get("/exporter-1/other", { headers: { Accept: "text/html" } }), d)).status).toBe(404);
  });
  it("refuses a script's request that is not recorded", async () => {
    const d = await deps();
    for (const headers of [{ "Sec-Fetch-Dest": "empty", Accept: "text/html" }, { Accept: "*/*" }] as Record<string, string>[]) {
      const res = await handle(get("/exporter-1/probe?collector=shop_json&target=x", { headers }), d);
      expect(res.status).toBe(403);
      expect(res.headers.get(REFUSED_HEADER)).toBe("1");
    }
  });
  it("redirects an instance without its slash", async () => {
    const res = await handle(get("/exporter-1?x=1"), await deps());
    expect(res.status).toBe(308);
    expect(res.headers.get("Location")).toBe("https://pue.example/exporter-1/?x=1");
  });
  it("answers HEAD without a body", async () => {
    const res = await handle(get("/exporter-1/static-targets/status", { method: "HEAD" }), await deps());
    expect(res.status).toBe(200);
    expect(await res.text()).toBe("");
  });
  it("refuses a body that is too large", async () => {
    const res = await handle(get("/exporter-2/debug/run", { method: "POST", body: "x".repeat(MAX_BODY + 1) }), await deps());
    expect(res.status).toBe(413);
  });
  it("answers 503 when the manifest is missing", async () => {
    const d: Deps = { asset: async () => new Response("no", { status: 404 }), now: () => NOW };
    expect((await handle(get("/exporter-1/"), d)).status).toBe(503);
  });
});

describe("withFrame", () => {
  it("adds the tags before </head>, or in front of a page without one", () => {
    expect(withFrame("<head></head>")).toMatch(/^<head><link .*<\/script><\/head>$/);
    expect(withFrame("text")).toMatch(/^<link .*text$/);
  });
});

describe("what leaves the Worker", () => {
  it("is nothing: no request it answers makes one of its own", async () => {
    const real = globalThis.fetch;
    const sent: string[] = [];
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      sent.push(String(input));
      throw new Error("the Worker must not fetch");
    }) as typeof fetch;
    try {
      const d = await deps();
      for (const path of ["/", "/exporter-1/static-targets/status", "/exporter-1/nothing", "/exporter-1/probe?collector=shop_json&target=http://example.com", "/allocator/", "/robots.txt", FRAME_JS_PATH]) {
        await handle(get(path), d);
      }
      await handle(get("/exporter-2/debug/run", { method: "POST", body: '{"target":"http://example.com"}' }), d);
    } finally {
      globalThis.fetch = real;
    }
    expect(sent).toEqual([]);
  });
});

describe("the tab's icon", () => {
  it("is the project's logo, docs/logo.svg", () => {
    const logo = readFileSync(fileURLToPath(new URL("../../docs/logo.svg", import.meta.url).href));
    expect(ICON).toBe("data:image/svg+xml;base64," + logo.toString("base64"));
    expect(shellHTML()).toContain(`<link rel="icon" type="image/svg+xml" href="${ICON}">`);
  });
});
