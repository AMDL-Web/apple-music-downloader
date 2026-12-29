import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { loadInstanceConfig } from "./config.mjs";
import { serveBuild } from "./router.mjs";

const SHA_MAIN = "4da745a4c1b2d3e4f5a6b7c8d9e0f1a2b3c4d5e6";
const SHA_RC_MAIN = "560fe9bf3f716754e86d02e66f9d1f2c15f402c6";

function makeMemoryCache() {
  const store = new Map();
  return {
    store,
    async match(key) {
      const k = typeof key === "string" ? key : key.url;
      const hit = store.get(k);
      return hit ? hit.clone() : undefined;
    },
    async put(key, res) {
      const k = typeof key === "string" ? key : key.url;
      store.set(k, res.clone());
    },
  };
}

function makeCtx() {
  const pending = [];
  return {
    waitUntil(p) {
      pending.push(Promise.resolve(p));
    },
    async flush() {
      await Promise.all(pending);
    },
  };
}

function sampleDesktopIndex() {
  return {
    schema: 1,
    current: {
      version: "2.8.2-main.763.g4da745a4",
      tag: "v2.8.2-main.763.g4da745a4",
      sha: SHA_MAIN,
      kind: "main",
      commitDate: "2026-12-27T10:00:00Z",
      publishedAt: "2026-12-27T10:05:00Z",
      manifests: {
        "darwin-arm64": {
          version: "2.8.2-main.763.g4da745a4",
          date: "2026-12-27T10:00:00Z",
          url: `https://amdl.dev/updates/desktop/builds/${SHA_MAIN}/amdl-desktop-2.8.2-main.763.g4da745a4-darwin-arm64.tar.gz`,
          size: 1234,
          signature: Buffer.alloc(64, 1).toString("base64"),
          signature2: Buffer.alloc(64, 2).toString("base64"),
          notes: "- `4da745a4` feat: unified desktop main channel",
        },
        "linux-amd64": {
          version: "2.8.2-main.763.g4da745a4",
          date: "2026-12-27T10:00:00Z",
          url: `https://amdl.dev/updates/desktop/builds/${SHA_MAIN}/amdl-desktop-2.8.2-main.763.g4da745a4-linux-amd64.tar.gz`,
          size: 5678,
          signature: Buffer.alloc(64, 3).toString("base64"),
          signature2: Buffer.alloc(64, 4).toString("base64"),
          notes: "- `4da745a4` feat: unified desktop main channel",
        },
      },
    },
    builds: [],
  };
}

test("desktop manifest route serves GET and HEAD for both targets with edge caching and short TTL", async () => {
  const index = sampleDesktopIndex();
  const raw = JSON.stringify(index);
  let gets = 0;
  const bucket = {
    async get(key) {
      assert.equal(key, "desktop/main/index.json");
      gets++;
      return {
        body: new TextEncoder().encode(raw),
        size: raw.length,
        httpEtag: '"desk-idx-1"',
        async json() {
          return index;
        },
      };
    },
  };
  const cache = makeMemoryCache();
  const ctx = makeCtx();
  const demo = loadInstanceConfig({ profile: "demo" });

  // GET darwin-arm64: MISS -> populates edge cache with 60s TTL (or custom desktopManifestCacheTTL).
  const res1 = await serveBuild(
    new Request("https://amdl.dev/updates/desktop/main/update-darwin-arm64.json"),
    bucket, cache, ctx, { instance: demo, desktopManifestCacheTTL: 45 },
  );
  await ctx.flush();
  assert.equal(res1.status, 200);
  assert.equal(res1.headers.get("Content-Type"), "application/json; charset=utf-8");
  assert.equal(res1.headers.get("Cache-Control"), "public, max-age=0, must-revalidate");
  assert.equal(res1.headers.get("X-Content-Type-Options"), "nosniff");
  assert.equal(res1.headers.get("X-Demo-Cache"), "MISS");
  assert.equal(res1.headers.get("ETag"), '"desk-idx-1-darwin-arm64"');
  const body1 = await res1.text();
  assert.equal(Number(res1.headers.get("Content-Length")), Buffer.byteLength(body1));
  assert.deepEqual(JSON.parse(body1), index.current.manifests["darwin-arm64"]);

  const cachedEntry = cache.store.get("https://amdl.dev/_desktop/main/update-darwin-arm64.json");
  assert.ok(cachedEntry, "manifest must be stored under internal edge cache key");
  assert.equal(cachedEntry.headers.get("Cache-Control"), "public, max-age=45");

  // Second GET with arbitrary query string hits cache with 0 extra R2 reads.
  const res2 = await serveBuild(
    new Request("https://amdl.dev/updates/desktop/main/update-darwin-arm64.json?t=123"),
    bucket, cache, ctx, { instance: demo, desktopManifestCacheTTL: 45 },
  );
  assert.equal(res2.status, 200);
  assert.equal(res2.headers.get("X-Demo-Cache"), "HIT");
  assert.deepEqual(await res2.json(), index.current.manifests["darwin-arm64"]);
  assert.equal(gets, 1);

  // HEAD on linux-amd64: MISS -> returns empty body with accurate Content-Length & ETag, and caches full body.
  const headRes = await serveBuild(
    new Request("https://amdl.dev/updates/desktop/main/update-linux-amd64.json", { method: "HEAD" }),
    bucket, cache, ctx, { instance: demo },
  );
  await ctx.flush();
  assert.equal(headRes.status, 200);
  assert.equal(headRes.body, null);
  assert.equal(headRes.headers.get("X-Demo-Cache"), "MISS");
  assert.equal(headRes.headers.get("ETag"), '"desk-idx-1-linux-amd64"');
  const expectedLinuxBody = JSON.stringify(index.current.manifests["linux-amd64"]);
  assert.equal(Number(headRes.headers.get("Content-Length")), Buffer.byteLength(expectedLinuxBody));
  assert.equal(
    cache.store.get("https://amdl.dev/_desktop/main/update-linux-amd64.json").headers.get("Cache-Control"),
    "public, max-age=60",
  );

  // Subsequent GET linux-amd64 hits cache and still returns full JSON body (not empty from HEAD!).
  const linuxGet = await serveBuild(
    new Request("https://amdl.dev/updates/desktop/main/update-linux-amd64.json"),
    bucket, cache, ctx, { instance: demo },
  );
  assert.equal(linuxGet.status, 200);
  assert.equal(linuxGet.headers.get("X-Demo-Cache"), "HIT");
  assert.deepEqual(await linuxGet.json(), index.current.manifests["linux-amd64"]);
  assert.equal(gets, 2);
});

