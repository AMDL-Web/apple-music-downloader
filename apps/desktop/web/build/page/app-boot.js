(function () {
  var wasmMeta = document.querySelector('meta[name="amdl-wasm"]');
  var sizeMeta = document.querySelector('meta[name="amdl-wasm-size"]');
  var backendWorkerMeta = document.querySelector('meta[name="amdl-backend-worker"]');
  var backendSizeMeta = document.querySelector('meta[name="amdl-backend-wasm-size"]');
  var wispMeta = document.querySelector('meta[name="amdl-wisp-url"]');

  var wasmFile = wasmMeta ? wasmMeta.getAttribute("content") : "";
  var rawSize = sizeMeta ? parseInt(sizeMeta.getAttribute("content") || "0", 10) : 0;
  var backendWorkerFile = backendWorkerMeta ? backendWorkerMeta.getAttribute("content") : "";
  var backendRawSize = backendSizeMeta ? parseInt(backendSizeMeta.getAttribute("content") || "0", 10) : 0;
  var defaultWispURL = wispMeta ? wispMeta.getAttribute("content") || "" : "";

  var fillEl = document.getElementById("boot-fill");
  var detailEl = document.getElementById("boot-detail");
  var errorEl = document.getElementById("boot-error");
  var trackEl = document.getElementById("boot-track");
  var titleEl = document.getElementById("boot-title");

  var failedShown = false;
  function showError(err) {
    if (failedShown) return;
    failedShown = true;
    var msg = String(err && err.message ? err.message : err);
    window.__amdlBackendError = msg;
    if (window.__amdlDemo && typeof window.__amdlDemo.failed === "function") {
      window.__amdlDemo.failed(err);
    }
    if (titleEl) titleEl.textContent = "Could not start AMDL";
    if (trackEl) trackEl.hidden = true;
    if (detailEl) detailEl.textContent = "";
    var spinner = document.querySelector && document.querySelector(".spinner");
    if (spinner) spinner.style.display = "none";
    if (errorEl) {
      errorEl.hidden = false;
      errorEl.textContent = msg;
    }
  }

  if (!wasmFile || !backendWorkerFile) {
    showError("Missing WASM bundle metadata.");
    return;
  }
  if (typeof Worker !== "function" || typeof MessageChannel !== "function") {
    showError("This browser does not support Dedicated Workers required by AMDL.");
    return;
  }

  // ---- Combined UI + Backend Worker download progress ----
  var uiLoaded = 0;
  var uiTotal = rawSize;
  var uiDone = false;
  var workerLoaded = 0;
  var workerTotal = backendRawSize;
  var workerDone = false;
  var progressFrame = null;

  function formatMB(bytes) {
    return (bytes / 1048576).toFixed(1) + " MB";
  }

  function paintProgress() {
    progressFrame = null;
    var total = (uiTotal || 0) + (workerTotal || 0);
    var loaded = Math.min(uiLoaded, uiTotal || uiLoaded) + Math.min(workerLoaded, workerTotal || workerLoaded);
    if (fillEl && total > 0) {
      fillEl.style.transform = "scaleX(" + Math.min(1, loaded / total) + ")";
    }
    if (detailEl) {
      if (uiDone && workerDone) {
        detailEl.textContent = "Starting…";
      } else {
        detailEl.textContent = formatMB(loaded) + (total > 0 ? " / " + formatMB(total) : "");
      }
    }
  }

  function scheduleProgress(immediate) {
    if (immediate) {
      if (progressFrame !== null && typeof cancelAnimationFrame === "function") {
        cancelAnimationFrame(progressFrame);
        progressFrame = null;
      }
      paintProgress();
      return;
    }
    if (progressFrame !== null) return;
    if (typeof requestAnimationFrame === "function") {
      progressFrame = requestAnimationFrame(paintProgress);
    } else {
      paintProgress();
    }
  }

  // ---- Resolve Wisp URL (demo settings win over query/localStorage/default) ----
  function resolveWispURL() {
    if (window.__amdlDemo) {
      return window.__amdlDemo.wisp || "";
    }
    try {
      var search = typeof location !== "undefined" && location.search ? location.search : "";
      if (search) {
        var u = new URLSearchParams(search).get("wisp");
        if (u && u.trim()) return u.trim();
      }
    } catch (_) {}
    try {
      var saved = typeof localStorage !== "undefined" ? localStorage.getItem("amdl:wasm:wispURL") : "";
      if (saved && saved.trim()) return saved.trim();
    } catch (_) {}
    if (defaultWispURL && defaultWispURL !== "{{WISP_URL}}") return defaultWispURL;
    return "";
  }

  // ---- Short-lived IndexedDB meta helper (musicDirHandle only; never held open) ----
  var IDB_NAME = (window.__amdlDemo && window.__amdlDemo.database) || "amdl-browser-app-fs";
  var STORE_FILES = "files";
  var STORE_META = "meta";
  var META_MUSIC_DIR_HANDLE = "musicDirHandle";
  var dirSupported = typeof window.showDirectoryPicker === "function";
  var musicDirHandle = null;

  function withMetaDB(mode, fn) {
    if (typeof indexedDB === "undefined") return Promise.resolve(null);
    return new Promise(function (resolve, reject) {
      try {
        var req = indexedDB.open(IDB_NAME, 1);
        req.onupgradeneeded = function () {
          var db = req.result;
          if (!db.objectStoreNames.contains(STORE_FILES)) db.createObjectStore(STORE_FILES);
          if (!db.objectStoreNames.contains(STORE_META)) db.createObjectStore(STORE_META);
        };
        req.onerror = function () { reject(req.error); };
        req.onsuccess = function () {
          var db = req.result;
          var done = function () { try { db.close(); } catch (_) {} };
          Promise.resolve(fn(db)).then(
            function (val) { done(); resolve(val); },
            function (err) { done(); reject(err); }
          );
        };
      } catch (err) {
        reject(err);
      }
    });
  }

  function loadSavedDirectory() {
    if (!dirSupported) return Promise.resolve({ handle: null, state: "unsupported" });
    return withMetaDB("readonly", function (db) {
      return new Promise(function (resolve) {
        try {
          var tx = db.transaction(STORE_META, "readonly");
          var req = tx.objectStore(STORE_META).get(META_MUSIC_DIR_HANDLE);
          req.onsuccess = function () { resolve(req.result || null); };
          req.onerror = function () { resolve(null); };
        } catch (_) { resolve(null); }
      });
    }).then(function (handle) {
      if (!handle) return { handle: null, state: "none" };
      musicDirHandle = handle;
      if (typeof handle.queryPermission === "function") {
        return handle.queryPermission({ mode: "readwrite" }).then(
          function (perm) { return { handle: handle, state: perm === "granted" ? "granted" : "prompt" }; },
          function () { return { handle: handle, state: "prompt" }; }
        );
      }
      return { handle: handle, state: "prompt" };
    }).catch(function () {
      return { handle: null, state: "none" };
    });
  }

  function saveDirectoryHandle(handle) {
    return withMetaDB("readwrite", function (db) {
      return new Promise(function (resolve, reject) {
        var tx = db.transaction(STORE_META, "readwrite");
        tx.oncomplete = resolve;
        tx.onabort = function () { reject(tx.error || new Error("Failed to save folder choice")); };
        var store = tx.objectStore(STORE_META);
        if (handle) store.put(handle, META_MUSIC_DIR_HANDLE);
        else store.delete(META_MUSIC_DIR_HANDLE);
      });
    });
  }

  // ---- Window-side __amdlFS proxy + __amdlBackendBridge ----
  var fsListeners = new Set();
  var jobZipIds = new Set();
  var fsStatus = {
    dirSupported: dirSupported,
    dirState: dirSupported ? "none" : "unsupported",
    dirName: "",
    pendingWrites: 0,
    mirrorError: "",
    zipError: "",
    musicFileCount: 0,
    musicFiles: [],
    jobZipIds: [],
  };
  var flushSeq = 0;
  var pendingFlushes = new Map();

  function updateFSStatus(next) {
    if (!next || typeof next !== "object") return;
    fsStatus = next;
    jobZipIds = new Set(Array.isArray(next.jobZipIds) ? next.jobZipIds : []);
    fsListeners.forEach(function (fn) {
      try { fn(fsStatus); } catch (_) {}
    });
  }

  function triggerWindowDownload(blob, filename) {
    if (typeof document === "undefined" || typeof URL === "undefined" || !blob) return;
    var url = URL.createObjectURL(blob);
    var a = document.createElement("a");
    a.href = url;
    a.download = filename || "AMDL.zip";
    a.style.display = "none";
    document.body.appendChild(a);
    a.click();
    setTimeout(function () {
      if (a.parentNode) a.parentNode.removeChild(a);
      URL.revokeObjectURL(url);
    }, 60000);
  }

  var worker = null;
  var port = null;
  var workerReady = false;
  var workerFatal = null;
  var nextReqId = 1;
  var inflight = new Map();
  var pendingPosts = [];

  var resolveBackendReady, rejectBackendReady;
  var backendReadyPromise = new Promise(function (resolve, reject) {
    resolveBackendReady = resolve;
    rejectBackendReady = reject;
  });

  function sendToWorker(msg, transfer) {
    if (port) {
      if (transfer && transfer.length) port.postMessage(msg, transfer);
      else port.postMessage(msg);
    } else {
      pendingPosts.push([msg, transfer]);
    }
  }

  function failWorker(err) {
    var message = String(err && err.message ? err.message : err);
    if (!workerFatal) workerFatal = new Error(message);
    rejectBackendReady(workerFatal);
    inflight.forEach(function (entry) {
      try { entry.onError(message); } catch (_) {}
    });
    inflight.clear();
    pendingFlushes.forEach(function (entry) { entry.reject(workerFatal); });
    pendingFlushes.clear();
    showError(workerFatal);
  }

  async function refreshDemoSession(msg) {
    var reply = { type: "demo-session-refreshed", seq: msg.seq, ok: false, error: "" };
    try {
      var result = await window.__amdlDemo.refreshWrapperSession({ startedAt: msg.startedAt, reason: msg.reason });
      reply.ok = result?.ok === true;
      reply.error = String(result?.error || "");
    } catch (err) {
      reply.error = String(err?.message || err);
    }
    if (port) port.postMessage(reply);
  }

  function handleWorkerMessage(msg) {
    if (!msg || typeof msg !== "object") return;
    if (msg.type === "demo-session-activity") {
      if (window.__amdlDemo && typeof window.__amdlDemo.onWrapperActivity === "function") {
        window.__amdlDemo.onWrapperActivity();
      }
      return;
    }
    if (msg.type === "demo-session-refresh") {
      void refreshDemoSession(msg);
      return;
    }
    if (msg.type === "backend-progress") {
      workerLoaded = msg.loaded || 0;
      if (msg.total) workerTotal = msg.total;
      if (msg.done) workerDone = true;
      scheduleProgress(!!msg.done);
      return;
    }
    if (msg.type === "backend-ready") {
      workerDone = true;
      workerReady = true;
      resolveBackendReady();
      return;
    }
    if (msg.type === "fatal") {
      failWorker(msg.error || "Backend worker failed");
      return;
    }
    if (msg.type === "fs-status") {
      updateFSStatus(msg.status);
      return;
    }
    if (msg.type === "fs-zip-ready") {
      triggerWindowDownload(msg.blob, msg.filename);
      return;
    }
    if (msg.type === "fs-flush-done") {
      var pending = pendingFlushes.get(msg.seq);
      if (pending) {
        pendingFlushes.delete(msg.seq);
        if (msg.error) pending.reject(new Error(msg.error));
        else pending.resolve();
      }
      return;
    }
    var req = inflight.get(msg.id);
    if (!req) return;
    if (msg.type === "response") {
      req.onHead(msg.status, JSON.stringify(msg.headers || {}));
    } else if (msg.type === "chunk") {
      req.onChunk(msg.data);
    } else if (msg.type === "end") {
      inflight.delete(msg.id);
      req.onDone();
    } else if (msg.type === "error") {
      inflight.delete(msg.id);
      req.onError(msg.error || "Worker request failed");
    }
  }

  window.__amdlBackendBridge = {
    request: function (raw, onHead, onChunk, onDone, onError, body) {
      if (workerFatal) {
        onError(workerFatal.message);
        return function () {};
      }
      var parsed = JSON.parse(raw);
      var id = String(nextReqId++);
      var transfer = [];
      var payloadBody = null;
      if (body && body.byteLength > 0) {
        payloadBody = body;
        if (body.buffer && body.byteOffset === 0 && body.byteLength === body.buffer.byteLength) {
          transfer.push(body.buffer);
        }
      } else if (parsed.body) {
        payloadBody = parsed.body;
      }
      inflight.set(id, { onHead: onHead, onChunk: onChunk, onDone: onDone, onError: onError });
      sendToWorker({
        type: "request",
        id: id,
        method: parsed.method,
        url: parsed.url,
        path: parsed.path,
        headers: parsed.headers || {},
        body: payloadBody,
      }, transfer);
      return function () {
        if (inflight.delete(id)) {
          sendToWorker({ type: "cancel", id: id });
        }
      };
    },
    close: function () {
      if (port) {
        try { port.close(); } catch (_) {}
        port = null;
      }
      if (worker) {
        try { worker.terminate(); } catch (_) {}
        worker = null;
      }
    },
  };

  window.__amdlFS = {
    ready: backendReadyPromise,
    getStatus: function () { return fsStatus; },
    onChange: function (fn) {
      fsListeners.add(fn);
      return function () { fsListeners.delete(fn); };
    },
    pickMusicDirectory: async function () {
      if (!dirSupported) {
        throw new Error("Local directory writing is not supported in this browser");
      }
      var handle = await window.showDirectoryPicker({ id: "amdl-music", mode: "readwrite" });
      await saveDirectoryHandle(handle);
      musicDirHandle = handle;
      updateFSStatus(Object.assign({}, fsStatus, { dirState: "granted", dirName: handle.name || "", mirrorError: "" }));
      sendToWorker({ type: "fs-set-dir", handle: handle, state: "granted", supported: true });
      return fsStatus;
    },
    resumeMusicDirectory: async function () {
      var handle = musicDirHandle;
      if (!handle || typeof handle.requestPermission !== "function") {
        return window.__amdlFS.pickMusicDirectory();
      }
      if (typeof handle.queryPermission === "function") {
        var current = "";
        try {
          current = await handle.queryPermission({ mode: "readwrite" });
        } catch (_) {
          return window.__amdlFS.pickMusicDirectory();
        }
        if (current === "denied") {
          return window.__amdlFS.pickMusicDirectory();
        }
      }
      var perm;
      try {
        perm = await handle.requestPermission({ mode: "readwrite" });
      } catch (err) {
        if (err && err.name === "AbortError") throw err;
        return window.__amdlFS.pickMusicDirectory();
      }
      if (handle !== musicDirHandle) return fsStatus;
      var state = perm === "granted" ? "granted" : "prompt";
      updateFSStatus(Object.assign({}, fsStatus, {
        dirState: state,
        dirName: handle.name || "",
        mirrorError: state === "granted" ? "" : fsStatus.mirrorError,
      }));
      sendToWorker({ type: "fs-set-dir", handle: handle, state: state, supported: true });
      return fsStatus;
    },
    forgetMusicDirectory: async function () {
      await saveDirectoryHandle(null);
      musicDirHandle = null;
      updateFSStatus(Object.assign({}, fsStatus, { dirState: "none", dirName: "", mirrorError: "" }));
      sendToWorker({ type: "fs-set-dir", handle: null, state: "none", supported: dirSupported });
      return fsStatus;
    },
    hasJobZip: function (id) { return jobZipIds.has(id); },
    downloadJob: function (id) { sendToWorker({ type: "fs-download-job", id: id }); },
    flush: function () {
      if (workerFatal) return Promise.reject(workerFatal);
      if (!workerReady && !worker) return Promise.resolve();
      var seq = ++flushSeq;
      return new Promise(function (resolve, reject) {
        pendingFlushes.set(seq, { resolve: resolve, reject: reject });
        sendToWorker({ type: "fs-flush", seq: seq });
      });
    },
  };

  function refreshDirectoryPermission() {
    var handle = musicDirHandle;
    if (!dirSupported || !handle || typeof handle.queryPermission !== "function") return;
    Promise.resolve()
      .then(function () { return handle.queryPermission({ mode: "readwrite" }); })
      .then(function (perm) {
        if (handle !== musicDirHandle) return;
        var nextState = perm === "granted" ? "granted" : "prompt";
        if (nextState === fsStatus.dirState) return;
        updateFSStatus(Object.assign({}, fsStatus, {
          dirState: nextState,
          dirName: handle.name || "",
          mirrorError: nextState === "granted" ? "" : fsStatus.mirrorError,
        }));
        sendToWorker({ type: "fs-set-dir", handle: handle, state: nextState, supported: true });
      })
      .catch(function () {
        if (handle !== musicDirHandle) return;
        if (fsStatus.dirState === "prompt") return;
        updateFSStatus(Object.assign({}, fsStatus, {
          dirState: "prompt",
          dirName: handle.name || "",
        }));
        sendToWorker({ type: "fs-set-dir", handle: handle, state: "prompt", supported: true });
      });
  }

  if (typeof window.addEventListener === "function") {
    window.addEventListener("pagehide", function () {
      sendToWorker({ type: "fs-save-bg" });
    });
  }
  if (typeof document.addEventListener === "function") {
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "hidden") {
        sendToWorker({ type: "fs-save-bg" });
      } else if (document.visibilityState === "visible") {
        refreshDirectoryPermission();
      }
    });
  }

  // Start Dedicated Worker immediately (resolving saved folder handle first).
  var workerURL = backendWorkerFile;
  try {
    if (typeof document.baseURI === "string" && document.baseURI) {
      workerURL = new URL(backendWorkerFile, document.baseURI).href;
    }
  } catch (_) {}

  try {
    worker = new Worker(workerURL);
    worker.onerror = function (ev) {
      failWorker((ev && ev.message) || "Backend worker error");
    };
    worker.onmessage = function (ev) { handleWorkerMessage(ev && ev.data); };
  } catch (err) {
    failWorker(err);
    return;
  }

  loadSavedDirectory().then(function (dir) {
    if (!worker || workerFatal) return;
    fsStatus = Object.assign({}, fsStatus, {
      dirState: dir.state,
      dirName: dir.handle ? (dir.handle.name || "") : "",
    });
    var channel = new MessageChannel();
    port = channel.port1;
    port.onmessage = function (ev) { handleWorkerMessage(ev && ev.data); };
    port.start();
    var demo = window.__amdlDemo;
    // Desktop-mode iPads identify as Macs. Only the page has touch points.
    var nav = globalThis.navigator || {};
    var ua = nav.userAgent || "";
    worker.postMessage({
      type: "connect",
      port: channel.port2,
      deferZipBlobs: /iPhone|iPad|iPod|Macintosh.*Mobile\//.test(ua) ||
        (/Macintosh/.test(ua) && nav.maxTouchPoints > 1),
      wisp: resolveWispURL(),
      database: demo && demo.database ? demo.database : "",
      cacheName: demo && demo.cacheName ? demo.cacheName : "",
      backendCacheKey: demo && demo.backendCacheKey ? demo.backendCacheKey : "",
      seedConfig: demo && demo.seedConfig ? JSON.stringify(demo.seedConfig) : "",
      wrapperUrl: demo && typeof demo.wrapperUrl === "string" ? demo.wrapperUrl : "",
      dpopPrivateKey: demo?.dpopPrivateKey || null,
      demoSession: Boolean(demo && typeof demo.refreshWrapperSession === "function"),
      wrapperRateLimit: demo && typeof demo.wrapperRateLimit === "number" ? demo.wrapperRateLimit : null,
      defaultTheme: demo && typeof demo.defaultTheme === "string" ? demo.defaultTheme : "",
      dirHandle: dir.handle || null,
      dirState: dir.state,
      dirSupported: dirSupported,
    }, [channel.port2]);
    var queued = pendingPosts;
    pendingPosts = [];
    for (var i = 0; i < queued.length; i++) {
      var item = queued[i];
      if (item[1] && item[1].length) port.postMessage(item[0], item[1]);
      else port.postMessage(item[0]);
    }
  }).catch(failWorker);

  // Download & instantiate UI WASM in parallel with the Backend Worker.
  var go = new Go();
  go.env = {};
  if (window.__amdlDemo) {
    go.env.BROWSER_DEMO = "1";
    go.env.BROWSER_WISP_URL = window.__amdlDemo.wisp || "";
    if (typeof window.__amdlDemo.defaultTheme === "string" && window.__amdlDemo.defaultTheme) {
      go.env.BROWSER_DEFAULT_THEME = window.__amdlDemo.defaultTheme;
    }
    if (typeof window.__amdlDemo.defaultAtmos === "string" && window.__amdlDemo.defaultAtmos) {
      go.env.BROWSER_DEFAULT_ATMOS = window.__amdlDemo.defaultAtmos;
    }
  } else if (defaultWispURL && defaultWispURL !== "{{WISP_URL}}") {
    go.env.BROWSER_WISP_URL = defaultWispURL;
  }

  var uiPromise = loadAMDLWasm(go, wasmFile, rawSize, function (loaded, total, done) {
    uiLoaded = loaded;
    if (total) uiTotal = total;
    if (done) uiDone = true;
    scheduleProgress(!!done);
  });

  Promise.all([backendReadyPromise, uiPromise])
    .then(function (results) {
      if (progressFrame !== null && typeof cancelAnimationFrame === "function") {
        cancelAnimationFrame(progressFrame);
        progressFrame = null;
      }
      if (detailEl) detailEl.textContent = "";
      return runAMDL(go, results[1]);
    })
    .catch(showError);
})();
