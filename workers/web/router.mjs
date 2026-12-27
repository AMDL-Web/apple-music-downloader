import { renderStaticPage, serializeBuilds } from "./page.mjs";
import { locales } from "./public/strings.js";
import { classifyBuildFileKind, recordHttpTelemetry } from "./telemetry.mjs";

const types = {
  html: "text/plain; charset=utf-8", // The launcher parses this shell, never navigate to it.
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  png: "image/png",
  wasm: "application/wasm",
};

const UPSTREAM_INDEX_TTL = 60;
const DESKTOP_MANIFEST_CACHE_TTL = 60;
const BUILD_ID_RE = /^[a-f0-9]{16,64}$/;
const VALID_CHANNELS = new Set(["stable", "rc", "main"]);
const DESKTOP_MANIFEST_RE = /^\/updates\/desktop\/main\/update-(darwin-arm64|linux-amd64)\.json$/;
const DESKTOP_ARCHIVE_RE = /^\/updates\/desktop\/builds\/([a-f0-9]{40})\/(amdl-desktop-(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)-(?:rc\.(?:0|[1-9]\d*)\.)?main\.(?:0|[1-9]\d*)\.g([a-f0-9]{8})-(darwin-arm64|linux-amd64)\.tar\.gz)$/;
const DESKTOP_INDEX_KEY = "desktop/main/index.json";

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

