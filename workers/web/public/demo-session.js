const apiURL = "https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit";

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

async function createBinding() {
  const subtle = globalThis.crypto?.subtle;
  if (!subtle) return null;
  try {
    const pair = await subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign", "verify"]);
    const { kty, crv, x, y } = await subtle.exportKey("jwk", pair.publicKey);
    return { privateKey: pair.privateKey, jwk: { kty, crv, x, y } };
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
}) {
  const endpoint = sessionEndpoint(wrapperUrl, origin);
  const enabled = Boolean(endpoint && typeof siteKey === "string" && siteKey.trim());
  let binding, inFlight, refreshTimer;
  let lastMintedAt = null, refreshAt = null;
  let started = false, disposed = false;

  function getBinding() {
    return binding ??= createBinding();
  }

  async function getDpopPrivateKey() {
    if (!enabled || disposed) return null;
    return (await getBinding())?.privateKey ?? null;
  }

  function visible() {
    return !documentObj || documentObj.visibilityState === "visible";
  }

  function schedule() {
    clearTimeout(refreshTimer);
    if (!started || disposed || !visible() || refreshAt === null) return;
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
      deadline(10000, "Turnstile load");
      const keys = getBinding();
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
      if (!proactive) inFlight.proactive = false;
      return inFlight.promise;
    }
    clearTimeout(refreshTimer);
    // Retry a deferred or failed attempt on the next visible/online event.
    refreshAt = 0;
    if (proactive && !visible()) return Promise.resolve({ ok: false, error: "Demo page hidden" });
    inFlight = { proactive, controller: new AbortController() };
    inFlight.promise = mint(inFlight)
      .catch(error => {
        const message = String(error?.message || error);
        if (started && !disposed) console.warn("Demo session failed", reason, message);
        return { ok: false, error: message };
      })
      .finally(() => { inFlight = null; });
    return inFlight.promise;
  }

  function refreshSession({ startedAt, reason } = {}) {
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

  return { enabled, getDpopPrivateKey, ensureSession, refreshSession, startLifecycle, dispose };
}
