(function () {
  var PREF_COOKIE = "amdl_console";
  var wasmMeta = document.querySelector('meta[name="amdl-wasm"]');
  var sizeMeta = document.querySelector('meta[name="amdl-wasm-size"]');
  var wasmFile = wasmMeta ? wasmMeta.getAttribute("content") : "";
  var rawSize = sizeMeta ? parseInt(sizeMeta.getAttribute("content") || "0", 10) : 0;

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

  loadAMDLWasm(go, wasmFile, rawSize)
    .then(function (result) {
      if (rawSize > 0 && detailEl) {
        detailEl.textContent = "";
      }
      return go.run(result.instance);
    })
    .catch(showError);
})();
