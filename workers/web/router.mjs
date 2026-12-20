import { renderStaticPage, serializeBuilds } from "./page.mjs";
import { locales } from "./public/strings.js";

const types = {
  html: "text/plain; charset=utf-8", // The launcher parses this shell, never navigate to it.
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  png: "image/png",
  wasm: "application/wasm",
};

function pickLocaleTag(raw) {
  if (!raw || typeof raw !== "string") return "en";
  for (const part of raw.split(",")) {
    const tag = part.split(";")[0].trim().toLowerCase();
    if (!tag) continue;
    if (tag.startsWith("zh")) return /hant|tw|hk|mo/.test(tag) ? "zh-Hant" : "zh-Hans";
    if (tag.startsWith("ja")) return "ja";
    if (tag.startsWith("en")) return "en";
  }
  return "en";
}

export const pageHeaders = {
  "Content-Type": "text/html; charset=utf-8",
  // Edge cache holds SSR pages per locale and is invalidated both by active
  // Zone Purge on WASM publish and automatically via X-Template-Rev on Worker
  // redeploy; browsers always revalidate cleanly.
  "Cache-Control": "public, max-age=0, must-revalidate",
  Vary: "Accept-Language",
  "X-Content-Type-Options": "nosniff",
  "Referrer-Policy": "no-referrer",
  "X-Frame-Options": "DENY",
  "Content-Security-Policy": "default-src 'self'; script-src 'self' 'wasm-unsafe-eval' https://static.cloudflareinsights.com; style-src 'self' 'unsafe-inline'; connect-src 'self' wss: https: http://localhost:* http://127.0.0.1:*; worker-src 'self' blob:; img-src 'self' https: data: blob:; media-src 'self' https: blob:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'none'",
};

export const unavailable = (status = 404) =>
  new Response(null, { status, headers: { "Cache-Control": "no-store" } });

async function readLiveIndex(bucket) {
  const obj = await bucket.get("v1/index.json");
  if (!obj) return null;
  const parsed = await obj.json();
  if (parsed?.schema !== 1 || !Array.isArray(parsed.builds)) return null;
  const live = parsed.builds.filter(b => !b.retiredAt);
  const rawEtag = typeof obj.httpEtag === "string" ? obj.httpEtag.replace(/^W\//, "").replace(/^"|"$/g, "") : "";
  return { live, rawEtag };
}

export async function serveBuild(request, bucket, cache, ctx, options = {}) {
  const pageCacheTTL = Number.isInteger(options.pageCacheTTL) && options.pageCacheTTL > 0
    ? options.pageCacheTTL
    : 60;
  const instance = options.instance;
  const templateRev = typeof options.templateRev === "string" ? options.templateRev.trim() : "";
  const url = new URL(request.url);
  if (url.pathname === "/" || url.pathname === "/index.html") {
    const lang = pickLocaleTag(request.headers.get("Accept-Language") || "");
    const localeIndex = Math.max(0, locales.indexOf(lang));
    const safeLang = locales[localeIndex] || "en";
    const cacheKey = `${url.origin}/_pages/${safeLang}.html`;
    let cached = await cache.match(cacheKey);
    if (cached && templateRev && cached.headers.get("X-Template-Rev") !== templateRev) {
      cached = null;
    }
    const cacheStatus = cached ? "HIT" : "MISS";
    if (!cached) {
      const idx = await readLiveIndex(bucket);
      if (!idx) return unavailable(503);
      const html = renderStaticPage(localeIndex, idx.live, instance);
      // Store without Vary in caches.default so exact-URL Zone Purge matches cleanly.
      const storeHeaders = new Headers({
        "Content-Type": "text/html; charset=utf-8",
        "Cache-Control": `public, max-age=${pageCacheTTL}`,
      });
      if (templateRev) storeHeaders.set("X-Template-Rev", templateRev);
      const etagParts = [idx.rawEtag, templateRev, safeLang].filter(Boolean);
      if (etagParts.length) storeHeaders.set("ETag", `"${etagParts.join("-")}"`);
      cached = new Response(html, { headers: storeHeaders });
      ctx.waitUntil(cache.put(cacheKey, cached.clone()));
    }
    const headers = new Headers(pageHeaders);
    const etag = cached.headers.get("ETag");
    if (etag) headers.set("ETag", etag);
    headers.set("X-Demo-Cache", cacheStatus);
    return new Response(request.method === "HEAD" ? null : cached.body, { headers });
  }

  if (url.pathname === "/versions.json") {
    const idx = await readLiveIndex(bucket);
    if (!idx) return unavailable(503);
    return Response.json(serializeBuilds(idx.live, instance?.channels), { headers: { "Cache-Control": "no-store" } });
  }

  const path = /^\/build\/([a-f0-9]{16,64})\/([a-zA-Z0-9_.-]+)$/.exec(url.pathname);
  if (!path) return unavailable();
  const [, id, file] = path;
  const ext = file.split(".").pop();
  if (!Object.hasOwn(types, ext)) return unavailable();
  const stored = ext === "wasm" ? file + ".br" : file;

  // Store the compressed representation as opaque bytes without Vary.
  // Revocation deletes the R2 objects and actively purges these cache keys.
  const key = `${url.origin}/_objects/${id}/${stored}`;
  let response = await cache.match(key);
  const cacheStatus = response ? "HIT" : "MISS";
  if (!response) {
    const asset = await bucket.get(`v1/${id}/${stored}`);
    if (!asset) return unavailable();
    const headers = {
      "Content-Type": "application/octet-stream",
      "X-Content-Type-Options": "nosniff",
      "Cache-Control": "public, max-age=31536000, immutable, no-transform",
      "Cross-Origin-Resource-Policy": "same-origin",
      ETag: asset.httpEtag,
    };
    response = new Response(asset.body, { headers });
    ctx.waitUntil(cache.put(key, response.clone()));
  }
  const headers = new Headers(response.headers);
  headers.set("Content-Type", types[ext]);
  headers.set("X-Demo-Cache", cacheStatus);
  if (ext === "wasm") headers.set("Content-Encoding", "br");
  return new Response(request.method === "HEAD" ? null : response.body, { headers, encodeBody: "manual" });
}
