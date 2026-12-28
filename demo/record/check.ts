// Checks a recording (docs/DEMO.md): serves OUT with the Worker's handler on
// 127.0.0.1:8788, opens the demo's page in a headless browser on the first
// page of each instance and on every recorded page, and fails when a page
// asks for something the recording does not have, shows the demo notice
// without a click, or logs a script error. It then clicks Probe and Debug of
// each collector and Run of each static target, on a persistent connection
// too where the page offers it, on both exporters, none of which the demo may
// refuse, checks that every link of every recorded page is recorded, uses the
// forms that open a page (Explain, Identify metric source, Search all, Show source labels) and Edit a
// copy, which must only show the notice, picks values of an answer at a
// desktop's and a phone's size, switches instances in the demo's own
// page, extends the status pages' long tables and chooses each chained
// collector, on the page that has them, at both sizes, and opens
// each page that refreshes itself with ?refresh=30s, which must refresh from the recording. With SHOTS set to a
// folder, it also takes screenshots of the demo at a desktop's and a phone's
// size.

import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { join } from "node:path";
import { chromium, type Locator } from "playwright";
import { handle } from "../src/handler";
import { EXAMPLE_ENDPOINT, EXPLAIN_ENDPOINTS, PICKED_COLLECTORS, READ_METRICS, READ_NOTE, READ_TYPES } from "../src/frame";
import { INSTANCES, type Manifest, requestKey } from "../src/snapshot";
import { chooseFormat, formats, metricsOf, tickAll } from "./tick";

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
 * Uses the Collectors page of each exporter as a visitor does: Probe and
 * Debug of each collector, then Run of each of its static targets, and the
 * links to the static targets that the other exporter scrapes. Each must
 * have a recorded answer.
 */
async function runs(base: string): Promise<number> {
  const browser = await chromium.launch({ executablePath: CHROME });
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const problems: string[] = [];
  const elsewhere = new Set<string>();
  let targets = 0;
  let reused = 0;
  let types = 0;
  for (const { id } of INSTANCES.filter((i) => i.id.startsWith("exporter"))) {
    const page = await context.newPage();
    page.on("pageerror", (e) => problems.push(`${id}: script error ${e.message}`));
    /** Clicks a button and waits for the answer of what it asks. */
    const click = async (button: string, path: string, what: string) => {
      const answer = page.waitForResponse((r) => new URL(r.url()).pathname === `/${id}${path}`, { timeout: 10_000 }).catch(() => undefined);
      await page.locator(button).click();
      const r = await answer;
      if (!r) problems.push(`${id}: ${what}: no answer`);
      else if (r.headers()["x-demo-refused"]) problems.push(`${id}: ${what}: not in the recording`);
    };
    await page.goto(`${base}/${id}/collectors`, { waitUntil: "networkidle" });
    const names = await page.$$eval("#list a[data-collector]", (els) => els.map((e) => e.getAttribute("data-collector") ?? "").filter((v) => v !== ""));
    /** Debug of each metric type alone, where the page offers it. */
    const alone = async (what: string) => {
      const only = page.locator("#only");
      if (!(await only.isVisible())) return;
      for (const type of READ_TYPES) {
        await only.fill(type);
        await click("#run", "/debug/run", `${what}, ${type} alone`);
        types++;
      }
      await only.fill("");
    };
    if (names.length === 0) problems.push(`${id}: no collectors`);
    for (const name of names) {
      const read = page.waitForResponse((r) => new URL(r.url()).pathname === `/${id}/debug/collector`, { timeout: 10_000 }).catch(() => undefined);
      await page.locator(`#list a[data-collector="${name}"]`).click();
      if ((await read)?.status() !== 200) problems.push(`${id}: ${name}: its configuration is not in the recording`);
      await page.waitForTimeout(300);
      // The page keeps the input chosen for the last collector.
      await page.locator('input[name="mode"][value="fetch"]').check({ force: true });
      await click("#probe", "/probe", `Probe of ${name}`);
      await click("#run", "/debug/run", `Debug of ${name}`);
      await alone(`Debug of ${name}`);
      for (const href of await page.$$eval("#static-elsewhere a", (els) => els.map((e) => e.getAttribute("href") ?? ""))) elsewhere.add(href);
      if (!(await page.locator("#mode-static").isEnabled())) continue;
      await page.locator("#mode-static").check({ force: true });
      for (const target of await page.$$eval("#static-target option", (els) => els.map((e) => e.getAttribute("value") ?? ""))) {
        await page.selectOption("#static-target", target, { force: true });
        await click("#run", "/debug/run", `static target ${target} of ${name}`);
        await alone(`static target ${target} of ${name}`);
        targets++;
        const reuse = page.locator("#reuse-connection");
        if (!(await reuse.isVisible())) continue;
        const says = page.locator("#result-connection");
        const own = await says.textContent();
        await reuse.check({ force: true });
        await click("#run", "/debug/run", `static target ${target} of ${name} on the persistent connection`);
        const kept = await says.textContent();
        if (!own || !kept || own === kept) problems.push(`${id}: ${name}: static target ${target}: the runs without and with the persistent connection say ${JSON.stringify(own)} and ${JSON.stringify(kept)}`);
        reused++;
      }
    }
    await page.close();
  }
  await browser.close();
  if (targets === 0) problems.push("no static target to run");
  if (types === 0) problems.push("no metric type to debug alone");
  if (reused === 0) problems.push("no static target to run on a persistent connection");
  for (const href of elsewhere) {
    const r = await fetch(new URL(href, base), { headers: { Accept: "text/html" } });
    if (r.status !== 200) problems.push(`the link to another exporter's static target ${href}: ${r.status}`);
  }
  for (const p of problems) console.log(p);
  console.log(`${targets} static targets, ${reused} also on a persistent connection, ${types} runs of one metric type, and ${elsewhere.size} links to them checked, ${problems.length} problems`);
  return problems.length;
}

