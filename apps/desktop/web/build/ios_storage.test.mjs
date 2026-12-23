import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { promisify } from "node:util";
import vm from "node:vm";
import { crc32 } from "node:zlib";

const src = readFileSync(new URL("page/browser-fs.js", import.meta.url), "utf8");
const page = 256 * 1024;
const track = "/amdl/music/01.m4a";
const second = "/amdl/music/02.flac";
const payload = () => Buffer.alloc(17 * page + 19, "0123456789abcdefg");

async function worker(navigator, directory) {
  const tasks = [], zips = [];
  const stats = { copied: 0, read: 0 };
  // Node lacks FileReaderSync. Model immutable parts and count only conversions
  // between Blob storage and typed arrays, not composition of existing Blobs.
  class TestBlob {
    constructor(parts) {
      this.bytes = Buffer.concat(parts.map(part => {
        if (part.bytes) return part.bytes;
        stats.copied += part.byteLength;
        return part;
      }));
    }
    get size() { return this.bytes.length; }
    slice(start, end) {
      const slice = new TestBlob([]);
      slice.bytes = this.bytes.subarray(start, end);
      return slice;
    }
  }
  const context = {
    navigator, crypto, TextDecoder, TextEncoder, Uint8Array, setTimeout,
    console: { ...console, warn: (_, error) => { stats.warning = error; } },
    __amdlDeferZipBlobs: true,
    __amdlWorkerPost: msg => zips.push(msg.blob.bytes),
    queueMicrotask: fn => tasks.push(fn),
    Blob: TestBlob,
    FileReaderSync: class {
      readAsArrayBuffer(blob) {
        if (stats.failRead) throw new Error("unreadable backing file");
        stats.read += blob.size;
        return Uint8Array.from(blob.bytes).buffer;
      }
    },
  };
  vm.runInNewContext(src, context);
  const api = context.__amdlFS;
  if (directory) api.setMusicDirectory(directory, "granted", true);
  await api.ready;
  const fs = Object.fromEntries(Object.entries(context.fs)
    .filter(([, fn]) => typeof fn === "function").map(([name, fn]) => [name, promisify(fn)]));
  async function save(path, bytes) {
    const fd = await fs.open(path, 66, 0o644);
    context.fs.writeSync(fd, bytes);
    await fs.close(fd);
  }
  async function read(path, pos, length) {
    const fd = await fs.open(path, 0, 0);
    const bytes = Buffer.alloc(length);
    assert.equal(await fs.read(fd, bytes, 0, length, pos), length);
    await fs.close(fd);
    return bytes;
  }
  async function warm() {
    while (tasks.length) await tasks.shift()();
  }
  return { fs, api, save, read, warm, zips, stats };
}

function checkZip(zip, expected) {
  let pos = 0;
  for (const [path, bytes] of expected) {
    assert.equal(zip.readUInt32LE(pos), 0x04034b50);
    assert.equal(zip.readUInt32LE(pos + 14), crc32(bytes));
    assert.equal(zip.readUInt32LE(pos + 18), bytes.length);
    const start = pos + 30 + zip.readUInt16LE(pos + 26);
    assert.equal(zip.toString("utf8", pos + 30, start), path.split("/").at(-1));
    assert.equal(zip.subarray(start, start + bytes.length).compare(bytes), 0);
    pos = start + bytes.length;
  }
  assert.equal(zip.readUInt32LE(pos), 0x02014b50);
}

test("seal each committed track before the album finishes; immediate export and retry use references", async () => {
  const { fs, api, save, read, warm, zips, stats } = await worker();
  const a = payload(), b = payload().fill(51);
  await save(track + ".part", a);
  await warm();
  assert.equal(stats.copied, 0);
  await fs.rename(track + ".part", track);
  await warm();
  assert.equal(stats.copied, a.length);
  assert.deepEqual(await read(track, page - 2, 4), a.subarray(page - 2, page + 2));
  assert.equal(stats.read, 4, "reads should use only the requested range of the backing Blob");
  await save(second, b);
  api.finishJob("album", "Album", [track, second]);
  await api.flush();
  await warm();
  api.downloadJob("album");
  await api.flush();
  assert.equal(zips.length, 2);
  for (const zip of zips) checkZip(zip, [[track, a], [second, b]]);
  assert.equal(stats.read, 4);
  assert.ok(stats.copied < a.length + b.length + 4096);
});

