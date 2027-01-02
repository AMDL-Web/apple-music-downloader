const apiURL = "https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit";
const KEY_DB_NAME = "amdl-demo-session";
const KEY_STORE_NAME = "kv";
const KEY_RECORD_ID = "dpop-key-v1";

function base64url(bytes) {
  let binary = "";
  for (let i = 0; i < bytes.length; i++) binary += String.fromCharCode(bytes[i]);
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

async function computeJkt(subtle, jwk) {
  if (!subtle || !jwk?.x || !jwk?.y) return "";
  const canonical = JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y });
  const digest = await subtle.digest("SHA-256", new TextEncoder().encode(canonical));
  return base64url(new Uint8Array(digest));
}

function withKeyDB(idb, fn) {
  if (!idb || typeof idb.open !== "function") return Promise.resolve(null);
  return new Promise(resolve => {
    try {
      const req = idb.open(KEY_DB_NAME, 1);
      req.onupgradeneeded = () => {
        const db = req.result;
        if (!db.objectStoreNames.contains(KEY_STORE_NAME)) db.createObjectStore(KEY_STORE_NAME);
      };
      req.onerror = () => resolve(null);
      req.onsuccess = () => {
        const db = req.result;
        const done = value => { try { db.close(); } catch {} resolve(value); };
        Promise.resolve(fn(db)).then(done, () => done(null));
      };
    } catch {
      resolve(null);
    }
  });
}

function loadPersistedBinding(idb) {
  return withKeyDB(idb, db => new Promise(resolve => {
    try {
      const tx = db.transaction(KEY_STORE_NAME, "readonly");
      const req = tx.objectStore(KEY_STORE_NAME).get(KEY_RECORD_ID);
      req.onsuccess = () => {
        const rec = req.result;
        if (rec?.privateKey && rec?.jwk?.kty === "EC" && rec?.jwk?.crv === "P-256" && rec?.jwk?.x && rec?.jwk?.y) {
          resolve({ privateKey: rec.privateKey, jwk: rec.jwk, jkt: typeof rec.jkt === "string" ? rec.jkt : "" });
        } else {
          resolve(null);
        }
      };
      req.onerror = () => resolve(null);
    } catch {
      resolve(null);
    }
  }));
}

function savePersistedBinding(idb, record) {
  return withKeyDB(idb, db => new Promise(resolve => {
    try {
      const tx = db.transaction(KEY_STORE_NAME, "readwrite");
      tx.oncomplete = () => resolve(true);
      tx.onabort = tx.onerror = () => resolve(false);
      tx.objectStore(KEY_STORE_NAME).put(record, KEY_RECORD_ID);
    } catch {
      resolve(false);
    }
  }));
}

function sessionEndpoint(wrapperUrl, origin) {
  try {
    const url = new URL(wrapperUrl);
    if (!["https:", "http:"].includes(url.protocol) || url.origin !== origin ||
        url.username || url.password || url.search || url.hash) return "";
    return url.origin + url.pathname.replace(/\/+$/, "") + "/_session";
  } catch {
    return "";
  }
}

async function createBinding(idb) {
  const subtle = globalThis.crypto?.subtle;
  if (!subtle) return null;
  try {
    const saved = await loadPersistedBinding(idb);
    if (saved) {
      if (!saved.jkt) saved.jkt = await computeJkt(subtle, saved.jwk);
      return saved;
    }
    const pair = await subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign", "verify"]);
    const { kty, crv, x, y } = await subtle.exportKey("jwk", pair.publicKey);
    const jwk = { kty, crv, x, y };
    const jkt = await computeJkt(subtle, jwk);
    const record = { privateKey: pair.privateKey, jwk, jkt };
    await savePersistedBinding(idb, record);
    return record;
  } catch (error) {
    console.warn("Demo proof key unavailable", error);
    return null;
  }
}

function loadAPI(documentObj, windowObj, signal) {
  if (windowObj.turnstile) return windowObj.turnstile;
  return new Promise((resolve, reject) => {
    const script = documentObj.createElement("script");
    script.src = apiURL;
    script.async = true;
    const remove = () => script.remove();
    script.onload = () => {
      signal.removeEventListener("abort", remove);
      const api = windowObj.turnstile;
      if (api) resolve(api);
      else reject(Error("Turnstile API unavailable"));
    };
    script.onerror = () => {
      script.remove();
      reject(Error("Failed to load Turnstile"));
    };
    signal.addEventListener("abort", remove, { once: true });
    documentObj.head.append(script);
  });
}

