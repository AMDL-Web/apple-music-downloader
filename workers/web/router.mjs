import { channelHeads, channels, visibleBuilds } from "./public/versions.js";

const types = {
  html: "text/plain; charset=utf-8", // The launcher parses this shell, never navigate to it.
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  png: "image/png",
  wasm: "application/wasm",
};

const locales = ["zh-Hans", "zh-Hant", "ja", "en"];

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
  // Edge cache holds pre-generated pages long-term and is actively purged on
  // publish/revoke/restore/render; browsers always revalidate cleanly.
  "Cache-Control": "public, max-age=0, must-revalidate",
  Vary: "Accept-Language",
  "X-Content-Type-Options": "nosniff",
  "Referrer-Policy": "no-referrer",
  "X-Frame-Options": "DENY",
  "Content-Security-Policy": "default-src 'self'; script-src 'self' 'wasm-unsafe-eval' https://static.cloudflareinsights.com; style-src 'self' 'unsafe-inline'; connect-src 'self' wss: https: http://localhost:* http://127.0.0.1:*; worker-src 'self' blob:; img-src 'self' https: data: blob:; media-src 'self' https: blob:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'none'",
};

export const unavailable = (status = 404) =>
  new Response(null, { status, headers: { "Cache-Control": "no-store" } });

function serializeBuilds(liveBuilds) {
  const visible = visibleBuilds(liveBuilds);
  const heads = channelHeads(visible, channels);
  const headIds = new Set(heads.map(b => b.id));
  const older = visible.filter(b => !headIds.has(b.id));
  return [...heads, ...older].map(({ id, channel, version, commit, date, bytes, files }) => ({
    id, channel, version, commit, date, bytes,
    split: Array.isArray(files) && files.filter(f => f.endsWith(".wasm.br")).length > 1,
  }));
}

export async function serveBuild(request, bucket, cache, ctx, options = {}) {
  const pageCacheTTL = Number.isInteger(options.pageCacheTTL) && options.pageCacheTTL > 0
    ? options.pageCacheTTL
    : 60;
  const url = new URL(request.url);
  if (url.pathname === "/" || url.pathname === "/index.html") {
    const lang = pickLocaleTag(request.headers.get("Accept-Language") || "");
    const safeLang = locales.includes(lang) ? lang : "en";
    const cacheKey = `${url.origin}/_pages/${safeLang}.html`;
    let cached = await cache.match(cacheKey);
    const cacheStatus = cached ? "HIT" : "MISS";
    if (!cached) {
      const asset = await bucket.get(`v1/pages/${safeLang}.html`);
      if (!asset) return unavailable(503);
      // Store without Vary in caches.default so exact-URL Zone Purge matches cleanly.
      const storeHeaders = new Headers({
        "Content-Type": "text/html; charset=utf-8",
        "Cache-Control": `public, max-age=${pageCacheTTL}`,
      });
      if (asset.httpEtag) storeHeaders.set("ETag", asset.httpEtag);
      cached = new Response(asset.body, { headers: storeHeaders });
      ctx.waitUntil(cache.put(cacheKey, cached.clone()));
    }
    const headers = new Headers(pageHeaders);
    const etag = cached.headers.get("ETag");
    if (etag) headers.set("ETag", etag);
    headers.set("X-Demo-Cache", cacheStatus);
    return new Response(request.method === "HEAD" ? null : cached.body, { headers });
  }

  if (url.pathname === "/versions.json") {
    const obj = await bucket.get("v1/index.json");
    if (!obj) return unavailable(503);
    const { schema, builds } = await obj.json();
    if (schema !== 1 || !Array.isArray(builds)) return unavailable(503);
    const live = builds.filter(b => !b.retiredAt);
    return Response.json(serializeBuilds(live), { headers: { "Cache-Control": "no-store" } });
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
