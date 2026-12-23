import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import zlib from "node:zlib";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const scriptSrc = fs.readFileSync(path.join(__dirname, "page", "browser-fs.js"), "utf8");

function loadBrowserFS(overrides = {}) {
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
    Blob,
    ...overrides,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(scriptSrc, sandbox);
  return { fs: sandbox.fs, process: sandbox.process, api: sandbox.__amdlFS };
}

test("worker bounds scratch buffers across temporary writes and reads, never during database I/O", async () => {
  let collections = 0;
  const { fs, api } = loadBrowserFS({ __amdlCollectFileBuffers() { collections++; } });
  await api.ready;
  const buf = new Uint8Array(256 * 1024);
  for (const path of ["/amdl/test.db", "/amdl/temp/download", "/amdl/music/song.part"]) {
    const fd = await callAsync(fs.open, path, 66, 0o644);
    for (let i = 0; i < 64; i++) {
      await callAsync(fs.write, fd, buf, 0, buf.length, 0);
      await callAsync(fs.read, fd, buf, 0, buf.length, 0);
    }
    await callAsync(fs.close, fd);
    assert.equal(collections, path.endsWith(".db") ? 0 : path.endsWith("download") ? 1 : 2);
  }
});

function folderFS(createWritable) {
  const files = new Map();
  const folder = {
    name: "music",
    async getFileHandle(name) {
      const data = [];
      return { createWritable: createWritable || (async () => ({
        async write(chunk) { data.push(chunk); },
        async close() { files.set(name, new Blob(data)); },
      })) };
    },
  };
  const host = loadBrowserFS({
    window: { showDirectoryPicker: async () => folder, addEventListener() {} },
    document: { addEventListener() {} },
  });
  return { ...host, files };
}

test("only a committed file reaches the local folder, including on permission recovery", async () => {
  const { fs, api, files } = folderFS();
  await api.ready;
  await api.pickMusicDirectory();
  const path = "/amdl/music/artist.jpg";
  const tmp = path + ".4196451525.part";
  const fd = await callAsync(fs.open, tmp, fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, new Uint8Array([1, 2, 3]));
  await callAsync(fs.close, fd);
  await api.resumeMusicDirectory();
  await api.flush();
  assert.equal(api.getStatus().musicFileCount, 0);
  assert.equal(files.size, 0);
  await callAsync(fs.rename, tmp, path);
  await api.flush();
  assert.deepEqual([...files.keys()], ["artist.jpg"]);
  assert.deepEqual(new Uint8Array(await files.get("artist.jpg").arrayBuffer()), new Uint8Array([1, 2, 3]));
});

test("forgetting a folder preserves committed files and stops subsequent local writes", async () => {
  const { fs, api, files } = folderFS();
  await api.ready;
  await api.pickMusicDirectory();
  async function save(name) {
    const fd = await callAsync(fs.open, "/amdl/music/" + name, 66, 0o644);
    fs.writeSync(fd, new Uint8Array([1]));
    await callAsync(fs.close, fd);
    await api.flush();
  }
  await save("before.m4a");
  await api.forgetMusicDirectory();
  assert.equal(api.getStatus().dirState, "none");
  assert.equal(api.getStatus().dirName, "");
  await save("after.m4a");
  assert.deepEqual([...files.keys()], ["before.m4a"]);
  assert.equal(api.getStatus().musicFileCount, 2);
});

