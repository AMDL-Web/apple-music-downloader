(function () {
  var PREF_COOKIE = "amdl_console";
  var wasmMeta = document.querySelector('meta[name="amdl-wasm"]');
  var sizeMeta = document.querySelector('meta[name="amdl-wasm-size"]');
  var wasmFile = wasmMeta ? wasmMeta.getAttribute("content") : "";
  var fallbackTotal = sizeMeta ? parseInt(sizeMeta.getAttribute("content") || "0", 10) : 0;

  var fillEl = document.getElementById("boot-fill");
  var detailEl = document.getElementById("boot-detail");
  var errorEl = document.getElementById("boot-error");
  var trackEl = document.getElementById("boot-track");
  var titleEl = document.getElementById("boot-title");
  var classicLink = document.getElementById("classic-link");

  function rootPath() {
    try {
      return new URL("../", document.baseURI).pathname;
    } catch (_) {
      return "/";
    }
  }

  function setConsolePref(value) {
    try {
      document.cookie =
        PREF_COOKIE + "=" + encodeURIComponent(value) + "; Path=" + rootPath() + "; Max-Age=31536000; SameSite=Lax";
    } catch (_) {}
  }

  // Remember the user's preference for the WASM console once loaded.
  setConsolePref("wasm");

  // Optimistically warm the same-origin IBM Plex stylesheet while WASM downloads
  // when this browser previously enabled it; ignore misses silently if removed.
  try {
    if (window.localStorage && window.localStorage.getItem("amdl:wasm:font") === "plex") {
      var plexLink = document.createElement("link");
      plexLink.rel = "stylesheet";
      plexLink.href = "fonts/plex-fonts.css";
      plexLink.setAttribute("data-amdl-plex", "1");
      plexLink.addEventListener("error", function () {
        if (plexLink.parentNode) plexLink.parentNode.removeChild(plexLink);
      });
      if (document.head) document.head.appendChild(plexLink);
    }
  } catch (_) {}

  if (classicLink) {
    classicLink.addEventListener("click", function () {
      setConsolePref("console");
    });
  }

  function formatMB(bytes) {
    return (bytes / 1048576).toFixed(1) + " MB";
  }

  function setProgress(loaded, total) {
    if (!fillEl || !detailEl) return;
    if (total > 0) {
      var pct = Math.min(100, Math.round((loaded / total) * 100));
      fillEl.style.width = pct + "%";
      detailEl.textContent = formatMB(loaded) + " / " + formatMB(total);
    } else if (loaded > 0) {
      detailEl.textContent = formatMB(loaded);
    }
  }

  function showError(err) {
    if (titleEl) titleEl.textContent = "Could not start AMDL Console (Beta)";
    if (trackEl) trackEl.hidden = true;
    if (detailEl) detailEl.textContent = "";
    var spinner = document.querySelector(".spinner");
    if (spinner) spinner.style.display = "none";
    if (errorEl) {
      errorEl.hidden = false;
      errorEl.textContent = String(err && err.message ? err.message : err);
    }
  }

  if (!wasmFile) {
    showError("Missing WASM bundle metadata.");
    return;
  }

  var go = new Go();
  go.env = { AMDL_WASM_CONSOLE: "1" };

  fetch(wasmFile)
    .then(function (resp) {
      if (!resp.ok) {
        throw new Error("HTTP " + resp.status + " loading " + wasmFile);
      }
      var contentLen = parseInt(resp.headers.get("Content-Length") || "0", 10);
      var isCompressed = Boolean(resp.headers.get("Content-Encoding"));
      // When Content-Encoding is set, ReadableStream emits decompressed bytes
      // while Content-Length reports compressed bytes; only compute a ratio
      // when both sides use the same scale.
      var total = !isCompressed && contentLen > 0 ? contentLen : 0;
      if (!resp.body || typeof ReadableStream === "undefined") {
        return WebAssembly.instantiateStreaming(Promise.resolve(resp), go.importObject);
      }
      var loaded = 0;
      var reader = resp.body.getReader();
      var stream = new ReadableStream({
        start: function (controller) {
          function pump() {
            reader
              .read()
              .then(function (res) {
                if (res.done) {
                  if (fillEl) fillEl.style.width = "100%";
                  if (detailEl) detailEl.textContent = "Starting…";
                  controller.close();
                  return;
                }
                loaded += res.value.byteLength;
                setProgress(loaded, total);
                controller.enqueue(res.value);
                pump();
              })
              .catch(function (err) {
                controller.error(err);
              });
          }
          pump();
        },
      });
      var headers = new Headers(resp.headers);
      headers.set("Content-Type", "application/wasm");
      if (isCompressed) {
        headers.delete("Content-Encoding");
        headers.delete("Content-Length");
      }
      var wrapped = new Response(stream, { status: resp.status, statusText: resp.statusText, headers: headers });
      if (typeof WebAssembly.instantiateStreaming === "function") {
        return WebAssembly.instantiateStreaming(wrapped, go.importObject);
      }
      return wrapped.arrayBuffer().then(function (buf) {
        return WebAssembly.instantiate(buf, go.importObject);
      });
    })
    .then(function (result) {
      if (fallbackTotal > 0 && detailEl) {
        detailEl.textContent = "";
      }
      return go.run(result.instance);
    })
    .catch(showError);
})();
