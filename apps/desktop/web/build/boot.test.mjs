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
    const page = {
      Go: class { run(instance) { ready.resolve(instance); } },
      fetch: async () => response,
      window: {},
      document: {
        getElementById: (id) => elements[id],
        querySelector: (s) => {
          if (s.includes("amdl-wasm-size")) return { getAttribute: () => String(wasm.length) };
          if (s.includes("amdl-wasm")) return { getAttribute: () => "bundle.wasm" };
          return null;
        },
      },
      requestAnimationFrame: (fn) => { frames.set(++serial, fn); return serial; },
      cancelAnimationFrame: (id) => frames.delete(id),
      ReadableStream, TransformStream, WebAssembly, Response, Headers,
    };
    // The build prepends the shared stream reader to each entry point.
    vm.runInNewContext(source("load-wasm.js") + "\n" + source(entry), page);
    for (const byte of wasm.slice(0, 4)) await writer.write(Uint8Array.of(byte));
    await setImmediate();
    assert.equal(updates.length, 0);
    assert.equal(frames.size, 1);
    for (const [id, fn] of frames) {
      frames.delete(id);
      fn();
    }
    assert.equal(updates.length, 1);
    assert.equal(fill.style.transform, "scaleX(0.5)");
    await writer.write(wasm.slice(4));
    await writer.close();
    assert.ok((await ready.promise) instanceof WebAssembly.Instance);
    assert.equal(frames.size, 0);
    assert.equal(fill.style.transform, "scaleX(1)");
  });
}
