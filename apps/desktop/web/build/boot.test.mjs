import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { setImmediate } from "node:timers/promises";

function source(file) {
  return readFileSync(new URL("./page/" + file, import.meta.url), "utf8");
}

// A compressed response yields uncompressed bytes. Stream a valid empty
// module in tiny chunks, with just one opportunity to paint halfway through.
for (const entry of ["boot.js", "app-boot.js"]) {
  test(entry + " updates progress once per frame and never after startup", async () => {
    const wasm = Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0);
    const { readable, writable } = new TransformStream();
    const writer = writable.getWriter();
    const response = new Response(readable, {
      headers: { "Content-Encoding": "gzip", "Content-Length": "28", "Content-Type": "application/wasm" },
    });
    const ready = Promise.withResolvers();
    const updates = [];
    const fill = { style: {} };
    const elements = {
      "boot-fill": fill,
      "boot-detail": { set textContent(value) { updates.push(value); } },
      "boot-error": { set textContent(value) { ready.reject(new Error(value)); } },
    };
    const frames = new Map();
    let serial = 0;
    const isApp = entry === "app-boot.js";
    class FakePort {
      start() {}
      close() {}
      postMessage(msg) { this._peer?.onmessage?.({ data: msg }); }
    }
    class FakeChannel {
      constructor() {
        this.port1 = new FakePort();
        this.port2 = new FakePort();
        this.port1._peer = this.port2;
        this.port2._peer = this.port1;
      }
    }
    class FakeWorker {
      constructor(url) { this.url = url; }
      postMessage(msg) {
        if (msg.type === "connect" && msg.port) {
          msg.port.postMessage({ type: "backend-progress", loaded: 8, total: 8, done: true });
          msg.port.postMessage({ type: "backend-ready" });
        }
      }
      terminate() {}
    }
    const page = {
      Go: class { run(instance) { ready.resolve(instance); } },
      fetch: async () => response,
      window: {},
      document: {
        getElementById: (id) => elements[id],
        querySelector: (s) => {
          if (s.includes("amdl-backend-wasm-size")) return isApp ? { getAttribute: () => "8" } : null;
          if (s.includes("amdl-backend-worker")) return isApp ? { getAttribute: () => "backend-worker.js" } : null;
          if (s.includes("amdl-wasm-size")) return { getAttribute: () => String(wasm.length) };
          if (s.includes("amdl-wasm")) return { getAttribute: () => "bundle.wasm" };
          return null;
        },
      },
      Worker: isApp ? FakeWorker : undefined,
      MessageChannel: isApp ? FakeChannel : undefined,
      requestAnimationFrame: (fn) => { frames.set(++serial, fn); return serial; },
      cancelAnimationFrame: (id) => frames.delete(id),
      ReadableStream, TransformStream, WebAssembly, Response, Headers, URL,
    };
    // The build prepends the shared stream reader to each entry point.
    vm.runInNewContext(source("load-wasm.js") + "\n" + source(entry), page);
    for (const byte of wasm.slice(0, 4)) await writer.write(Uint8Array.of(byte));
    await setImmediate();
    if (!isApp) {
      assert.equal(updates.length, 0);
      assert.equal(frames.size, 1);
    }
    for (const [id, fn] of frames) {
      frames.delete(id);
      fn();
    }
    assert.ok(updates.length >= 1);
    assert.equal(fill.style.transform, isApp ? "scaleX(0.75)" : "scaleX(0.5)");
    await writer.write(wasm.slice(4));
    await writer.close();
    assert.ok((await ready.promise) instanceof WebAssembly.Instance);
    assert.equal(frames.size, 0);
    assert.equal(fill.style.transform, "scaleX(1)");
  });
}

test("app-boot.js reports an explicit error when Dedicated Workers are unavailable", () => {
  let errorText = "";
  const page = {
    window: {},
    document: {
      getElementById: (id) => id === "boot-error" ? { set textContent(v) { errorText = v; } } : null,
      querySelector: (s) => {
        if (s.includes("amdl-backend-worker")) return { getAttribute: () => "backend-worker.js" };
        if (s.includes("amdl-wasm")) return { getAttribute: () => "bundle.wasm" };
        return null;
      },
    },
  };
  vm.runInNewContext(source("load-wasm.js") + "\n" + source("app-boot.js"), page);
  assert.match(errorText, /Dedicated Workers/i);
  assert.equal(page.window.__amdlBackendBridge, undefined);
});

// Startup must hand the live instance straight to Go, even if posting the
// module is unsupported, blocked by policy or the worker never replies.
for (const mode of ["stream", "buffer", "blocked", "no-clone", "small-device", "low-memory", "no-memory-hint", "no-core-count", "plain"]) {
  test("background compilation keeps startup independent / " + mode, async () => {
    const module = await WebAssembly.compile(Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0));
    const instance = { exports: mode === "plain" ? {} : { __amdlWarm: () => assert.fail("ran on live instance") } };
    const sent = [];
    let worker, timer, animation, ended = 0;
    const page = {
      WebAssembly: {
        instantiateStreaming: mode !== "buffer" ? async () => ({module, instance}) : undefined,
        instantiate: async () => ({module, instance}),
      },
      fetch: async () => new Response(null),
      document: {
        getElementById: () => null,
        querySelector: s => s.includes("amdl-artwork-worker") ? {content: "worker.js"} : null,
      },
      navigator: {
        hardwareConcurrency: mode === "no-core-count" ? undefined : mode === "small-device" ? 2 : 8,
        deviceMemory: mode === "no-memory-hint" ? undefined : mode === "low-memory" ? 2 : 8,
      },
      Worker: class {
        constructor(url) {
          if (mode === "blocked") throw new Error("unavailable");
          assert.equal(url, "worker.js");
          worker = this;
        }
        postMessage(value) {
          if (mode === "no-clone") throw new Error("cannot clone");
          sent.push(value);
        }
        terminate() { ended++; }
      },
      requestAnimationFrame(f) { animation = f; },
      setTimeout(f) { timer = f; return 1; },
      clearTimeout() { timer = undefined; },
      performance, Response, Headers,
    };
    const {loadAMDLWasm, runAMDL} = vm.runInNewContext(source("load-wasm.js") + "\n({loadAMDLWasm, runAMDL})", page);
    const running = Promise.withResolvers();
    const go = {run(live) { assert.equal(live, instance); return running.promise; }};
    assert.equal(runAMDL(go, await loadAMDLWasm(go, "bundle.wasm", 8)), running.promise);
    assert.equal(worker, undefined, "Go gets the startup frame to itself");
    if (animation) animation();
    if (mode === "stream" || mode === "buffer") {
      assert.equal(sent.length, 1);
      assert.equal(sent[0], module);
      if (mode === "stream") worker.onmessage({data: true});
      else timer();
    } else {
      assert.equal(sent.length, 0);
    }
    assert.equal(ended, worker ? 1 : 0);
    assert.equal(timer, undefined);
  });
}

test("the artwork worker still decodes without WebAssembly in its own realm", async () => {
  const blob = new Blob(["test"]), options = {resizeWidth: 96}, bitmap = {};
  let reply;
  const self = {postMessage(value, transfer) { reply = {value, transfer}; }};
  vm.runInNewContext(source("artwork-worker.js"), {
    self, WebAssembly: undefined,
    async createImageBitmap(input, resize) {
      assert.equal(input, blob);
      assert.equal(resize, options);
      return bitmap;
    },
  });
  await self.onmessage({data: {blob, options}});
  assert.equal(reply.value, bitmap);
  assert.equal(reply.transfer[0], bitmap);
});
