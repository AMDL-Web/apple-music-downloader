import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const scriptSrc = fs.readFileSync(path.join(__dirname, "page", "browser-fs.js"), "utf8");

function loadBrowserFS() {
  const sandbox = {
    console,
    TextDecoder,
    TextEncoder,
    Uint8Array,
    Uint32Array,
    DataView,
    Map,
    Set,
    Array,
    Promise,
    Error,
    Date,
    Math,
    setTimeout,
    clearTimeout,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(scriptSrc, sandbox);
  return { fs: sandbox.fs, process: sandbox.process, api: sandbox.__amdlFS };
}

function callAsync(fn, ...args) {
  return new Promise((resolve, reject) => {
    fn(...args, (err, res) => (err ? reject(err) : resolve(res)));
  });
}

test("browser-fs supports POSIX mkdir, open, write, read, rename, stat, readdir, truncate, unlink", async () => {
  const { fs: vfs, process: vproc, api } = loadBrowserFS();
  await api.ready;

  assert.equal(vproc.cwd(), "/amdl");

  const { O_RDWR, O_CREAT, O_TRUNC, O_EXCL } = vfs.constants;
  await callAsync(vfs.mkdir, "/amdl/music/Artist", 0o755);
  await callAsync(vfs.mkdir, "/amdl/music/Artist/Album", 0o755);

  const tmpPath = "/amdl/temp/track.part";
  const fd = await callAsync(vfs.open, tmpPath, O_RDWR | O_CREAT | O_TRUNC | O_EXCL, 0o644);
  const payload = new TextEncoder().encode("hello-amdl-browser-fs");
  const written = await callAsync(vfs.write, fd, payload, 0, payload.length, null);
  assert.equal(written, payload.length);

  // Exclusive create must fail with EEXIST.
  await assert.rejects(
    () => callAsync(vfs.open, tmpPath, O_RDWR | O_CREAT | O_EXCL, 0o644),
    (err) => err.code === "EEXIST",
  );

  // Random-access positional read.
  const out = new Uint8Array(4);
  const readN = await callAsync(vfs.read, fd, out, 0, 4, 6);
  assert.equal(readN, 4);
  assert.equal(new TextDecoder().decode(out), "amdl");
  await callAsync(vfs.close, fd);

  // Atomic rename from temp into music library.
  const finalPath = "/amdl/music/Artist/Album/01 Track.flac";
  await callAsync(vfs.rename, tmpPath, finalPath);

  const st = await callAsync(vfs.stat, finalPath);
  assert.equal(st.isDirectory(), false);
  assert.equal(st.size, payload.length);

  const dirEntries = await callAsync(vfs.readdir, "/amdl/music/Artist/Album");
  assert.deepEqual(Array.from(dirEntries), ["01 Track.flac"]);

  const status = api.getStatus();
  assert.equal(status.musicFileCount, 1);
  assert.equal(status.musicFiles[0].relPath, "Artist/Album/01 Track.flac");

  // Truncate and unlink.
  await callAsync(vfs.truncate, finalPath, 5);
  const st2 = await callAsync(vfs.stat, finalPath);
  assert.equal(st2.size, 5);

  await callAsync(vfs.unlink, finalPath);
  await assert.rejects(
    () => callAsync(vfs.stat, finalPath),
    (err) => err.code === "ENOENT",
  );
});

test("browser-fs Store ZIP builder produces valid local/central/EOCD headers", async () => {
  const { api } = loadBrowserFS();
  await api.ready;

  const data1 = new TextEncoder().encode("track-1-audio");
  const data2 = new TextEncoder().encode("lyrics-text");
  const zip = api._buildStoreZip([
    { name: "Artist/Album/01 Song.flac", data: data1 },
    { name: "Artist/Album/01 Song.lrc", data: data2 },
  ]);

  const dv = new DataView(zip.buffer, zip.byteOffset, zip.byteLength);
  // Local file header signature PK\x03\x04
  assert.equal(dv.getUint32(0, true), 0x04034b50);
  // End of Central Directory signature PK\x05\x06 at tail - 22
  const eocdOff = zip.byteLength - 22;
  assert.equal(dv.getUint32(eocdOff, true), 0x06054b50);
  assert.equal(dv.getUint16(eocdOff + 8, true), 2);
  assert.equal(dv.getUint16(eocdOff + 10, true), 2);
  // Central directory signature PK\x01\x02 at reported offset
  const cdOff = dv.getUint32(eocdOff + 16, true);
  assert.equal(dv.getUint32(cdOff, true), 0x02014b50);
});