test("local writes wait for the last writer and expose errors instead of losing the export", async () => {
  const { fs, api } = folderFS(async () => { throw new Error("out of space"); });
  await api.ready;
  await api.pickMusicDirectory();
  const path = "/amdl/music/song.m4a";
  const fd = await callAsync(fs.open, path, fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  const second = await callAsync(fs.open, path, fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, new Uint8Array([1]));
  assert.equal(api.getStatus().musicFileCount, 0);
  await callAsync(fs.close, fd);
  assert.equal(api.getStatus().musicFileCount, 0);
  await callAsync(fs.close, second);
  await assert.rejects(api.flush(), /out of space/);
  assert.match(api.getStatus().mirrorError, /out of space/);
  assert.equal(api.getStatus().pendingWrites, 0);
  assert.equal(api.getStatus().musicFileCount, 1);
});

test("overlapping saves preserve the old snapshot and commit the latest contents last", async () => {
  const writes = [];
  let unblock;
  const delay = new Promise(resolve => { unblock = resolve; });
  const { fs, api } = folderFS(async () => {
    await delay;
    const contents = [];
    return {
      async write(chunk) { contents.push(...chunk); },
      async close() { writes.push(contents); },
    };
  });
  await api.ready;
  await api.pickMusicDirectory();
  const path = "/amdl/music/artist.jpg";
  for (const value of [1, 2]) {
    const fd = await callAsync(fs.open, path, fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
    fs.writeSync(fd, new Uint8Array([value]));
    await callAsync(fs.close, fd);
  }
  assert.equal(api.getStatus().pendingWrites, 2);
  unblock();
  await api.flush();
  assert.deepEqual(writes, [[1], [2]]);
  assert.equal(api.getStatus().pendingWrites, 0);
});

test("append growth is bounded and sparse, truncated and overwritten ranges read back correctly", async () => {
  let allocated = 0;
  class BufferView extends Uint8Array {
    constructor(...args) {
      super(...args);
      if (typeof args[0] === "number") allocated += args[0];
    }
  }
  const { fs, api } = loadBrowserFS({ Uint8Array: BufferView, __amdlDeferZipBlobs: true });
  await api.ready;
  const fd = await callAsync(fs.open, "/amdl/temp/track", fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  const buf = new Uint8Array(32768).fill(42);
  for (let n = 0; n < 64; n++) {
    if (n % 2) fs.writeSync(fd, buf);
    else await callAsync(fs.write, fd, buf, 0, buf.length, null);
  }
  const size = 64 * buf.length;
  assert.ok(allocated < 1.25 * size, `allocated ${allocated} for ${size} bytes`);
  await callAsync(fs.ftruncate, fd, size / 2 + 1);
  await callAsync(fs.ftruncate, fd, size + 1);
  await callAsync(fs.write, fd, new Uint8Array([7, 8]), 0, 2, size - 1);
  const bytes = new Uint8Array(size + 1).fill(99);
  assert.equal(await callAsync(fs.read, fd, bytes, 0, bytes.length, 0), bytes.length);
  assert.ok(bytes.subarray(0, size / 2 + 1).every(b => b === 42));
  assert.ok(bytes.subarray(size / 2 + 1, size - 1).every(b => b === 0));
  assert.deepEqual([...bytes.subarray(-2)], [7, 8]);
  await callAsync(fs.close, fd);
});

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

test("one ZIP per finished job, including only its tracks and sidecars", async () => {
  const downloads = [];
  const { fs, api } = loadBrowserFS({
    document: {
      body: { appendChild() {} },
      createElement() { return { style: {}, click() { downloads.push([this.download, this.href]); } }; },
    },
    URL: { createObjectURL(blob) { return blob; }, revokeObjectURL() {} },
    setTimeout(fn) { fn(); },
  });
  await api.ready;
  const root = "/amdl/music/";
  for (const name of ["a.m4a", "a.lrc", "b.m4a", "c.flac", "c.ttml", "old.m4a", "c.flac.1.part"]) {
    const fd = await callAsync(fs.open, root + name, 66, 0o644);
    fs.writeSync(fd, new Uint8Array([1]));
    await callAsync(fs.close, fd);
  }
  assert.equal(downloads.length, 0);
  api.finishJob("first", "A/B", [root + "a.m4a", root + "b.m4a", root + "a.m4a"]);
  api.finishJob("second", "C", [root + "c.flac"]);
  api.finishJob("empty", "Empty", [root + "missing.m4a", "/amdl/data/amdl.db"]);
  await api.flush();
  assert.deepEqual(downloads.map(([name]) => name), ["A_B.zip", "C.zip"]);
  const first = await downloads[0][1].text(), second = await downloads[1][1].text();
  for (const name of ["a.m4a", "b.m4a", "a.lrc"]) {
    assert.ok(first.includes(name) && !second.includes(name));
  }
  for (const name of ["c.flac", "c.ttml"]) assert.ok(!first.includes(name) && second.includes(name));
  assert.doesNotMatch(first + second, /old\.m4a|\.part/);
});

test("jobs saved to a granted folder do not download a second ZIP", async () => {
  const { fs, api, files } = folderFS();
  await api.ready;
  await api.pickMusicDirectory();
  const fd = await callAsync(fs.open, "/amdl/music/track.m4a", 66, 0o644);
  fs.writeSync(fd, new Uint8Array([1]));
  await callAsync(fs.close, fd);
  api.finishJob("one", "Song", ["/amdl/music/track.m4a"]);
  await api.flush();
  assert.deepEqual([...files.keys()], ["track.m4a"]);
});

test("ZIP-only browsers export committed data, including a single file, without staging entries", async () => {
  let download;
  const { fs, api } = loadBrowserFS({
    document: {
      body: { appendChild() {} },
      createElement() { return { style: {}, click() {} }; },
    },
    URL: { createObjectURL(blob) { download = blob; }, revokeObjectURL() {} },
    setTimeout(fn) { fn(); },
  });
  await api.ready;
  assert.equal(api.getStatus().dirSupported, false);
  const save = async (name, data) => {
    const fd = await callAsync(fs.open, "/amdl/music/" + name, fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
    fs.writeSync(fd, data);
    await callAsync(fs.close, fd);
  };
  const data = new TextEncoder().encode("123456789");
  await save("artist.jpg.555.part", data);
  api.finishJob("staging", "Staging", ["/amdl/music/artist.jpg.555.part"]);
  await api.flush();
  assert.equal(download, undefined);
  await save("artist.jpg", data);
  api.finishJob("single", "Single", ["/amdl/music/artist.jpg"]);
  await api.flush();
  assert.equal(download.type, "application/zip");
  const single = new DataView(await download.arrayBuffer());
  assert.equal(single.getUint16(single.byteLength - 12, true), 1);
  assert.equal(single.getUint32(14, true), 0xcbf43926); // CRC-32 check vector
  assert.deepEqual(new Uint8Array(single.buffer, 40, 9), data);
  await save("track.m4a", new Uint8Array(512 * 1024 + 17).fill(55));
  api.finishJob("multi", "Multiple", ["/amdl/music/track.m4a"]);
  await api.flush();
  const dv = new DataView(await download.arrayBuffer());
  // Local file header signature PK\x03\x04
  assert.equal(dv.getUint32(0, true), 0x04034b50);
  // End of Central Directory signature PK\x05\x06 at tail - 22
  const eocdOff = dv.byteLength - 22;
  assert.equal(dv.getUint32(eocdOff, true), 0x06054b50);
  assert.equal(dv.getUint16(eocdOff + 8, true), 2);
  assert.equal(dv.getUint16(eocdOff + 10, true), 2);
  // Central directory signature PK\x01\x02 at reported offset
  const cdOff = dv.getUint32(eocdOff + 16, true);
  assert.equal(dv.getUint32(cdOff, true), 0x02014b50);
});

test("SQLite progress commits coalesce and skip transient rollback journals until flush", async () => {
  const puts = [];
  const deletes = [];
  const timers = [];
  const makeReq = (fn) => {
    const req = {};
    queueMicrotask(() => { fn(); req.onsuccess?.(); });
    return req;
  };
  const fakeStore = {
    put(val, key) { puts.push([key, val.data.byteLength]); return {}; },
    delete(key) { deletes.push(key); return {}; },
    openCursor() { return makeReq(() => {}); },
    get() { return makeReq(() => {}); },
  };
  const fakeDB = {
    objectStoreNames: { contains: () => true },
    transaction() {
      const tx = { objectStore: () => fakeStore };
      queueMicrotask(() => tx.oncomplete?.());
      return tx;
    },
  };
  const { fs, api } = loadBrowserFS({
    indexedDB: {
      open() {
        const req = { result: fakeDB };
        queueMicrotask(() => req.onsuccess?.());
        return req;
      },
    },
    setTimeout(fn, delay) {
      const t = { fn, delay, cancelled: false };
      timers.push(t);
      return t;
    },
    clearTimeout(t) { if (t) t.cancelled = true; },
  });
  await api.ready;

  // Simulate 5 rapid SQLite rollback transactions (journal -> fsync -> db -> fsync -> unlink journal).
  for (let i = 1; i <= 5; i++) {
    const jfd = await callAsync(fs.open, "/amdl/data/amdl.db-journal", 66, 0o644);
    fs.writeSync(jfd, new Uint8Array(1024));
    await callAsync(fs.fsync, jfd);
    await callAsync(fs.close, jfd);
    const dfd = await callAsync(fs.open, "/amdl/data/amdl.db", 66, 0o644);
    fs.writeSync(dfd, new Uint8Array(4096 + i));
    await callAsync(fs.fsync, dfd);
    await callAsync(fs.close, dfd);
    await callAsync(fs.unlink, "/amdl/data/amdl.db-journal");
  }
  assert.equal(puts.length, 0);

  // Critical non-DB key flushes promptly without pulling amdl.db along.
  await callAsync(fs.mkdir, "/amdl/data/keys", 0o755);
  const kfd = await callAsync(fs.open, "/amdl/data/keys/k1.key", 66, 0o644);
  fs.writeSync(kfd, new Uint8Array(32));
  await callAsync(fs.close, kfd);
  const fast = timers.find(t => t.delay === 120 && !t.cancelled);
  assert.ok(fast, "expected fast timer for key file");
  fast.fn();
  await new Promise(r => queueMicrotask(r));
  await new Promise(r => queueMicrotask(r));
  assert.deepEqual(puts.map(([k]) => k), ["/amdl/data/keys/k1.key"]);
  assert.equal(deletes.length, 0);

  // When the coalesced DB timer fires, only the committed DB is written once.
  const dbTimer = timers.find(t => t.delay >= 2000 && !t.cancelled);
  assert.ok(dbTimer, "expected coalesced DB timer");
  dbTimer.fn();
  await new Promise(r => queueMicrotask(r));
  await new Promise(r => queueMicrotask(r));
  assert.deepEqual(puts.map(([k]) => k), ["/amdl/data/keys/k1.key", "/amdl/data/amdl.db"]);
  assert.equal(deletes.length, 0);
});

test("Worker mode keeps /amdl/music off IndexedDB, mirrors directly to directory handle, and posts ZIP Blobs", async () => {
  const idbPuts = [];
  const posted = [];
  const written = new Map();
  const makeDir = (prefix = "") => ({
    name: prefix || "Music",
    async getDirectoryHandle(name) { return makeDir(prefix ? `${prefix}/${name}` : name); },
    async getFileHandle(name) {
      const full = prefix ? `${prefix}/${name}` : name;
      const chunks = [];
      return {
        async createWritable() {
          return {
            async write(chunk) { chunks.push(new Uint8Array(chunk)); },
            async close() {
              const total = chunks.reduce((n, c) => n + c.byteLength, 0);
              const out = new Uint8Array(total);
              let off = 0;
              for (const c of chunks) { out.set(c, off); off += c.byteLength; }
              written.set(full, out);
            },
            async abort() {},
          };
        },
      };
    },
  });
  const fakeStore = {
    put(_val, key) { idbPuts.push(key); return {}; },
    delete() { return {}; },
    openCursor() { const r = {}; queueMicrotask(() => r.onsuccess?.()); return r; },
    get() { const r = {}; queueMicrotask(() => r.onsuccess?.()); return r; },
  };
  const fakeDB = {
    objectStoreNames: { contains: () => true },
    transaction() {
      const tx = { objectStore: () => fakeStore };
      queueMicrotask(() => tx.oncomplete?.());
      return tx;
    },
  };
  const { fs, api } = loadBrowserFS({
    indexedDB: {
      open() { const r = { result: fakeDB }; queueMicrotask(() => r.onsuccess?.()); return r; },
    },
    __amdlWorkerPost(msg) { posted.push(msg); },
  });
  await api.ready;

  // 1) ZIP mode in Worker (no directory granted): posts fs-zip-ready Blob, zero /amdl/music in IDB.
  api.setMusicDirectory(null, "none", true);
  await callAsync(fs.mkdir, "/amdl/music/Album", 0o755);
  const fd = await callAsync(fs.open, "/amdl/music/Album/01.m4a", 66, 0o644);
  const payload = new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8]);
  fs.writeSync(fd, payload);
  await callAsync(fs.close, fd);
  api.finishJob("job-1", "My Album", ["/amdl/music/Album/01.m4a"]);
  await api.flush();
  assert.equal(idbPuts.filter(k => k.startsWith("/amdl/music")).length, 0);
  assert.deepEqual(api.getStatus().jobZipIds, ["job-1"]);
  const zipMsg = posted.find(m => m.type === "fs-zip-ready");
  assert.ok(zipMsg && zipMsg.id === "job-1" && zipMsg.filename === "My Album.zip");
  assert.equal(new DataView(await zipMsg.blob.arrayBuffer()).getUint32(0, true), 0x04034b50);

  // 2) Directory mode in Worker: setMusicDirectory(handle, "granted") mirrors directly inside Worker.
  api.setMusicDirectory(makeDir(), "granted", true);
  await api.flush();
  assert.deepEqual(written.get("Album/01.m4a"), payload);
  assert.equal(idbPuts.filter(k => k.startsWith("/amdl/music")).length, 0);
});

test("incremental musicFileCount tracks rename, link, unlink and coalesces onChange emissions", async () => {
  const { fs, api } = loadBrowserFS();
  await api.ready;
  const events = [];
  api.onChange((snap) => events.push(snap));

  await callAsync(fs.mkdir, "/amdl/music/Album", 0o755);
  // Perform 3 open/write/close bursts in the same turn so microtask coalescing merges them.
  for (const name of ["01.m4a", "02.m4a", "03.m4a"]) {
    let fd;
    fs.open("/amdl/music/Album/" + name, 66, 0o644, (err, got) => {
      assert.ifError(err);
      fd = got;
    });
    fs.writeSync(fd, new Uint8Array([1, 2, 3]));
    fs.close(fd, (err) => assert.ifError(err));
  }
  assert.equal(api.getStatus().musicFileCount, 3);
  await Promise.resolve();
  assert.equal(events.length, 1);
  assert.equal(events[0].musicFileCount, 3);

  await callAsync(fs.link, "/amdl/music/Album/01.m4a", "/amdl/music/Album/01-copy.m4a");
  assert.equal(api.getStatus().musicFileCount, 4);
  await callAsync(fs.rename, "/amdl/music/Album", "/amdl/music/Renamed");
  assert.equal(api.getStatus().musicFileCount, 4);
  await callAsync(fs.unlink, "/amdl/music/Renamed/02.m4a");
  assert.equal(api.getStatus().musicFileCount, 3);
  await callAsync(fs.rename, "/amdl/music/Renamed/01.m4a", "/amdl/music/Renamed/03.m4a");
  assert.equal(api.getStatus().musicFileCount, 2);
});

function parseStoreZip(buf) {
  const bytes = new Uint8Array(buf);
  const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const eocdOff = bytes.byteLength - 22;
  assert.equal(dv.getUint32(eocdOff, true), 0x06054b50, "EOCD signature");
  const count = dv.getUint16(eocdOff + 8, true);
  assert.equal(dv.getUint16(eocdOff + 10, true), count);
  const cdOff = dv.getUint32(eocdOff + 16, true);
  const decoder = new TextDecoder("utf-8");
  const entries = [];
  let pos = cdOff;
  for (let i = 0; i < count; i++) {
    assert.equal(dv.getUint32(pos, true), 0x02014b50, "CD header signature");
    const cdCrc = dv.getUint32(pos + 16, true);
    const cdSize = dv.getUint32(pos + 20, true);
    assert.equal(dv.getUint32(pos + 24, true), cdSize);
    const nameLen = dv.getUint16(pos + 28, true);
    const extraLen = dv.getUint16(pos + 30, true);
    const commentLen = dv.getUint16(pos + 32, true);
    const lhOff = dv.getUint32(pos + 42, true);
    const name = decoder.decode(bytes.subarray(pos + 46, pos + 46 + nameLen));
    pos += 46 + nameLen + extraLen + commentLen;

    assert.equal(dv.getUint32(lhOff, true), 0x04034b50, "local header signature");
    const lhCrc = dv.getUint32(lhOff + 14, true);
    const lhSize = dv.getUint32(lhOff + 18, true);
    const lhNameLen = dv.getUint16(lhOff + 26, true);
    const lhExtraLen = dv.getUint16(lhOff + 28, true);
    assert.equal(lhCrc, cdCrc, `local/central CRC match for ${name}`);
    assert.equal(lhSize, cdSize, `local/central size match for ${name}`);
    const dataOff = lhOff + 30 + lhNameLen + lhExtraLen;
    const payload = bytes.subarray(dataOff, dataOff + lhSize);
    entries.push({ name, crc: lhCrc, size: lhSize, payload });
  }
  return entries;
}

function makePatternBytes(length, seed) {
  const out = new Uint8Array(length);
  let x = (seed >>> 0) || 1;
  for (let i = 0; i < length; i++) {
    x = (Math.imul(x, 1664525) + 1013904223) >>> 0;
    out[i] = x >>> 24;
  }
  return out;
}

test("multi-segment incremental CRC/Blob prep matches zlib.crc32 and reuses untouched tail after in-place head patch", async () => {
  const blobCalls = [];
  class CountingBlob extends Blob {
    constructor(parts, opts) {
      super(parts, opts);
      blobCalls.push({ partsCount: parts.length, type: opts?.type || "", size: this.size });
    }
  }
  const posted = [];
  const { fs, api } = loadBrowserFS({
    Blob: CountingBlob,
    MessageChannel,
    performance,
    __amdlWorkerPost(msg) { posted.push(msg); },
  });
  await api.ready;
  api.setMusicDirectory(null, "none", true);

  await callAsync(fs.mkdir, "/amdl/music/Album", 0o755);

  // 1) 4.5 MiB track spanning 18 pages (2 Blob segments: 4 MiB + 0.5 MiB), committed via temp rename.
  const trackBytes = makePatternBytes(4 * 1024 * 1024 + 512 * 1024 + 37, 0x12345678);
  const tmpTrack = "/amdl/temp/01.m4a.part";
  const finalTrack = "/amdl/music/Album/01.m4a";
  let fd = await callAsync(fs.open, tmpTrack, fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, trackBytes);
  await callAsync(fs.close, fd);
  assert.equal(blobCalls.length, 0, "temp writes must not build ZIP Blobs");

  await callAsync(fs.rename, tmpTrack, finalTrack);
  // Wait for background MessageChannel-driven prep to finish both 4 MiB segments.
  for (let i = 0; i < 30 && blobCalls.length < 2; i++) {
    await new Promise(r => setTimeout(r, 5));
  }
  assert.equal(blobCalls.length, 2, "expected 2 prebuilt segment Blobs for 4.5 MiB track");
  assert.equal(blobCalls[0].size, 4 * 1024 * 1024);
  assert.equal(blobCalls[1].size, 512 * 1024 + 37);

  // 2) Simulate album ReplayGain in-place head patch on the first 4 KiB (page 0 of segment 0).
  const patch = makePatternBytes(4096, 0xdeadbeef);
  const patchedExpected = trackBytes.slice();
  patchedExpected.set(patch, 0);
  const beforePatchBlobs = blobCalls.length;
  fd = await callAsync(fs.open, finalTrack, fs.constants.O_RDWR, 0o644);
  await callAsync(fs.write, fd, patch, 0, patch.length, 0);
  await callAsync(fs.close, fd);
  for (let i = 0; i < 30 && blobCalls.length < beforePatchBlobs + 1; i++) {
    await new Promise(r => setTimeout(r, 5));
  }
  // Only segment 0 (4 MiB) should have been rebuilt; segment 1 (untouched tail) must be reused.
  assert.equal(blobCalls.length, beforePatchBlobs + 1);
  assert.equal(blobCalls.at(-1).size, 4 * 1024 * 1024);

  // 3) Include an exact 512 KiB boundary file, a 0-byte file, and a full-rewrite replacement track.
  const exactBytes = makePatternBytes(512 * 1024, 0xabcdef01);
  fd = await callAsync(fs.open, "/amdl/music/Album/02.m4a", fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, exactBytes);
  await callAsync(fs.close, fd);

  fd = await callAsync(fs.open, "/amdl/music/Album/02.lrc", fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  await callAsync(fs.close, fd);

  const replacedOld = makePatternBytes(300 * 1024, 0x11111111);
  const replacedNew = makePatternBytes(300 * 1024 + 123, 0x22222222);
  fd = await callAsync(fs.open, "/amdl/music/Album/03.flac", fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, replacedOld);
  await callAsync(fs.close, fd);
  fd = await callAsync(fs.open, "/amdl/temp/03.flac.part", fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, replacedNew);
  await callAsync(fs.close, fd);
  await callAsync(fs.rename, "/amdl/temp/03.flac.part", "/amdl/music/Album/03.flac");

  // Wait briefly for remaining background preps, then trigger finishJob.
  await new Promise(r => setTimeout(r, 30));
  const beforeZipBlobs = blobCalls.length;
  api.finishJob("album-rg", "Album With RG", [
    "/amdl/music/Album/01.m4a",
    "/amdl/music/Album/02.m4a",
    "/amdl/music/Album/03.flac",
  ]);
  await api.flush();

  // Only the outer application/zip Blob should be created at finishJob when all files are prepped.
  const afterBlobs = blobCalls.slice(beforeZipBlobs);
  assert.equal(afterBlobs.length, 1);
  assert.equal(afterBlobs[0].type, "application/zip");

  const zipMsg = posted.find(m => m.type === "fs-zip-ready" && m.id === "album-rg");
  assert.ok(zipMsg);
  const entries = parseStoreZip(await zipMsg.blob.arrayBuffer());
  const byName = new Map(entries.map(e => [e.name, e]));
  assert.deepEqual([...byName.keys()].sort(), [
    "Album/01.m4a",
    "Album/02.lrc",
    "Album/02.m4a",
    "Album/03.flac",
  ]);

  for (const [name, expected] of [
    ["Album/01.m4a", patchedExpected],
    ["Album/02.m4a", exactBytes],
    ["Album/02.lrc", new Uint8Array(0)],
    ["Album/03.flac", replacedNew],
  ]) {
    const entry = byName.get(name);
    assert.equal(entry.size, expected.byteLength, `size for ${name}`);
    assert.equal(entry.crc, zlib.crc32(expected) >>> 0, `CRC-32 for ${name}`);
    assert.deepEqual(entry.payload, expected, `payload bytes for ${name}`);
  }
});

test("iPhone ZIP warm-up and retries do not pin a second copy of completed tracks", async () => {
  const microtasks = [];
  let segmentBytes = 0;
  const posted = [];
  const { fs, api } = loadBrowserFS({
    __amdlDeferZipBlobs: true,
    queueMicrotask(fn) { microtasks.push(fn); },
    Blob: class extends Blob {
      constructor(parts, opts) {
        super(parts, opts);
        if (!this.type) segmentBytes += this.size;
      }
    },
    __amdlWorkerPost(msg) { posted.push(msg); },
  });
  await api.ready;
  const path = "/amdl/music/track.m4a";
  const payload = makePatternBytes(4 * 1024 * 1024 + 37, 7);
  const fd = await callAsync(fs.open, path, fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, payload);
  await callAsync(fs.close, fd);
  for (const run of microtasks) await run();
  assert.equal(segmentBytes, 0, "background prep should only hash pages");

  api.finishJob("phone", "Album", [path]);
  await api.flush();
  assert.equal(segmentBytes, payload.length);
  api.downloadJob("phone");
  await api.flush();
  assert.equal(segmentBytes, 2 * payload.length, "retry must not reuse live file Blobs");
  assert.equal(posted.length, 2);
  for (const msg of posted) {
    const [entry] = parseStoreZip(await msg.blob.arrayBuffer());
    assert.equal(entry.crc, zlib.crc32(payload) >>> 0);
    assert.deepEqual(entry.payload, payload);
  }
});

test("iOS ZIP retries reuse completed media instead of copying the album again", async () => {
  const posted = [];
  const bytes = makePatternBytes(8 * 1024 * 1024 + 37, 11);
  let fromArrays = 0;
  class TestBlob extends Blob {
    constructor(parts, opts) {
      super(parts, opts);
      for (const part of parts) if (ArrayBuffer.isView(part)) fromArrays += part.byteLength;
    }
  }
  const { fs, api } = loadBrowserFS({
    __amdlDeferZipBlobs: true,
    __amdlWorkerPost(msg) { posted.push(msg); },
    Blob: TestBlob,
    FileReaderSync: class {
      readAsArrayBuffer() { throw new Error("ZIP should not read back immutable file data"); }
    },
  });
  await api.ready;
  const file = "/amdl/music/large.m4a";
  const fd = await callAsync(fs.open, file, 66, 0o644);
  fs.writeSync(fd, bytes);
  await callAsync(fs.close, fd);
  api.finishJob("album", "Album", [file]);
  await api.flush();
  api.downloadJob("album");
  await api.flush();
  assert.equal(posted.length, 2);
  for (const { blob } of posted) {
    const [entry] = parseStoreZip(await blob.arrayBuffer());
    assert.equal(entry.crc, zlib.crc32(bytes) >>> 0);
    assert.deepEqual(entry.payload, bytes);
  }
  assert.ok(fromArrays < bytes.length + 4096, `materialized ${fromArrays} bytes from arrays`);
});

test("truncate and sparse writes invalidate cached CRCs and Blobs cleanly", async () => {
  const posted = [];
  const { fs, api } = loadBrowserFS({
    MessageChannel,
    performance,
    __amdlWorkerPost(msg) { posted.push(msg); },
  });
  await api.ready;
  api.setMusicDirectory(null, "none", true);

  const filePath = "/amdl/music/sparse.m4a";
  const initial = makePatternBytes(600 * 1024, 0x99887766);
  let fd = await callAsync(fs.open, filePath, fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, initial);
  await callAsync(fs.close, fd);
  await new Promise(r => setTimeout(r, 20));

  // Shrink mid-page, then extend past another page boundary, then write across a sparse gap.
  await callAsync(fs.truncate, filePath, 300 * 1024 + 5);
  await callAsync(fs.truncate, filePath, 700 * 1024);
  const tail = makePatternBytes(1024, 0x55443322);
  fd = await callAsync(fs.open, filePath, fs.constants.O_RDWR, 0o644);
  await callAsync(fs.write, fd, tail, 0, tail.length, 900 * 1024);
  await callAsync(fs.close, fd);

  const expected = new Uint8Array(900 * 1024 + 1024);
  expected.set(initial.subarray(0, 300 * 1024 + 5), 0);
  expected.set(tail, 900 * 1024);

  api.finishJob("sparse-job", "Sparse", [filePath]);
  await api.flush();

  const zipMsg = posted.find(m => m.type === "fs-zip-ready" && m.id === "sparse-job");
  const entries = parseStoreZip(await zipMsg.blob.arrayBuffer());
  assert.equal(entries.length, 1);
  assert.equal(entries[0].size, expected.byteLength);
  assert.equal(entries[0].crc, zlib.crc32(expected) >>> 0);
  assert.deepEqual(entries[0].payload, expected);
});

test("granted directory mode skips background ZIP Blob prebuilding and still exports if forgotten later", async () => {
  const blobCalls = [];
  class CountingBlob extends Blob {
    constructor(parts, opts) {
      super(parts, opts);
      blobCalls.push({ type: opts?.type || "", size: this.size });
    }
  }
  const downloads = [];
  const dir = {
    name: "music",
    async getFileHandle() {
      return { createWritable: async () => ({ async write() {}, async close() {} }) };
    },
  };
  const { fs, api } = loadBrowserFS({
    Blob: CountingBlob,
    MessageChannel,
    performance,
    window: { showDirectoryPicker: async () => dir, addEventListener() {} },
    document: {
      addEventListener() {},
      body: { appendChild() {} },
      createElement() { return { style: {}, click() { downloads.push([this.download, this.href]); } }; },
    },
    URL: { createObjectURL(blob) { return blob; }, revokeObjectURL() {} },
    setTimeout() {},
  });
  await api.ready;
  await api.pickMusicDirectory();

  const payload = makePatternBytes(300 * 1024, 0x77777777);
  const fd = await callAsync(fs.open, "/amdl/music/direct.m4a", fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, payload);
  await callAsync(fs.close, fd);
  await api.flush();
  await new Promise(r => setTimeout(r, 20));
  assert.equal(blobCalls.length, 0, "directory-granted mode must not prebuild ZIP Blobs");

  await api.forgetMusicDirectory();
  api.finishJob("after-forget", "After Forget", ["/amdl/music/direct.m4a"]);
  await api.flush();
  assert.equal(downloads.length, 1);
  const entries = parseStoreZip(await downloads[0][1].arrayBuffer());
  assert.equal(entries.length, 1);
  assert.equal(entries[0].crc, zlib.crc32(payload) >>> 0);
  assert.deepEqual(entries[0].payload, payload);
});

test("finishJob settles cleanly when MessageChannel yield fires during ZIP prep", async () => {
  const posted = [];
  let now = 0;
  const { fs, api } = loadBrowserFS({
    MessageChannel,
    performance: { now() { now += 20; return now; } },
    __amdlWorkerPost(msg) { posted.push(msg); },
  });
  await api.ready;
  api.setMusicDirectory(null, "none", true);

  const filePath = "/amdl/music/yield-test.m4a";
  const payload = makePatternBytes(600 * 1024, 0x33445566);
  const fd = await callAsync(fs.open, filePath, fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  fs.writeSync(fd, payload);
  await callAsync(fs.close, fd);

  api.finishJob("yield-job", "Yield", [filePath]);
  await api.flush();

  const zipMsg = posted.find(m => m.type === "fs-zip-ready" && m.id === "yield-job");
  assert.ok(zipMsg);
  const entries = parseStoreZip(await zipMsg.blob.arrayBuffer());
  assert.equal(entries.length, 1);
  assert.equal(entries[0].size, payload.byteLength);
  assert.equal(entries[0].crc, zlib.crc32(payload) >>> 0);
  assert.deepEqual(entries[0].payload, payload);
});

test("browser-fs syncs permission revocation on visibilitychange and falls back on stale handles", async () => {
  let perm = "granted";
  let picks = 0;
  const listeners = new Map();
  const stale = {
    name: "AMDL",
    async queryPermission() { return perm; },
    async requestPermission() { throw new Error("NotFoundError"); },
  };
  const fresh = {
    name: "AMDL-Fresh",
    async queryPermission() { return "granted"; },
    async requestPermission() { return "granted"; },
  };
  const doc = {
    visibilityState: "visible",
    addEventListener(type, fn) { listeners.set(type, fn); },
  };
  const { api } = loadBrowserFS({
    window: {
      showDirectoryPicker: async () => (++picks === 1 ? stale : fresh),
      addEventListener() {},
    },
    document: doc,
  });
  await api.ready;
  await api.pickMusicDirectory();
  assert.equal(api.getStatus().dirState, "granted");

  perm = "prompt";
  listeners.get("visibilitychange")();
  await new Promise(r => setTimeout(r, 0));
  assert.equal(api.getStatus().dirState, "prompt");

  await api.resumeMusicDirectory();
  assert.equal(picks, 2);
  assert.equal(api.getStatus().dirState, "granted");
  assert.equal(api.getStatus().dirName, "AMDL-Fresh");
});
