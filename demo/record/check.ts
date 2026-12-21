// Checks a recording (docs/DEMO.md): serves OUT with the Worker's handler on
// 127.0.0.1:8788, opens the demo's page in a headless browser on the first
// page of each instance and on every recorded page, and fails when a page
// asks for something the recording does not have, shows the demo notice
// without a click, or logs a script error. Each page that refreshes itself
// is then opened with ?refresh=30s and must refresh from the recording. With SHOTS set to a folder, it
// also takes screenshots of the demo at a desktop's and a phone's size.

import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { join } from "node:path";
import { chromium } from "playwright";
import { handle } from "../src/handler";
import { type Manifest, requestKey } from "../src/snapshot";

const OUT = process.env.OUT ?? "dist";
const PORT = Number(process.env.PORT ?? "8788");
const CHROME = process.env.CHROME ?? "/usr/bin/google-chrome";
const SHOTS = process.env.SHOTS;
const SERVE = process.env.SERVE === "1";

async function asset(path: string): Promise<Response> {
  try {
    const data = await readFile(join(OUT, decodeURIComponent(path)));
    return new Response(data, { headers: { "Content-Type": path.endsWith(".json") ? "application/json" : "text/plain" } });
  } catch {
    return new Response("not found", { status: 404 });
  }
}

function serve(): Promise<() => void> {
  const server = createServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on("data", (c: Buffer) => chunks.push(c));
    req.on("end", () => {
      const body = ["GET", "HEAD"].includes(req.method ?? "GET") ? undefined : Buffer.concat(chunks);
      const headers = new Headers();
      for (const [k, v] of Object.entries(req.headers)) {
        if (typeof v === "string") headers.set(k, v);
      }
      const request = new Request(`http://127.0.0.1:${PORT}${req.url ?? "/"}`, { method: req.method, headers, body });
      void handle(request, { asset, now: () => Date.now() }).then(async (r) => {
        res.writeHead(r.status, Object.fromEntries(r.headers.entries()));
        res.end(Buffer.from(await r.arrayBuffer()));
      });
    });
  });
  return new Promise((resolve) => server.listen(PORT, "127.0.0.1", () => resolve(() => server.close())));
}

/** The demo paths of the recorded HTML pages. */
async function pages(): Promise<string[]> {
  const m = JSON.parse(await readFile(join(OUT, "snap", "manifest.json"), "utf8")) as Manifest;
  return Object.entries(m.routes)
    .filter(([key, r]) => key.startsWith("GET ") && r.type.startsWith("text/html") && !key.includes("format=fragment"))
    .map(([key]) => key.slice(4));
}

const SHOT_PAGES = [
  ["allocator", "/allocator/?refresh=30s"],
  ["allocator-follower", "/allocator-follower/?refresh=30s"],
  ["exporter-1-overview", "/exporter-1/"],
  ["exporter-1-status", "/exporter-1/static-targets/status"],
  ["exporter-2-collectors", "/exporter-2/collectors"],
  ["exporter-1-playground", "/exporter-1/collectors?playground=1"],
] as const;

async function shots(base: string): Promise<void> {
  const browser = await chromium.launch({ executablePath: CHROME });
  for (const [w, h, name] of [[1440, 900, "desktop"], [390, 844, "phone"]] as const) {
    const context = await browser.newContext({ viewport: { width: w, height: h }, isMobile: w < 800, hasTouch: w < 800 });
    const page = await context.newPage();
    for (const [shot, path] of SHOT_PAGES) {
      await page.goto(base + "/#" + path, { waitUntil: "networkidle" });
      await page.waitForTimeout(1200);
      await page.screenshot({ path: join(SHOTS!, `${name}-${shot}.png`) });
    }
    if (name === "desktop") {
      // A probe, as a visitor would click it.
      await page.goto(base + "/#/exporter-1/collectors", { waitUntil: "networkidle" });
      const frame = page.frameLocator("iframe");
      await frame.locator('#list a[data-collector="shop_json"]').click();
      await page.waitForTimeout(800);
      await frame.locator("#probe").click();
      await page.waitForTimeout(1500);
      await page.screenshot({ path: join(SHOTS!, `${name}-exporter-1-probe.png`) });
      // The playground's Run.
      await page.goto(base + "/#/exporter-2/collectors?playground=1", { waitUntil: "networkidle" });
      await frame.locator("#run").click();
      await page.waitForTimeout(1500);
      await frame.locator("h2", { hasText: /^Output/ }).first().scrollIntoViewIfNeeded().catch(() => undefined);
      await page.waitForTimeout(300);
      await page.screenshot({ path: join(SHOTS!, `${name}-exporter-2-debug-run.png`) });
      await frame.locator("#run").scrollIntoViewIfNeeded();
      // A refused change: the playground's collector edited.
      await frame.locator(".cm-content, textarea#collector").first().click().catch(() => undefined);
      await page.keyboard.type(" ");
      await frame.locator("#run").click();
      await page.waitForTimeout(800);
      await page.screenshot({ path: join(SHOTS!, `${name}-notice.png`) });
    }
    await context.close();
  }
  await browser.close();
}