function fnv1aHex(text) {
  let h = 0x811c9dc5;
  for (let i = 0; i < text.length; i++) {
    h ^= text.charCodeAt(i);
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h.toString(16).padStart(8, "0");
}

function normalizeUpstreamBuilds(list) {
  if (!Array.isArray(list)) return null;
  const live = [];
  for (const b of list) {
    if (!b || typeof b !== "object") continue;
    if (typeof b.id !== "string" || !BUILD_ID_RE.test(b.id)) continue;
    if (!VALID_CHANNELS.has(b.channel)) continue;
    if (typeof b.version !== "string" || !b.version) continue;
    if (typeof b.commit !== "string" || !/^[a-f0-9]{7,40}$/i.test(b.commit)) continue;
    if (typeof b.date !== "string" || !Number.isFinite(Date.parse(b.date))) continue;
    if (!Number.isSafeInteger(b.bytes) || b.bytes <= 0) continue;
    live.push({
      id: b.id,
      channel: b.channel,
      version: b.version,
      commit: b.commit,
      date: b.date,
      bytes: b.bytes,
      split: Boolean(b.split),
    });
  }
  return live;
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

const releases = "https://github.com/AMDL-Web/apple-music-downloader/releases";
const desktopPackages = new Map();
for (const [cpu, arch] of [["x64", "amd64"], ["arm64", "arm64"]]) {
  desktopPackages.set(`win-${cpu}`, v => `amdl-desktop-setup-${v}-${arch}.exe`);
  desktopPackages.set(`win-${cpu}-portable`, v => `amdl-desktop-${v}-windows-${arch}.tar.gz`);
  desktopPackages.set(cpu === "x64" ? "mac-intel" : "mac-arm64", v => `amdl-desktop-${v}-${arch}.dmg`);
  desktopPackages.set(`deb-${cpu}`, v => `amdl-desktop_${v}_${arch}.deb`);
  desktopPackages.set(`linux-${cpu}`, v => `amdl-desktop-${v}-linux-${arch}.tar.gz`);
}

// The asset names include the version, so GitHub's latest/download/<name>
// cannot address them. Read only the tag redirect and let GitHub serve the file.
async function desktopDownload(slug, fetchFn) {
  const filename = desktopPackages.get(slug);
  if (!filename) return unavailable();
  const latest = `${releases}/latest`;
  const redirect = location => new Response(null, {
    status: 302, headers: { Location: location, "Cache-Control": "no-store" },
  });
  try {
    const response = await fetchFn(latest, {
      method: "HEAD", redirect: "manual", signal: AbortSignal.timeout(5000),
    });
    const prefix = `${releases}/tag/v`;
    const location = response.headers.get("Location") || "";
    const version = location.startsWith(prefix) && location.slice(prefix.length);
    if (response.status === 302 && version && /^\d+\.\d+\.\d+$/.test(version)) {
      return redirect(`${releases}/download/v${version}/${filename(version)}`);
    }
    console.warn("Unexpected GitHub latest release redirect", response.status);
  } catch (error) {
    console.warn("Could not resolve the latest desktop release", error.message);
  }
  return redirect(latest);
}

async function readLiveIndex(bucket, { upstreamOrigin = "", fetchFn = fetch, cache, requestOrigin = "", ctx } = {}) {
  if (bucket) {
    const obj = await bucket.get("v1/index.json");
    if (!obj) return null;
    const parsed = await obj.json();
    if (parsed?.schema !== 1 || !Array.isArray(parsed.builds)) return null;
    const live = parsed.builds.filter(b => !b.retiredAt);
    const rawEtag = typeof obj.httpEtag === "string" ? obj.httpEtag.replace(/^W\//, "").replace(/^"|"$/g, "") : "";
    return { live, rawEtag };
  }
  if (!upstreamOrigin) return null;

  const base = upstreamOrigin.replace(/\/+$/, "");
  const cacheKey = cache && requestOrigin ? `${requestOrigin}/_upstream/versions.json` : "";
  let cachedText = "";
  if (cacheKey) {
    const hit = await cache.match(cacheKey);
    if (hit) cachedText = await hit.text();
  }
  if (!cachedText) {
    const res = await fetchFn(`${base}/versions.json`, {
      headers: { Accept: "application/json" },
    });
    if (!res.ok) return null;
    cachedText = await res.text();
    if (cacheKey) {
      const store = new Response(cachedText, {
        headers: {
          "Content-Type": "application/json; charset=utf-8",
          "Cache-Control": `public, max-age=${UPSTREAM_INDEX_TTL}`,
        },
      });
      if (ctx?.waitUntil) ctx.waitUntil(cache.put(cacheKey, store));
      else await cache.put(cacheKey, store);
    }
  }
  let parsed;
  try {
    parsed = JSON.parse(cachedText);
  } catch {
    return null;
  }
  const live = normalizeUpstreamBuilds(parsed);
  if (!live) return null;
  return { live, rawEtag: `up-${fnv1aHex(cachedText)}` };
}

async function putEdgeCache(cache, ctx, key, response) {
  if (!cache) return;
  const op = cache.put(key, response);
  if (ctx?.waitUntil) ctx.waitUntil(op);
  else await op;
}

async function serveDesktopUpdate(request, url, bucket, cache, ctx, { desktopManifestCacheTTL, telemetryEnv, startedAt }) {
  if (request.method !== "GET" && request.method !== "HEAD") return unavailable(405);

  const manifestMatch = DESKTOP_MANIFEST_RE.exec(url.pathname);
  if (manifestMatch) {
    const target = manifestMatch[1];
    const cacheKey = `${url.origin}/_desktop/main/update-${target}.json`;
    let cached = cache ? await cache.match(cacheKey) : null;
    const cacheStatus = cached ? "HIT" : "MISS";
    let byteLen = 0;

    if (!cached) {
      if (!bucket) {
        recordHttpTelemetry(telemetryEnv, request, {
          eventType: "desktop_manifest",
          detail: target,
          cacheStatus,
          status: 503,
          durationMs: Date.now() - startedAt,
        });
        return unavailable(503);
      }
      const obj = await bucket.get(DESKTOP_INDEX_KEY);
      if (!obj) {
        recordHttpTelemetry(telemetryEnv, request, {
          eventType: "desktop_manifest",
          detail: target,
          cacheStatus,
          status: 404,
          durationMs: Date.now() - startedAt,
        });
        return unavailable(404);
      }
      let parsed;
      try {
        parsed = typeof obj.json === "function"
          ? await obj.json()
          : JSON.parse(await new Response(obj.body).text());
      } catch {
        recordHttpTelemetry(telemetryEnv, request, {
          eventType: "desktop_manifest",
          detail: target,
          cacheStatus,
          status: 502,
          durationMs: Date.now() - startedAt,
        });
        return unavailable(502);
      }
      const manifest = parsed?.schema === 1 && parsed?.current?.manifests?.[target];
      if (!manifest || typeof manifest !== "object" || Array.isArray(manifest)
        || typeof manifest.version !== "string" || typeof manifest.url !== "string") {
        recordHttpTelemetry(telemetryEnv, request, {
          eventType: "desktop_manifest",
          detail: target,
          cacheStatus,
          status: 404,
          durationMs: Date.now() - startedAt,
        });
        return unavailable(404);
      }
      const bodyText = JSON.stringify(manifest);
      byteLen = new TextEncoder().encode(bodyText).byteLength;
      const rawEtag = typeof obj.httpEtag === "string"
        ? obj.httpEtag.replace(/^W\//, "").replace(/^"|"$/g, "")
        : "";
      const etag = `"${rawEtag || fnv1aHex(bodyText)}-${target}"`;
      const storeHeaders = new Headers({
        "Content-Type": "application/json; charset=utf-8",
        "Cache-Control": `public, max-age=${desktopManifestCacheTTL}`,
        "X-Content-Type-Options": "nosniff",
        "Content-Length": String(byteLen),
        "X-Demo-Bytes": String(byteLen),
        ETag: etag,
      });
      cached = new Response(bodyText, { headers: storeHeaders });
      await putEdgeCache(cache, ctx, cacheKey, cached.clone());
    } else {
      byteLen = Number(cached.headers.get("X-Demo-Bytes") || cached.headers.get("Content-Length") || 0) || 0;
    }

    const headers = new Headers(cached.headers);
    headers.delete("X-Demo-Bytes");
    headers.set("Content-Type", "application/json; charset=utf-8");
    headers.set("Cache-Control", "public, max-age=0, must-revalidate");
    headers.set("X-Content-Type-Options", "nosniff");
    headers.set("X-Demo-Cache", cacheStatus);
    if (byteLen > 0) headers.set("Content-Length", String(byteLen));
    recordHttpTelemetry(telemetryEnv, request, {
      eventType: "desktop_manifest",
      detail: target,
      cacheStatus,
      status: 200,
      durationMs: Date.now() - startedAt,
      bytes: request.method === "HEAD" ? 0 : byteLen,
    });
    return new Response(request.method === "HEAD" ? null : cached.body, { status: 200, headers });
  }

  const archiveMatch = DESKTOP_ARCHIVE_RE.exec(url.pathname);
  if (!archiveMatch) return unavailable();
  const [, sha, name, shortSha, target] = archiveMatch;
  if (shortSha !== sha.slice(0, 8)) return unavailable();

  const r2Key = `desktop/builds/${sha}/${name}`;
  const cacheKey = `${url.origin}/_desktop/builds/${sha}/${name}`;
  const cached = cache ? await cache.match(cacheKey) : null;
  if (cached) {
    const byteLen = Number(cached.headers.get("X-Demo-Bytes") || cached.headers.get("Content-Length") || 0) || 0;
    const headers = new Headers(cached.headers);
    headers.delete("X-Demo-Bytes");
    headers.set("X-Demo-Cache", "HIT");
    recordHttpTelemetry(telemetryEnv, request, {
      eventType: "desktop_archive",
      detail: target,
      cacheStatus: "HIT",
      buildId: sha,
      status: 200,
      durationMs: Date.now() - startedAt,
      bytes: request.method === "HEAD" ? 0 : byteLen,
    });
    return new Response(request.method === "HEAD" ? null : cached.body, { status: 200, headers });
  }

  if (!bucket) {
    recordHttpTelemetry(telemetryEnv, request, {
      eventType: "desktop_archive",
      detail: target,
      cacheStatus: "MISS",
      buildId: sha,
      status: 503,
      durationMs: Date.now() - startedAt,
    });
    return unavailable(503);
  }

  if (request.method === "HEAD") {
    const asset = typeof bucket.head === "function" ? await bucket.head(r2Key) : await bucket.get(r2Key);
    if (!asset) {
      recordHttpTelemetry(telemetryEnv, request, {
        eventType: "desktop_archive",
        detail: target,
        cacheStatus: "MISS",
        buildId: sha,
        status: 404,
        durationMs: Date.now() - startedAt,
      });
      return unavailable(404);
    }
    if (asset.body && typeof asset.body.cancel === "function") {
      asset.body.cancel().catch(() => {});
    }
    const headers = new Headers({
      "Content-Type": "application/gzip",
      "X-Content-Type-Options": "nosniff",
      "Cache-Control": "public, max-age=31536000, immutable, no-transform",
      "X-Demo-Cache": "MISS",
    });
    if (asset.httpEtag) headers.set("ETag", asset.httpEtag);
    if (Number.isSafeInteger(asset.size) && asset.size >= 0) {
      headers.set("Content-Length", String(asset.size));
    }
    recordHttpTelemetry(telemetryEnv, request, {
      eventType: "desktop_archive",
      detail: target,
      cacheStatus: "MISS",
      buildId: sha,
      status: 200,
      durationMs: Date.now() - startedAt,
      bytes: 0,
    });
    return new Response(null, { status: 200, headers });
  }

  const asset = await bucket.get(r2Key);
  if (!asset) {
    recordHttpTelemetry(telemetryEnv, request, {
      eventType: "desktop_archive",
      detail: target,
      cacheStatus: "MISS",
      buildId: sha,
      status: 404,
      durationMs: Date.now() - startedAt,
    });
    return unavailable(404);
  }
  const byteLen = Number(asset.size) || 0;
  const storeHeaders = new Headers({
    "Content-Type": "application/gzip",
    "X-Content-Type-Options": "nosniff",
    "Cache-Control": "public, max-age=31536000, immutable, no-transform",
  });
  if (asset.httpEtag) storeHeaders.set("ETag", asset.httpEtag);
  if (Number.isSafeInteger(asset.size) && asset.size >= 0) {
    storeHeaders.set("Content-Length", String(asset.size));
  }
  if (byteLen > 0) storeHeaders.set("X-Demo-Bytes", String(byteLen));

  const stored = new Response(asset.body, { status: 200, headers: storeHeaders });
  if (cache) {
    await putEdgeCache(cache, ctx, cacheKey, stored.clone());
  }
  const clientHeaders = new Headers(storeHeaders);
  clientHeaders.delete("X-Demo-Bytes");
  clientHeaders.set("X-Demo-Cache", "MISS");
  recordHttpTelemetry(telemetryEnv, request, {
    eventType: "desktop_archive",
    detail: target,
    cacheStatus: "MISS",
    buildId: sha,
    status: 200,
    durationMs: Date.now() - startedAt,
    bytes: byteLen,
  });
  return new Response(stored.body, { status: 200, headers: clientHeaders });
}

export async function serveBuild(request, bucket, cache, ctx, options = {}) {
  const pageCacheTTL = Number.isInteger(options.pageCacheTTL) && options.pageCacheTTL > 0
    ? options.pageCacheTTL
    : 60;
  const desktopManifestCacheTTL = Number.isInteger(options.desktopManifestCacheTTL) && options.desktopManifestCacheTTL > 0
    ? options.desktopManifestCacheTTL
    : DESKTOP_MANIFEST_CACHE_TTL;
  const instance = options.instance;
  const templateRev = typeof options.templateRev === "string" ? options.templateRev.trim() : "";
  const upstreamOrigin = typeof options.upstreamOrigin === "string"
    ? options.upstreamOrigin.trim().replace(/\/+$/, "")
    : (typeof instance?.upstreamOrigin === "string" ? instance.upstreamOrigin.trim().replace(/\/+$/, "") : "");
  const fetchFn = options.fetchFn || fetch;
  const telemetryEnv = options.env || null;
  const startedAt = Date.now();
  const url = new URL(request.url);

  if (url.pathname.startsWith("/dl/")) {
    if (url.origin !== "https://amdl.dev" || instance?.mode !== "demo") return unavailable();
    return desktopDownload(url.pathname.slice(4), fetchFn);
  }

  if (url.pathname.startsWith("/updates/desktop/")) {
    if (url.origin !== "https://amdl.dev" || instance?.mode !== "demo") return unavailable();
    return serveDesktopUpdate(request, url, bucket, cache, ctx, { desktopManifestCacheTTL, telemetryEnv, startedAt });
  }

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
    let byteLen = 0;
    if (!cached) {
      const idx = await readLiveIndex(bucket, { upstreamOrigin, fetchFn, cache, requestOrigin: url.origin, ctx });
      if (!idx) {
        recordHttpTelemetry(telemetryEnv, request, {
          eventType: "page",
          detail: safeLang,
          cacheStatus,
          status: 503,
          durationMs: Date.now() - startedAt,
        });
        return unavailable(503);
      }
      const html = renderStaticPage(localeIndex, idx.live, instance, { requestOrigin: url.origin });
      byteLen = new TextEncoder().encode(html).byteLength;
      // Store without Vary in caches.default so exact-URL Zone Purge matches cleanly.
      const storeHeaders = new Headers({
        "Content-Type": "text/html; charset=utf-8",
        "Cache-Control": `public, max-age=${pageCacheTTL}`,
        "X-Demo-Bytes": String(byteLen),
      });
      if (templateRev) storeHeaders.set("X-Template-Rev", templateRev);
      const etagParts = [idx.rawEtag, templateRev, safeLang].filter(Boolean);
      if (etagParts.length) storeHeaders.set("ETag", `"${etagParts.join("-")}"`);
      cached = new Response(html, { headers: storeHeaders });
      ctx.waitUntil(cache.put(cacheKey, cached.clone()));
    } else {
      byteLen = Number(cached.headers.get("X-Demo-Bytes") || cached.headers.get("Content-Length") || 0) || 0;
    }
    const headers = new Headers(pageHeaders);
    const etag = cached.headers.get("ETag");
    if (etag) headers.set("ETag", etag);
    headers.set("X-Demo-Cache", cacheStatus);
    recordHttpTelemetry(telemetryEnv, request, {
      eventType: "page",
      detail: safeLang,
      cacheStatus,
      status: 200,
      durationMs: Date.now() - startedAt,
      bytes: request.method === "HEAD" ? 0 : byteLen,
    });
    return new Response(request.method === "HEAD" ? null : cached.body, { headers });
  }

  if (url.pathname === "/versions.json") {
    const idx = await readLiveIndex(bucket, { upstreamOrigin, fetchFn, cache, requestOrigin: url.origin, ctx });
    if (!idx) {
      recordHttpTelemetry(telemetryEnv, request, {
        eventType: "versions",
        detail: Array.isArray(instance?.channels) ? instance.channels.join(",") : "",
        cacheStatus: "NONE",
        status: 503,
        durationMs: Date.now() - startedAt,
      });
      return unavailable(503);
    }
    const body = JSON.stringify(serializeBuilds(idx.live, instance?.channels));
    recordHttpTelemetry(telemetryEnv, request, {
      eventType: "versions",
      detail: Array.isArray(instance?.channels) ? instance.channels.join(",") : "",
      cacheStatus: "NONE",
      status: 200,
      durationMs: Date.now() - startedAt,
      bytes: request.method === "HEAD" ? 0 : body.length,
    });
    return new Response(request.method === "HEAD" ? null : body, {
      headers: {
        "Content-Type": "application/json; charset=utf-8",
        "Cache-Control": "no-store",
      },
    });
  }

  const path = /^\/build\/([a-f0-9]{16,64})\/([a-zA-Z0-9_.-]+)$/.exec(url.pathname);
  if (!path) return unavailable();
  const [, id, file] = path;
  if (file.includes("..") || file.startsWith(".")) return unavailable();
  const isRawWasmBr = file.endsWith(".wasm.br");
  const ext = isRawWasmBr ? "wasm.br" : file.split(".").pop();
  if (!isRawWasmBr && !Object.hasOwn(types, ext)) return unavailable();
  const stored = ext === "wasm" ? file + ".br" : file;
  const fileKind = classifyBuildFileKind(file);
  const eventType = ext === "wasm" || isRawWasmBr ? "wasm" : "build_asset";

  // Store the compressed representation as opaque bytes without Vary.
  // Revocation deletes the R2 objects and actively purges these cache keys.
  const key = `${url.origin}/_objects/${id}/${stored}`;
  let response = await cache.match(key);
  const cacheStatus = response ? "HIT" : "MISS";
  let assetBytes = 0;
  if (!response) {
    if (bucket) {
      const asset = await bucket.get(`v1/${id}/${stored}`);
      if (!asset) {
        recordHttpTelemetry(telemetryEnv, request, {
          eventType,
          detail: fileKind,
          cacheStatus,
          buildId: id,
          status: 404,
          durationMs: Date.now() - startedAt,
        });
        return unavailable();
      }
      assetBytes = Number(asset.size) || 0;
      const headers = {
        "Content-Type": "application/octet-stream",
        "X-Content-Type-Options": "nosniff",
        "Cache-Control": "public, max-age=31536000, immutable, no-transform",
        "Cross-Origin-Resource-Policy": "same-origin",
        ETag: asset.httpEtag,
      };
      if (assetBytes > 0) headers["X-Demo-Bytes"] = String(assetBytes);
      if (ext === "wasm" || isRawWasmBr) headers["X-Stored-Encoding"] = "br";
      response = new Response(asset.body, { headers });
      ctx.waitUntil(cache.put(key, response.clone()));
    } else if (upstreamOrigin) {
      let storedEncoding = (ext === "wasm" || isRawWasmBr) ? "br" : "";
      let upstreamRes = await fetchFn(`${upstreamOrigin}/build/${id}/${stored}`);
      if (ext === "wasm" && upstreamRes.status === 404) {
        // Fallback for older upstream deployments that only serve /build/<id>/<file>.wasm.
        upstreamRes = await fetchFn(`${upstreamOrigin}/build/${id}/${file}`);
        storedEncoding = "identity";
      }
      if (!upstreamRes.ok) {
        const errStatus = upstreamRes.status === 404 ? 404 : 502;
        recordHttpTelemetry(telemetryEnv, request, {
          eventType,
          detail: fileKind,
          cacheStatus,
          buildId: id,
          status: errStatus,
          durationMs: Date.now() - startedAt,
        });
        return unavailable(errStatus);
      }
      assetBytes = Number(upstreamRes.headers.get("Content-Length") || 0) || 0;
      const headers = {
        "Content-Type": "application/octet-stream",
        "X-Content-Type-Options": "nosniff",
        "Cache-Control": "public, max-age=31536000, immutable, no-transform",
        "Cross-Origin-Resource-Policy": "same-origin",
      };
      const upstreamEtag = upstreamRes.headers.get("ETag");
      if (upstreamEtag) headers.ETag = upstreamEtag;
      if (assetBytes > 0) headers["X-Demo-Bytes"] = String(assetBytes);
      if (storedEncoding) headers["X-Stored-Encoding"] = storedEncoding;
      response = new Response(upstreamRes.body, { headers });
      ctx.waitUntil(cache.put(key, response.clone()));
    } else {
      recordHttpTelemetry(telemetryEnv, request, {
        eventType,
        detail: fileKind,
        cacheStatus,
        buildId: id,
        status: 503,
        durationMs: Date.now() - startedAt,
      });
      return unavailable(503);
    }
  } else {
    assetBytes = Number(response.headers.get("X-Demo-Bytes") || response.headers.get("Content-Length") || 0) || 0;
  }
  const headers = new Headers(response.headers);
  const storedEncoding = headers.get("X-Stored-Encoding") || (ext === "wasm" ? "br" : "");
  headers.delete("X-Stored-Encoding");
  headers.delete("X-Demo-Bytes");
  headers.set("Content-Type", isRawWasmBr ? "application/octet-stream" : types[ext]);
  headers.set("X-Demo-Cache", cacheStatus);
  recordHttpTelemetry(telemetryEnv, request, {
    eventType,
    detail: fileKind,
    cacheStatus,
    buildId: id,
    status: 200,
    durationMs: Date.now() - startedAt,
    bytes: request.method === "HEAD" ? 0 : assetBytes,
  });
  const useManualBrotli = ext === "wasm" && storedEncoding === "br";
  if (useManualBrotli) {
    headers.set("Content-Encoding", "br");
    return new Response(request.method === "HEAD" ? null : response.body, { headers, encodeBody: "manual" });
  }
  return new Response(request.method === "HEAD" ? null : response.body, { headers });
}
