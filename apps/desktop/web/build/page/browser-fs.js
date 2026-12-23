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
    zipPrepQueue.delete(path);
    nodes.delete(path);
  }

  // A 32 KiB append must not copy the previous contents of an entire track.
  // Keep the last page small for sidecars, and materialize holes only on read.
  var PAGE = 256 * 1024;
  var BLOB_SEG_PAGES = 16; // 4 MiB per cached Blob segment
  // On iOS, retaining Blob segments alongside the readable VFS pages keeps
  // another album's worth of data in WebKit even after the download URL expires.
  var cacheZipBlobs = !globalThis.__amdlDeferZipBlobs;
  var blobReader = null;
  if (!cacheZipBlobs && typeof window === "undefined" &&
      typeof SharedWorkerGlobalScope === "undefined" && typeof FileReaderSync === "function") {
    try { blobReader = new FileReaderSync(); }
    catch (error) { console.warn("AMDL synchronous Blob reads unavailable", error); }
  }
  var shared = new WeakSet();
  class FileData {
    constructor() {
      // Once sealed, pages contains only writes over the immutable backing.
      this.backing = null;
      this.zipView = null;
      this.pages = [];
      this.byteLength = 0;
      this.pageCRCs = [];
      this.pageCRCLens = [];
      this.blobSegments = [];
      this.blobSegLens = [];
    }

    invalidatePage(index) {
      if (index < this.pageCRCs.length) this.pageCRCs[index] = undefined;
      var seg = Math.floor(index / BLOB_SEG_PAGES);
      if (seg < this.blobSegments.length) this.blobSegments[seg] = undefined;
    }

    write(src, pos) {
      this.zipView = null;
      var prevLen = this.byteLength;
      if (src.length && pos > prevLen && prevLen % PAGE !== 0) {
        this.invalidatePage(Math.floor(prevLen / PAGE));
      }
      if (src.length && pos > prevLen && prevLen > 0) {
        var oldLastSeg = Math.floor((Math.ceil(prevLen / PAGE) - 1) / BLOB_SEG_PAGES);
        if (oldLastSeg < this.blobSegments.length) this.blobSegments[oldLastSeg] = undefined;
      }
      for (var i = 0; i < src.length;) {
        var index = Math.floor(pos / PAGE), off = pos % PAGE;
        var n = Math.min(PAGE - off, src.length - i);
        var page = this.pages[index];
        if (!page && this.backing && index * PAGE < this.backing.size &&
            (off || n < Math.min(PAGE, this.backing.size - pos))) {
          page = this.pages[index] = this.pageSlice(index);
        }
        if (!page || page.length < off + n || shared.has(page)) {
          var cap = Math.max(4096, off + n, page ? page.length * 2 : 0);
          // Once a sequential mobile download crosses its first page, skip
          // the 32/64/128 KiB copies on every subsequent page.
          if (!cacheZipBlobs && !page && index > 0 && !off && pos === prevLen + i) cap = PAGE;
          var next = new Uint8Array(Math.min(PAGE, cap));
          if (page) next.set(page);
          page = this.pages[index] = next;
        }
        page.set(src.subarray(i, i + n), off);
        this.invalidatePage(index);
        i += n;
        pos += n;
      }
      if (src.length) this.byteLength = Math.max(this.byteLength, pos);
    }

    read(dst, offset, length, pos) {
      for (var i = 0; i < length;) {
        var page = this.pages[Math.floor(pos / PAGE)], off = pos % PAGE;
        var n = Math.min(PAGE - off, length - i);
        if (!page && this.backing && pos < this.backing.size) {
          var end = Math.min(pos + n, this.backing.size);
          page = new Uint8Array(blobReader.readAsArrayBuffer(this.backing.slice(pos, end)));
          if (page.length !== end - pos) throw makeErr("EIO", "short Blob read");
          off = 0;
        }
        var available = page ? Math.min(n, Math.max(0, page.length - off)) : 0;
        if (available) dst.set(page.subarray(off, off + available), offset + i);
        if (available < n) dst.fill(0, offset + i + available, offset + i + n);
        i += n;
        pos += n;
      }
    }

    truncate(length) {
      this.zipView = null;
      var prevLen = this.byteLength;
      if (length < prevLen) {
        if (this.backing && length < this.backing.size) {
          this.backing = length ? this.backing.slice(0, length) : null;
        }
        var newPages = Math.ceil(length / PAGE);
        this.pages.length = newPages;
        var last = newPages - 1;
        if (length % PAGE && this.pages[last]) {
          this.pages[last] = this.pages[last].slice(0, length % PAGE);
        }
        if (this.pageCRCs.length > newPages) {
          this.pageCRCs.length = newPages;
          this.pageCRCLens.length = newPages;
        }
        if (length % PAGE && last >= 0 && last < this.pageCRCs.length) {
          this.pageCRCs[last] = undefined;
        }
        var newSegs = Math.ceil(newPages / BLOB_SEG_PAGES);
        if (this.blobSegments.length > newSegs) {
          this.blobSegments.length = newSegs;
          this.blobSegLens.length = newSegs;
        }
        if (newSegs > 0 && newSegs - 1 < this.blobSegments.length) {
          this.blobSegments[newSegs - 1] = undefined;
        }
      } else if (length > prevLen) {
        if (prevLen % PAGE !== 0) {
          this.invalidatePage(Math.floor(prevLen / PAGE));
        }
        if (prevLen > 0) {
          var prevLastSeg = Math.floor((Math.ceil(prevLen / PAGE) - 1) / BLOB_SEG_PAGES);
          if (prevLastSeg < this.blobSegments.length) this.blobSegments[prevLastSeg] = undefined;
        }
      }
      this.byteLength = length;
    }

    // In-flight directory writes and ZIP exports must see a stable snapshot.
    // Only copy an existing page if another write actually touches it.
    snapshot() {
      var copy = new FileData();
      copy.byteLength = this.byteLength;
      copy.backing = this.backing;
      copy.pages = this.pages.slice();
      copy.pageCRCs = this.pageCRCs.slice();
      copy.pageCRCLens = this.pageCRCLens.slice();
      copy.blobSegments = this.blobSegments.slice();
      copy.blobSegLens = this.blobSegLens.slice();
      copy.pages.forEach(page => shared.add(page));
      return copy;
    }

    pageSlice(index) {
      var start = index * PAGE;
      var n = Math.min(PAGE, this.byteLength - start);
      if (n <= 0) return new Uint8Array(0);
      var page = this.pages[index];
      if (page && page.length >= n) return page.subarray(0, n);
      var padded = new Uint8Array(n);
      this.read(padded, 0, n, start);
      return padded;
    }

    *chunks() {
      var count = Math.ceil(this.byteLength / PAGE);
      for (var index = 0; index < count; index++) {
        yield this.pageSlice(index);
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
    if (!isUnder(entry.path, MUSIC_PREFIX) && !isUnder(entry.path, "/amdl/temp")) {
      return callback(null, n);
    }
    // Bound the lifetime of syscall/fs_js scratch arrays, not the files.
    // The dedicated backend worker has no window and a separate Go heap.
    if (typeof window === "undefined" && globalThis.__amdlCollectFileBuffers) {
      ioBytes += n;
      if (ioBytes >= 32 * 1024 * 1024) {
        ioBytes = 0;
        globalThis.__amdlCollectFileBuffers();
      }
    } else if (typeof window !== "undefined" && typeof performance !== "undefined") {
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
      if (document.visibilityState === "hidden") {
        saveBackground();
      } else if (document.visibilityState === "visible") {
        refreshDirectoryPermission();
      }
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
    if (musicDirHandle && musicDirState === "granted") {
      queueMirror(path, node);
    } else {
      scheduleZipPrep(path, node);
    }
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
  // Slice-by-8 CRC-32 tables + GF(2) CRC-32 combine let each 256 KiB page cache
  // its own CRC so in-place head patches (e.g. album ReplayGain) only rehash
  // the touched pages while reusing the audio payload's cached CRCs and Blobs.
  var crcTables = (function () {
    var tables = [];
    var t0 = new Uint32Array(256);
    for (var n = 0; n < 256; n++) {
      var c = n;
      for (var k = 0; k < 8; k++) {
        c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
      }
      t0[n] = c >>> 0;
    }
    tables.push(t0);
    for (var s = 1; s < 8; s++) {
      var prev = tables[s - 1];
      var next = new Uint32Array(256);
      for (var i = 0; i < 256; i++) {
        next[i] = ((prev[i] >>> 8) ^ t0[prev[i] & 0xff]) >>> 0;
      }
      tables.push(next);
    }
    return tables;
  })();

  function updateCRC(c, bytes) {
    var t0 = crcTables[0], t1 = crcTables[1], t2 = crcTables[2], t3 = crcTables[3];
    var t4 = crcTables[4], t5 = crcTables[5], t6 = crcTables[6], t7 = crcTables[7];
    var i = 0;
    var len = bytes.length;
    for (; i + 8 <= len; i += 8) {
      var a = (c ^ (bytes[i] | (bytes[i + 1] << 8) | (bytes[i + 2] << 16) | (bytes[i + 3] << 24))) >>> 0;
      var b = (bytes[i + 4] | (bytes[i + 5] << 8) | (bytes[i + 6] << 16) | (bytes[i + 7] << 24)) >>> 0;
      c = (
        t7[a & 0xff] ^ t6[(a >>> 8) & 0xff] ^ t5[(a >>> 16) & 0xff] ^ t4[a >>> 24] ^
        t3[b & 0xff] ^ t2[(b >>> 8) & 0xff] ^ t1[(b >>> 16) & 0xff] ^ t0[b >>> 24]
      ) >>> 0;
    }
    for (; i + 4 <= len; i += 4) {
      c ^= bytes[i] | (bytes[i + 1] << 8) | (bytes[i + 2] << 16) | (bytes[i + 3] << 24);
      c = (t3[c & 0xff] ^ t2[(c >>> 8) & 0xff] ^ t1[(c >>> 16) & 0xff] ^ t0[c >>> 24]) >>> 0;
    }
    for (; i < len; i++) {
      c = t0[(c ^ bytes[i]) & 0xff] ^ (c >>> 8);
    }
    return c >>> 0;
  }

  function gf2MatrixTimes(mat, vec) {
    var sum = 0;
    var i = 0;
    vec >>>= 0;
    while (vec !== 0) {
      if (vec & 1) sum ^= mat[i];
      vec >>>= 1;
      i++;
    }
    return sum >>> 0;
  }

  function gf2MatrixSquare(square, mat) {
    for (var n = 0; n < 32; n++) {
      square[n] = gf2MatrixTimes(mat, mat[n]);
    }
  }

  function buildCRCZeroMatrix(len) {
    var odd = new Uint32Array(32);
    var even = new Uint32Array(32);
    odd[0] = 0xedb88320;
    var row = 1;
    for (var n = 1; n < 32; n++) {
      odd[n] = row;
      row <<= 1;
    }
    gf2MatrixSquare(even, odd);
    gf2MatrixSquare(odd, even);
    var out = new Uint32Array(32);
    for (var b = 0; b < 32; b++) out[b] = (1 << b) >>> 0;
    var rem = len;
    while (rem > 0) {
      gf2MatrixSquare(even, odd);
      if (rem & 1) {
        for (var j = 0; j < 32; j++) out[j] = gf2MatrixTimes(even, out[j]);
      }
      rem = Math.floor(rem / 2);
      if (rem === 0) break;
      gf2MatrixSquare(odd, even);
      if (rem & 1) {
        for (var k = 0; k < 32; k++) out[k] = gf2MatrixTimes(odd, out[k]);
      }
      rem = Math.floor(rem / 2);
    }
    return out;
  }

  // Precomputed GF(2) operator for shifting a CRC by one full 256 KiB page.
  var crcPageMatrix = buildCRCZeroMatrix(PAGE);

  function crc32Combine(crc1, crc2, len2) {
    if (len2 <= 0) return crc1 >>> 0;
    if (len2 === PAGE) return (gf2MatrixTimes(crcPageMatrix, crc1) ^ crc2) >>> 0;
    var odd = new Uint32Array(32);
    var even = new Uint32Array(32);
    odd[0] = 0xedb88320;
    var row = 1;
    for (var n = 1; n < 32; n++) {
      odd[n] = row;
      row <<= 1;
    }
    gf2MatrixSquare(even, odd);
    gf2MatrixSquare(odd, even);
    crc1 >>>= 0;
    crc2 >>>= 0;
    var rem = len2;
    while (rem > 0) {
      gf2MatrixSquare(even, odd);
      if (rem & 1) crc1 = gf2MatrixTimes(even, crc1);
      rem = Math.floor(rem / 2);
      if (rem === 0) break;
      gf2MatrixSquare(odd, even);
      if (rem & 1) crc1 = gf2MatrixTimes(odd, crc1);
      rem = Math.floor(rem / 2);
    }
    return (crc1 ^ crc2) >>> 0;
  }

  // Cooperative macrotask yield without setTimeout(0)'s 4ms nested clamp or
  // 1000ms background-tab throttling.
  var yieldZipTask = (function () {
    if (typeof MessageChannel === "function") {
      var ch = new MessageChannel();
      var waiters = [];
      ch.port1.onmessage = function () {
        var list = waiters;
        waiters = [];
        if (typeof ch.port1.unref === "function") ch.port1.unref();
        for (var i = 0; i < list.length; i++) list[i]();
      };
      if (typeof ch.port1.start === "function") ch.port1.start();
      if (typeof ch.port1.unref === "function") ch.port1.unref();
      if (typeof ch.port2.unref === "function") ch.port2.unref();
      return function () {
        return new Promise(function (resolve) {
          waiters.push(resolve);
          if (waiters.length === 1) {
            if (typeof ch.port1.ref === "function") ch.port1.ref();
            ch.port2.postMessage(null);
          }
        });
      };
    }
    return function () {
      return new Promise(function (resolve) { setTimeout(resolve, 0); });
    };
  })();

  function nowMs() {
    return typeof performance !== "undefined" && typeof performance.now === "function"
      ? performance.now()
      : Date.now();
  }

  var ZIP_PREP_SLICE_MS = 12;
  var zipPrepQueue = new Set();
  var zipPrepRunning = false;
  var zipUrgentCount = 0;

  // OPFS Files may outlive their paths in the VFS (links, old snapshots,
  // posted ZIPs). Never overwrite or unlink them during the worker's lifetime.
  // Only the worker holding this origin-wide lock may use the scratch folder.
  // Other tabs and browsers without Web Locks use ordinary Blobs.
  async function openZipScratch() {
    if (!blobReader || musicDirState === "granted" || !globalThis.navigator?.locks?.request ||
        !navigator.storage?.getDirectory || !globalThis.crypto?.randomUUID) return null;
    if (globalThis.FileSystemFileHandle && !FileSystemFileHandle.prototype.createSyncAccessHandle) return null;
    var key = "amdl-zip-scratch-v1";
    return new Promise(function (resolve, reject) {
      navigator.locks.request(key, { ifAvailable: true }, async function (lock) {
        if (!lock) {
          // A previous worker can still be exiting during a reload. Let
          // the next track try again without blocking this ZIP on a tab.
          zipScratch = null;
          return resolve(null);
        }
        var root = await navigator.storage.getDirectory();
        var dir = await root.getDirectoryHandle(key, { create: true });
        if (typeof dir.removeEntry !== "function") return resolve(null);
        // Allow a grace period for downloads handed off to the browser.
        var cutoff = Date.now() - 3600000;
        for await (var name of dir.keys()) {
          if (/^\d{13}-[0-9a-f-]{36}\.tmp$/.test(name) && Number(name.slice(0, 13)) < cutoff) {
            try { await dir.removeEntry(name); }
            catch (error) { console.warn("AMDL ZIP scratch cleanup deferred", error); }
          }
        }
        resolve(dir);
        return new Promise(function () {}); // Released when this worker exits.
      }).catch(reject);
    });
  }

  function requestZipScratch() {
    return Promise.resolve().then(openZipScratch).catch(function (error) {
      console.warn("AMDL ZIP scratch unavailable; using Blobs", error);
      return null;
    });
  }
  var zipScratch = requestZipScratch();

  async function storeTrack(data, budgetRef) {
    if (!zipScratch) zipScratch = requestZipScratch();
    var dir = await zipScratch;
    if (!dir) return null;
    try {
      var name = Date.now() + "-" + crypto.randomUUID() + ".tmp";
      var file = await dir.getFileHandle(name, { create: true });
      var handle = await file.createSyncAccessHandle();
      try {
        var offset = 0;
        for (var chunk of data.chunks()) {
          if (handle.write(chunk, { at: offset }) !== chunk.length) throw makeErr("EIO", "short OPFS write");
          offset += chunk.length;
          if (nowMs() - budgetRef.t >= ZIP_PREP_SLICE_MS) {
            await yieldZipTask();
            budgetRef.t = nowMs();
          }
        }
        handle.flush();
      } finally {
        handle.close();
      }
      var blob = await file.getFile();
      if (blob.size !== data.byteLength) throw makeErr("EIO", "incomplete OPFS file");
      return blob;
    } catch (error) {
      console.warn("AMDL ZIP scratch write failed; using Blobs", error);
      if (file) await dir.removeEntry(name).catch(() => {}); // Retry stale cleanup next launch.
      return null;
    }
  }

  function ensurePageCRC(data, index) {
    var start = index * PAGE;
    var expectedLen = Math.min(PAGE, data.byteLength - start);
    if (expectedLen <= 0) return 0;
    var cached = data.pageCRCs[index];
    if (cached !== undefined && data.pageCRCLens[index] === expectedLen) {
      return cached;
    }
    var crc = (updateCRC(0xffffffff, data.pageSlice(index)) ^ 0xffffffff) >>> 0;
    data.pageCRCs[index] = crc;
    data.pageCRCLens[index] = expectedLen;
    return crc;
  }

  function ensureBlobSegment(data, segIndex) {
    var firstPage = segIndex * BLOB_SEG_PAGES;
    var segStart = firstPage * PAGE;
    var expectedLen = Math.min(BLOB_SEG_PAGES * PAGE, data.byteLength - segStart);
    if (expectedLen <= 0) return null;
    var cached = data.blobSegments[segIndex];
    if (cached !== undefined && data.blobSegLens[segIndex] === expectedLen) {
      return cached;
    }
    var pageCount = Math.ceil(data.byteLength / PAGE);
    var endPage = Math.min(pageCount, firstPage + BLOB_SEG_PAGES);
    var parts = [];
    for (var p = firstPage; p < endPage; p++) {
      if (!data.pages[p] && data.backing && p * PAGE < data.backing.size) {
        var start = p * PAGE;
        while (p + 1 < endPage && !data.pages[p + 1]) p++;
        var end = Math.min((p + 1) * PAGE, data.byteLength);
        parts.push(data.backing.slice(start, end));
        if (end > data.backing.size) parts.push(new Uint8Array(end - data.backing.size));
      } else {
        parts.push(data.pageSlice(p));
      }
    }
    var blob = new Blob(parts);
    data.blobSegments[segIndex] = blob;
    data.blobSegLens[segIndex] = expectedLen;
    return blob;
  }

  function mirrorPageCRC(live, snap, index, crc, len) {
    if (!live || live === snap || live.byteLength !== snap.byteLength) return;
    if (live.backing !== snap.backing || live.pages[index] !== snap.pages[index]) return;
    live.pageCRCs[index] = crc;
    live.pageCRCLens[index] = len;
  }

  function mirrorBlobSegment(live, snap, segIndex, blob, segLen) {
    if (!live || live === snap || live.byteLength !== snap.byteLength) return;
    var firstPage = segIndex * BLOB_SEG_PAGES;
    var endPage = Math.min(Math.ceil(snap.byteLength / PAGE), firstPage + BLOB_SEG_PAGES);
    for (var p = firstPage; p < endPage; p++) {
      if (live.pages[p] !== snap.pages[p]) return;
    }
    live.blobSegments[segIndex] = blob;
    live.blobSegLens[segIndex] = segLen;
  }

  async function prepareFileCRC(data, shouldAbort, budgetRef, mirrorTo) {
    var pageCount = Math.ceil(data.byteLength / PAGE);
    var crc = 0;
    for (var p = 0; p < pageCount; p++) {
      if (shouldAbort && shouldAbort()) return null;
      var start = p * PAGE;
      var len = Math.min(PAGE, data.byteLength - start);
      var hadCached = data.pageCRCs[p] !== undefined && data.pageCRCLens[p] === len;
      var pageCRC = ensurePageCRC(data, p);
      if (!hadCached) mirrorPageCRC(mirrorTo, data, p, pageCRC, len);
      crc = p === 0 ? pageCRC : crc32Combine(crc, pageCRC, len);
      if (!hadCached && nowMs() - budgetRef.t >= ZIP_PREP_SLICE_MS) {
        await yieldZipTask();
        budgetRef.t = nowMs();
      }
    }
    return crc >>> 0;
  }

  async function prepareFileData(data, shouldAbort, budgetRef, mirrorTo) {
    var crc = await prepareFileCRC(data, shouldAbort, budgetRef, mirrorTo);
    if (crc === null) return null;
    if (data.backing && !data.pages.length && data.backing.size === data.byteLength) {
      return { crc: crc, blobs: [data.backing] };
    }
    if (canSeal(data) && !data.backing) {
      var file = await storeTrack(data, budgetRef);
      if (file) return { crc: crc, blobs: [file] };
    }
    var segCount = Math.ceil(data.byteLength / (PAGE * BLOB_SEG_PAGES));
    var blobs = [];
    for (var s = 0; s < segCount; s++) {
      if (shouldAbort && shouldAbort()) return null;
      var segStart = s * BLOB_SEG_PAGES * PAGE;
      var segLen = Math.min(BLOB_SEG_PAGES * PAGE, data.byteLength - segStart);
      var hadBlob = data.blobSegments[s] !== undefined && data.blobSegLens[s] === segLen;
      var segBlob = ensureBlobSegment(data, s);
      if (segBlob) {
        if (cacheZipBlobs && !hadBlob) mirrorBlobSegment(mirrorTo, data, s, segBlob, segLen);
        blobs.push(segBlob);
      }
      if (!hadBlob && nowMs() - budgetRef.t >= ZIP_PREP_SLICE_MS) {
        await yieldZipTask();
        budgetRef.t = nowMs();
      }
    }
    return { crc: crc, blobs: blobs };
  }

  function canSeal(data) {
    return blobReader && data.byteLength >= PAGE * BLOB_SEG_PAGES;
  }

  // The job captures its version synchronously, even when delivery is queued.
  // Background prep and immediate exports share that version until the next
  // mutation. Never install a delayed result over a newer write or truncate.
  function zipSnapshot(live) {
    if (!canSeal(live)) return live.snapshot();
    if (!live.zipView) live.zipView = live.snapshot();
    return live.zipView;
  }

  async function sealTrack(data, live, budgetRef) {
    var prepared = await prepareFileData(data, null, budgetRef);
    var blob = prepared.blobs.length === 1 ? prepared.blobs[0] : new Blob(prepared.blobs);
    data.backing = blob;
    data.pages = [];
    data.blobSegments = [];
    if (live.zipView === data) {
      live.backing = blob;
      live.pages = [];
      live.pageCRCs = data.pageCRCs.slice();
      live.pageCRCLens = data.pageCRCLens.slice();
    }
    return { crc: prepared.crc, blobs: [blob] };
  }

  function prepareEntry(data, live, budgetRef) {
    if (!canSeal(data)) return prepareFileData(data, null, budgetRef, live);
    if (!data.sealed) {
      data.sealed = sealTrack(data, live, budgetRef).catch(function (error) {
        data.sealed = null;
        throw error;
      });
    }
    return data.sealed;
  }

  function scheduleMicrotask(fn) {
    if (typeof queueMicrotask === "function") queueMicrotask(fn);
    else Promise.resolve().then(fn);
  }

  function scheduleZipPrep(path, node) {
    if (!musicOutput(path, node) || musicDirState === "granted") return;
    if (typeof Blob !== "function") return;
    zipPrepQueue.add(path);
    if (!zipPrepRunning) {
      zipPrepRunning = true;
      scheduleMicrotask(pumpZipPrep);
    }
  }

  async function pumpZipPrep() {
    try {
      await yieldZipTask();
      var budgetRef = { t: nowMs() };
      while (zipPrepQueue.size > 0) {
        if (zipUrgentCount > 0 || musicDirState === "granted") {
          if (musicDirState === "granted") zipPrepQueue.clear();
          break;
        }
        var path = zipPrepQueue.values().next().value;
        zipPrepQueue.delete(path);
        var node = nodes.get(path);
        if (!musicOutput(path, node)) continue;
        if (canSeal(node.data)) {
          await prepareEntry(zipSnapshot(node.data), node.data, budgetRef);
          continue;
        }
        // Without synchronous Blob reads, retain pages and warm only CRCs on iOS.
        var prepare = cacheZipBlobs ? prepareFileData : prepareFileCRC;
        var res = await prepare(
          node.data,
          function () {
            return zipUrgentCount > 0 || musicDirState === "granted" || nodes.get(path) !== node || !!node.writers;
          },
          budgetRef
        );
        if (res === null && zipUrgentCount > 0 && musicOutput(path, node)) {
          zipPrepQueue.add(path);
          break;
        }
      }
    } catch (_) {
      // Background warm-up is best-effort; buildStoreZip computes on demand.
    } finally {
      zipPrepRunning = false;
      if (zipPrepQueue.size > 0 && zipUrgentCount === 0 && musicDirState !== "granted") {
        zipPrepRunning = true;
        scheduleMicrotask(pumpZipPrep);
      }
    }
  }

  async function buildStoreZip(entries) {
    var encoder = new TextEncoder();
    var localParts = [];
    var centralParts = [];
    var offset = 0;
    var budgetRef = { t: nowMs() };
    if (entries.length > 65535) throw new Error("Too many files for ZIP32");

    zipUrgentCount++;
    try {
      for (var i = 0; i < entries.length; i++) {
        var nameBytes = encoder.encode(entries[i].name);
        var data = entries[i].data;
        var size = data.byteLength;
        if (nameBytes.length > 65535 || offset + size + 30 + nameBytes.length > 0xffffffff) {
          throw new Error("Files exceed ZIP32 limits");
        }
        var prepared = await prepareEntry(data, entries[i].live, budgetRef);
        var crc = prepared.crc;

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

        localParts.push(lh);
        for (var b = 0; b < prepared.blobs.length; b++) {
          localParts.push(prepared.blobs[b]);
        }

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
    } finally {
      zipUrgentCount--;
      if (zipUrgentCount === 0 && zipPrepQueue.size > 0 && !zipPrepRunning && musicDirState !== "granted") {
        zipPrepRunning = true;
        scheduleMicrotask(pumpZipPrep);
      }
    }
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
    }, 60000);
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
      try {
        data.read(buffer, offset, n, pos);
      } catch (error) {
        return callback(makeErr("EIO", String(error)));
      }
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
      try {
        entry.node.data.write(src, pos);
      } catch (error) {
        return callback(makeErr("EIO", String(error)));
      }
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
      if (!node.writers && musicOutput(p, node)) {
        scheduleZipPrep(p, node);
      }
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
      throw new Error("Local directory writing is not supported in this browser");
    }
    var handle = await window.showDirectoryPicker({ id: "amdl-music", mode: "readwrite" });
    await rememberDirectory(handle);
    musicDirHandle = handle;
    musicDirState = "granted";
    // Sync any already-downloaded files in /amdl/music into the newly chosen folder.
    return syncDirectory();
  }

  function refreshDirectoryPermission() {
    var handle = musicDirHandle;
    if (!handle || typeof handle.queryPermission !== "function") return;
    Promise.resolve()
      .then(function () { return handle.queryPermission({ mode: "readwrite" }); })
      .then(function (perm) {
        if (handle !== musicDirHandle) return;
        var nextState = perm === "granted" ? "granted" : "prompt";
        if (nextState === musicDirState) return;
        musicDirState = nextState;
        if (nextState === "granted") {
          syncDirectory();
          return;
        }
        emitChange();
      })
      .catch(function () {
        if (handle !== musicDirHandle || musicDirState === "prompt") return;
        musicDirState = "prompt";
        emitChange();
      });
  }

  async function resumeMusicDirectory() {
    var handle = musicDirHandle;
    if (!handle || typeof handle.requestPermission !== "function") {
      return pickMusicDirectory();
    }
    if (typeof handle.queryPermission === "function") {
      var current = "";
      try {
        current = await handle.queryPermission({ mode: "readwrite" });
      } catch (_) {
        return pickMusicDirectory();
      }
      if (current === "denied") {
        return pickMusicDirectory();
      }
    }
    var perm;
    try {
      perm = await handle.requestPermission({ mode: "readwrite" });
    } catch (err) {
      if (err && err.name === "AbortError") throw err;
      return pickMusicDirectory();
    }
    if (handle !== musicDirHandle) return getStatus();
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
    var entries = job.paths.filter(path => musicOutput(path, nodes.get(path))).map(path => {
      var live = nodes.get(path).data;
      return { name: path.slice(MUSIC_PREFIX.length + 1), data: zipSnapshot(live), live: live };
    });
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
