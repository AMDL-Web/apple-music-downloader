// Dedicated Worker bootstrap for the standalone browser app backend.
(function () {
  "use strict";

  var BACKEND_WASM_FILE = "{{BACKEND_WASM_FILE}}";
  var BACKEND_WASM_RAW_BYTES = parseInt("{{BACKEND_WASM_RAW_BYTES}}", 10) || 0;
  var DEFAULT_WISP_URL = "{{WISP_URL}}";

  var commandPort = null;
  var commandQueue = [];
  var booted = false;

  function post(message, transfer) {
    (commandPort || self).postMessage(message, transfer || []);
  }
  self.__amdlWorkerPost = post;

  function fail(err) {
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

  async function loadBackendWasm(go) {
    var response = await fetch(BACKEND_WASM_FILE);
    if (!response.ok) throw new Error("HTTP " + response.status + " loading backend worker");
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

    var fsReady = self.__amdlFS && self.__amdlFS.ready ? self.__amdlFS.ready : Promise.resolve();
    var results = await Promise.all([fsReady, loadBackendWasm(go)]);
    go.run(results[1].instance).catch(fail);
    setTimeout(flushQueue, 0);
  }
})();
