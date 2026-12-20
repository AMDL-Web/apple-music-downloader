import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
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
  const { fs, api } = loadBrowserFS({ Uint8Array: BufferView });
  await api.ready;
  const fd = await callAsync(fs.open, "/amdl/temp/track", fs.constants.O_CREAT | fs.constants.O_RDWR, 0o644);
  const buf = new Uint8Array(32768).fill(42);
  for (let n = 0; n < 64; n++) {
    if (n % 2) fs.writeSync(fd, buf);
    else await callAsync(fs.write, fd, buf, 0, buf.length, null);
  }
  const size = 64 * buf.length;
  assert.ok(allocated < 4 * size, `allocated ${allocated} for ${size} bytes`);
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
