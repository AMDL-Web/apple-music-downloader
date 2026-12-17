(function () {
  var wasmMeta = document.querySelector('meta[name="amdl-wasm"]');
  var sizeMeta = document.querySelector('meta[name="amdl-wasm-size"]');
  var wispMeta = document.querySelector('meta[name="amdl-wisp-url"]');
  var wasmFile = wasmMeta ? wasmMeta.getAttribute("content") : "";
  var rawSize = sizeMeta ? parseInt(sizeMeta.getAttribute("content") || "0", 10) : 0;
  var defaultWispURL = wispMeta ? wispMeta.getAttribute("content") || "" : "";

  var detailEl = document.getElementById("boot-detail");
  var errorEl = document.getElementById("boot-error");
  var trackEl = document.getElementById("boot-track");
  var titleEl = document.getElementById("boot-title");
  var dockEl = document.getElementById("fs-dock");
  var statusEl = document.getElementById("fs-status");
  var pickBtn = document.getElementById("fs-pick");
  var exportBtn = document.getElementById("fs-export");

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

  Promise.all([fsReady, loadAMDLWasm(go, wasmFile, rawSize)])
    .then(function (results) {
      if (window.__amdlFS) {
        syncDock(window.__amdlFS.getStatus());
      }
      if (rawSize > 0 && detailEl) {
        detailEl.textContent = "";
      }
      return go.run(results[1].instance);
    })
    .catch(showError);
})();
