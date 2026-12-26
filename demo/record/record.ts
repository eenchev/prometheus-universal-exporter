// Records the demo (docs/DEMO.md). The Target Allocator's leader and
// follower and the two exporters run on loopback addresses with the fake
// backends of demo/feed (demo/start.sh). The recorder:
//
// 1. waits WARMUP_S seconds, so the pages have scrapes, discoveries and
//    OTLP exports to show;
// 2. opens the exporters' pages in a headless browser and clicks what only
//    reads or calculates: Probe and Debug on each collector, Run of the
//    playground and of every static target of each collector, with the
//    persistent connection and with one metric type alone too where the
//    page offers them, and the OTLP endpoint tests. With Pick values, it makes a metric of each value of the
//    playground's example and of shop_json's answer, one at a time, and runs
//    the collector with it. It records each request the pages send and its answer;
// 3. follows every link of the pages of the four instances, and gets each
//    page FRAMES times, one time each FRAME_MS (a frame), so the pages change
//    as the demo plays in a loop. A page that refreshes itself also gets its
//    fragment (?format=fragment), which its script asks for, and a Target
//    Allocator page its instance's role (?format=role). What a rule's
//    Explain form, Who reads this metric? and a job's Show source labels
//    box open is followed too,
//    and so are the links to other exporters' static targets, which the
//    Collectors page's script asks for and no page's HTML has;
// 4. writes the answers, with their times and the instances' addresses as
//    tokens (src/snapshot.ts), and dist/snap/manifest.json.