test("patched and truncated pages preserve old exports, links and sparse holes without reloading the tail", async () => {
  const { fs, api, save, warm, read, zips, stats } = await worker();
  const original = payload();
  await save(track, original);
  await warm();
  await fs.link(track, second);
  const patch = Buffer.from([1, 2, 3]);
  const fd = await fs.open(track, 2, 0);
  await fs.write(fd, patch, 0, patch.length, page - 1);
  await fs.close(fd);
  const patched = Buffer.from(original);
  patched.set(patch, page - 1);
  api.finishJob("before", "Album", [track, second]);
  await fs.truncate(track, 16 * page + 5);
  const tail = await fs.open(track, 2, 0);
  await fs.write(tail, patch, 0, patch.length, original.length);
  await fs.close(tail);
  const latest = Buffer.concat([patched, patch]);
  latest.fill(0, 16 * page + 5, original.length);
  api.finishJob("after", "Album", [track]);
  await api.flush();
  await warm();
  checkZip(zips[0], [[track, patched], [second, original]]);
  checkZip(zips[1], [[track, latest]]);
  assert.deepEqual(await read(track, page - 1, 3), patch);
  assert.deepEqual(await read(second, page - 1, 3), original.subarray(page - 1, page + 2));
  assert.ok(stats.read <= 4 * page, `read back ${stats.read} bytes`);
  assert.ok(stats.copied < original.length + 7 * page);
});

test("failed partial writes report EIO; truncate and regrow cannot expose discarded bytes", async () => {
  const { fs, api, save, read, warm, zips, stats } = await worker();
  const bytes = payload();
  await save(track, bytes);
  await warm();
  const fd = await fs.open(track, 2, 0);
  stats.failRead = true;
  await assert.rejects(fs.write(fd, Buffer.from([0]), 0, 1, 1), { code: "EIO" });
  await assert.rejects(fs.read(fd, Buffer.alloc(1), 0, 1, 0), { code: "EIO" });
  stats.failRead = false;
  await fs.ftruncate(fd, page + 7);
  await fs.ftruncate(fd, bytes.length);
  await fs.close(fd);
  bytes.fill(0, page + 7);
  api.finishJob("sparse", "Album", [track]);
  await api.flush();
  checkZip(zips[0], [[track, bytes]]);
  assert.deepEqual(await read(track, page, 14), bytes.subarray(page, page + 14));
});

function scratch(failure) {
  const stale = `${Date.now() - 86400000}-${crypto.randomUUID()}.tmp`;
  const files = new Set(["unrelated.tmp", stale]);
  const state = { files, stale, writes: 0, closes: 0, opens: 0 };
  const dir = {
    keys: () => files.keys(),
    async removeEntry(name) {
      if (name === stale && failure === "busy") throw new DOMException("busy", "NoModificationAllowedError");
      files.delete(name);
    },
    async getFileHandle(name) {
      files.add(name);
      const parts = [];
      return {
        async createSyncAccessHandle() {
          return {
            write(bytes) {
              state.writes++;
              if (failure === "short") return bytes.length - 1;
              if (failure === "quota") throw new DOMException("full", "QuotaExceededError");
              parts.push(Buffer.from(bytes));
              return bytes.length;
            },
            flush() {},
            close() { state.closes++; },
          };
        },
        async getFile() {
          const bytes = Buffer.concat(parts);
          return {
            size: bytes.length, bytes,
            slice: (start, end) => ({ size: end - start, bytes: bytes.subarray(start, end) }),
          };
        },
      };
    },
  };
  state.navigator = {
    locks: {
      async request(name, opts, callback) {
        if (state.locked && opts.ifAvailable) return callback(null);
        state.locked = true;
        try { return await callback({ name }); } finally { state.locked = false; }
      },
    },
    storage: {
      async getDirectory() {
        state.opens++;
        return { getDirectoryHandle: async () => dir };
      },
    },
  };
  return state;
}