async function check(base: string): Promise<number> {
  const browser = await chromium.launch({ executablePath: CHROME });
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const problems: string[] = [];
  // The demo makes no request but to itself: anything else is refused, and
  // is a problem.
  await context.route("**/*", (route) => {
    const url = new URL(route.request().url());
    if (url.origin === base || url.protocol === "data:") return route.continue();
    problems.push(`a request to another host: ${route.request().method()} ${url.href}`);
    return route.abort("blockedbyclient");
  });
  const list = await pages();
  for (const path of list) {
    const page = await context.newPage();
    page.on("response", (r) => {
      if (r.status() === 404 || r.headers()["x-demo-refused"]) problems.push(`${path}: ${r.request().method()} ${r.url()} ${r.status()}`);
    });
    page.on("pageerror", (e) => problems.push(`${path}: script error ${e.message}`));
    await page.goto(base + "/#" + path, { waitUntil: "networkidle" });
    await page.waitForTimeout(300);
    if (await page.frameLocator("iframe").locator(".pue-demo-notice:not([hidden])").count()) {
      problems.push(`${path}: the demo notice shows without a click`);
    }
    await page.close();
  }
  await browser.close();
  for (const p of problems) console.log(p);
  console.log(`${list.length} pages checked, ${problems.length} problems`);
  return problems.length;
}

/**
 * Opens every recorded page that refreshes itself with ?refresh=30s, the
 * shortest a page offers, and
 * waits for two refreshes: each fetch of its fragment must be answered from
 * the recording, the notice must stay hidden, and the page's "As of" time
 * must move on, as the frames of the recording play.
 */
async function autoRefresh(base: string): Promise<number> {
  const m = JSON.parse(await readFile(join(OUT, "snap", "manifest.json"), "utf8")) as Manifest;
  const keys = new Set(Object.keys(m.routes));
  const list: string[] = [];
  for (const path of await pages()) {
    const u = new URL(path, "http://demo");
    u.searchParams.set("format", "fragment");
    if (keys.has(await requestKey("GET", u, ""))) list.push(path);
  }
  const browser = await chromium.launch({ executablePath: CHROME });
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const problems: string[] = [];
  const one = async (path: string) => {
    const page = await context.newPage();
    let fetched = 0;
    page.on("response", (r) => {
      if (!r.url().includes("format=fragment")) return;
      fetched++;
      if (r.status() !== 200 || r.headers()["x-demo-refused"]) problems.push(`${path}: the refresh got ${r.status()} for ${r.url()}`);
    });
    page.on("pageerror", (e) => problems.push(`${path}: script error ${e.message}`));
    const u = new URL(path, "http://demo");
    u.searchParams.set("refresh", "30s");
    await page.goto(base + "/#" + u.pathname + u.search, { waitUntil: "networkidle" });
    const frame = page.frameLocator("iframe");
    const state = frame.locator("#refresh-state");
    const first = await state.textContent().catch(() => null);
    await page.waitForTimeout(61_500);
    const later = await state.textContent().catch(() => null);
    if (fetched < 2) problems.push(`${path}: ${fetched} refreshes in 61.5s at 30s`);
    if (first === null || first === later) problems.push(`${path}: the refresh state stayed ${JSON.stringify(first)}`);
    if (await frame.locator(".pue-demo-notice:not([hidden])").count()) problems.push(`${path}: the demo notice shows after a refresh`);
    await page.close();
  };
  for (let i = 0; i < list.length; i += 16) {
    await Promise.all(list.slice(i, i + 16).map(one));
  }
  await browser.close();
  for (const p of problems) console.log(p);
  console.log(`${list.length} auto-refreshing pages checked, ${problems.length} problems`);
  return problems.length;
}

const stop = await serve();
const base = `http://127.0.0.1:${PORT}`;
if (SERVE) {
  console.log(`serving ${OUT} on ${base}`);
} else {
  let failed = 0;
  try {
    failed = await check(base);
    failed += await autoRefresh(base);
    if (SHOTS) await shots(base);
  } finally {
    stop();
  }
  process.exit(failed > 0 ? 1 : 0);
}