test("desktop archive route supports GET/HEAD, immutable caching, bucket.head optimization, and never poisons cache on HEAD", async () => {
  const name = `amdl-desktop-2.8.2-rc.1.main.766.g560fe9bf-darwin-arm64.tar.gz`;
  const r2Key = `desktop/builds/${SHA_RC_MAIN}/${name}`;
  const url = `https://amdl.dev/updates/desktop/builds/${SHA_RC_MAIN}/${name}`;
  const payload = new Uint8Array([0x1f, 0x8b, 0x08, 0x00, 1, 2, 3, 4]);
  let headCalls = 0;
  let getCalls = 0;
  const bucket = {
    async head(key) {
      assert.equal(key, r2Key);
      headCalls++;
      return { size: payload.byteLength, httpEtag: '"arc-etag-1"' };
    },
    async get(key) {
      assert.equal(key, r2Key);
      getCalls++;
      return { body: payload, size: payload.byteLength, httpEtag: '"arc-etag-1"' };
    },
  };
  const cache = makeMemoryCache();
  const ctx = makeCtx();
  const demo = loadInstanceConfig({ profile: "demo" });

  // HEAD on cold cache uses bucket.head() and does NOT write an empty body into cache.
  const headMiss = await serveBuild(new Request(url, { method: "HEAD" }), bucket, cache, ctx, { instance: demo });
  await ctx.flush();
  assert.equal(headMiss.status, 200);
  assert.equal(headMiss.body, null);
  assert.equal(headMiss.headers.get("Content-Type"), "application/gzip");
  assert.equal(headMiss.headers.get("Content-Length"), String(payload.byteLength));
  assert.equal(headMiss.headers.get("ETag"), '"arc-etag-1"');
  assert.equal(headMiss.headers.get("Cache-Control"), "public, max-age=31536000, immutable, no-transform");
  assert.equal(headCalls, 1);
  assert.equal(getCalls, 0);
  assert.equal(cache.store.size, 0);

  // GET fills cache; subsequent GET and HEAD hit cache with 0 additional R2 calls.
  const getMiss = await serveBuild(new Request(url), bucket, cache, ctx, { instance: demo });
  await ctx.flush();
  assert.equal(getMiss.status, 200);
  assert.equal(getMiss.headers.get("X-Demo-Cache"), "MISS");
  assert.deepEqual(new Uint8Array(await getMiss.arrayBuffer()), payload);
  assert.equal(getCalls, 1);

  const getHit = await serveBuild(new Request(url + "?retry=1"), bucket, cache, ctx, { instance: demo });
  assert.equal(getHit.status, 200);
  assert.equal(getHit.headers.get("X-Demo-Cache"), "HIT");
  assert.deepEqual(new Uint8Array(await getHit.arrayBuffer()), payload);

  const headHit = await serveBuild(new Request(url, { method: "HEAD" }), bucket, cache, ctx, { instance: demo });
  assert.equal(headHit.status, 200);
  assert.equal(headHit.body, null);
  assert.equal(headHit.headers.get("X-Demo-Cache"), "HIT");
  assert.equal(headHit.headers.get("Content-Length"), String(payload.byteLength));
  assert.equal(headCalls, 1);
  assert.equal(getCalls, 1);

  // Fallback HEAD when bucket does not implement .head(): cancels stream and returns empty body.
  let canceled = false;
  const getOnlyBucket = {
    async get() {
      return {
        body: { async cancel() { canceled = true; } },
        size: payload.byteLength,
        httpEtag: '"arc-etag-fallback"',
      };
    },
  };
  const headFallback = await serveBuild(new Request(url, { method: "HEAD" }), getOnlyBucket, null, null, { instance: demo });
  assert.equal(headFallback.status, 200);
  assert.equal(headFallback.body, null);
  assert.equal(headFallback.headers.get("Content-Length"), String(payload.byteLength));
  assert.equal(canceled, true);
});

