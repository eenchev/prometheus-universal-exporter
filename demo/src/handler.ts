// The request handling of the demo Worker, without the Cloudflare runtime
// parts (worker.ts gives them as Deps), so the tests run in Node.
//
// The demo has no backend. Its own page (shell.ts) embeds the pages of the
// Target Allocator's leader and follower and the two exporters, under
// /allocator/, /allocator-follower/, /exporter-1/ and /exporter-2/. A request there gets the recorded answer of the same
// request (snapshot.ts), with its times moved to now. A request that was not
// recorded gets an error, and the page shows the demo notice for a refused
// run (frame.ts), but for a run of what a visitor picked in the playground,
// whose answer picked.ts works out.

import { FRAME_CSS, FRAME_CSS_PATH, FRAME_JS, FRAME_JS_PATH, RECORDED_START, REFUSED_HEADER, withFrame } from "./frame";
import { pickedRun } from "./picked";
import { SHELL_CSS, SHELL_CSS_PATH, SHELL_JS, SHELL_JS_PATH, shellHTML } from "./shell";
import { type Manifest, detokenize, frameAt, instanceOf, requestKey, withRefresh } from "./snapshot";

export interface Deps {
  /** Gets a file of the recording by its path, such as /snap/manifest.json. */
  asset(path: string): Promise<Response>;
  /** The time now, in Unix milliseconds. */
  now(): number;
}

export const MANIFEST_PATH = "/snap/manifest.json";
export const MAX_BODY = 64 * 1024;

export const RECORDED =
  RECORDED_START +
  ": it shows recorded answers, and it cannot do this. " +
  "To try it, run the exporter yourself: https://github.com/eenchev/prometheus-universal-exporter#readme";

export const SECURITY_HEADERS: Record<string, string> = {
  "Strict-Transport-Security": "max-age=31536000; includeSubDomains",
  "X-Content-Type-Options": "nosniff",
  "Referrer-Policy": "no-referrer",
  "Cross-Origin-Opener-Policy": "same-origin",
  "Cross-Origin-Resource-Policy": "same-origin",
  "Permissions-Policy": "camera=(), microphone=(), geolocation=(), payment=(), usb=()",
};

// The demo's page: its own script and style sheet, and the frame of the
// instances' pages, which only it may embed.
export const SHELL_CSP =
  "default-src 'none'; script-src 'self'; style-src 'self'; img-src data:; frame-src 'self'; " +
  "base-uri 'none'; form-action 'none'; frame-ancestors 'none'";

// The instances' pages: their own policy (pagekit.Policy), with the frame's
// script and style sheet of the demo's origin, and embedded by the demo's
// page only.
export const PAGE_CSP =
  "default-src 'none'; img-src data:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; " +
  "connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'self'";

// Anything else: no scripts at all.
const STRICT_CSP = "default-src 'none'; frame-ancestors 'none'";

let manifest: Promise<Manifest> | undefined;

/** Forgets the cached manifest (for the tests). */
export function resetManifest(): void {
  manifest = undefined;
}

function loadManifest(deps: Deps): Promise<Manifest> {
  manifest ??= deps.asset(MANIFEST_PATH).then(async (r) => {
    if (!r.ok) {
      throw new Error(`no manifest: ${r.status}`);
    }
    return (await r.json()) as Manifest;
  });
  manifest.catch(() => {
    manifest = undefined;
  });
  return manifest;
}

function json(status: number, error: string): Response {
  return new Response(JSON.stringify({ error }), {
    status,
    headers: { "Content-Type": "application/json; charset=utf-8" },
  });
}

/** refused is the answer to a change or a run the recording has not: the page shows the demo notice. */
function refused(): Response {
  const res = json(403, RECORDED);
  res.headers.set(REFUSED_HEADER, "1");
  return res;
}

function notRecorded(): Response {
  const page =
    '<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">' +
    "<title>Not in the demo</title></head><body class=\"pue-demo-missing\">" +
    "<h1>This page is not in the demo recording</h1>" +
    '<p>The demo shows the pages it recorded. <a href="/" target="_top">Back to the demo</a>, or ' +
    '<a href="https://github.com/eenchev/prometheus-universal-exporter#readme" target="_blank" rel="noopener">run the exporter yourself</a>.</p></body></html>';
  return new Response(withFrame(page), { status: 404, headers: { "Content-Type": "text/html; charset=utf-8" } });
}

function secured(response: Response, csp: string, frame: "DENY" | "SAMEORIGIN", store: boolean): Response {
  const out = new Response(response.body, response);
  out.headers.set("Content-Security-Policy", csp);
  out.headers.set("X-Frame-Options", frame);
  for (const [k, v] of Object.entries(SECURITY_HEADERS)) {
    out.headers.set(k, v);
  }
  out.headers.delete("Set-Cookie");
  out.headers.set("Cache-Control", store ? "no-store" : "public, max-age=300");
  return out;
}

