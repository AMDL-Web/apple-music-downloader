import assert from "node:assert/strict";
import { webcrypto } from "node:crypto";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";
import { setImmediate } from "node:timers/promises";

const subtle = webcrypto.subtle;

function source(file) {
  return readFileSync(new URL("./page/" + file, import.meta.url), "utf8");
}

function fromBase64Url(str) {
  const padded = str.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (str.length % 4)) % 4);
  return new Uint8Array(Buffer.from(padded, "base64"));
}

async function createDpopPair() {
  return subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign", "verify"]);
}

async function verifyDpopHeader(header, publicKey, method, pathWithQuery) {
  assert.equal(typeof header, "string", "expected X-Demo-Proof header");
  const parts = header.split(".");
  assert.equal(parts.length, 4, `unexpected X-Demo-Proof format: ${header}`);
  const [ver, tsStr, nonce, sigB64] = parts;
  assert.equal(ver, "v1");
  assert.match(tsStr, /^\d+$/);
  assert.ok(nonce.length >= 8);
  const payload = `v1\n${method.toUpperCase()}\n${pathWithQuery}\n${tsStr}\n${nonce}`;
  const ok = await subtle.verify(
    { name: "ECDSA", hash: "SHA-256" },
    publicKey,
    fromBase64Url(sigB64),
    new TextEncoder().encode(payload),
  );
  assert.equal(ok, true, "X-Demo-Proof ECDSA signature must verify against public key");
  return { tsSec: Number(tsStr), nonce };
}

function createWorkerAndBootHarness({ fetchImpl, dpopPair, refreshWrapperSession, wrapperUrl = "https://demo.amdl.dev/wrapper" }) {
  class FakePort {
    constructor() {
      this.onmessage = null;
      this._peer = null;
    }
    start() {}
    close() {}
    postMessage(msg) {
      const target = this._peer;
      queueMicrotask(() => target?.onmessage?.({ data: msg }));
    }
  }
  class FakeChannel {
    constructor() {
      this.port1 = new FakePort();
      this.port2 = new FakePort();
      this.port1._peer = this.port2;
      this.port2._peer = this.port1;
    }
  }

  let workerCtx = null;
  class FakeWorker {
    constructor() {
      const selfObj = {
        location: { origin: "https://demo.amdl.dev", href: "https://demo.amdl.dev/build/abc/backend-worker.js" },
        fetch: fetchImpl,
        crypto: webcrypto,
        postMessage(msg) {
          queueMicrotask(() => workerInstance.onmessage?.({ data: msg }));
        },
        importScripts() {},
      };
      const workerInstance = this;
      workerCtx = {
        self: selfObj,
        globalThis: selfObj,
        fetch: fetchImpl,
        crypto: webcrypto,
        location: selfObj.location,
        importScripts() {},
        Go: class {
          constructor() {
            this.env = {};
            this.importObject = {};
          }
          run() {
            return new Promise(() => {});
          }
        },
        WebAssembly: {
          instantiateStreaming: async () => ({ instance: {} }),
          instantiate: async () => ({ instance: {} }),
        },
        Response,
        Request,
        Headers,
        URL,
        TextEncoder,
        Uint8Array,
        TransformStream,
        setTimeout,
        clearTimeout,
        btoa: (s) => Buffer.from(s, "binary").toString("base64"),
      };
      // Expose self.fetch synced to context fetch so backend-worker.js can wrap either self.fetch or global fetch.
      Object.defineProperty(workerCtx, "fetch", {
        get() { return selfObj.fetch; },
        set(v) { selfObj.fetch = v; },
      });
      vm.runInNewContext(
        source("backend-worker.js")
          .replace("{{BACKEND_WASM_FILE}}", "backend.wasm")
          .replace("{{BACKEND_WASM_RAW_BYTES}}", "8")
          .replace("{{WISP_URL}}", "wss://demo.amdl.dev/wisp/")
          .replace("{{BROWSER_FS_FILE}}", "browser-fs.js")
          .replace("{{LOADER_FILE}}", "wasm_exec.js"),
        workerCtx,
      );
    }
    postMessage(msg) {
      queueMicrotask(() => workerCtx.self.onmessage?.({ data: msg }));
    }
    terminate() {}
  }

  const page = {
    Go: class {
      constructor() {
        this.env = {};
      }
      run() {
        return Promise.resolve();
      }
    },
    fetch: async () => new Response(Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0)),
    window: {
      __amdlDemo: {
        wisp: "wss://demo.amdl.dev/wisp/",
        wrapperUrl,
        dpopPrivateKey: dpopPair?.privateKey || null,
        refreshWrapperSession,
        loadWasm: async () => new Response(Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0)),
      },
      addEventListener() {},
    },
    document: {
      baseURI: "https://demo.amdl.dev/build/abc/",
      visibilityState: "visible",
      addEventListener() {},
      getElementById: () => null,
      querySelector: (s) => {
        if (s.includes("amdl-backend-wasm-size")) return { getAttribute: () => "8" };
        if (s.includes("amdl-backend-worker")) return { getAttribute: () => "backend-worker.js" };
        if (s.includes("amdl-wasm-size")) return { getAttribute: () => "8" };
        if (s.includes("amdl-wasm")) return { getAttribute: () => "bundle.wasm" };
        return null;
      },
    },
    Worker: FakeWorker,
    MessageChannel: FakeChannel,
    Uint8Array,
    ReadableStream,
    TransformStream,
    WebAssembly,
    Response,
    Request,
    Headers,
    URL,
    setTimeout,
    clearTimeout,
  };
  vm.runInNewContext(source("load-wasm.js") + "\n" + source("app-boot.js"), page);
  return {
    getWorkerFetch: () => workerCtx.self.fetch,
    page,
  };
}

