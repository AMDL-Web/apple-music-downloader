const assert = require("node:assert/strict");
const fs = require("node:fs");
const crypto = require("node:crypto");
const path = require("node:path");
const vm = require("node:vm");
globalThis.fs = fs;
globalThis.crypto ??= crypto.webcrypto;
require(path.join(process.argv[2], "lib/wasm/wasm_exec.js"));

async function run() {
  const module = await WebAssembly.compile(fs.readFileSync(process.argv[3]));
  assert.equal(WebAssembly.Module.customSections(module, "name").length, 0);
  let ready, closed;
  const self = { postMessage(value) { ready = value; }, close() { closed = true; } };
  vm.runInNewContext(fs.readFileSync("page/artwork-worker.js", "utf8"), { self, WebAssembly });
  await self.onmessage({ data: module });
  assert.equal(ready, true);
  assert.equal(closed, true);

  const go = new Go();
  const instance = await WebAssembly.instantiate(module, go.importObject);
  const e = instance.exports;
  const hash = () => crypto.createHash("sha256").update(new Uint8Array(e.mem.buffer)).digest("hex");
  const before = hash(), sp = e.getsp();
  // A second call must be just as inert, even on this instance. Running
  // Go afterwards detects a compile flag that wasn't reset on return.
  assert.equal(e.__amdlWarm(), 1);
  assert.equal(e.__amdlWarm(), 1);
  assert.equal(hash(), before);
  assert.equal(e.getsp(), sp);
  await go.run(instance);
}
run().catch(error => { console.error(error); process.exitCode = 1; });