export function createDemoSessionManager({
  siteKey, wrapperUrl, origin = globalThis.location?.origin,
  fetchFn = globalThis.fetch, loadTurnstile, container, now = Date.now,
  onInteractiveChange = () => {}, documentObj = globalThis.document, windowObj = globalThis.window,
  indexedDBObj = globalThis.indexedDB, requireActivity = false,
}) {
  const endpoint = sessionEndpoint(wrapperUrl, origin);
  const enabled = Boolean(endpoint && typeof siteKey === "string" && siteKey.trim());
  let binding, inFlight, refreshTimer;
  let lastMintedAt = null, refreshAt = null, lastActivityAt = null;
  let activityRequired = Boolean(requireActivity);
  let legacyFallback = false;
  let started = false, disposed = false, warmed = false;

  function getBinding() {
    return binding ??= createBinding(indexedDBObj);
  }

  async function getDpopPrivateKey() {
    if (!enabled || disposed) return null;
    return (await getBinding())?.privateKey ?? null;
  }

  function visible() {
    return !documentObj || documentObj.visibilityState === "visible";
  }

  function hasRecentActivity() {
    if (!activityRequired) return true;
    if (lastActivityAt === null) return false;
    return lastMintedAt === null || lastActivityAt > lastMintedAt;
  }

  function schedule() {
    clearTimeout(refreshTimer);
    if (!started || disposed || !visible() || refreshAt === null) return;
    if (activityRequired && !hasRecentActivity()) return;
    const delay = refreshAt - now();
    if (delay <= 0) void ensureSession({ reason: "proactive" });
    else refreshTimer = setTimeout(schedule, Math.min(delay, 0x7fffffff));
  }

  // Each attempt owns its widget. A late callback must never reopen the
  // prompt or supply a token to another exchange.
  async function verify(api, aborted) {
    let widget, interactive = false, finished = false;
    function show(visible) {
      if (finished || interactive === visible) return;
      interactive = visible;
      onInteractiveChange(visible);
    }
    try {
      const challenge = new Promise((resolve, reject) => {
        widget = api.render(container, {
          sitekey: siteKey,
          appearance: "interaction-only",
          execution: "execute",
          action: "demo-wrapper",
          retry: "never",
          callback: resolve,
          "before-interactive-callback": () => show(true),
          "after-interactive-callback": () => show(false),
          "error-callback": code => reject(Error("Turnstile error " + code)),
          "expired-callback": () => reject(Error("Turnstile token expired")),
          "timeout-callback": () => reject(Error("Turnstile verification timed out")),
          "unsupported-callback": () => reject(Error("Turnstile unsupported")),
        });
        api.execute(widget);
      });
      return await Promise.race([challenge, aborted]);
    } finally {
      show(false);
      finished = true;
      if (widget != null) api.remove?.(widget);
    }
  }

  async function probeSession(signal, aborted, keys) {
    try {
      const key = await Promise.race([keys, aborted]);
      const probeUrl = key?.jkt ? `${endpoint}?jkt=${encodeURIComponent(key.jkt)}` : endpoint;
      const response = await Promise.race([
        fetchFn(probeUrl, { method: "GET", credentials: "same-origin", redirect: "error", signal }),
        aborted,
      ]);
      if (!response?.ok) return null;
      const result = await Promise.race([response.json(), aborted]);
      if (result?.ok === true && result?.active === true) return result;
      return null;
    } catch {
      return null;
    }
  }

  async function mint(attempt) {
    const { controller } = attempt;
    const { signal } = controller;
    const aborted = new Promise((_, reject) => {
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
    });
    let timer;
    function deadline(ms, stage) {
      clearTimeout(timer);
      timer = setTimeout(() => controller.abort(Error(stage + " timed out")), ms);
    }

    try {
      const keys = getBinding();
      if (attempt.probeFirst) {
        deadline(8000, "Demo session probe");
        const active = await probeSession(signal, aborted, keys);
        if (disposed) throw Error("Demo session disposed");
        if (active && attempt.probeFirst) {
          const delay = active.refreshAfterMs;
          // Reuse an already-valid session across reloads or after sliding renewal
          // without invoking Turnstile unless it is right near expiry.
          if (!attempt.proactive || (Number.isFinite(delay) && delay > 60_000)) {
            lastMintedAt = now();
            refreshAt = Number.isFinite(delay) && delay > 0 ? lastMintedAt + delay : null;
            schedule();
            return { ok: true };
          }
        }
      }
      deadline(10000, "Turnstile load");
      const loading = loadTurnstile ? loadTurnstile() : loadAPI(documentObj, windowObj, signal);
      const api = await Promise.race([loading, aborted]);
      if (disposed) throw Error("Demo session disposed");
      if (attempt.proactive && !visible()) return { ok: false, error: "Demo page hidden" };

      deadline(60000, "Turnstile verification");
      const turnstileToken = await verify(api, aborted);
      if (!turnstileToken) throw Error("Missing Turnstile token");
      const key = await Promise.race([keys, aborted]);
      deadline(15000, "Demo session exchange");
      const exchange = fetchFn(endpoint, {
        method: "POST",
        credentials: "same-origin",
        redirect: "error",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ turnstileToken, dpopJwk: key?.jwk }),
        signal,
      });
      const response = await Promise.race([exchange, aborted]);
      if (!response.ok) throw Error("Demo session HTTP " + response.status);
      const result = await Promise.race([response.json(), aborted]);
      if (result?.ok !== true) throw Error(result?.error || "Demo session rejected");
      lastMintedAt = now();
      const delay = result.refreshAfterMs;
      refreshAt = Number.isFinite(delay) && delay > 0 ? lastMintedAt + delay : null;
      schedule();
      return { ok: true };
    } finally {
      clearTimeout(timer);
    }
  }

  function ensureSession({ reason } = {}) {
    if (!enabled || disposed) return Promise.resolve({ ok: false });
    const proactive = reason === "proactive";
    if (inFlight) {
      // A playback 401 can join a scheduled check while the script loads.
      // Keep that shared attempt alive even if the tab has since been hidden.
      if (!proactive) {
        inFlight.proactive = false;
        if (reason !== "warm") inFlight.probeFirst = false;
      }
      return inFlight.promise;
    }
    clearTimeout(refreshTimer);
    if (proactive && activityRequired && !hasRecentActivity()) {
      return Promise.resolve({ ok: false, error: "Demo wrapper idle" });
    }
    // Retry a deferred or failed attempt on the next visible/online event.
    refreshAt = 0;
    if (proactive && !visible()) return Promise.resolve({ ok: false, error: "Demo page hidden" });
    const probeFirst = reason === "warm" || (proactive && (activityRequired || legacyFallback));
    inFlight = { proactive, probeFirst, controller: new AbortController() };
    inFlight.promise = mint(inFlight)
      .catch(error => {
        const message = String(error?.message || error);
        if (started && !disposed) console.warn("Demo session failed", reason, message);
        return { ok: false, error: message };
      })
      .finally(() => { inFlight = null; });
    return inFlight.promise;
  }

  function enableLegacyFallback() {
    if (!enabled || disposed) return;
    activityRequired = false;
    legacyFallback = true;
    if (!warmed) {
      warmed = true;
      void ensureSession({ reason: "warm" });
      return;
    }
    schedule();
  }

  function noteActivity() {
    if (!enabled || disposed) return;
    lastActivityAt = now();
    if (!warmed) {
      warmed = true;
      void ensureSession({ reason: "warm" });
      return;
    }
    schedule();
  }

  function refreshSession({ startedAt, reason } = {}) {
    lastActivityAt = now();
    warmed = true;
    // The request and mint may share a millisecond on coarse browser clocks.
    if (!disposed && lastMintedAt !== null && Number.isFinite(startedAt) && lastMintedAt >= startedAt) {
      return Promise.resolve({ ok: true });
    }
    return ensureSession({ reason });
  }

  function startLifecycle() {
    if (!enabled || started || disposed) return;
    started = true;
    documentObj?.addEventListener("visibilitychange", schedule);
    windowObj?.addEventListener("online", schedule);
    schedule();
  }

  function dispose() {
    disposed = true;
    clearTimeout(refreshTimer);
    inFlight?.controller.abort(Error("Demo session disposed"));
    if (started) {
      documentObj?.removeEventListener("visibilitychange", schedule);
      windowObj?.removeEventListener("online", schedule);
    }
  }

  return {
    enabled,
    getDpopPrivateKey,
    ensureSession,
    enableLegacyFallback,
    noteActivity,
    refreshSession,
    startLifecycle,
    dispose,
  };
}