test("desktop routes strictly enforce official host/mode, target allowlist, SHA consistency, and HTTP methods", async () => {
  let bucketTouched = 0;
  const bucket = {
    async get() { bucketTouched++; return null; },
    async head() { bucketTouched++; return null; },
  };
  const demo = loadInstanceConfig({ profile: "demo" });
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });

  // Method enforcement on official host.
  for (const method of ["POST", "PUT", "DELETE", "PATCH"]) {
    const res = await serveBuild(
      new Request("https://amdl.dev/updates/desktop/main/update-darwin-arm64.json", { method }),
      bucket, null, null, { instance: demo },
    );
    assert.equal(res.status, 405, method);
  }

  // Host, mode, and path allowlist rejections must never touch R2.
  const rejected = [
    ["https://amdl.dev/updates/desktop/main/update-darwin-arm64.json", selfHosted],
    ["https://amdl.dev/updates/desktop/main/update-darwin-arm64.json", undefined],
    ["https://demo.amdl.dev/updates/desktop/main/update-darwin-arm64.json", demo],
    ["https://amdl.dev/updates/desktop/main/update-windows-amd64.json", demo],
    ["https://amdl.dev/updates/desktop/main/update-darwin-amd64.json", demo],
    ["https://amdl.dev/updates/desktop/main/update-linux-arm64.json", demo],
    ["https://amdl.dev/updates/desktop/main/index.json", demo],
    ["https://amdl.dev/updates/desktop/", demo],
    [`https://amdl.dev/updates/desktop/builds/${SHA_MAIN}/index.json`, demo],
    [`https://amdl.dev/updates/desktop/builds/${SHA_MAIN}/amdl-desktop-2.8.2-main.763.g00000000-darwin-arm64.tar.gz`, demo],
    [`https://amdl.dev/updates/desktop/builds/${SHA_MAIN}/amdl-desktop-2.8.2-main.763.g4da745a4-windows-amd64.tar.gz`, demo],
    [`https://amdl.dev/updates/desktop/builds/${SHA_MAIN}/amdl-desktop-2.8.2-main.763.g4da745a4-arm64.dmg`, demo],
    [`https://amdl.dev/updates/desktop/builds/${SHA_MAIN.slice(0, 8)}/amdl-desktop-2.8.2-main.763.g4da745a4-darwin-arm64.tar.gz`, demo],
    [`https://amdl.dev/updates/desktop/builds/${SHA_MAIN}/../main/index.json`, demo],
  ];
  for (const [uri, instance] of rejected) {
    const res = await serveBuild(new Request(uri), bucket, null, null, { instance });
    assert.equal(res.status, 404, `${uri} (${instance?.mode})`);
  }
  assert.equal(bucketTouched, 0);

  // Missing bucket -> 503; missing R2 object -> 404; corrupt index -> 502.
  assert.equal(
    (await serveBuild(new Request("https://amdl.dev/updates/desktop/main/update-darwin-arm64.json"), null, null, null, { instance: demo })).status,
    503,
  );
  assert.equal(
    (await serveBuild(
      new Request(`https://amdl.dev/updates/desktop/builds/${SHA_MAIN}/amdl-desktop-2.8.2-main.763.g4da745a4-darwin-arm64.tar.gz`),
      null, null, null, { instance: demo },
    )).status,
    503,
  );
  assert.equal(
    (await serveBuild(new Request("https://amdl.dev/updates/desktop/main/update-darwin-arm64.json"), bucket, null, null, { instance: demo })).status,
    404,
  );
  const corruptBucket = {
    async get() {
      return { body: new TextEncoder().encode("not json"), async json() { throw new SyntaxError("bad"); } };
    },
  };
  assert.equal(
    (await serveBuild(new Request("https://amdl.dev/updates/desktop/main/update-darwin-arm64.json"), corruptBucket, null, null, { instance: demo })).status,
    502,
  );
});