test("backend-worker signs same-origin /wrapper fetches with ECDSA P-256 X-Demo-Proof and leaves external/auth URLs untouched", async () => {
  const dpopPair = await createDpopPair();
  const seen = [];
  const rawFetch = async (input, init) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.endsWith("backend.wasm")) {
      return new Response(Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0), {
        headers: { "content-type": "application/wasm" },
      });
    }
    const headers = new Headers(init?.headers || (input instanceof Request ? input.headers : undefined));
    const method = (init?.method || (input instanceof Request ? input.method : "GET")).toUpperCase();
    seen.push({ url, method, proof: headers.get("x-demo-proof"), auth: headers.get("authorization") });
    return new Response(JSON.stringify({ code: 0 }), { status: 200 });
  };

  const h = createWorkerAndBootHarness({
    fetchImpl: rawFetch,
    dpopPair,
    refreshWrapperSession: async () => ({ ok: true }),
  });
  await new Promise((r) => setTimeout(r, 25));

  const wFetch = h.getWorkerFetch();

  // 1) Same-origin /wrapper/key gets valid X-Demo-Proof
  const r1 = await wFetch("https://demo.amdl.dev/wrapper/key?adamId=999&uri=skd://x/1", { method: "GET" });
  assert.equal(r1.status, 200);
  assert.equal(seen.length, 1);
  await verifyDpopHeader(seen[0].proof, dpopPair.publicKey, "GET", "/wrapper/key?adamId=999&uri=skd://x/1");

  // 2) Public hm.amdl.dev (TG Key), Apple CDN, /wrapper/_session, and requests with Authorization stay completely untouched.
  await wFetch("https://hm.amdl.dev/key?adamId=999", { headers: { Authorization: "Bearer hm_user_key" } });
  await wFetch("https://audio-ssl.itunes.apple.com/track.m4a");
  await wFetch("https://demo.amdl.dev/wrapper/_session", { method: "POST" });
  await wFetch("https://demo.amdl.dev/wrapper/key?adamId=999", { headers: { Authorization: "Bearer explicit" } });

  assert.equal(seen[1].proof, null);
  assert.equal(seen[1].auth, "Bearer hm_user_key");
  assert.equal(seen[2].proof, null);
  assert.equal(seen[3].proof, null);
  assert.equal(seen[4].proof, null);
});