// Legacy builds (<= v2.8.3) read __amdlDemo.wrapperUrl when starting their
// backend worker, but never read refreshWrapperSession / onWrapperActivity /
// dpopPrivateKey because they predate the demo-session protocol. Detect that
// synchronously in a microtask and fall back to probing/minting an L1 session
// so pinned stable builds do not stall on 401 after unverified grace expires.
export function attachDemoSessionProperties(target, demoSession, { wrapperUrl, dpopPrivateKey }) {
  let sessionBridgeRead = false;
  let fallbackScheduled = false;
  Object.defineProperties(target, {
    wrapperUrl: {
      enumerable: true,
      configurable: true,
      get() {
        if (demoSession && !sessionBridgeRead && !fallbackScheduled) {
          fallbackScheduled = true;
          queueMicrotask(() => {
            if (!sessionBridgeRead) demoSession.enableLegacyFallback?.();
          });
        }
        return wrapperUrl;
      },
    },
    dpopPrivateKey: {
      enumerable: true,
      configurable: true,
      get() {
        sessionBridgeRead = true;
        return dpopPrivateKey;
      },
    },
    onWrapperActivity: {
      enumerable: true,
      configurable: true,
      get() {
        sessionBridgeRead = true;
        return demoSession?.noteActivity;
      },
    },
    refreshWrapperSession: {
      enumerable: true,
      configurable: true,
      get() {
        sessionBridgeRead = true;
        return demoSession?.refreshSession;
      },
    },
  });
  return target;
}
