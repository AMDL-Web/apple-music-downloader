// Browser POSIX virtual filesystem for standalone AMDL WebAssembly App.
// Installs globalThis.fs and globalThis.process before Go's wasm_exec.js loads
// so os.* and ncruces/go-sqlite3 run transparently in the browser:
//   - /amdl/data/**  -> persisted in IndexedDB (amdl.db, Apple accounts, keys)
//   - /amdl/temp/**  -> fast in-memory scratch for decryption/muxing/tagging
//   - /amdl/music/** -> mirrored directly to a user-chosen local folder via
//                       showDirectoryPicker() when available, and exportable as
//                       uncompressed (Store) ZIP archives.
(function () {
  "use strict";

  var IDB_NAME = globalThis.__amdlDemo?.database || "amdl-browser-app-fs";
  var IDB_VERSION = 1;
  var STORE_FILES = "files";
  var STORE_META = "meta";
  var META_MUSIC_DIR_HANDLE = "musicDirHandle";

  var DATA_PREFIX = "/amdl/data";
  var MUSIC_PREFIX = "/amdl/music";

  var S_IFDIR = 0o040000;
  var S_IFREG = 0o100000;

  var O_WRONLY = 1;
  var O_RDWR = 2;
  var O_CREAT = 64;
  var O_EXCL = 128;
  var O_TRUNC = 512;
  var O_APPEND = 1024;
  var O_DIRECTORY = 65536;

  var decoder = new TextDecoder("utf-8");
  var cwd = "/amdl";
  var nextIno = 2;
  var nextFd = 3;
  var stdoutBuf = "";
  var stderrBuf = "";

  // Map<normalizedPath, Node>
  // Node = { type: "dir", ino, mode, atimeMs, mtimeMs, ctimeMs }
  //      | { type: "file", ino, mode, data: FileData, atimeMs, mtimeMs, ctimeMs }
  var nodes = new Map();
  // Incremental O(1) indexes kept in sync with nodes via putNode/delNode.
  var musicFileCount = 0;
  var openJournals = new Set();
  // Map<fd, { path, node, pos, flags }>
  var fds = new Map();

  function refreshMusicCount(path, node) {
    if (!node || node.type !== "file") return;
    var want = !node.writers && isUnder(path, MUSIC_PREFIX) && path !== MUSIC_PREFIX && !path.endsWith(".part");
    var have = !!node._musicCounted;
    if (want && !have) {
      node._musicCounted = true;
      musicFileCount++;
    } else if (!want && have) {
      node._musicCounted = false;
      musicFileCount--;
    }
  }

  function putNode(path, node) {
    var prev = nodes.get(path);
    if (prev && prev !== node) {
      if (prev._musicCounted) {
        prev._musicCounted = false;
        musicFileCount--;
      }
      openJournals.delete(path);
    }
    nodes.set(path, node);
    if (node.type === "file") {
      refreshMusicCount(path, node);
      if (isUnder(path, DATA_PREFIX) && isJournalFile(path)) {
        openJournals.add(path);
      }
    }
  }

  function delNode(path) {
    var node = nodes.get(path);
    if (!node) return;
    if (node._musicCounted) {
      node._musicCounted = false;
      musicFileCount--;
    }
    openJournals.delete(path);
    nodes.delete(path);
  }

  // A 32 KiB append must not copy the previous contents of an entire track.
  // Keep the last page small for sidecars, and materialize holes only on read.
  var PAGE = 256 * 1024;
  var shared = new WeakSet();
  class FileData {
    constructor() {
      this.pages = [];
      this.byteLength = 0;
    }

    write(src, pos) {
      for (var i = 0; i < src.length;) {
        var index = Math.floor(pos / PAGE), off = pos % PAGE;
        var n = Math.min(PAGE - off, src.length - i);
        var page = this.pages[index];
        if (!page || page.length < off + n || shared.has(page)) {
          var cap = Math.max(4096, off + n, page ? page.length * 2 : 0);
          var next = new Uint8Array(Math.min(PAGE, cap));
          if (page) next.set(page);
          page = this.pages[index] = next;
        }
        page.set(src.subarray(i, i + n), off);
        i += n;
        pos += n;
      }
      if (src.length) this.byteLength = Math.max(this.byteLength, pos);
    }

    read(dst, offset, length, pos) {
      for (var i = 0; i < length;) {
        var page = this.pages[Math.floor(pos / PAGE)], off = pos % PAGE;
        var n = Math.min(PAGE - off, length - i);
        var available = page ? Math.min(n, Math.max(0, page.length - off)) : 0;
        if (available) dst.set(page.subarray(off, off + available), offset + i);
        if (available < n) dst.fill(0, offset + i + available, offset + i + n);
        i += n;
        pos += n;
      }
    }

    truncate(length) {
      if (length < this.byteLength) {
        this.pages.length = Math.ceil(length / PAGE);
        var last = this.pages.length - 1;
        if (length % PAGE && this.pages[last]) {
          this.pages[last] = this.pages[last].slice(0, length % PAGE);
        }
      }
      this.byteLength = length;
    }

    // In-flight directory writes and ZIP exports must see a stable snapshot.
    // Only copy an existing page if another write actually touches it.
    snapshot() {
      var copy = new FileData();
      copy.byteLength = this.byteLength;
      copy.pages = this.pages.slice();
      copy.pages.forEach(page => shared.add(page));
      return copy;
    }

    *chunks() {
      for (var pos = 0; pos < this.byteLength; pos += PAGE) {
        var n = Math.min(PAGE, this.byteLength - pos);
        var page = this.pages[pos / PAGE];
        if (page && page.length >= n) yield page.subarray(0, n);
        else {
          var padded = new Uint8Array(n);
          if (page) padded.set(page);
          yield padded;
        }
      }
    }

    bytes() {
      var dst = new Uint8Array(this.byteLength);
      this.read(dst, 0, dst.length, 0);
      return dst;
    }
  }

  // Go's fsCall can complete asynchronously. Give input and the audio queue a
  // browser task during sustained media I/O, not during SQLite transactions.
  var ioStart = 0, ioBytes = 0;
  function finishIO(entry, n, callback) {
    if (typeof window !== "undefined" && typeof performance !== "undefined" &&
        (isUnder(entry.path, MUSIC_PREFIX) || isUnder(entry.path, "/amdl/temp"))) {
      var now = performance.now();
      if (!ioBytes) ioStart = now;
      ioBytes += n;
      if (ioBytes >= 65536 && now - ioStart >= 4) {
        ioBytes = 0;
        setTimeout(callback, 0, null, n);
        return;
      }
    }
    callback(null, n);
  }

  function makeErr(code, message) {
    var err = new Error(message || code);
    err.code = code;
    return err;
  }

  function normPath(raw) {
    if (typeof raw !== "string" || raw.length === 0) return "";
    var p = raw.replace(/\\/g, "/");
    if (p.charCodeAt(0) !== 47) {
      p = cwd + "/" + p;
    }
    var parts = p.split("/");
    var out = [];
    for (var i = 0; i < parts.length; i++) {
      var seg = parts[i];
      if (!seg || seg === ".") continue;
      if (seg === "..") {
        if (out.length > 0) out.pop();
      } else {
        out.push(seg);
      }
    }
    return "/" + out.join("/");
  }

  function parentDir(p) {
    if (p === "/") return "/";
    var idx = p.lastIndexOf("/");
    return idx <= 0 ? "/" : p.slice(0, idx);
  }

  function baseName(p) {
    if (p === "/") return "/";
    var idx = p.lastIndexOf("/");
    return idx < 0 ? p : p.slice(idx + 1);
  }

  function isUnder(path, prefix) {
    return path === prefix || path.indexOf(prefix + "/") === 0;
  }

  function ensureDirSync(path, mode) {
    var p = normPath(path);
    if (nodes.has(p)) {
      var existing = nodes.get(p);
      if (existing.type !== "dir") throw makeErr("ENOTDIR", "not a directory: " + p);
      return existing;
    }
    var par = parentDir(p);
    if (par !== p) ensureDirSync(par, 0o755);
    var now = Date.now();
    var node = {
      type: "dir",
      ino: nextIno++,
      mode: S_IFDIR | ((mode || 0o755) & 0o777),
      atimeMs: now,
      mtimeMs: now,
      ctimeMs: now,
    };
    nodes.set(p, node);
    return node;
  }

  function makeStat(node) {
    var isDir = node.type === "dir";
    var size = isDir ? 0 : node.data.byteLength;
    return {
      dev: 1,
      ino: node.ino,
      mode: node.mode,
      nlink: 1,
      uid: 0,
      gid: 0,
      rdev: 0,
      size: size,
      blksize: 4096,
      blocks: Math.ceil(size / 512),
      atimeMs: node.atimeMs,
      mtimeMs: node.mtimeMs,
      ctimeMs: node.ctimeMs,
      isDirectory: function () {
        return isDir;
      },
      isFile: function () {
        return !isDir;
      },
      isSymbolicLink: function () {
        return false;
      },
    };
  }

  // Bootstrap root and standard AMDL directories.
  ensureDirSync("/", 0o755);
  ensureDirSync("/amdl", 0o755);
  ensureDirSync("/amdl/data", 0o755);
  ensureDirSync("/amdl/cache", 0o755);
  ensureDirSync("/amdl/logs", 0o755);
  ensureDirSync("/amdl/temp", 0o755);
  ensureDirSync("/amdl/music", 0o755);
  ensureDirSync("/tmp", 0o777);

  // ---- IndexedDB persistence for /amdl/data/** and FileSystemDirectoryHandle ----
  var idb = null;
  var dirtyFiles = new Set();
  var deletedFiles = new Set();
  var persistedJournals = new Set();
  var fastFlushTimer = null;
  var dbFlushTimer = null;
  var dbDeferSince = 0;
  var pendingTransactions = new Set();
  var FAST_FLUSH_DELAY_MS = 120;
  var DB_FLUSH_DELAY_MS = 2500;
  var JOURNAL_DEFER_MS = 150;
  var MAX_JOURNAL_DEFER_MS = 5000;
  var musicDirHandle = null;
  var musicDirState = "none"; // "none" | "prompt" | "granted" | "unsupported"
  var dirSupportedOverride = null;
  var listeners = new Set();

  var emitPending = false;
  function emitChange() {
    if (!listeners.size || emitPending) return;
    emitPending = true;
    var flushEmit = function () {
      emitPending = false;
      if (!listeners.size) return;
      var snap = getSummaryStatus();
      listeners.forEach(function (fn) {
        try {
          fn(snap);
        } catch (_) {}
      });
    };
    if (typeof queueMicrotask === "function") queueMicrotask(flushEmit);
    else Promise.resolve().then(flushEmit);
  }

  function openIDB() {
    if (typeof indexedDB === "undefined") {
      if (globalThis.__amdlDemo) return Promise.reject(new Error("IndexedDB unavailable"));
      return Promise.resolve(null);
    }
    return new Promise(function (resolve, reject) {
      try {
        var req = indexedDB.open(IDB_NAME, IDB_VERSION);
        req.onupgradeneeded = function () {
          var db = req.result;
          if (!db.objectStoreNames.contains(STORE_FILES)) {
            db.createObjectStore(STORE_FILES);
          }
          if (!db.objectStoreNames.contains(STORE_META)) {
            db.createObjectStore(STORE_META);
          }
        };
        req.onsuccess = function () {
          resolve(req.result);
        };
        req.onerror = function () {
          reject(req.error);
        };
      } catch (error) {
        reject(error);
      }
    });
  }

  function hydrateFromIDB() {
    return openIDB().then(function (db) {
      idb = db;
      if (!db) {
        if (dirSupportedOverride === null) {
          musicDirState = typeof window !== "undefined" && typeof window.showDirectoryPicker === "function" ? "none" : "unsupported";
        }
        return;
      }
      var filesPromise = new Promise(function (resolve, reject) {
        try {
          var tx = db.transaction(STORE_FILES, "readonly");
          tx.oncomplete = resolve;
          tx.onabort = () => reject(tx.error || new Error("Failed to load browser storage"));
          var store = tx.objectStore(STORE_FILES);
          var cursorReq = store.openCursor();
          cursorReq.onsuccess = function () {
            var cur = cursorReq.result;
            if (!cur) return;
            var p = normPath(String(cur.key));
            var rec = cur.value;
            if (p && rec && rec.data) {
              ensureDirSync(parentDir(p), 0o755);
              var bytes = rec.data instanceof Uint8Array ? rec.data : new Uint8Array(rec.data);
              var now = rec.mtimeMs || Date.now();
              var data = new FileData();
              data.write(bytes, 0);
              putNode(p, {
                type: "file",
                ino: nextIno++,
                mode: S_IFREG | ((rec.mode || 0o644) & 0o777),
                data: data,
                atimeMs: now,
                mtimeMs: now,
                ctimeMs: now,
              });
              if (isJournalFile(p)) persistedJournals.add(p);
            }
            cur.continue();
          };
        } catch (error) {
          reject(error);
        }
      });

      var metaPromise = new Promise(function (resolve) {
        if (dirSupportedOverride !== null) {
          resolve();
          return;
        }
        if (typeof window === "undefined" || typeof window.showDirectoryPicker !== "function") {
          musicDirState = "unsupported";
          resolve();
          return;
        }
        try {
          var tx = db.transaction(STORE_META, "readonly");
          var req = tx.objectStore(STORE_META).get(META_MUSIC_DIR_HANDLE);
          req.onsuccess = function () {
            var handle = req.result;
            if (!handle) {
              musicDirState = "none";
              resolve();
              return;
            }
            musicDirHandle = handle;
            if (typeof handle.queryPermission === "function") {
              handle
                .queryPermission({ mode: "readwrite" })
                .then(function (perm) {
                  musicDirState = perm === "granted" ? "granted" : "prompt";
                  resolve();
                })
                .catch(function () {
                  musicDirState = "prompt";
                  resolve();
                });
            } else {
              musicDirState = "prompt";
              resolve();
            }
          };
          req.onerror = function () {
            musicDirState = "none";
            resolve();
          };
        } catch (_) {
          musicDirState = "none";
          resolve();
        }
      });

      return Promise.all([filesPromise, metaPromise]).then(function () {
        emitChange();
      });
    });
  }

  function isJournalFile(path) {
    return path.endsWith("-journal") || path.endsWith("-wal") || path.endsWith("-shm");
  }

  function isDeferredDataFile(path) {
    return isJournalFile(path) ||
      path === DATA_PREFIX + "/amdl.db" ||
      isUnder(path, DATA_PREFIX + "/logs");
  }

  function hasOpenJournal() {
    return openJournals.size > 0;
  }

  function markPersist(path, deleted) {
    if (!isUnder(path, DATA_PREFIX) || path === DATA_PREFIX) return;
    if (deleted) {
      dirtyFiles.delete(path);
      if (!isJournalFile(path) || persistedJournals.has(path)) {
        deletedFiles.add(path);
      } else {
        deletedFiles.delete(path);
      }
    } else {
      deletedFiles.delete(path);
      dirtyFiles.add(path);
    }
    scheduleFlush(path);
  }

  function scheduleFlush(path) {
    if (!idb) return;
    if (path && isDeferredDataFile(path)) {
      if (dbFlushTimer !== null) return;
      dbFlushTimer = setTimeout(function () {
        dbFlushTimer = null;
        flushDeferredBackground();
      }, DB_FLUSH_DELAY_MS);
      return;
    }
    if (fastFlushTimer !== null) return;
    fastFlushTimer = setTimeout(function () {
      fastFlushTimer = null;
      flushIDB({ deferred: false }).catch(error => console.error("AMDL storage write failed", error));
    }, FAST_FLUSH_DELAY_MS);
  }

  function flushDeferredBackground() {
    if (!idb) return;
    if (hasOpenJournal()) {
      var now = Date.now();
      if (!dbDeferSince) dbDeferSince = now;
      if (now - dbDeferSince < MAX_JOURNAL_DEFER_MS) {
        if (dbFlushTimer === null) {
          dbFlushTimer = setTimeout(function () {
            dbFlushTimer = null;
            flushDeferredBackground();
          }, JOURNAL_DEFER_MS);
        }
        return;
      }
    }
    dbDeferSince = 0;
    flushIDB({ deferred: true, fast: false }).catch(error => console.error("AMDL storage write failed", error));
  }

  function saveBackground() {
    if (fastFlushTimer !== null) {
      clearTimeout(fastFlushTimer);
      fastFlushTimer = null;
    }
    if (dbFlushTimer !== null) {
      clearTimeout(dbFlushTimer);
      dbFlushTimer = null;
    }
    dbDeferSince = 0;
    flushIDB().catch(error => console.error("AMDL storage write failed", error));
  }

  async function flushIDB(opts) {
    if (!idb) return;
    var includeFast = !opts || opts.fast !== false;
    var includeDeferred = !opts || opts.deferred !== false;
    if (includeFast && includeDeferred) {
      if (fastFlushTimer !== null) {
        clearTimeout(fastFlushTimer);
        fastFlushTimer = null;
      }
      if (dbFlushTimer !== null) {
        clearTimeout(dbFlushTimer);
        dbFlushTimer = null;
      }
      dbDeferSince = 0;
    }
    var want = function (p) {
      return isDeferredDataFile(p) ? includeDeferred : includeFast;
    };
    var toPut = [];
    var toDel = [];
    for (var p of Array.from(dirtyFiles)) {
      if (want(p)) {
        dirtyFiles.delete(p);
        toPut.push(p);
      }
    }
    for (var d of Array.from(deletedFiles)) {
      if (want(d)) {
        deletedFiles.delete(d);
        toDel.push(d);
      }
    }
    if (!toPut.length && !toDel.length) return Promise.all(pendingTransactions);

    var write = new Promise(function (resolve, reject) {
      try {
        var tx = idb.transaction(STORE_FILES, "readwrite");
        tx.onabort = () => reject(tx.error || new Error("Failed to save browser storage"));
        var store = tx.objectStore(STORE_FILES);
        var addedJournals = [];
        var removedJournals = [];
        for (var i = 0; i < toDel.length; i++) {
          store.delete(toDel[i]);
          if (isJournalFile(toDel[i])) removedJournals.push(toDel[i]);
        }
        for (var j = 0; j < toPut.length; j++) {
          var p = toPut[j];
          var node = nodes.get(p);
          if (node && node.type === "file") {
            store.put(
              {
                data: node.data.bytes(),
                mtimeMs: node.mtimeMs,
                mode: node.mode & 0o777,
              },
              p
            );
            if (isJournalFile(p)) addedJournals.push(p);
          }
        }
        tx.oncomplete = function () {
          for (var a = 0; a < addedJournals.length; a++) persistedJournals.add(addedJournals[a]);
          for (var r = 0; r < removedJournals.length; r++) persistedJournals.delete(removedJournals[r]);
          resolve();
        };
      } catch (error) {
        if (tx) tx.abort();
        reject(error);
      }
    });
    pendingTransactions.add(write);
    try {
      await write;
    } catch (error) {
      // Preserve the latest operation for a later retry, not the stale snapshot.
      for (var path of toPut.concat(toDel)) {
        (nodes.has(path) ? dirtyFiles : deletedFiles).add(path);
      }
      throw error;
    } finally {
      pendingTransactions.delete(write);
    }
  }

  if (typeof window !== "undefined") {
    window.addEventListener("pagehide", function () {
      saveBackground();
    });
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "hidden") saveBackground();
    });
  }

  // ---- Mirror /amdl/music/** into user-granted local folder (Chromium) ----
  function sanitizeSegment(seg) {
    var clean = seg.replace(/[<>:"/\\|?*\x00-\x1f]/g, "_").replace(/[. ]+$/, "");
    return clean || "_";
  }

  function musicOutput(path, node) {
    // A Go staging file can be closed and reopened before its final rename.
    // Never publish it, even on permission recovery or a manual ZIP export.
    return node && node.type === "file" && !node.writers &&
      isUnder(path, MUSIC_PREFIX) && path !== MUSIC_PREFIX && !path.endsWith(".part");
  }

  var mirrors = Promise.resolve();
  var pendingWrites = 0;
  var mirrorErrors = new Map();

  async function writeLocal(dir, path, data) {
    var parts = path.slice(MUSIC_PREFIX.length + 1).split("/").map(sanitizeSegment);
    for (var i = 0; i < parts.length - 1; i++) {
      dir = await dir.getDirectoryHandle(parts[i], { create: true });
    }
    var handle = await dir.getFileHandle(parts.at(-1), { create: true });
    var writable = await handle.createWritable();
    try {
      for (var chunk of data.chunks()) await writable.write(chunk);
      await writable.close();
    } catch (error) {
      try { await writable.abort(); } catch (_) { /* Already closed. */ }
      throw error;
    }
  }

  function queueMirror(path, node) {
    if (!musicDirHandle || musicDirState !== "granted") return;
    var dir = musicDirHandle;
    var data = node.data.snapshot();
    pendingWrites++;
    // Serial commits prevent an older write closing over a newer replacement.
    mirrors = mirrors.then(async function () {
      try {
        await writeLocal(dir, path, data);
        if (dir === musicDirHandle) mirrorErrors.delete(path);
      } catch (error) {
        if (dir === musicDirHandle) mirrorErrors.set(path, error);
      } finally {
        if (--pendingWrites === 0) emitChange();
      }
    });
  }

  function mirrorToLocalFolder(path) {
    var node = nodes.get(path);
    if (!musicOutput(path, node)) return;
    queueMirror(path, node);
    emitChange();
  }

  function syncDirectory() {
    mirrorErrors.clear();
    nodes.forEach(function (node, path) {
      if (musicOutput(path, node)) queueMirror(path, node);
    });
    emitChange();
    return getStatus();
  }

  async function flush() {
    await flushIDB();
    while (pendingWrites) await mirrors;
    await deliveries;
    if (deliveryErrors.size) throw deliveryErrors.values().next().value;
    if (mirrorErrors.size) throw mirrorErrors.values().next().value;
  }

  function listMusicFiles() {
    var out = [];
    nodes.forEach(function (node, p) {
      if (musicOutput(p, node)) {
        out.push({
          path: p,
          relPath: p.slice(MUSIC_PREFIX.length + 1),
          size: node.data.byteLength,
          mtimeMs: node.mtimeMs,
        });
      }
    });
    out.sort(function (a, b) {
      return a.relPath < b.relPath ? -1 : a.relPath > b.relPath ? 1 : 0;
    });
    return out;
  }

  // ---- Minimal uncompressed (Store) ZIP builder (RFC / PKWARE APPNOTE) ----
  // Slice-by-4 CRC-32 tables avoid byte-by-byte loops during multi-MB track export.
  var crcTables = (function () {
    var t0 = new Uint32Array(256);
    var t1 = new Uint32Array(256);
    var t2 = new Uint32Array(256);
    var t3 = new Uint32Array(256);
    for (var n = 0; n < 256; n++) {
      var c = n;
      for (var k = 0; k < 8; k++) {
        c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
      }
      t0[n] = c >>> 0;
    }
    for (var i = 0; i < 256; i++) {
      t1[i] = ((t0[i] >>> 8) ^ t0[t0[i] & 0xff]) >>> 0;
      t2[i] = ((t1[i] >>> 8) ^ t0[t1[i] & 0xff]) >>> 0;
      t3[i] = ((t2[i] >>> 8) ^ t0[t2[i] & 0xff]) >>> 0;
    }
    return [t0, t1, t2, t3];
  })();

  function updateCRC(c, bytes) {
    var t0 = crcTables[0], t1 = crcTables[1], t2 = crcTables[2], t3 = crcTables[3];
    var i = 0;
    var len = bytes.length;
    for (; i + 4 <= len; i += 4) {
      c ^= bytes[i] | (bytes[i + 1] << 8) | (bytes[i + 2] << 16) | (bytes[i + 3] << 24);
      c = (t3[c & 0xff] ^ t2[(c >>> 8) & 0xff] ^ t1[(c >>> 16) & 0xff] ^ t0[c >>> 24]) >>> 0;
    }
    for (; i < len; i++) {
      c = t0[(c ^ bytes[i]) & 0xff] ^ (c >>> 8);
    }
    return c >>> 0;
  }

  async function buildStoreZip(entries) {
    var encoder = new TextEncoder();
    var localParts = [];
    var centralParts = [];
    var offset = 0;
    var budget = Date.now();
    if (entries.length > 65535) throw new Error("Too many files for ZIP32");

    for (var i = 0; i < entries.length; i++) {
      var nameBytes = encoder.encode(entries[i].name);
      var data = entries[i].data;
      var size = data.byteLength;
      if (nameBytes.length > 65535 || offset + size + 30 + nameBytes.length > 0xffffffff) {
        throw new Error("Files exceed ZIP32 limits");
      }
      var crc = 0xffffffff;
      var parts = [];
      for (var chunk of data.chunks()) {
        crc = updateCRC(crc, chunk);
        parts.push(chunk);
        if (Date.now() - budget >= 5) {
          await new Promise(resolve => setTimeout(resolve, 0));
          budget = Date.now();
        }
      }
      crc = (crc ^ 0xffffffff) >>> 0;

      var lh = new Uint8Array(30 + nameBytes.byteLength);
      var ldv = new DataView(lh.buffer);
      ldv.setUint32(0, 0x04034b50, true);
      ldv.setUint16(4, 20, true);
      ldv.setUint16(6, 0x0800, true); // UTF-8 filename flag
      ldv.setUint16(8, 0, true); // Store (no compression)
      ldv.setUint16(10, 0, true);
      ldv.setUint16(12, 0x5421, true);
      ldv.setUint32(14, crc, true);
      ldv.setUint32(18, size, true);
      ldv.setUint32(22, size, true);
      ldv.setUint16(26, nameBytes.byteLength, true);
      ldv.setUint16(28, 0, true);
      lh.set(nameBytes, 30);

      localParts.push(lh, new Blob(parts));

      var ch = new Uint8Array(46 + nameBytes.byteLength);
      var cdv = new DataView(ch.buffer);
      cdv.setUint32(0, 0x02014b50, true);
      cdv.setUint16(4, 20, true);
      cdv.setUint16(6, 20, true);
      cdv.setUint16(8, 0x0800, true);
      cdv.setUint16(10, 0, true);
      cdv.setUint16(12, 0, true);
      cdv.setUint16(14, 0x5421, true);
      cdv.setUint32(16, crc, true);
      cdv.setUint32(20, size, true);
      cdv.setUint32(24, size, true);
      cdv.setUint16(28, nameBytes.byteLength, true);
      cdv.setUint16(30, 0, true);
      cdv.setUint16(32, 0, true);
      cdv.setUint16(34, 0, true);
      cdv.setUint16(36, 0, true);
      cdv.setUint32(38, 0, true);
      cdv.setUint32(42, offset, true);
      ch.set(nameBytes, 46);
      centralParts.push(ch);

      offset += lh.byteLength + size;
    }

    var cdSize = 0;
    for (var j = 0; j < centralParts.length; j++) {
      cdSize += centralParts[j].byteLength;
    }
    var eocd = new Uint8Array(22);
    var edv = new DataView(eocd.buffer);
    edv.setUint32(0, 0x06054b50, true);
    edv.setUint16(4, 0, true);
    edv.setUint16(6, 0, true);
    edv.setUint16(8, entries.length, true);
    edv.setUint16(10, entries.length, true);
    edv.setUint32(12, cdSize, true);
    edv.setUint32(16, offset, true);
    edv.setUint16(20, 0, true);

    if (offset + cdSize + eocd.byteLength > 0xffffffff) throw new Error("Files exceed ZIP32 limits");
    return new Blob(localParts.concat(centralParts, eocd), { type: "application/zip" });
  }

  function triggerDownload(blob, filename, jobId) {
    if (typeof document === "undefined") {
      if (typeof globalThis.__amdlWorkerPost === "function") {
        globalThis.__amdlWorkerPost({ type: "fs-zip-ready", id: jobId || "", filename: filename, blob: blob });
      }
      return;
    }
    var url = URL.createObjectURL(blob);
    var a = document.createElement("a");
    a.href = url;
    a.download = filename;
    a.style.display = "none";
    document.body.appendChild(a);
    a.click();
    setTimeout(function () {
      if (a.parentNode) a.parentNode.removeChild(a);
      URL.revokeObjectURL(url);
    }, 1000);
  }

  // ---- POSIX fs implementation consumed by Go's syscall/fs_js.go ----
  function writeConsole(fd, buf) {
    var chunk = decoder.decode(buf);
    if (fd === 2) {
      stderrBuf += chunk;
      var nl2 = stderrBuf.lastIndexOf("\n");
      if (nl2 !== -1) {
        console.warn(stderrBuf.substring(0, nl2));
        stderrBuf = stderrBuf.substring(nl2 + 1);
      }
    } else {
      stdoutBuf += chunk;
      var nl = stdoutBuf.lastIndexOf("\n");
      if (nl !== -1) {
        console.log(stdoutBuf.substring(0, nl));
        stdoutBuf = stdoutBuf.substring(nl + 1);
      }
    }
    return buf.length;
  }

  var posixFS = {
    constants: {
      O_WRONLY: O_WRONLY,
      O_RDWR: O_RDWR,
      O_CREAT: O_CREAT,
      O_TRUNC: O_TRUNC,
      O_APPEND: O_APPEND,
      O_EXCL: O_EXCL,
      O_DIRECTORY: O_DIRECTORY,
    },

    writeSync: function (fd, buf) {
      if (fd === 1 || fd === 2) return writeConsole(fd, buf);
      var entry = fds.get(fd);
      if (!entry || entry.node.type !== "file") throw makeErr("EBADF", "bad file descriptor");
      var src = buf instanceof Uint8Array ? buf : new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
      var pos = entry.flags & O_APPEND ? entry.node.data.byteLength : entry.pos;
      var end = pos + src.byteLength;
      entry.node.data.write(src, pos);
      entry.pos = end;
      entry.node.mtimeMs = Date.now();
      entry.node.ctimeMs = entry.node.mtimeMs;
      entry.dirty = true;
      markPersist(entry.path, false);
      return src.byteLength;
    },

    open: function (rawPath, flags, mode, callback) {
      try {
        var p = normPath(rawPath);
        if (!p) return callback(makeErr("ENOENT", "empty path"));
        var node = nodes.get(p);
        var create = (flags & O_CREAT) !== 0;
        var excl = (flags & O_EXCL) !== 0;
        var trunc = (flags & O_TRUNC) !== 0;
        var wantDir = (flags & O_DIRECTORY) !== 0;

        var created = !node;
        if (!node) {
          if (!create) return callback(makeErr("ENOENT", "no such file or directory: " + p));
          var par = parentDir(p);
          var parNode = nodes.get(par);
          if (!parNode) return callback(makeErr("ENOENT", "no such parent directory: " + par));
          if (parNode.type !== "dir") return callback(makeErr("ENOTDIR", "parent is not a directory: " + par));
          var now = Date.now();
          node = {
            type: "file",
            ino: nextIno++,
            mode: S_IFREG | ((mode || 0o644) & 0o777),
            data: new FileData(),
            atimeMs: now,
            mtimeMs: now,
            ctimeMs: now,
          };
          putNode(p, node);
          markPersist(p, false);
        } else {
          if (create && excl) return callback(makeErr("EEXIST", "file exists: " + p));
          if (wantDir && node.type !== "dir") return callback(makeErr("ENOTDIR", "not a directory: " + p));
          if (node.type === "dir" && ((flags & O_WRONLY) !== 0 || (flags & O_RDWR) !== 0 || trunc)) {
            return callback(makeErr("EISDIR", "illegal operation on a directory: " + p));
          }
          if (trunc && node.type === "file") {
            node.data = new FileData();
            node.mtimeMs = Date.now();
            node.ctimeMs = node.mtimeMs;
            markPersist(p, false);
          }
        }

        var fd = nextFd++;
        var writer = node.type === "file" && !!(flags & (O_WRONLY | O_RDWR));
        if (writer) {
          node.writers = (node.writers || 0) + 1;
          refreshMusicCount(p, node);
        }
        fds.set(fd, {
          path: p,
          node: node,
          pos: flags & O_APPEND && node.type === "file" ? node.data.byteLength : 0,
          flags: flags,
          writer: writer,
          dirty: created || trunc,
        });
        callback(null, fd);
      } catch (err) {
        callback(err);
      }
    },

    close: function (fd, callback) {
      if (fd <= 2) return callback(null);
      var entry = fds.get(fd);
      if (!entry) return callback(makeErr("EBADF", "bad file descriptor"));
      fds.delete(fd);
      if (entry.writer) entry.node.writers--;
      if (nodes.get(entry.path) === entry.node) {
        if (entry.writer) refreshMusicCount(entry.path, entry.node);
        if (entry.dirty) {
          markPersist(entry.path, false);
          entry.node.pendingClose = true;
        }
        if (!entry.node.writers && entry.node.pendingClose) {
          entry.node.pendingClose = false;
          mirrorToLocalFolder(entry.path);
        }
      }
      callback(null);
    },

    read: function (fd, buffer, offset, length, position, callback) {
      if (fd === 0) return callback(null, 0);
      var entry = fds.get(fd);
      if (!entry) return callback(makeErr("EBADF", "bad file descriptor"));
      if (entry.node.type !== "file") return callback(makeErr("EISDIR", "is a directory"));
      var pos = position !== null && position !== undefined ? position : entry.pos;
      var data = entry.node.data;
      if (pos >= data.byteLength || length <= 0) {
        return callback(null, 0);
      }
      var n = Math.min(length, data.byteLength - pos);
      data.read(buffer, offset, n, pos);
      if (position === null || position === undefined) {
        entry.pos = pos + n;
      }
      entry.node.atimeMs = Date.now();
      finishIO(entry, n, callback);
    },

    write: function (fd, buf, offset, length, position, callback) {
      if (fd === 1 || fd === 2) {
        var slice = buf.subarray(offset, offset + length);
        return callback(null, writeConsole(fd, slice));
      }
      var entry = fds.get(fd);
      if (!entry) return callback(makeErr("EBADF", "bad file descriptor"));
      if (entry.node.type !== "file") return callback(makeErr("EISDIR", "is a directory"));
      var src = buf.subarray(offset, offset + length);
      var pos;
      if (position !== null && position !== undefined) {
        pos = position;
      } else if (entry.flags & O_APPEND) {
        pos = entry.node.data.byteLength;
      } else {
        pos = entry.pos;
      }
      var end = pos + src.byteLength;
      entry.node.data.write(src, pos);
      if (position === null || position === undefined) {
        entry.pos = end;
      }
      entry.node.mtimeMs = Date.now();
      entry.node.ctimeMs = entry.node.mtimeMs;
      entry.dirty = true;
      markPersist(entry.path, false);
      finishIO(entry, src.byteLength, callback);
    },

    stat: function (rawPath, callback) {
      var p = normPath(rawPath);
      var node = nodes.get(p);
      if (!node) return callback(makeErr("ENOENT", "no such file or directory: " + p));
      callback(null, makeStat(node));
    },

    lstat: function (rawPath, callback) {
      posixFS.stat(rawPath, callback);
    },

    fstat: function (fd, callback) {
      if (fd <= 2) {
        var now = Date.now();
        return callback(null, {
          dev: 1,
          ino: fd,
          mode: S_IFREG | 0o600,
          nlink: 1,
          uid: 0,
          gid: 0,
          rdev: 0,
          size: 0,
          blksize: 4096,
          blocks: 0,
          atimeMs: now,
          mtimeMs: now,
          ctimeMs: now,
          isDirectory: function () {
            return false;
          },
        });
      }
      var entry = fds.get(fd);
      if (!entry) return callback(makeErr("EBADF", "bad file descriptor"));
      callback(null, makeStat(entry.node));
    },

    readdir: function (rawPath, callback) {
      var p = normPath(rawPath);
      var node = nodes.get(p);
      if (!node) return callback(makeErr("ENOENT", "no such directory: " + p));
      if (node.type !== "dir") return callback(makeErr("ENOTDIR", "not a directory: " + p));
      var prefix = p === "/" ? "/" : p + "/";
      var names = [];
      nodes.forEach(function (_v, key) {
        if (key === p || key.indexOf(prefix) !== 0) return;
        var rest = key.slice(prefix.length);
        if (rest.indexOf("/") === -1) names.push(rest);
      });
      names.sort();
      callback(null, names);
    },

    mkdir: function (rawPath, perm, callback) {
      var p = normPath(rawPath);
      if (!p) return callback(makeErr("ENOENT", "empty path"));
      if (nodes.has(p)) return callback(makeErr("EEXIST", "file exists: " + p));
      var par = parentDir(p);
      var parNode = nodes.get(par);
      if (!parNode) return callback(makeErr("ENOENT", "no such parent: " + par));
      if (parNode.type !== "dir") return callback(makeErr("ENOTDIR", "parent is not a directory: " + par));
      var now = Date.now();
      nodes.set(p, {
        type: "dir",
        ino: nextIno++,
        mode: S_IFDIR | ((perm || 0o755) & 0o777),
        atimeMs: now,
        mtimeMs: now,
        ctimeMs: now,
      });
      callback(null);
    },

    rmdir: function (rawPath, callback) {
      var p = normPath(rawPath);
      if (p === "/") return callback(makeErr("EBUSY", "cannot remove root"));
      var node = nodes.get(p);
      if (!node) return callback(makeErr("ENOENT", "no such directory: " + p));
      if (node.type !== "dir") return callback(makeErr("ENOTDIR", "not a directory: " + p));
      var prefix = p + "/";
      var hasChild = false;
      nodes.forEach(function (_v, key) {
        if (key.indexOf(prefix) === 0) hasChild = true;
      });
      if (hasChild) return callback(makeErr("ENOTEMPTY", "directory not empty: " + p));
      nodes.delete(p);
      callback(null);
    },

    unlink: function (rawPath, callback) {
      var p = normPath(rawPath);
      var node = nodes.get(p);
      if (!node) return callback(makeErr("ENOENT", "no such file: " + p));
      if (node.type === "dir") return callback(makeErr("EISDIR", "is a directory: " + p));
      delNode(p);
      markPersist(p, true);
      if (isUnder(p, MUSIC_PREFIX) && !p.endsWith(".part")) {
        mirrorErrors.delete(p);
        emitChange();
      }
      callback(null);
    },

    rename: function (rawFrom, rawTo, callback) {
      var from = normPath(rawFrom);
      var to = normPath(rawTo);
      var node = nodes.get(from);
      if (!node) return callback(makeErr("ENOENT", "no such file or directory: " + from));
      var toPar = parentDir(to);
      var toParNode = nodes.get(toPar);
      if (!toParNode) return callback(makeErr("ENOENT", "no such target parent: " + toPar));
      if (toParNode.type !== "dir") return callback(makeErr("ENOTDIR", "target parent not dir: " + toPar));
      if (from === to) return callback(null);

      if (node.type === "file") {
        var existing = nodes.get(to);
        if (existing && existing.type === "dir") {
          return callback(makeErr("EISDIR", "cannot overwrite directory with file: " + to));
        }
        delNode(from);
        delNode(to);
        putNode(to, node);
        fds.forEach(function (entry) {
          if (entry.path === from) entry.path = to;
        });
        markPersist(from, true);
        markPersist(to, false);
        if (node.writers) node.pendingClose = true;
        else mirrorToLocalFolder(to);
        return callback(null);
      }

      // Directory rename: move subtree.
      var prefix = from + "/";
      var moves = [];
      nodes.forEach(function (val, key) {
        if (key === from) {
          moves.push([key, to, val]);
        } else if (key.indexOf(prefix) === 0) {
          moves.push([key, to + key.slice(from.length), val]);
        }
      });
      for (var i = 0; i < moves.length; i++) {
        delNode(moves[i][0]);
        markPersist(moves[i][0], true);
      }
      for (var j = 0; j < moves.length; j++) {
        delNode(moves[j][1]);
        putNode(moves[j][1], moves[j][2]);
        markPersist(moves[j][1], false);
        if (moves[j][2].writers) moves[j][2].pendingClose = true;
        else mirrorToLocalFolder(moves[j][1]);
      }
      fds.forEach(function (entry) {
        if (entry.path === from || entry.path.startsWith(prefix)) entry.path = to + entry.path.slice(from.length);
      });
      callback(null);
    },

    truncate: function (rawPath, length, callback) {
      var p = normPath(rawPath);
      var node = nodes.get(p);
      if (!node) return callback(makeErr("ENOENT", "no such file: " + p));
      if (node.type !== "file") return callback(makeErr("EISDIR", "is a directory: " + p));
      node.data.truncate(Math.max(0, length));
      node.mtimeMs = Date.now();
      node.ctimeMs = node.mtimeMs;
      markPersist(p, false);
      callback(null);
    },

    ftruncate: function (fd, length, callback) {
      var entry = fds.get(fd);
      if (!entry) return callback(makeErr("EBADF", "bad file descriptor"));
      if (entry.node.type !== "file") return callback(makeErr("EISDIR", "is a directory"));
      entry.node.data.truncate(Math.max(0, length));
      entry.node.mtimeMs = Date.now();
      entry.node.ctimeMs = entry.node.mtimeMs;
      entry.dirty = true;
      markPersist(entry.path, false);
      callback(null);
    },

    fsync: function (fd, callback) {
      var entry = fds.get(fd);
      if (entry && entry.dirty) {
        markPersist(entry.path, false);
      }
      if (!entry || !isUnder(entry.path, DATA_PREFIX)) return callback(null);
      if (isDeferredDataFile(entry.path)) {
        // SQLite stays consistent in RAM; persist committed snapshots on the
        // coalesced timer (and immediately on pagehide/visibilitychange/flush)
        // instead of blocking every journal+db fsync on IndexedDB.
        return callback(null);
      }
      flushIDB({ deferred: false }).then(function () {
        callback(null);
      }, error => callback(makeErr("EIO", String(error))));
    },

    chmod: function (rawPath, mode, callback) {
      var p = normPath(rawPath);
      var node = nodes.get(p);
      if (!node) return callback(makeErr("ENOENT", "no such file: " + p));
      node.mode = (node.mode & ~0o777) | (mode & 0o777);
      callback(null);
    },

    fchmod: function (fd, mode, callback) {
      var entry = fds.get(fd);
      if (!entry) return callback(makeErr("EBADF", "bad file descriptor"));
      entry.node.mode = (entry.node.mode & ~0o777) | (mode & 0o777);
      callback(null);
    },

    chown: function (_p, _u, _g, callback) { callback(null); },
    fchown: function (_fd, _u, _g, callback) { callback(null); },
    lchown: function (_p, _u, _g, callback) { callback(null); },

    utimes: function (rawPath, atime, mtime, callback) {
      var p = normPath(rawPath);
      var node = nodes.get(p);
      if (!node) return callback(makeErr("ENOENT", "no such file: " + p));
      if (typeof atime === "number") node.atimeMs = atime * 1000;
      if (typeof mtime === "number") node.mtimeMs = mtime * 1000;
      callback(null);
    },

    readlink: function (rawPath, callback) {
      callback(makeErr("EINVAL", "not a symbolic link: " + rawPath));
    },

    symlink: function (_target, _path, callback) {
      callback(makeErr("ENOSYS", "symlink not supported"));
    },

    link: function (rawExisting, rawNew, callback) {
      var from = normPath(rawExisting);
      var to = normPath(rawNew);
      var node = nodes.get(from);
      if (!node) return callback(makeErr("ENOENT", "no such file: " + from));
      if (node.type !== "file") return callback(makeErr("EPERM", "cannot link directory"));
      if (nodes.has(to)) return callback(makeErr("EEXIST", "file exists: " + to));
      putNode(to, {
        type: "file",
        ino: nextIno++,
        mode: node.mode,
        data: node.data.snapshot(),
        atimeMs: node.atimeMs,
        mtimeMs: node.mtimeMs,
        ctimeMs: Date.now(),
      });
      markPersist(to, false);
      mirrorToLocalFolder(to);
      callback(null);
    },
  };

  globalThis.fs = posixFS;

  if (!globalThis.process) {
    globalThis.process = {
      getuid: function () { return 0; },
      getgid: function () { return 0; },
      geteuid: function () { return 0; },
      getegid: function () { return 0; },
      getgroups: function () { return []; },
      pid: 1,
      ppid: 0,
      umask: function () { return 0o022; },
      cwd: function () { return cwd; },
      chdir: function (dir) {
        var next = normPath(dir);
        var node = nodes.get(next);
        if (!node || node.type !== "dir") throw makeErr("ENOENT", "no such directory: " + next);
        cwd = next;
      },
    };
  }

  function getSummaryStatus() {
    return {
      dirSupported: dirSupportedOverride !== null ? dirSupportedOverride : (typeof window !== "undefined" && typeof window.showDirectoryPicker === "function"),
      dirState: musicDirState,
      dirName: musicDirHandle ? musicDirHandle.name : "",
      pendingWrites: pendingWrites,
      mirrorError: mirrorErrors.size ? String(mirrorErrors.values().next().value) : "",
      zipError: deliveryErrors.size ? String(deliveryErrors.values().next().value) : "",
      musicFileCount: musicFileCount,
      musicFiles: [],
      jobZipIds: Array.from(zipJobs.keys()),
    };
  }

  function getStatus() {
    var status = getSummaryStatus();
    status.musicFiles = listMusicFiles();
    return status;
  }

  function setMusicDirectory(handle, state, supported) {
    dirSupportedOverride = typeof supported === "boolean" ? supported : !!handle;
    musicDirHandle = handle || null;
    musicDirState = state || (dirSupportedOverride ? "none" : "unsupported");
    if (musicDirHandle && musicDirState === "granted") {
      return syncDirectory();
    }
    mirrorErrors.clear();
    emitChange();
    return getStatus();
  }

  async function rememberDirectory(handle) {
    if (!idb) return;
    await new Promise(function (resolve, reject) {
      var tx = idb.transaction(STORE_META, "readwrite");
      tx.oncomplete = resolve;
      tx.onabort = () => reject(tx.error || new Error("Failed to save folder choice"));
      var store = tx.objectStore(STORE_META);
      if (handle) store.put(handle, META_MUSIC_DIR_HANDLE);
      else store.delete(META_MUSIC_DIR_HANDLE);
    });
  }

  async function forgetMusicDirectory() {
    // Forget only the handle. Never remove files or the rest of the profile.
    await rememberDirectory(null);
    musicDirHandle = null;
    musicDirState = "none";
    mirrorErrors.clear();
    emitChange();
    return getStatus();
  }

  async function pickMusicDirectory() {
    if (typeof window === "undefined" || typeof window.showDirectoryPicker !== "function") {
      throw new Error("Local directory writing requires a Chromium desktop browser");
    }
    var handle = await window.showDirectoryPicker({ id: "amdl-music", mode: "readwrite" });
    await rememberDirectory(handle);
    musicDirHandle = handle;
    musicDirState = "granted";
    // Sync any already-downloaded files in /amdl/music into the newly chosen folder.
    return syncDirectory();
  }

  async function resumeMusicDirectory() {
    if (!musicDirHandle || typeof musicDirHandle.requestPermission !== "function") {
      return pickMusicDirectory();
    }
    var perm = await musicDirHandle.requestPermission({ mode: "readwrite" });
    musicDirState = perm === "granted" ? "granted" : "prompt";
    if (musicDirState === "granted") {
      return syncDirectory();
    }
    emitChange();
    return getStatus();
  }

  // Completion, not closing a file or an idle timer, defines a download.
  // Keep only path manifests for manual retries if the browser blocks a batch.
  var deliveries = Promise.resolve();
  var deliveryErrors = new Map();
  var zipJobs = new Map();

  function jobFiles(paths) {
    var outputs = new Set();
    function add(path) {
      if (musicOutput(path, nodes.get(path))) outputs.add(path);
    }
    for (var raw of paths) {
      var path = normPath(raw);
      if (!musicOutput(path, nodes.get(path))) continue;
      add(path);
      var stem = path.replace(/\.(m4a|flac)$/i, "");
      add(stem + ".lrc");
      add(stem + ".ttml");
      // Only the app's named companion files, never an entire directory:
      // multiple jobs can share a parent, or even a flat output template.
      var dir = parentDir(path);
      for (var file of ["cover.jpg", "cover.png", "cover.mp4", "cover_tall.mp4"]) add(dir + "/" + file);
      for (var ext of [".jpg", ".png"]) {
        add(dir + "/artist" + ext);
        add(parentDir(dir) + "/artist" + ext);
      }
    }
    return [...outputs];
  }

  function downloadJob(id) {
    var job = zipJobs.get(id);
    if (!job || job.busy) return;
    var entries = job.paths.filter(path => musicOutput(path, nodes.get(path))).map(path => ({
      name: path.slice(MUSIC_PREFIX.length + 1), data: nodes.get(path).data.snapshot(),
    }));
    if (!entries.length) return;
    job.busy = true;
    deliveries = deliveries.then(async function () {
      try {
        triggerDownload(await buildStoreZip(entries), job.name, id);
        deliveryErrors.delete(id);
      } catch (error) {
        deliveryErrors.set(id, error);
        console.error("AMDL ZIP export failed", error);
      } finally {
        job.busy = false;
        emitChange();
      }
    });
  }

  function finishJob(id, title, paths) {
    if (zipJobs.has(id) || musicDirState === "granted") return;
    var outputs = jobFiles(paths);
    if (!outputs.length) return;
    var name = sanitizeSegment((title || "AMDL-" + id).trim()).slice(0, 80) + ".zip";
    zipJobs.set(id, { paths: outputs, name: name });
    emitChange();
    downloadJob(id);
  }

  var readyPromise = hydrateFromIDB();

  globalThis.__amdlFS = {
    ready: readyPromise,
    getStatus: getStatus,
    onChange: function (fn) {
      listeners.add(fn);
      return function () { listeners.delete(fn); };
    },
    setMusicDirectory: setMusicDirectory,
    saveBackground: saveBackground,
    pickMusicDirectory: pickMusicDirectory,
    forgetMusicDirectory: forgetMusicDirectory,
    resumeMusicDirectory: resumeMusicDirectory,
    finishJob: finishJob,
    hasJobZip: id => zipJobs.has(id),
    downloadJob: downloadJob,
    flush: flush,
  };
})();