test("granted directories bypass both OPFS and Blob sealing", async () => {
  const storage = scratch();
  const chunks = [];
  const directory = {
    getFileHandle: async () => ({
      createWritable: async () => ({ write: chunk => chunks.push(chunk), close() {} }),
    }),
  };
  const { api, save, warm, stats } = await worker(storage.navigator, directory);
  const bytes = payload();
  await save(track, bytes);
  await warm();
  await api.flush();
  assert.equal(storage.opens, 0);
  assert.equal(stats.copied, 0);
  assert.equal(Buffer.concat(chunks).compare(bytes), 0);
});

test("OPFS backing is anonymous, exclusive across tabs and used directly by ZIP retries", async () => {
  const storage = scratch();
  const { api, save, read, zips, stats } = await worker(storage.navigator);
  const bytes = payload();
  await save(track, bytes);
  api.finishJob("job", "Album", [track]);
  await api.flush();
  assert.deepEqual(await read(track, 1, 2), bytes.subarray(1, 3));
  assert.ok(!storage.files.has(storage.stale));
  assert.ok(storage.files.has("unrelated.tmp"));
  assert.equal(storage.files.size, 2);
  assert.ok(![...storage.files].some(name => name.includes("01.m4a")));
  const other = await worker(storage.navigator);
  await other.save(track, bytes);
  await other.warm();
  assert.equal(other.stats.copied, bytes.length);
  assert.equal(storage.opens, 1);
  api.downloadJob("job");
  await api.flush();
  assert.equal(storage.closes, 1);
  assert.equal(stats.read, 2);
  assert.ok(stats.copied < 4096);
  assert.equal(zips.length, 2);
  for (const zip of zips) checkZip(zip, [[track, bytes]]);
});

test("a worker can use OPFS again after the previous tab releases its lock", async () => {
  const storage = scratch();
  storage.locked = true;
  const { api, save, warm, stats, zips } = await worker(storage.navigator);
  const bytes = payload();
  await save(track, bytes);
  await warm();
  assert.equal(stats.copied, bytes.length);
  storage.locked = false;
  await save(second, bytes);
  await warm();
  assert.equal(storage.closes, 1);
  assert.equal(stats.copied, bytes.length);
  api.finishJob("job", "Album", [track, second]);
  await api.flush();
  checkZip(zips[0], [[track, bytes], [second, bytes]]);
});

test("an undeletable stale scratch file does not force new tracks into memory", async () => {
  const storage = scratch("busy");
  const { save, warm, stats } = await worker(storage.navigator);
  await save(track, payload());
  await warm();
  assert.ok(storage.files.has(storage.stale));
  assert.ok(stats.warning);
  assert.equal(storage.closes, 1);
  assert.equal(stats.copied, 0);
});

for (const failure of ["quota", "short"]) {
  test(`OPFS ${failure} write closes and removes the partial file, then seals once in memory`, async () => {
    const storage = scratch(failure);
    const { api, save, warm, zips, stats } = await worker(storage.navigator);
    const bytes = payload();
    await save(track, bytes);
    await warm();
    assert.equal(storage.writes, 1);
    assert.equal(storage.closes, 1);
    assert.deepEqual([...storage.files], ["unrelated.tmp"]);
    assert.ok(stats.warning);
    api.finishJob("job", "Album", [track]);
    await api.flush();
    api.downloadJob("job");
    await api.flush();
    assert.equal(zips.length, 2);
    for (const zip of zips) checkZip(zip, [[track, bytes]]);
    assert.ok(stats.copied < bytes.length + 4096);
    assert.equal(stats.read, 0);
  });
}