test("cloudflare.config.ts attaches amdl.dev/updates/desktop/* only to the official demo worker", () => {
  const cfgSrc = readFileSync(new URL("./cloudflare.config.ts", import.meta.url), "utf8");
  assert.match(cfgSrc, /amdl\.dev\/dl\/\*/);
  assert.match(cfgSrc, /amdl\.dev\/updates\/desktop\/\*/);
  const officialBlock = cfgSrc.match(/official\s*\?\s*\{[\s\S]*?\}\s*:\s*\{\}/);
  assert.ok(officialBlock, "official trigger block must be guarded by official flag");
  assert.match(officialBlock[0], /amdl\.dev\/updates\/desktop\/\*/);
});

test("desktop channels route serves GET/HEAD with edge caching and If-None-Match 304", async () => {
  const payload = {
    schema: 1,
    generatedAt: "2026-12-29T12:00:00Z",
    repo: "AMDL-Web/apple-music-downloader",
    targets: {
      "darwin-arm64": {
        stable: { version: "2.8.1", tag: "v2.8.1", revision: 762, linear: true, manifestURL: "https://github.com/AMDL-Web/apple-music-downloader/releases/download/v2.8.1/update-darwin-arm64.json" },
        rc: { version: "2.8.1-rc.2", tag: "v2.8.1-rc.2", revision: 790, linear: true, manifestURL: "https://github.com/AMDL-Web/apple-music-downloader/releases/download/v2.8.1-rc.2/update-darwin-arm64.json" },
        main: { version: "2.8.2-main.763.g4da745a4", tag: "v2.8.2-main.763.g4da745a4", revision: 763, linear: true, manifestURL: "https://amdl.dev/updates/desktop/main/update-darwin-arm64.json" },
      },
    },
    revisions: { "2.8.1": { commit: SHA_MAIN, revision: 762, linear: true } },
  };
  const raw = JSON.stringify(payload);
  let gets = 0;
  const bucket = {
    async get(key) {
      assert.equal(key, "desktop/channels.json");
      gets++;
      return {
        body: new TextEncoder().encode(raw),
        size: raw.length,
        httpEtag: '"chan-1"',
        async json() { return payload; },
      };
    },
  };
  const cache = makeMemoryCache();
  const ctx = makeCtx();
  const demo = loadInstanceConfig({ profile: "demo" });
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });

  // Host & mode guard.
  assert.equal(
    (await serveBuild(new Request("https://demo.amdl.dev/updates/desktop/channels.json"), bucket, cache, ctx, { instance: demo })).status,
    404,
  );
  assert.equal(
    (await serveBuild(new Request("https://amdl.dev/updates/desktop/channels.json"), bucket, cache, ctx, { instance: selfHosted })).status,
    404,
  );
  assert.equal(gets, 0);

  // First GET: MISS -> caches with ETag.
  const res1 = await serveBuild(
    new Request("https://amdl.dev/updates/desktop/channels.json"),
    bucket, cache, ctx, { instance: demo },
  );
  await ctx.flush();
  assert.equal(res1.status, 200);
  assert.equal(res1.headers.get("X-Demo-Cache"), "MISS");
  assert.equal(res1.headers.get("ETag"), '"chan-1-channels"');
  assert.equal(res1.headers.get("Cache-Control"), "public, max-age=0, must-revalidate");
  assert.deepEqual(await res1.json(), payload);
  assert.equal(gets, 1);

  // Conditional GET with matching If-None-Match -> 304 Not Modified from edge cache.
  const res304 = await serveBuild(
    new Request("https://amdl.dev/updates/desktop/channels.json", {
      headers: { "If-None-Match": 'W/"chan-1-channels"' },
    }),
    bucket, cache, ctx, { instance: demo },
  );
  assert.equal(res304.status, 304);
  assert.equal(res304.body, null);
  assert.equal(res304.headers.get("X-Demo-Cache"), "HIT");
  assert.equal(res304.headers.get("ETag"), '"chan-1-channels"');
  assert.equal(gets, 1);

  // HEAD request works from cache.
  const headRes = await serveBuild(
    new Request("https://amdl.dev/updates/desktop/channels.json", { method: "HEAD" }),
    bucket, cache, ctx, { instance: demo },
  );
  assert.equal(headRes.status, 200);
  assert.equal(headRes.body, null);
  assert.equal(Number(headRes.headers.get("Content-Length")), Buffer.byteLength(raw));

  // Corrupt payload -> 502.
  const badBucket = { async get() { return { async json() { return { schema: 99 }; } }; } };
  assert.equal(
    (await serveBuild(new Request("https://amdl.dev/updates/desktop/channels.json"), badBucket, null, null, { instance: demo })).status,
    502,
  );
});
