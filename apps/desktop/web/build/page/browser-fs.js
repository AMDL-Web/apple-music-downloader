// Browser POSIX virtual filesystem for standalone AMDL WebAssembly App.
// Installs globalThis.fs and globalThis.process before Go's wasm_exec.js loads
// so os.* and ncruces/go-sqlite3 run transparently in the browser:
//   - /amdl/data/**  -> persisted in IndexedDB (amdl.db, Apple accounts, keys)
//   - /amdl/temp/**  -> fast in-memory scratch for decryption/muxing/tagging
//   - /amdl/music/** -> mirrored directly to a user-chosen local folder via
//                       showDirectoryPicker() when available, and exportable as
//                       individual files or uncompressed (Store) ZIP archives.
(function () {
  "use strict";

  var IDB_NAME = "amdl-browser-app-fs";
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
  //      | { type: "file", ino, mode, data: Uint8Array, atimeMs, mtimeMs, ctimeMs }
  var nodes = new Map();
  // Map<fd, { path, node, pos, flags }>
  var fds = new Map();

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
  var flushTimer = null;
  var musicDirHandle = null;
  var musicDirState = "none"; // "none" | "prompt" | "granted" | "unsupported"
  var listeners = new Set();

  function emitChange() {
    var snap = getStatus();
    listeners.forEach(function (fn) {
      try {
        fn(snap);
      } catch (_) {}
    });
  }

  function openIDB() {
    if (typeof indexedDB === "undefined") {
      return Promise.resolve(null);
    }
    return new Promise(function (resolve) {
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
          resolve(null);
        };
      } catch (_) {
        resolve(null);
      }
    });
  }

  function hydrateFromIDB() {
    return openIDB().then(function (db) {
      idb = db;
      if (!db) {
        musicDirState = typeof window !== "undefined" && typeof window.showDirectoryPicker === "function" ? "none" : "unsupported";
        return;
      }
      var filesPromise = new Promise(function (resolve) {
        try {
          var tx = db.transaction(STORE_FILES, "readonly");
          var store = tx.objectStore(STORE_FILES);
          var cursorReq = store.openCursor();
          cursorReq.onsuccess = function () {
            var cur = cursorReq.result;
            if (!cur) {
              resolve();
              return;
            }
            var p = normPath(String(cur.key));
            var rec = cur.value;
            if (p && rec && rec.data) {
              ensureDirSync(parentDir(p), 0o755);
              var bytes = rec.data instanceof Uint8Array ? rec.data : new Uint8Array(rec.data);
              var now = rec.mtimeMs || Date.now();
              nodes.set(p, {
                type: "file",
                ino: nextIno++,
                mode: S_IFREG | ((rec.mode || 0o644) & 0o777),
                data: bytes,
                atimeMs: now,
                mtimeMs: now,
                ctimeMs: now,
              });
            }
            cur.continue();
          };
          cursorReq.onerror = function () {
            resolve();
          };
        } catch (_) {
          resolve();
        }
      });

      var metaPromise = new Promise(function (resolve) {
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

  function markPersist(path, deleted) {
    if (!isUnder(path, DATA_PREFIX) || path === DATA_PREFIX) return;
    if (deleted) {
      dirtyFiles.delete(path);
      deletedFiles.add(path);
    } else {
      deletedFiles.delete(path);
      dirtyFiles.add(path);
    }
    scheduleFlush();
  }

  function scheduleFlush() {
    if (!idb || flushTimer !== null) return;
    flushTimer = setTimeout(function () {
      flushTimer = null;
      flushIDB();
    }, 120);
  }

  function flushIDB() {
    if (!idb || (dirtyFiles.size === 0 && deletedFiles.size === 0)) {
      return Promise.resolve();
    }
    var toPut = Array.from(dirtyFiles);
    var toDel = Array.from(deletedFiles);
    dirtyFiles.clear();
    deletedFiles.clear();

    return new Promise(function (resolve) {
      try {
        var tx = idb.transaction(STORE_FILES, "readwrite");
        var store = tx.objectStore(STORE_FILES);
        for (var i = 0; i < toDel.length; i++) {
          store.delete(toDel[i]);
        }
        for (var j = 0; j < toPut.length; j++) {
          var p = toPut[j];
          var node = nodes.get(p);
          if (node && node.type === "file") {
            store.put(
              {
                data: new Uint8Array(node.data),
                mtimeMs: node.mtimeMs,
                mode: node.mode & 0o777,
              },
              p
            );
          }
        }
        tx.oncomplete = function () {
          resolve();
        };
        tx.onerror = function () {
          resolve();
        };
      } catch (_) {
        resolve();
      }
    });
  }

  if (typeof window !== "undefined") {
    window.addEventListener("pagehide", function () {
      flushIDB();
    });
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "hidden") flushIDB();
    });
  }

  // ---- Mirror /amdl/music/** into user-granted local folder (Chromium) ----
  function sanitizeSegment(seg) {
    var clean = seg.replace(/[<>:"/\\|?*\x00-\x1f]/g, "_").replace(/[. ]+$/, "");
    return clean || "_";
  }

  function mirrorToLocalFolder(path) {
    if (!isUnder(path, MUSIC_PREFIX) || path === MUSIC_PREFIX) return;
    var node = nodes.get(path);
    if (!node || node.type !== "file") return;
    emitChange();
    if (!musicDirHandle || musicDirState !== "granted") return;

    var rel = path.slice(MUSIC_PREFIX.length + 1);
    var parts = rel.split("/").filter(Boolean);
    if (parts.length === 0) return;

    var bytes = new Uint8Array(node.data);
    (async function () {
      try {
        var dir = musicDirHandle;
        for (var i = 0; i < parts.length - 1; i++) {
          dir = await dir.getDirectoryHandle(sanitizeSegment(parts[i]), { create: true });
        }
        var fileHandle = await dir.getFileHandle(sanitizeSegment(parts[parts.length - 1]), { create: true });
        var writable = await fileHandle.createWritable();
        await writable.write(bytes);
        await writable.close();
      } catch (err) {
        console.warn("[amdl-browser-fs] local folder mirror failed for", rel, err);
      }
    })();
  }

  function listMusicFiles() {
    var out = [];
    nodes.forEach(function (node, p) {
      if (node.type === "file" && isUnder(p, MUSIC_PREFIX) && p !== MUSIC_PREFIX) {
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
  var crcTable = (function () {
    var tbl = new Uint32Array(256);
    for (var n = 0; n < 256; n++) {
      var c = n;
      for (var k = 0; k < 8; k++) {
        c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
      }
      tbl[n] = c >>> 0;
    }
    return tbl;
  })();

  function crc32(bytes) {
    var c = 0xffffffff;
    for (var i = 0; i < bytes.length; i++) {
      c = crcTable[(c ^ bytes[i]) & 0xff] ^ (c >>> 8);
    }
    return (c ^ 0xffffffff) >>> 0;
  }

  function buildStoreZip(entries) {
    var encoder = new TextEncoder();
    var localParts = [];
    var centralParts = [];
    var offset = 0;

    for (var i = 0; i < entries.length; i++) {
      var nameBytes = encoder.encode(entries[i].name);
      var data = entries[i].data;
      var crc = crc32(data);
      var size = data.byteLength;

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

      localParts.push(lh, data);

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

    var total = offset + cdSize + eocd.byteLength;
    var out = new Uint8Array(total);
    var pos = 0;
    for (var a = 0; a < localParts.length; a++) {
      out.set(localParts[a], pos);
      pos += localParts[a].byteLength;
    }
    for (var b = 0; b < centralParts.length; b++) {
      out.set(centralParts[b], pos);
      pos += centralParts[b].byteLength;
    }
    out.set(eocd, pos);
    return out;
  }

  function triggerDownload(blob, filename) {
    if (typeof document === "undefined") return;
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
      if (end > entry.node.data.byteLength) {
        var grown = new Uint8Array(end);
        grown.set(entry.node.data, 0);
        entry.node.data = grown;
      }
      entry.node.data.set(src, pos);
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
            data: new Uint8Array(0),
            atimeMs: now,
            mtimeMs: now,
            ctimeMs: now,
          };
          nodes.set(p, node);
          markPersist(p, false);
        } else {
          if (create && excl) return callback(makeErr("EEXIST", "file exists: " + p));
          if (wantDir && node.type !== "dir") return callback(makeErr("ENOTDIR", "not a directory: " + p));
          if (node.type === "dir" && ((flags & O_WRONLY) !== 0 || (flags & O_RDWR) !== 0 || trunc)) {
            return callback(makeErr("EISDIR", "illegal operation on a directory: " + p));
          }
          if (trunc && node.type === "file") {
            node.data = new Uint8Array(0);
            node.mtimeMs = Date.now();
            node.ctimeMs = node.mtimeMs;
            markPersist(p, false);
          }
        }

        var fd = nextFd++;
        fds.set(fd, {
          path: p,
          node: node,
          pos: flags & O_APPEND && node.type === "file" ? node.data.byteLength : 0,
          flags: flags,
          dirty: create || trunc,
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
      if (entry.dirty) {
        markPersist(entry.path, false);
        mirrorToLocalFolder(entry.path);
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
      buffer.set(data.subarray(pos, pos + n), offset);
      if (position === null || position === undefined) {
        entry.pos = pos + n;
      }
      entry.node.atimeMs = Date.now();
      callback(null, n);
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
      if (end > entry.node.data.byteLength) {
        var grown = new Uint8Array(end);
        grown.set(entry.node.data, 0);
        entry.node.data = grown;
      }
      entry.node.data.set(src, pos);
      if (position === null || position === undefined) {
        entry.pos = end;
      }
      entry.node.mtimeMs = Date.now();
      entry.node.ctimeMs = entry.node.mtimeMs;
      entry.dirty = true;
      markPersist(entry.path, false);
      callback(null, src.byteLength);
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
      nodes.delete(p);
      markPersist(p, true);
      if (isUnder(p, MUSIC_PREFIX)) emitChange();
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
        nodes.delete(from);
        nodes.set(to, node);
        fds.forEach(function (entry) {
          if (entry.path === from) entry.path = to;
        });
        markPersist(from, true);
        markPersist(to, false);
        mirrorToLocalFolder(to);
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
        nodes.delete(moves[i][0]);
        markPersist(moves[i][0], true);
      }
      for (var j = 0; j < moves.length; j++) {
        nodes.set(moves[j][1], moves[j][2]);
        markPersist(moves[j][1], false);
        mirrorToLocalFolder(moves[j][1]);
      }
      callback(null);
    },

    truncate: function (rawPath, length, callback) {
      var p = normPath(rawPath);
      var node = nodes.get(p);
      if (!node) return callback(makeErr("ENOENT", "no such file: " + p));
      if (node.type !== "file") return callback(makeErr("EISDIR", "is a directory: " + p));
      var next = new Uint8Array(Math.max(0, length));
      next.set(node.data.subarray(0, Math.min(node.data.byteLength, next.byteLength)), 0);
      node.data = next;
      node.mtimeMs = Date.now();
      node.ctimeMs = node.mtimeMs;
      markPersist(p, false);
      callback(null);
    },

    ftruncate: function (fd, length, callback) {
      var entry = fds.get(fd);
      if (!entry) return callback(makeErr("EBADF", "bad file descriptor"));
      if (entry.node.type !== "file") return callback(makeErr("EISDIR", "is a directory"));
      var next = new Uint8Array(Math.max(0, length));
      next.set(entry.node.data.subarray(0, Math.min(entry.node.data.byteLength, next.byteLength)), 0);
      entry.node.data = next;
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
      flushIDB().then(function () {
        callback(null);
      });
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
      nodes.set(to, {
        type: "file",
        ino: nextIno++,
        mode: node.mode,
        data: new Uint8Array(node.data),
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

  function getStatus() {
    var files = listMusicFiles();
    return {
      dirSupported: typeof window !== "undefined" && typeof window.showDirectoryPicker === "function",
      dirState: musicDirState,
      dirName: musicDirHandle ? musicDirHandle.name : "",
      musicFileCount: files.length,
      musicFiles: files,
    };
  }

  async function pickMusicDirectory() {
    if (typeof window === "undefined" || typeof window.showDirectoryPicker !== "function") {
      throw new Error("Local directory writing requires a Chromium desktop browser");
    }
    var handle = await window.showDirectoryPicker({ id: "amdl-music", mode: "readwrite" });
    musicDirHandle = handle;
    musicDirState = "granted";
    if (idb) {
      await new Promise(function (resolve) {
        try {
          var tx = idb.transaction(STORE_META, "readwrite");
          tx.objectStore(STORE_META).put(handle, META_MUSIC_DIR_HANDLE);
          tx.oncomplete = function () { resolve(); };
          tx.onerror = function () { resolve(); };
        } catch (_) {
          resolve();
        }
      });
    }
    // Sync any already-downloaded files in /amdl/music into the newly chosen folder.
    var existing = listMusicFiles();
    for (var i = 0; i < existing.length; i++) {
      mirrorToLocalFolder(existing[i].path);
    }
    emitChange();
    return getStatus();
  }

  async function resumeMusicDirectory() {
    if (!musicDirHandle || typeof musicDirHandle.requestPermission !== "function") {
      return pickMusicDirectory();
    }
    var perm = await musicDirHandle.requestPermission({ mode: "readwrite" });
    musicDirState = perm === "granted" ? "granted" : "prompt";
    if (musicDirState === "granted") {
      var existing = listMusicFiles();
      for (var i = 0; i < existing.length; i++) {
        mirrorToLocalFolder(existing[i].path);
      }
    }
    emitChange();
    return getStatus();
  }

  function exportMusicZip(zipName) {
    var files = listMusicFiles();
    if (files.length === 0) return false;
    if (files.length === 1) {
      var single = nodes.get(files[0].path);
      if (!single) return false;
      triggerDownload(new Blob([single.data]), baseName(files[0].relPath));
      return true;
    }
    var entries = [];
    for (var i = 0; i < files.length; i++) {
      var node = nodes.get(files[i].path);
      if (node && node.type === "file") {
        entries.push({ name: files[i].relPath, data: node.data });
      }
    }
    var zipBytes = buildStoreZip(entries);
    triggerDownload(new Blob([zipBytes], { type: "application/zip" }), zipName || "AMDL-Music.zip");
    return true;
  }

  var readyPromise = hydrateFromIDB();

  globalThis.__amdlFS = {
    ready: readyPromise,
    getStatus: getStatus,
    onChange: function (fn) {
      listeners.add(fn);
      return function () { listeners.delete(fn); };
    },
    pickMusicDirectory: pickMusicDirectory,
    resumeMusicDirectory: resumeMusicDirectory,
    exportMusicZip: exportMusicZip,
    flush: flushIDB,
    _buildStoreZip: buildStoreZip,
  };
})();