async function readBody(request: Request): Promise<string | null> {
  if (request.method === "GET" || request.method === "HEAD") {
    return "";
  }
  if (!(Number(request.headers.get("Content-Length") ?? "0") <= MAX_BODY)) {
    return null;
  }
  const body = await request.arrayBuffer();
  return body.byteLength > MAX_BODY ? null : new TextDecoder().decode(body);
}

/**
 * navigation tells a page that a visitor opens from a request that a page's
 * script sends: a page not recorded gets a page that says so, and a
 * script's request the refusal, for which the page shows the demo notice.
 */
function navigation(request: Request): boolean {
  const dest = request.headers.get("Sec-Fetch-Dest");
  if (dest !== null) {
    return dest === "document" || dest === "iframe";
  }
  return (request.headers.get("Accept") ?? "").includes("text/html");
}

/** The recorded answer of the playground's example, of the exporter at url. */
async function exampleRun(m: Manifest, url: URL, deps: Deps): Promise<string | null> {
  const key = m.examples?.[instanceOf(url.pathname)?.instance.id ?? ""];
  const file = key === undefined ? undefined : m.routes[key]?.files[0];
  if (file === undefined) return null;
  const res = await deps.asset("/snap/" + file);
  return res.ok ? detokenize(await res.text(), deps.now(), url.origin) : null;
}

/** The recorded answer of a request to an instance. */
async function recorded(request: Request, url: URL, deps: Deps): Promise<Response> {
  const body = await readBody(request);
  if (body === null) {
    return json(413, "The body is too large for the demo.");
  }
  const method = request.method === "HEAD" ? "GET" : request.method;
  const m = await loadManifest(deps);
  const route = m.routes[await requestKey(method, url, body)];
  const file = route && frameAt(route.files, deps.now(), m.frameMs);
  if (route === undefined || file === undefined) {
    const picked = method === "POST" && /^\/exporter-\d\/debug\/run$/.test(url.pathname) ? pickedRun(body, await exampleRun(m, url, deps)) : null;
    if (picked !== null) {
      return new Response(picked.body, { status: picked.status, headers: { "Content-Type": "application/json; charset=utf-8" } });
    }
    return method === "GET" && navigation(request) ? notRecorded() : refused();
  }
  const res = await deps.asset("/snap/" + file);
  if (!res.ok) {
    return notRecorded();
  }
  let text = detokenize(await res.text(), deps.now(), url.origin);
  const html = route.type.startsWith("text/html");
  if (html) {
    text = withFrame(withRefresh(text, url));
  }
  return new Response(request.method === "HEAD" ? null : text, {
    status: route.status,
    headers: { "Content-Type": route.type },
  });
}

function text(body: string, type: string): Response {
  return new Response(body, { headers: { "Content-Type": type + "; charset=utf-8" } });
}

/** Handles one request of a visitor. */
export async function handle(request: Request, deps: Deps): Promise<Response> {
  const url = new URL(request.url);
  if (!["GET", "HEAD", "POST", "PUT", "DELETE"].includes(request.method)) {
    return secured(json(405, "This method is not allowed in the demo."), STRICT_CSP, "DENY", true);
  }
  const files: Record<string, [string, string]> = {
    [SHELL_CSS_PATH]: [SHELL_CSS, "text/css"],
    [SHELL_JS_PATH]: [SHELL_JS, "text/javascript"],
    [FRAME_CSS_PATH]: [FRAME_CSS, "text/css"],
    [FRAME_JS_PATH]: [FRAME_JS, "text/javascript"],
  };
  const file = files[url.pathname];
  if (file) {
    return secured(text(...file), STRICT_CSP, "DENY", false);
  }
  const at = instanceOf(url.pathname);
  if (at) {
    if (at.rest === "/" && !url.pathname.endsWith("/")) {
      // The pages' links are relative to the instance's folder.
      return secured(Response.redirect(url.origin + url.pathname + "/" + url.search, 308), STRICT_CSP, "DENY", true);
    }
    const res = await recorded(request, url, deps).catch(() => json(503, "The demo recording cannot be read now."));
    return secured(res, PAGE_CSP, "SAMEORIGIN", true);
  }
  if (request.method !== "GET" && request.method !== "HEAD") {
    return secured(json(405, "This method is not allowed in the demo."), STRICT_CSP, "DENY", true);
  }
  if (url.pathname === "/" || url.pathname === "/index.html") {
    return secured(text(request.method === "HEAD" ? "" : shellHTML(), "text/html"), SHELL_CSP, "DENY", true);
  }
  if (url.pathname === "/robots.txt") {
    return secured(text("User-agent: *\nAllow: /$\nDisallow: /\n", "text/plain"), STRICT_CSP, "DENY", false);
  }
  return secured(notRecorded(), PAGE_CSP, "DENY", true);
}