test("backend-worker transparently auto-refreshes on 401 X-Demo-Auth: refresh, self-heals clock skew, and caps retries at 1", async () => {
  const dpopPair = await createDpopPair();
  const refreshCalls = [];
  let keyAttempt = 0;
  let skewAttempt = 0;
  let alwaysFailAttempt = 0;
  const proofs = [];

  const rawFetch = async (input, init) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.endsWith("backend.wasm")) {
      return new Response(Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0), {
        headers: { "content-type": "application/wasm" },
      });
    }
    const headers = new Headers(init?.headers || (input instanceof Request ? input.headers : undefined));
    const proof = headers.get("x-demo-proof");
    proofs.push({ url, proof });

    if (url.includes("adamId=play1")) {
      keyAttempt++;
      if (keyAttempt === 1) {
        return new Response(JSON.stringify({ code: 401, error: "demo_session_expired" }), {
          status: 401,
          headers: { "x-demo-auth": "refresh", "content-type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ code: 0, data: { key: "ok" } }), { status: 200 });
    }

    if (url.includes("adamId=skew1")) {
      skewAttempt++;
      if (skewAttempt === 1) {
        return new Response(JSON.stringify({ code: 401, error: "demo_dpop_clock_skew" }), {
          status: 401,
          headers: {
            "x-demo-auth": "dpop-clock-skew",
            "x-server-time": String(Math.floor(Date.now() / 1000) + 600),
            "content-type": "application/json",
          },
        });
      }
      return new Response(JSON.stringify({ code: 0 }), { status: 200 });
    }

    if (url.includes("adamId=fail401")) {
      alwaysFailAttempt++;
      return new Response(JSON.stringify({ code: 401, error: "demo_session_required" }), {
        status: 401,
        headers: { "x-demo-auth": "refresh", "content-type": "application/json" },
      });
    }

    return new Response(JSON.stringify({ code: 0 }), { status: 200 });
  };

  const h = createWorkerAndBootHarness({
    fetchImpl: rawFetch,
    dpopPair,
    refreshWrapperSession: async (opts) => {
      refreshCalls.push(opts);
      return { ok: true };
    },
  });
  await new Promise((r) => setTimeout(r, 25));
  await setImmediate();
  const wFetch = h.getWorkerFetch();

  // 1) Playback 401 -> refreshes via main thread -> retries once with new nonce -> caller gets seamless 200 OK
  const playRes = await wFetch("https://demo.amdl.dev/wrapper/key?adamId=play1");
  assert.equal(playRes.status, 200);
  assert.equal(keyAttempt, 2);
  assert.equal(refreshCalls.length, 1);
  const p1 = await verifyDpopHeader(proofs[0].proof, dpopPair.publicKey, "GET", "/wrapper/key?adamId=play1");
  const p2 = await verifyDpopHeader(proofs[1].proof, dpopPair.publicKey, "GET", "/wrapper/key?adamId=play1");
  assert.notEqual(p1.nonce, p2.nonce);

  // 2) Clock-skew 401 -> adjusts offset and retries WITHOUT invoking Turnstile refresh
  const skewRes = await wFetch("https://demo.amdl.dev/wrapper/key?adamId=skew1");
  assert.equal(skewRes.status, 200);
  assert.equal(skewAttempt, 2);
  assert.equal(refreshCalls.length, 1);
  const skewProof1 = await verifyDpopHeader(proofs[2].proof, dpopPair.publicKey, "GET", "/wrapper/key?adamId=skew1");
  const skewProof2 = await verifyDpopHeader(proofs[3].proof, dpopPair.publicKey, "GET", "/wrapper/key?adamId=skew1");
  assert.ok(skewProof2.tsSec - skewProof1.tsSec >= 550, "retry timestamp should reflect calibrated server offset");

  // 3) Persistent 401 -> caps at exactly 1 retry (2 total fetches) and returns 401 cleanly
  const failRes = await wFetch("https://demo.amdl.dev/wrapper/key?adamId=fail401");
  assert.equal(failRes.status, 401);
  assert.equal(alwaysFailAttempt, 2);
});