/** Every link of every recorded page, in each of its frames, that stays on the demo must be recorded. */
async function recordedLinks(): Promise<number> {
  const m = JSON.parse(await readFile(join(OUT, "snap", "manifest.json"), "utf8")) as Manifest;
  const problems = new Set<string>();
  let count = 0;
  for (const [key, route] of Object.entries(m.routes)) {
    if (!route.type.startsWith("text/html")) continue;
    for (const file of new Set(route.files)) {
      const html = (await readFile(join(OUT, "snap", file), "utf8")).split("@@O@@").join("http://demo");
      for (const [, href] of html.matchAll(/\shref="([^"#][^"]*)"/g)) {
        const url = new URL(href!.replace(/&#34;|&quot;/g, '"').replace(/&#39;/g, "'").replace(/&#43;/g, "+").replace(/&amp;/g, "&"), "http://demo" + key.slice(4));
        if (url.host !== "demo") continue;
        count++;
        if (!m.routes[await requestKey("GET", url, "")]) problems.add(`${key} links to ${url.pathname}${url.search}, which is not recorded`);
      }
    }
  }
  if (count === 0) problems.add("no links in the recording");
  for (const p of problems) console.log(p);
  console.log(`${count} links checked, ${problems.size} problems`);
  return problems.size;
}

/**
 * Uses Edit a copy, which must only show the notice, and the forms of the
 * allocator's pages that open a page: each Explain the demo suggests shows
 * its explanation, and what is not recorded, an unknown endpoint and Search
 * all, shows the notice on the page as it is.
 */
async function forms(base: string): Promise<number> {
  const browser = await chromium.launch({ executablePath: CHROME });
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  const problems: string[] = [];
  let count = 0;
  const page = await context.newPage();
  page.on("pageerror", (e) => problems.push(`${page.url()}: script error ${e.message}`));
  const noticed = async (what: string, path: string) => {
    count++;
    const shown = await page.locator(".pue-demo-notice:not([hidden])").waitFor({ timeout: 5000 }).then(() => true, () => false);
    if (!shown) problems.push(`${what}: no demo notice`);
    if (page.url() !== base + path) problems.push(`${what}: left the page for ${page.url()}`);
  };
  const open = async (path: string) => {
    await page.goto(base + path, { waitUntil: "networkidle" });
  };
  // A list is the page's own drawing of a select, whose options open below.
  const options = page.locator('.listbox:not([hidden]) [role="option"]');
  // A scroll closes it, so the list is brought in sight first.
  const unfold = async (list: Locator) => {
    await list.scrollIntoViewIfNeeded();
    await page.waitForTimeout(100);
    await list.click();
  };
  const choose = async (list: Locator, value: string) => {
    await unfold(list);
    await options.filter({ hasText: value }).click({ timeout: 5000 });
  };
  const chosen = async (list: Locator) => (await list.locator(".select-sizer > :not(.hide)").textContent({ timeout: 5000 }))?.trim();
  /** Whether a list is in sight, offers all that known has, and starts with the first. */
  const offers = async (what: string, list: Locator, known: string[]) => {
    if (!(await list.isVisible())) throw new Error(`${what}: no list`);
    await unfold(list);
    const offered = (await options.allTextContents()).map((text) => text.replace("✓", ""));
    await page.keyboard.press("Escape");
    if (offered.join() !== known.join()) problems.push(`${what} offers ${offered.join(", ")}, not ${known.join(", ")}`);
    if ((await chosen(list)) !== known[0]) problems.push(`${what} does not start with ${known[0]}`);
  };
  for (const [rule, endpoints] of Object.entries(EXPLAIN_ENDPOINTS)) {
    const path = `/allocator/?rule=${rule}`;
    const list = page.locator("form.explain button.select");
    const submit = page.locator('form.explain button[type="submit"]');
    const known = [...endpoints, EXAMPLE_ENDPOINT];
    await open(path);
    await offers(`${path}: Explain`, list, known);
    for (const endpoint of known) {
      await open(path);
      await choose(list, endpoint);
      await page.evaluate(() => { (globalThis as { stayed?: boolean }).stayed = true; });
      await submit.click();
      count++;
      const shown = await page.locator("#explanation").waitFor({ timeout: 5000 }).then(() => true, () => false);
      if (!shown) problems.push(`Explain of ${endpoint} by ${rule}: no explanation`);
      else if (!(await page.evaluate(() => (globalThis as { stayed?: boolean }).stayed))) problems.push(`Explain of ${endpoint} by ${rule}: the page was loaded again`);
    }
  }
  {
    const path = "/allocator/?reads=";
    const list = page.locator("form.reads button.select");
    const submit = page.locator('form.reads button[type="submit"]');
    await open(path);
    await offers("Identify metric source", list, [...READ_METRICS, READ_NOTE]);
    // A refresh of an answer makes the form anew, and keeps what was chosen.
    await open(path + encodeURIComponent(READ_METRICS[0]!));
    await choose(list, READ_METRICS[2]!);
    await page.locator("#refresh-now").click();
    await page.waitForTimeout(1000);
    if ((await chosen(list)) !== READ_METRICS[2]) problems.push("Identify metric source loses the metric chosen at a refresh");
    for (const metric of READ_METRICS) {
      await open(path);
      await choose(list, metric);
      await page.evaluate(() => { (globalThis as { stayed?: boolean }).stayed = true; });
      await submit.click();
      count++;
      const shown = await page.locator("#readers").waitFor({ timeout: 5000 }).then(() => true, () => false);
      if (!shown) problems.push(`Identify the source of ${metric}: no answer`);
      else if (!(await page.title()).includes(metric)) problems.push(`Identify the source of ${metric}: the answer is of another`);
      else if (!(await page.evaluate(() => (globalThis as { stayed?: boolean }).stayed))) problems.push(`Identify the source of ${metric}: the page was loaded again`);
      else if ((await page.locator("#reads-targets, #reads-may").count()) === 0) problems.push(`Identify the source of ${metric}: no target`);
    }
  }
  for (const { id } of INSTANCES.filter((i) => i.id.startsWith("exporter"))) {
    const path = `/${id}/collectors?collector=shop_json`;
    await open(path);
    await page.locator("#edit-copy").click();
    await noticed(`Edit a copy on ${id}`, path);
    if ((await page.locator("#configured").inputValue()) !== "shop_json") problems.push(`Edit a copy on ${id}: opened the copy`);
  }
  const job = "/allocator/?job=nodes";
  await open(job);
  await page.locator("#target-filter").fill("8191");
  await page.locator('#filter button[type="submit"]').click();
  await noticed("Search all", job);
  await open(job);
  const labelled = page.waitForResponse((r) => r.url().includes("meta=1"), { timeout: 5000 }).catch(() => undefined);
  await page.locator("#source-labels").check();
  count++;
  if ((await labelled)?.status() !== 200) problems.push("Show source labels: not in the recording");
  await browser.close();
  for (const p of problems) console.log(p);
  console.log(`${count} uses of forms checked, ${problems.length} problems`);
  return problems.length;
}

/**
 * Builds metrics by clicking, at a desktop's and a phone's size: from the
 * playground's example and from the answers of
 * PICKED_COLLECTORS and the example in each format, on one exporter at
 * each size. The run with any one value picked, and with all of them,
 * must be recorded and have the metric. A second metric is added too, whose run is not recorded:
 * that shows the notice.
 */
async function picking(base: string): Promise<number> {
  const browser = await chromium.launch({ executablePath: CHROME });
  const problems: string[] = [];
  let count = 0;
  for (const [width, height] of [[1440, 900], [390, 844]] as const) {
    const phone = width < 800;
    const context = await browser.newContext({ viewport: { width, height }, isMobile: phone, hasTouch: phone });
    const page = await context.newPage();
    page.on("pageerror", (e) => problems.push(`picking at ${width} pixels: script error ${e.message}`));
    const frame = page.frameLocator("iframe");
    const values = frame.locator("#pick-tree .jv-pick");
    const runs = async (what: string, recorded: boolean) => {
      count++;
      const answer = page.waitForResponse((r) => new URL(r.url()).pathname.endsWith("/debug/run"), { timeout: 10_000 }).catch(() => undefined);
      await frame.locator("#run").click();
      const r = await answer;
      if (!r) return problems.push(`${what} at ${width} pixels: no answer`);
      if (Boolean(r.headers()["x-demo-refused"]) === recorded) problems.push(`${what} at ${width} pixels: ${recorded ? "not in the recording" : "answered"}`);
      return recorded ? await r.text() : "";
    };
    // others is whether the runs that were not recorded are answered too.
    const each = async (what: string, others: boolean) => {
      await values.first().waitFor({ timeout: 5000 }).catch(() => undefined);
      const metrics = await metricsOf(frame, values);
      if (metrics.length === 0) problems.push(`${what} at ${width} pixels: no values to pick`);
      await frame.locator("#pick-several").check();
      await tickAll(values);
      await frame.locator("#pick-list-add").click();
      await runs(`${what} with every value`, true);
      await frame.locator("#pick-undo").click();
      await frame.locator("#pick-several").uncheck();
      for (const [i, { value }] of metrics.entries()) {
        await value.click();
        const name = await frame.locator("#pick-name").inputValue();
        await frame.locator("#pick-add").click();
        const text = await runs(`${what} with ${name}`, true);
        if (typeof text === "string" && !text.includes(name)) problems.push(`${what} at ${width} pixels: the run has no ${name}`);
        if (i < metrics.length - 1) await frame.locator("#pick-undo").click();
      }
      await values.first().click();
      await frame.locator("#pick-add").click();
      await runs(`${what} with two metrics`, others);
      if (others) {
        // One entry alone, without a label, renamed and of the other type.
        await values.last().click();
        await frame.locator("#pick-levels label").last().click();
        for (const box of await frame.locator("#pick-labels input:checked").all()) await box.uncheck();
        // The page has a list of its own in the select's place.
        await frame.locator("#pick-type").evaluate((e) => {
          Object.assign(e, { value: "counter" }).dispatchEvent(new Event("change", { bubbles: true }));
        });
        await frame.locator("#pick-name").fill("renamed_total");
        await frame.locator("#pick-add").click();
        const text = await runs(`${what} with one entry, renamed`, true);
        if (typeof text === "string" && !text.includes("\\nrenamed_total 17\\n")) problems.push(`${what} at ${width} pixels: the run has no renamed_total 17`);
        if (!((await frame.locator("#series").textContent()) ?? "").includes("renamed_total")) problems.push(`${what} at ${width} pixels: the page shows no renamed_total`);
      } else if (!(await frame.locator(".pue-demo-notice:not([hidden])").waitFor({ timeout: 5000 }).then(() => true, () => false))) problems.push(`${what} with two metrics at ${width} pixels: no demo notice`);
    };
    await page.goto(base + "/#/exporter-1/collectors?playground=1", { waitUntil: "networkidle" });
    await each("the playground's example", true);
    // One exporter at each size: every run takes most of a second.
    for (const { id } of INSTANCES.filter((i) => i.id === (phone ? "exporter-2" : "exporter-1"))) {
      for (const name of PICKED_COLLECTORS) {
        await page.goto("about:blank");
        await page.goto(`${base}/#/${id}/collectors?collector=${name}`, { waitUntil: "networkidle" });
        await runs(`Debug of ${name} on ${id}`, true);
        await frame.locator("#pick-answer").click();
        await each(`a copy of ${name} on ${id}`, false);
      }
      const playground = async () => {
        await page.goto("about:blank");
        await page.goto(`${base}/#/${id}/collectors?playground=1`, { waitUntil: "networkidle" });
        await frame.locator('input[name="body-view"][value="pick"]').check({ force: true });
      };
      await playground();
      for (const format of (await formats(frame)).filter((one) => one !== "json")) {
        await playground();
        await chooseFormat(frame, format);
        if (format === "prometheus") await runs(`the example in ${format} on ${id}`, true);
        else await each(`the example in ${format} on ${id}`, false);
      }
    }
    await context.close();
  }
  await browser.close();
  for (const p of problems) console.log(p);
  console.log(`${count} runs of picked values checked, ${problems.length} problems`);
  return problems.length;
}

/**
 * Uses the controls of the exporters' pages at a desktop's and a
 * phone's size: the button under the status page's static targets shows 15 more of them at
 * each press until all show, and the dropdown of the chained collectors shows
 * the one chosen, whose last trip is recorded.
 */
async function controls(base: string): Promise<number> {
  const list = await pages();
  const chained = async (id: string): Promise<string | undefined> => {
    for (const path of list.filter((p) => p.startsWith(`/${id}/`))) {
      if ((await (await fetch(base + path)).text()).includes('<select id="chained-collector"')) return path;
    }
    return undefined;
  };
  const browser = await chromium.launch({ executablePath: CHROME });
  const problems: string[] = [];
  let count = 0;
  for (const [width, height] of [[1440, 900], [390, 844]] as const) {
    const phone = width < 800;
    const context = await browser.newContext({ viewport: { width, height }, isMobile: phone, hasTouch: phone });
    for (const { id } of INSTANCES.filter((i) => i.id.startsWith("exporter"))) {
      const at = `${id}'s status page at ${width} pixels`;
      const page = await context.newPage();
      page.on("pageerror", (e) => problems.push(`${at}: script error ${e.message}`));
      await page.goto(`${base}/#/${id}/static-targets/status`, { waitUntil: "networkidle" });
      const frame = page.frameLocator("iframe");
      const rows = frame.locator("#static-targets-table > tbody > tr"), shown = frame.locator("#static-targets-table > tbody > tr:visible");
      const more = frame.locator("#static-targets .more-rows button"), total = await rows.count();
      if (total <= 15) problems.push(`${at}: ${total} static targets, too few for the button`);
      for (let want = 15; ; want += 15) {
        count++;
        const now = await shown.count();
        if (now !== Math.min(want, total)) problems.push(`${at}: ${now} of ${total} rows show, not ${Math.min(want, total)}`);
        if (want >= total) break;
        await more.click({ timeout: 5000 });
      }
      if (await more.isVisible()) problems.push(`${at}: the button stays with every row shown`);
      // The dropdown is wherever the exporter has its chained collectors.
      const found = await chained(id);
      if (!found) {
        problems.push(`${id}: no recorded page has the dropdown of the chained collectors`);
        await page.close();
        continue;
      }
      await page.goto("about:blank");
      await page.goto(`${base}/#${found}`, { waitUntil: "networkidle" });
      const chains = await frame.locator("#chained-collector option").evaluateAll((all) => all.map((o) => o.getAttribute("value")));
      if (chains.length < 2) problems.push(`${at}: ${chains.length} chained collectors to choose from`);
      for (const [i, chain] of chains.entries()) {
        count++;
        await frame.locator(".chain-pick button").click({ timeout: 5000 });
        await frame.locator(".chain-pick [role=option]").nth(i).click({ timeout: 5000 });
        const visible = await frame.locator("section.chain:visible").evaluateAll((all) => all.map((e) => e.id));
        if (visible.join() !== `chain-${chain}`) problems.push(`${at}: ${chain} chosen shows ${visible.join(", ") || "nothing"}`);
      }
      if (await frame.locator(".pue-demo-notice:not([hidden])").count()) problems.push(`${at}: the demo notice shows`);
      if (SHOTS) {
        await frame.locator("#chains").evaluate((e) => e.scrollIntoView({ block: "center" }));
        await page.screenshot({ path: join(SHOTS, `chains-${id}-${width}.png`) });
      }
      await page.close();
    }
    await context.close();
  }
  await browser.close();
  for (const p of problems) console.log(p);
  console.log(`${count} uses of the tables' button and the dropdown checked, ${problems.length} problems`);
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

/**
 * Uses the demo's own page, on a phone: the address follows the collector
 * opened, a tab returns to it, and the tab of the instance shown leaves a
 * text page and then goes to the instance's first page. An address that is
 * no valid escape still opens a page. The title names the collector opened,
 * and the palette's Documentation opens a tab of its own.
 */
async function navigation(base: string): Promise<number> {
  const browser = await chromium.launch({ executablePath: CHROME });
  const context = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const problems: string[] = [];
  const page = await context.newPage();
  page.on("pageerror", (e) => problems.push(`the demo's page: script error ${e.message}`));
  const at = async (what: string, path: string) => {
    const want = base + path;
    const now = () => [page.frame("instance")?.url(), base + new URL(page.url()).hash.slice(1)];
    for (let i = 0; i < 50 && now().some((url) => url !== want); i++) await page.waitForTimeout(100);
    if (now().some((url) => url !== want)) problems.push(`${what}: the frame and the address have ${now().join(" and ")}, not ${want}`);
  };
  const tab = (id: string) => page.locator(`.pue-tab[data-instance="${id}"]`).tap();
  const opened = "/exporter-1/collectors?collector=shop_json";
  await page.goto(base + "/#/exporter-1/collectors", { waitUntil: "networkidle" });
  await page.frameLocator("iframe").locator('#list a[data-collector="shop_json"]').tap();
  await at("a collector opened", opened);
  if (!(await page.title()).startsWith("shop_json · ")) problems.push(`a collector opened: the title is ${await page.title()}`);
  // A page's palette follows a link as a click on it would: one that leaves
  // the demo opens a tab of its own, as the frame may show nothing else.
  await page.keyboard.press("Control+k");
  await page.keyboard.type("documentation");
  const [left] = await Promise.all([context.waitForEvent("page", { timeout: 10_000 }).catch(() => null), page.keyboard.press("Enter")]);
  if (!left) problems.push("the palette's Documentation opened no tab");
  await left?.close();
  await tab("exporter-2");
  await at("the tab of another instance", "/exporter-2/");
  await tab("exporter-1");
  await at("back to the first instance", opened);
  await page.goto("about:blank");
  await page.goto(base + "/#/exporter-1/endpoints", { waitUntil: "networkidle" });
  await page.frameLocator("iframe").locator('main a[href*="self-metrics"]').first().tap();
  await at("a text page", "/exporter-1/self-metrics");
  await tab("exporter-1");
  await at("the tab, on a text page", "/exporter-1/endpoints");
  await tab("exporter-1");
  await at("the tab, on a page of its instance", "/exporter-1/");
  await page.goto("about:blank");
  await page.goto(base + "/#%zz", { waitUntil: "networkidle" });
  await at("an address that is no valid escape", "/allocator/?refresh=30s");
  await browser.close();
  for (const p of problems) console.log(p);
  console.log(`the demo's own page checked, ${problems.length} problems`);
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
    failed += await recordedLinks();
    failed += await runs(base);
    failed += await forms(base);
    failed += await picking(base);
    failed += await navigation(base);
    failed += await controls(base);
    failed += await autoRefresh(base);
    if (SHOTS) await shots(base);
  } finally {
    stop();
  }
  process.exit(failed > 0 ? 1 : 0);
}
