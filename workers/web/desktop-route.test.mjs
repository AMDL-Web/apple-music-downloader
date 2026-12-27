import assert from "node:assert/strict";
import test from "node:test";
import { serveBuild } from "./router.mjs";

test("main desktop archives are served only from the official updates route", async () => {
  const sha = "560fe9bf3f716754e86d02e66f9d1f2c15f402c6";
  const name = "amdl-desktop-2.8.2-rc.1.main.766.g560fe9bf-linux-amd64.tar.gz";
  const url = "https://amdl.dev/updates/desktop/builds/" + sha + "/" + name;
  const bytes = new Uint8Array([31, 139, 8]);
  const bucket = { async get(key) {
    return key === "desktop/builds/" + sha + "/" + name
      ? { body: bytes, size: bytes.length, httpEtag: '"example"' } : null;
  }};
  const request = (uri, mode) => serveBuild(new Request(uri), bucket, null, null, { instance: { mode } });
  const res = await request(url, "demo");
  assert.equal(res.status, 200);
  assert.deepEqual(new Uint8Array(await res.arrayBuffer()), bytes);
  assert.equal((await request(url, "self-hosted")).status, 404);
  assert.equal((await request(url.replace("amdl.dev", "demo.amdl.dev"), "demo")).status, 404);
  assert.equal((await request(url.replace(name, "index.json"), "demo")).status, 404);
});