import { createHash } from "node:crypto";
import { mkdir, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { type Browser, type Page, chromium } from "playwright";
import { EXAMPLE_ENDPOINT, EXPLAIN_ENDPOINTS, PICKED_COLLECTORS, PROBE_TARGETS, READ_METRICS, READ_TYPES } from "../src/frame";
import { INSTANCES, type Instance, type Manifest, type Route, instanceAt, requestKey, tokenize } from "../src/snapshot";
import { compare } from "./compare";
import { chooseFormat, formats, metricsOf, tickAll } from "./tick";

const OUT = process.env.OUT ?? "dist";
const WARMUP_S = Number(process.env.WARMUP_S ?? "60");
const FRAMES = Number(process.env.FRAMES ?? "12");
const FRAME_MS = 5000;
const MAX_PAGES = Number(process.env.MAX_PAGES ?? "600");
// The Chrome of the machine (CI's runner has one), so nothing is downloaded.
const CHROME = process.env.CHROME ?? "/usr/bin/google-chrome";

const routes: Record<string, Route> = {};
/** The keys of the runs of the playground's example, by instance (Manifest.examples). */
const examples: Record<string, string> = {};
const files = new Map<string, string>();

function sleep(ms: number): Promise<void> {
  return new Promise((r) => setTimeout(r, ms));
}

function log(...args: unknown[]): void {
  console.log(new Date().toISOString().slice(11, 19), ...args);
}

/** The instance of an address, and the demo's URL of it. */
function onDemo(raw: string): { instance: Instance; url: URL } | undefined {
  const u = new URL(raw);
  const instance = instanceAt(u.origin);
  if (!instance) {
    return undefined;
  }
  return { instance, url: new URL("http://demo/" + instance.id + u.pathname + u.search) };
}

/** Saves one answer as a frame of its request. */
async function keep(method: string, raw: string, body: string, status: number, type: string, text: string, at: number) {
  const on = onDemo(raw);
  if (!on) {
    return;
  }
  const key = await requestKey(method, on.url, body);
  const data = tokenize(text, at);
  const name = createHash("sha256").update(data).digest("hex").slice(0, 24) + (type.startsWith("text/html") ? ".html" : ".txt");
  files.set(name, data);
  const route = (routes[key] ??= { files: [], status, type });
  route.files.push(name);
  route.status = status;
  route.type = type;
}

function typeOf(headers: Headers | Record<string, string>): string {
  const t = headers instanceof Headers ? headers.get("content-type") : headers["content-type"];
  return t ?? "application/octet-stream";
}

// --- 2. the clicks ---

/**
 * Records each request a page sends to an instance, and its answer. What it
 * returns waits until the answers so far are kept: the browser drops the
 * answers of a page it leaves, so each page is settled before the next is
 * opened. An answer lost all the same fails the recording, as the demo
 * would refuse that request. The pages that the answers link to are added
 * to opened.
 */
function recordRequests(page: Page, opened: Set<string>): () => Promise<void> {
  const pending: Promise<void>[] = [];
  const lost: string[] = [];
  page.on("response", (response) => {
    const req = response.request();
    if (!["fetch", "xhr"].includes(req.resourceType()) || !onDemo(req.url())) {
      return;
    }
    pending.push(
      response.text().then(
        (text) => {
          for (const url of elsewhere(req.url(), text)) opened.add(url);
          return keep(req.method(), req.url(), req.postData() ?? "", response.status(), typeOf(response.headers()), text, Date.now());
        },
        (err: unknown) => {
          lost.push(`${req.method()} ${req.url()} ${req.postData() ?? ""}: ${String(err)}`);
        },
      ),
    );
  });
  return async () => {
    await Promise.all(pending);
    if (lost.length > 0) throw new Error("answers the recorder could not read:\n" + lost.join("\n"));
  };
}

async function idle(page: Page): Promise<void> {
  await page.waitForLoadState("networkidle").catch(() => undefined);
}

/** The collectors of the collectors page's list, the playground left out. */
async function collectorNames(page: Page): Promise<string[]> {
  return page.$$eval("#list a[data-collector]", (els) => els.map((e) => e.getAttribute("data-collector") ?? "").filter((v) => v !== ""));
}

/** Opens a collector from the list beside it, as a visitor does. */
async function openCollector(page: Page, name: string): Promise<void> {
  const read = page
    .waitForResponse((r) => new URL(r.url()).pathname === "/debug/collector", { timeout: 10_000 })
    .catch(() => undefined);
  await page.locator(`#list a[data-collector="${name}"]`).click();
  await read;
  await idle(page);
  await page.waitForTimeout(300);
}

/** Probe and Debug on each collector of the collectors page. */
async function collectors(page: Page, origin: string, opened: Set<string>): Promise<void> {
  await page.goto(origin + "/collectors", { waitUntil: "networkidle" });
  for (const name of await collectorNames(page)) {
    await openCollector(page, name);
    opened.add(page.url());
    const target = page.locator("#target");
    if (PROBE_TARGETS[name] && (await target.isVisible())) {
      await target.fill(PROBE_TARGETS[name]);
    }
    const probe = page.waitForResponse((r) => new URL(r.url()).pathname === "/probe", { timeout: 20_000 }).catch(() => undefined);
    await page.locator("#probe").click();
    const answer = await probe;
    await idle(page);
    log("probed", name, answer ? answer.status() : "no answer");
    await run(page, "debug of " + name);
    await alone(page, "debug of " + name);
    if (PICKED_COLLECTORS.includes(name)) {
      await page.locator("#pick-answer").click();
      await page.locator("#pick-tree .jv-pick").first().waitFor();
      await picks(page, "a copy of " + name);
    }
  }
}

/**
 * Makes each metric that the playground's Pick values offers of the values it
 * shows, and runs the collector with that metric alone added, then with all
 * of them, added at once by Pick several. With changes, each metric is also
 * run with each choice of its form turned the other way.
 */
async function picks(page: Page, what: string, changes = false): Promise<void> {
  const values = page.locator("#pick-tree .jv-pick");
  const metrics = await metricsOf(page, values);
  if (metrics.length === 0) throw new Error(`no values to pick in ${what}`);
  const choices = page.locator("#pick-levels input:not(:checked), #pick-labels input");
  for (const { value, path } of metrics) {
    await value.click();
    const others = changes ? await choices.count() : 0;
    for (let i = -1; i < others; i++) {
      if (i >= 0) {
        await value.click();
        await choices.nth(i).dispatchEvent("click");
        // Two series alike, which the page does not add.
        if (await page.locator("#pick-add").isDisabled()) {
          await page.locator("#pick-close").click();
          continue;
        }
      }
      await page.locator("#pick-add").click();
      await run(page, `${what} with ${path} picked${i < 0 ? "" : `, choice ${i + 1}`}`);
      await page.locator("#pick-undo").click();
    }
  }
  await page.locator("#pick-several").check();
  await tickAll(values);
  await page.locator("#pick-list-add").click();
  await run(page, `${what} with every value picked`);
  await page.locator("#pick-undo").click();
  await page.locator("#pick-several").uncheck();
}

/**
 * Clicks Run, or Debug as a target's run is called, and waits for its answer
 * and its series. A run the exporter does not answer fails the recording.
 */
/** Presses Run, and answers what the page sent. */
async function run(page: Page, what: string): Promise<string> {
  const answer = page.waitForResponse((r) => new URL(r.url()).pathname === "/debug/run", { timeout: 30_000 }).catch(() => undefined);
  await page.locator("#run").click();
  const r = await answer;
  await idle(page);
  log("ran", what, r ? r.status() : "no answer");
  if (r?.status() !== 200) throw new Error(`the run of ${what} got ${r ? r.status() : "no answer"}`);
  return r.request().postData() ?? "";
}

/**
 * The same run of each of READ_TYPES alone, where the page offers it. One
 * that another shard reads is recorded too: the answer says which.
 */
async function alone(page: Page, what: string): Promise<void> {
  const only = page.locator("#only");
  if (!(await only.isVisible())) return;
  for (const type of READ_TYPES) {
    await only.fill(type);
    await run(page, `${what}, ${type} alone`);
  }
  await only.fill("");
}

/** Run of the playground, then of every static target of each collector. */
async function debugTools(page: Page, origin: string): Promise<void> {
  await page.goto(origin + "/collectors?playground=1", { waitUntil: "networkidle" });
  const ran = await run(page, "the playground"), on = onDemo(origin + "/debug/run")!;
  examples[on.instance.id] = await requestKey("POST", on.url, ran);
  await page.locator('input[name="body-view"][value="pick"]').check({ force: true });
  await picks(page, "the playground");
  // The example in each other format, with what a visitor changes first.
  for (const format of (await formats(page)).filter((one) => one !== "json")) {
    await chooseFormat(page, format);
    if (format === "prometheus") await run(page, "the playground in " + format);
    else await picks(page, "the playground in " + format, true);
  }
  await chooseFormat(page, "json");
  // What else is picked of the example, the Worker answers by itself.
  const example = page.locator("#collector"), pasted = page.locator("#body");
  const given = async (field: typeof example, name: string) => (await field.getAttribute(name)) ?? "";
  log("compared", await compare(origin + "/", await given(example, "data-example"), await given(pasted, "data-example")), "answers of the demo to picked runs");
  for (const name of await collectorNames(page)) {
    await openCollector(page, name);
    const statics = page.locator("#mode-static");
    if (await statics.isEnabled()) {
      await statics.check({ force: true });
      await page.waitForTimeout(300);
      // Every static target of the collector, so a visitor can run any of
      // them and see its series in each tab (Table, Text, OTLP), which all
      // show the one answer of the run.
      const targets = await page.$$eval("#static-target option", (els) => els.map((e) => e.getAttribute("value") ?? ""));
      for (const target of targets) {
        await page.selectOption("#static-target", target, { force: true });
        await run(page, name + ", static target " + target);
        await alone(page, name + ", static target " + target);
        // A collector that keeps its connection offers to use it, off by
        // default, so a visitor can compare the two runs.
        const reuse = page.locator("#reuse-connection");
        if (await reuse.isVisible()) {
          await reuse.check({ force: true });
          await run(page, name + ", static target " + target + " on the persistent connection");
        }
      }
    } else {
      log("no static target for", name);
    }
  }
}

/** The OTLP endpoint tests. */
async function otlpPage(page: Page, origin: string): Promise<void> {
  await page.goto(origin + "/debug/otlp", { waitUntil: "networkidle" });
  const buttons = page.locator(".otlp-test button");
  for (let i = 0; i < (await buttons.count()); i++) {
    const answer = page.waitForResponse((r) => new URL(r.url()).pathname === "/debug/otlp-test", { timeout: 20_000 }).catch(() => undefined);
    await buttons.nth(i).click();
    await answer;
  }
  log("tested the OTLP endpoints");
}

// Nothing the recorder's browser asks for may leave the machine: the
// instances and the fake backends are all on 127.0.0.1, but for the
// allocator's follower on 127.0.0.2. A request to any other host is refused,
// and fails the recording.
const outside: string[] = [];
function isLocal(url: string): boolean {
  const u = new URL(url);
  return u.protocol === "data:" || u.protocol === "about:" || u.hostname === "127.0.0.1" || u.hostname === "127.0.0.2";
}

async function clicks(browser: Browser): Promise<string[]> {
  const opened = new Set<string>();
  for (const instance of INSTANCES.filter((i) => i.id.startsWith("exporter"))) {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    await context.route("**/*", (route) => {
      if (isLocal(route.request().url())) return route.continue();
      outside.push(route.request().url());
      return route.abort("blockedbyclient");
    });
    const page = await context.newPage();
    const settled = recordRequests(page, opened);
    await collectors(page, instance.origin, opened);
    await settled();
    await debugTools(page, instance.origin);
    await settled();
    await otlpPage(page, instance.origin);
    await settled();
    await context.close();
  }
  return [...opened];
}

// --- 3. the pages ---

function decode(s: string): string {
  return s.replace(/&amp;/g, "&").replace(/&#34;|&quot;/g, '"').replace(/&#39;/g, "'").replace(/&lt;/g, "<").replace(/&gt;/g, ">");
}

/** The links of a page that stay on an instance. */
function links(html: string, base: string): string[] {
  const out: string[] = [];
  for (const m of html.matchAll(/\shref="([^"#][^"]*)"/g)) {
    const url = onInstance(decode(m[1] ?? ""), base);
    if (url) out.push(url);
  }
  return out;
}

/** The page a link of the page at base opens, if it stays on an instance. */
function onInstance(href: string, base: string): string | undefined {
  try {
    const u = new URL(href, base);
    // A link by an alias is followed at the instance's own origin.
    const instance = instanceAt(u.origin);
    return instance && instance.origin + u.pathname + u.search;
  } catch {
    // Not a URL.
    return undefined;
  }
}

/**
 * The Collectors pages of the other exporters that an answer of
 * /debug/collector?name=...&elsewhere=1 links its static targets to.
 */
function elsewhere(url: string, answer: string): string[] {
  const at = new URL(url);
  if (at.pathname !== "/debug/collector" || !at.searchParams.has("elsewhere")) return [];
  const { elsewhere: found } = JSON.parse(answer) as { elsewhere?: { targets: { href?: string }[] } };
  return (found?.targets ?? []).flatMap((t) => (t.href && onInstance(t.href, url)) || []);
}

/**
 * The pages that a page's forms open and the demo offers: a discovery
 * rule's explanation of each endpoint of EXPLAIN_ENDPOINTS, which target
 * reads each of READ_METRICS, and the rows with their source labels (?meta=1).
 */
function formPages(html: string, url: string): string[] {
  const out: string[] = [];
  const at = new URL(url);
  const form = /<form class="explain"[^>]*>\s*<input type="hidden" name="(rule|job)" value="([^"]*)">/.exec(html);
  if (form && !at.searchParams.has("endpoint")) {
    const rule = decode(form[2]!);
    const known = EXPLAIN_ENDPOINTS[rule];
    if (!known) throw new Error(`EXPLAIN_ENDPOINTS has no endpoints of the rule ${rule}`);
    for (const endpoint of [...known, EXAMPLE_ENDPOINT]) {
      const u = new URL(url);
      u.searchParams.set("endpoint", endpoint);
      out.push(u.href);
    }
  }
  if (html.includes('<input name="reads"') && !at.searchParams.has("reads")) {
    for (const metric of READ_METRICS) {
      const u = new URL("/", url);
      u.searchParams.set("reads", metric);
      out.push(u.href);
    }
  }
  if (html.includes('id="source-labels"') && !at.searchParams.has("meta")) {
    at.searchParams.set("meta", "1");
    out.push(at.href);
  }
  // An endpoint the observers no longer have would be explained as unknown.
  const endpoint = at.searchParams.get("endpoint");
  if (endpoint !== null && endpoint !== EXAMPLE_ENDPOINT && html.includes("none of the rule&#39;s observers has")) {
    throw new Error(`EXPLAIN_ENDPOINTS has ${endpoint}, which no observer of its rule has: ${url}`);
  }
  return out;
}

/** Follows the links of the four instances, from their first pages. */
async function crawl(extra: string[]): Promise<string[]> {
  const allocators = INSTANCES.filter((i) => i.id.startsWith("allocator"));
  const queue = [...INSTANCES.map((i) => i.origin + "/"), ...allocators.map((i) => i.origin + "/?refresh=30s"), ...extra];
  const seen = new Set<string>();
  const pages: string[] = [];
  while (queue.length > 0 && seen.size < MAX_PAGES) {
    const url = queue.shift()!;
    if (seen.has(url)) {
      continue;
    }
    seen.add(url);
    if (!isLocal(url)) throw new Error("the crawl reached what is not on the loopback: " + url);
    const res = await fetch(url, { redirect: "manual" });
    const body = await res.text();
    if (res.status >= 300 && res.status < 400) {
      continue;
    }
    pages.push(url);
    if (typeOf(res.headers).startsWith("text/html")) {
      queue.push(...links(body, url), ...formPages(body, url));
      if (body.includes('"fragment"')) {
        const f = new URL(url);
        f.searchParams.set("format", "fragment");
        pages.push(f.href);
      }
      // A Target Allocator page with peers asks for its instance's role
      // every round of the checks (?format=role), to load itself again when
      // it changes; the recording answers it as it answered then.
      if (body.includes("data-role=")) {
        const r = new URL(url);
        r.search = "?format=role";
        r.hash = "";
        if (!seen.has(r.href)) {
          seen.add(r.href);
          pages.push(r.href);
        }
      }
    }
  }
  if (queue.length > 0) {
    throw new Error(`stopped at ${MAX_PAGES} pages; ${queue.length} links not followed: raise MAX_PAGES`);
  }
  return pages;
}

async function frames(pages: string[]): Promise<void> {
  const start = Date.now();
  for (let i = 0; i < FRAMES; i++) {
    await sleep(Math.max(0, start + i * FRAME_MS - Date.now()));
    await Promise.all(
      pages.map(async (url) => {
        const at = Date.now();
        if (!isLocal(url)) throw new Error("the crawl reached what is not on the loopback: " + url);
        const res = await fetch(url, { redirect: "manual" });
        await keep("GET", url, "", res.status, typeOf(res.headers), await res.text(), at);
      }),
    );
    log(`frame ${i + 1} of ${FRAMES}`);
  }
}

async function main(): Promise<void> {
  log(`warming up for ${WARMUP_S} s`);
  await sleep(WARMUP_S * 1000);
  const browser = await chromium.launch({ executablePath: CHROME });
  let opened: string[];
  try {
    opened = await clicks(browser);
  } finally {
    await browser.close();
  }
  if (outside.length > 0) {
    throw new Error("the recording asked for what is not on 127.0.0.1: " + outside.join(", "));
  }
  const pages = await crawl(opened);
  log(`${pages.length} pages and fragments`);
  await frames(pages);
  await rm(OUT, { recursive: true, force: true });
  await mkdir(join(OUT, "snap"), { recursive: true });
  for (const [name, data] of files) {
    await writeFile(join(OUT, "snap", name), data);
  }
  const manifest: Manifest = { frameMs: FRAME_MS, recorded: new Date().toISOString(), routes, examples };
  await writeFile(join(OUT, "snap", "manifest.json"), JSON.stringify(manifest));
  await writeFile(join(OUT, ".assetsignore"), "");
  log(`wrote ${Object.keys(routes).length} requests in ${files.size} files to ${OUT}`);
}

await main();
