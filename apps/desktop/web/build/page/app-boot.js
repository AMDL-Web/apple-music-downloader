(function () {
  var wasmMeta = document.querySelector('meta[name="amdl-wasm"]');
  var sizeMeta = document.querySelector('meta[name="amdl-wasm-size"]');
  var wispMeta = document.querySelector('meta[name="amdl-wisp-url"]');
  var wasmFile = wasmMeta ? wasmMeta.getAttribute("content") : "";
  var fallbackTotal = sizeMeta ? parseInt(sizeMeta.getAttribute("content") || "0", 10) : 0;
  var defaultWispURL = wispMeta ? wispMeta.getAttribute("content") || "" : "";

  var fillEl = document.getElementById("boot-fill");
  var detailEl = document.getElementById("boot-detail");
  var errorEl = document.getElementById("boot-error");
  var trackEl = document.getElementById("boot-track");
  var titleEl = document.getElementById("boot-title");
  var dockEl = document.getElementById("fs-dock");
  var statusEl = document.getElementById("fs-status");
  var pickBtn = document.getElementById("fs-pick");
  var exportBtn = document.getElementById("fs-export");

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
    if (titleEl) titleEl.textContent = "Could not start AMDL";
    if (trackEl) trackEl.hidden = true;
    if (detailEl) detailEl.textContent = "";
    var spinner = document.querySelector(".spinner");
    if (spinner) spinner.style.display = "none";
    if (errorEl) {
      errorEl.hidden = false;
      errorEl.textContent = String(err && err.message ? err.message : err);
    }
  }

  function syncDock(snap) {
    if (!dockEl || !snap) return;
    var showPick = snap.dirSupported;
    var showExport = snap.musicFileCount > 0 && snap.dirState !== "granted";
    var showStatus = snap.dirState === "granted" && snap.dirName;

    if (!showPick && !showExport) {
      dockEl.hidden = true;
      return;
    }
    dockEl.hidden = false;

    if (statusEl) {
      if (showStatus) {
        statusEl.hidden = false;
        statusEl.textContent = "Folder: " + snap.dirName;
      } else {
        statusEl.hidden = true;
      }
    }

    if (pickBtn) {
      pickBtn.hidden = !showPick;
      if (snap.dirState === "prompt" && snap.dirName) {
        pickBtn.textContent = "Resume " + snap.dirName;
      } else if (snap.dirState === "granted") {
        pickBtn.textContent = "Change folder";
      } else {
        pickBtn.textContent = "Music folder…";
      }
    }

    if (exportBtn) {
      exportBtn.hidden = !showExport;
      if (snap.musicFileCount === 1) {
        exportBtn.textContent = "Save 1 file";
      } else if (snap.musicFileCount > 1) {
        exportBtn.textContent = "Export " + snap.musicFileCount + " files (.zip)";
      }
    }
  }

  if (window.__amdlFS) {
    window.__amdlFS.onChange(syncDock);
    if (pickBtn) {
      pickBtn.addEventListener("click", function () {
        var st = window.__amdlFS.getStatus();
        var op = st.dirState === "prompt"
          ? window.__amdlFS.resumeMusicDirectory()
          : window.__amdlFS.pickMusicDirectory();
        op.catch(function (err) {
          if (err && err.name === "AbortError") return;
          console.warn("[amdl-browser-fs]", err);
        });
      });
    }
    if (exportBtn) {
      exportBtn.addEventListener("click", function () {
        window.__amdlFS.exportMusicZip("AMDL-Music.zip");
      });
    }
  }

  if (!wasmFile) {
    showError("Missing WASM bundle metadata.");
    return;
  }

  var fsReady = window.__amdlFS && window.__amdlFS.ready ? window.__amdlFS.ready : Promise.resolve();

  var go = new Go();
  go.env = {};
  if (defaultWispURL && defaultWispURL !== "{{WISP_URL}}") {
    go.env.BROWSER_WISP_URL = defaultWispURL;
  }

  function loadWasm() {
    return fetch(wasmFile).then(function (resp) {
      if (!resp.ok) {
        throw new Error("HTTP " + resp.status + " loading " + wasmFile);
      }
      var contentLen = parseInt(resp.headers.get("Content-Length") || "0", 10);
      var isCompressed = Boolean(resp.headers.get("Content-Encoding"));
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
    });
  }

  Promise.all([fsReady, loadWasm()])
    .then(function (results) {
      if (window.__amdlFS) {
        syncDock(window.__amdlFS.getStatus());
      }
      if (fallbackTotal > 0 && detailEl) {
        detailEl.textContent = "";
      }
      return go.run(results[1].instance);
    })
    .catch(showError);
})();
