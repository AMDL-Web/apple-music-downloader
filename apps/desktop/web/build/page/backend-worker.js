// Dedicated Worker bootstrap for the standalone browser app backend.
(function () {
  "use strict";

  var BACKEND_WASM_FILE = "{{BACKEND_WASM_FILE}}";
  var BACKEND_WASM_RAW_BYTES = parseInt("{{BACKEND_WASM_RAW_BYTES}}", 10) || 0;
  var DEFAULT_WISP_URL = "{{WISP_URL}}";

  var commandPort = null;
  var commandQueue = [];
  var booted = false;
  var activeCacheName = "";
  var activeCacheKey = "";
  var refreshSeq = 0;
  var pendingRefreshes = new Map();

  function post(message, transfer) {
    (commandPort || self).postMessage(message, transfer || []);
  }
  self.__amdlWorkerPost = post;

  function refreshSession(startedAt, signal) {
    return new Promise(function (resolve) {
      var seq = ++refreshSeq;
      // Allow for script load, interactive verification and the session POST.
      var timer = setTimeout(cancel, 90000);
      function finish(ok) {
        clearTimeout(timer);
        pendingRefreshes.delete(seq);
        signal.removeEventListener("abort", cancel);
        resolve(ok);
      }
      function cancel() { finish(false); }
      if (signal.aborted) return cancel();
      signal.addEventListener("abort", cancel, { once: true });
      pendingRefreshes.set(seq, finish);
      try {
        post({ type: "demo-session-refresh", seq: seq, startedAt: startedAt, reason: "401" });
      } catch (_) {
        cancel();
      }
    });
  }

  function base64url(bytes) {
    return btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function installDemoFetch(cfg) {
    if (!cfg.wrapperUrl || !(cfg.demoSession || cfg.dpopPrivateKey)) return;
    var wrapper;
    try { wrapper = new URL(cfg.wrapperUrl); } catch (_) { return; }
    if (wrapper.origin !== self.location.origin || !/^https?:$/.test(wrapper.protocol) ||
        wrapper.username || wrapper.password || wrapper.search || wrapper.hash) return;

    var prefix = wrapper.pathname.replace(/\/+$/, "");
    var nativeFetch = self.fetch.bind(self);
    var serverClockOffsetSec = 0;
    var lastActivityNotifiedAt = 0;
    var encoder = new TextEncoder();

    async function send(request, url) {
      if (cfg.dpopPrivateKey) {
        var ts = Math.floor(Date.now() / 1000) + serverClockOffsetSec;
        var nonce = base64url(self.crypto.getRandomValues(new Uint8Array(16)));
        var payload = ["v1", request.method.toUpperCase(), url.pathname + url.search, ts, nonce].join("\n");
        var signature = await self.crypto.subtle.sign(
          { name: "ECDSA", hash: "SHA-256" }, cfg.dpopPrivateKey, encoder.encode(payload)
        );
        request.headers.set("X-Demo-Proof", ["v1", ts, nonce, base64url(new Uint8Array(signature))].join("."));
      }
      return nativeFetch(request);
    }

    self.fetch = async function (input, init) {
      var isRequest = input instanceof Request;
      var url = new URL(isRequest ? input.url : input, self.location.href);
      var path = url.pathname;
      if (url.origin !== wrapper.origin || url.protocol !== wrapper.protocol ||
          (path !== prefix && !path.startsWith(prefix + "/")) || path.startsWith("/build/") ||
          /^\/(?:_session|admin|_admin)(?:\/|$)/.test(path.slice(prefix.length)) ||
          (isRequest && input.headers.has("Authorization")) || new Headers(init?.headers).has("Authorization")) {
        return nativeFetch(input, init);
      }

      var startedAt = Date.now();
      if (cfg.demoSession && (lastActivityNotifiedAt === 0 || startedAt - lastActivityNotifiedAt >= 60000)) {
        lastActivityNotifiedAt = startedAt;
        try { post({ type: "demo-session-activity" }); } catch (_) {}
      }
      // Normalize before the first await so callers can reuse their buffers.
      // Clone before fetch consumes the body, including Request stream bodies.
      var request = new Request(isRequest ? input : url.href, init);
      var retry = request.clone();
      try {
        var response = await send(request, url);
        if (response.status !== 401) return response;
        var reason = response.headers.get("X-Demo-Auth");
        if (reason === "dpop-clock-skew" && cfg.dpopPrivateKey) {
          var raw = response.headers.get("X-Server-Time");
          if (!/^-?\d+$/.test(raw) || !Number.isSafeInteger(Number(raw))) return response;
          serverClockOffsetSec = Number(raw) - Math.floor(Date.now() / 1000);
        } else if (reason === "refresh" && cfg.demoSession) {
          if (!await refreshSession(startedAt, request.signal)) return response;
        } else {
          return response;
        }
        response.body?.cancel().catch(function () {});
        return await send(retry, url);
      } finally {
        if (retry.body && !retry.bodyUsed) retry.body.cancel().catch(function () {});
      }
    };
  }

  function fail(err) {
    if (activeCacheName && activeCacheKey && typeof caches !== "undefined") {
      caches.open(activeCacheName).then(function (c) { return c.delete(activeCacheKey); }).catch(function () {});
    }
    post({ type: "fatal", error: String(err && err.message ? err.message : err) });
  }

  function handleFSCommand(message) {
    var fs = self.__amdlFS;
    if (!fs) return false;
    if (message.type === "fs-set-dir") {
      var snap = fs.setMusicDirectory(message.handle || null, message.state, message.supported);
      post({ type: "fs-status", status: snap });
      return true;
    }
    if (message.type === "fs-download-job") {
      fs.downloadJob(message.id);
      return true;
    }
    if (message.type === "fs-save-bg") {
      if (typeof fs.saveBackground === "function") fs.saveBackground();
      return true;
    }
    if (message.type === "fs-flush") {
      Promise.resolve(fs.flush()).then(
        function () { post({ type: "fs-flush-done", seq: message.seq, error: "" }); },
        function (err) { post({ type: "fs-flush-done", seq: message.seq, error: String(err && err.message ? err.message : err) }); }
      );
      return true;
    }
    return false;
  }

  function dispatch(message) {
    if (!message) return;
    if (message.type === "connect" && message.port) {
      if (booted) return;
      booted = true;
      commandPort = message.port;
      commandPort.onmessage = function (event) { dispatch(event && event.data); };
      commandPort.start();
      boot(message).catch(fail);
      return;
    }
    if (message.type === "demo-session-refreshed") {
      var finish = pendingRefreshes.get(message.seq);
      if (finish) finish(message.ok === true);
      return;
    }
    if (message.type === "fs-set-dir" || message.type === "fs-download-job" ||
        message.type === "fs-save-bg" || message.type === "fs-flush") {
      if (!handleFSCommand(message)) commandQueue.push(message);
      return;
    }
    if (message.type === "request" && typeof self.amdlBackendRequest === "function") {
      self.amdlBackendRequest(message);
    } else if (message.type === "cancel" && typeof self.amdlBackendCancel === "function") {
      self.amdlBackendCancel(message);
    } else {
      commandQueue.push(message);
    }
  }

  function flushQueue() {
    var pending = commandQueue;
    commandQueue = [];
    for (var i = 0; i < pending.length; i++) {
      dispatch(pending[i]);
    }
  }

  self.onmessage = function (event) { dispatch(event && event.data); };

  async function fetchBackendResponse(cacheName, cacheKey) {
    if (cacheName && cacheKey && typeof caches !== "undefined") {
      try {
        var cache = await caches.open(cacheName);
        var hit = await cache.match(cacheKey);
        if (hit) return hit;
      } catch (_) {}
    }
    var res = await fetch(BACKEND_WASM_FILE);
    if (!res.ok) throw new Error("HTTP " + res.status + " loading backend worker");
    if (cacheName && cacheKey && typeof caches !== "undefined") {
      var copy = res.clone();
      caches.open(cacheName).then(function (cache) { return cache.put(cacheKey, copy); }).catch(function () {});
    }
    return res;
  }

  async function loadBackendWasm(go, cacheName, cacheKey) {
    var response = await fetchBackendResponse(cacheName, cacheKey);
    var headers = new Headers(response.headers);
    if (headers.has("Content-Encoding")) {
      headers.delete("Content-Encoding");
      headers.delete("Content-Length");
    }
    var total = Number(headers.get("Content-Length")) || BACKEND_WASM_RAW_BYTES;
    var loaded = 0;
    var lastPost = 0;
    var moduleResponse = response;
    if (response.body && typeof TransformStream !== "undefined") {
      var stream = response.body.pipeThrough(new TransformStream({
        transform: function (chunk, controller) {
          loaded += chunk.byteLength;
          var now = typeof performance !== "undefined" ? performance.now() : Date.now();
          if (now - lastPost >= 50) {
            lastPost = now;
            post({ type: "backend-progress", loaded: loaded, total: total, done: false });
          }
          controller.enqueue(chunk);
        },
        flush: function () {
          post({ type: "backend-progress", loaded: Math.max(loaded, total), total: total, done: true });
        },
      }));
      headers.set("Content-Type", "application/wasm");
      moduleResponse = new Response(stream, { headers: headers });
    }
    var result = typeof WebAssembly.instantiateStreaming === "function"
      ? await WebAssembly.instantiateStreaming(moduleResponse, go.importObject)
      : await WebAssembly.instantiate(await moduleResponse.arrayBuffer(), go.importObject);
    post({ type: "backend-progress", loaded: Math.max(loaded, total), total: total, done: true });
    return result;
  }

  async function boot(cfg) {
    installDemoFetch(cfg);
    activeCacheName = cfg.cacheName || "";
    activeCacheKey = cfg.backendCacheKey || "";
    if (cfg.database) {
      self.__amdlDemo = { database: cfg.database };
    }
    self.__amdlDeferZipBlobs = !!cfg.deferZipBlobs;
    importScripts("{{BROWSER_FS_FILE}}", "{{LOADER_FILE}}");
    if (self.__amdlFS) {
      self.__amdlFS.onChange(function (snap) {
        post({ type: "fs-status", status: snap });
      });
      var initialStatus = self.__amdlFS.setMusicDirectory(cfg.dirHandle || null, cfg.dirState, cfg.dirSupported);
      post({ type: "fs-status", status: initialStatus });
    }

    var go = new Go();
    go.env = {};
    var wisp = cfg.wisp || (DEFAULT_WISP_URL !== "{{WISP_URL}}" ? DEFAULT_WISP_URL : "");
    if (wisp) go.env.BROWSER_WISP_URL = wisp;
    if (cfg.seedConfig) go.env.BROWSER_SEED_CONFIG = cfg.seedConfig;
    if (cfg.wrapperUrl) go.env.BROWSER_WRAPPER_URL = cfg.wrapperUrl;
    if (typeof cfg.wrapperRateLimit === "number") go.env.BROWSER_WRAPPER_RATE_LIMIT = String(cfg.wrapperRateLimit);
    if (cfg.defaultTheme) go.env.BROWSER_DEFAULT_THEME = cfg.defaultTheme;

    var fsReady = self.__amdlFS && self.__amdlFS.ready ? self.__amdlFS.ready : Promise.resolve();
    var results = await Promise.all([fsReady, loadBackendWasm(go, activeCacheName, activeCacheKey)]);
    go.run(results[1].instance).catch(fail);
    setTimeout(flushQueue, 0);
  }
})();
