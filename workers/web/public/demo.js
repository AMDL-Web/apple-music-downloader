import { channelOptions, channels as defaultChannels, checkIntervalMs, relay, resolveChannel, selectBuild, title } from "./versions.js";
import {
  forgetDatabase,
  formatDatabaseLabel,
  isValidProfileDatabase,
  listKnownDatabases,
  nextProfileDatabase,
  parseNewerSchemaError,
  profileDatabase,
  readSQLiteUserVersion,
  recordBuildSchema,
  rememberDatabase,
  schemaDatabase,
  selectDatabaseForBuild,
} from "./profile.js";
import { t } from "./strings.js";
import { createDemoSessionManager } from "./demo-session.js";

const $ = id => document.getElementById(id);
const storageKey = "amdl:demo:v1";
const buildIdPattern = /^[a-f0-9]{16,64}$/;
function safeBuildId(b) {
  const raw = String(b?.id || "");
  if (!buildIdPattern.test(raw)) throw Error("Invalid build ID");
  return raw.replace(/[^a-f0-9]/g, "");
}
const path = b => `/build/${safeBuildId(b)}/`;
const profileLock = "amdl:demo:sqlite";
const cacheName = "amdl-demo-v1";
const cacheKey = b => `${location.origin}/_wasm/${b.id}`;
const backendCacheKey = b => `${location.origin}/_wasm/${b.id}/backend`;
const form = $("launcher");
const query = new URLSearchParams(location.search);
let builds = [], active = null, activeChannel = "", last = {}, running = false, updatePrompt = false;
let slideIndex = 0, maxReached = 0, totalSlides = 4;
let pageTitle = "AMDL", instanceMode = "self-hosted", defaultWispSetting = "same-origin", seedConfig = null;
let configuredChannels = [...defaultChannels];
let wrapperUrl = "", wrapperRateLimit = null, defaultTheme = "", defaultAtmos = "";
let demoSession = null;
let updateCheckIntervals = null;
let availableUpdate = null, updateWatcherStarted = false, lastCheckAt = 0, checkingUpdate = false;
let activeDatabase = "", pendingSchemaFallback = "", pendingDatabase = "";
let knownDatabases = [];
const updateListeners = new Set();

async function discoverDatabases(activeName) {
  let discovered = [];
  if (typeof indexedDB !== "undefined" && typeof indexedDB.databases === "function") {
    try {
      const list = await indexedDB.databases();
      discovered = list.map(entry => entry?.name).filter(isValidProfileDatabase);
    } catch { discovered = []; }
  }
  const names = listKnownDatabases(localStorage, discovered, activeName);
  knownDatabases = names;
  const schemas = await Promise.all(names.map(name => probeSQLiteUserVersion(name)));
  const labels = { default: t("dbDefault"), profile: t("dbProfile") };
  return [
    ...names.map((id, i) => ({ id, label: formatDatabaseLabel(id, schemas[i], labels) })),
    { id: "__new__", label: t("dbNew") },
  ];
}

function probeSQLiteUserVersion(dbName) {
  return new Promise(resolve => {
    if (!dbName || typeof indexedDB === "undefined") return resolve(0);
    let created = false;
    let req;
    try { req = indexedDB.open(dbName); } catch { return resolve(0); }
    req.onupgradeneeded = () => {
      // Never create an empty IndexedDB while probing for an existing schema version.
      created = true;
      try { req.transaction?.abort(); } catch {}
    };
    req.onerror = () => resolve(0);
    req.onsuccess = () => {
      const db = req.result;
      if (created || !db.objectStoreNames.contains("files")) {
        try { db.close(); } catch {}
        return resolve(0);
      }
      try {
        const tx = db.transaction("files", "readonly");
        const getReq = tx.objectStore("files").get("/amdl/data/amdl.db");
        getReq.onsuccess = () => {
          const ver = readSQLiteUserVersion(getReq.result?.data);
          try { db.close(); } catch {}
          resolve(ver);
        };
        getReq.onerror = () => { try { db.close(); } catch {} resolve(0); };
      } catch {
        try { db.close(); } catch {}
        resolve(0);
      }
    };
  });
}

function resolveDefaultWisp() {
  if (!defaultWispSetting || defaultWispSetting === "disabled") return "disabled";
  if (defaultWispSetting === "same-origin") {
    const scheme = location.protocol === "https:" ? "wss:" : "ws:";
    return `${scheme}//${location.host}/wisp/`;
  }
  return defaultWispSetting;
}

try {
  last = JSON.parse(localStorage.getItem(storageKey)) || {};
  last.wisp = relay(last.wisp || "");
} catch { last = {}; }

function save(value) {
  try {
    localStorage.setItem(storageKey, JSON.stringify(value));
    last = value;
    return true;
  } catch (error) {
    console.warn("App preferences unavailable", error);
    return false;
  }
}

function readStaticState() {
  const el = $("demo-state");
  if (!el || !el.textContent) return null;
  try {
    return JSON.parse(el.textContent);
  } catch {
    return null;
  }
}

async function versions() {
  const res = await fetch("/versions.json", { cache: "no-store" });
  if (!res.ok) throw Error(`Version list: HTTP ${res.status}`);
  const list = await res.json();
  if (!list.length) throw Error("No available builds");
  return list;
}

function bindRadios() {
  for (const input of form.querySelectorAll('input[name="build"]')) {
    const build = builds.find(b => b.id === input.value);
    if (!build) continue;
    input.onchange = () => {
      activeChannel = input.dataset.channel || "";
      choose(build);
    };
  }
}

function syncLaunchButton() {
  const onFinal = slideIndex === totalSlides - 1;
  const startBtn = $("start");
  const nextBtn = $("next-slide");
  const prevBtn = $("prev-slide");
  const githubLink = $("github-link");
  if (githubLink) githubLink.hidden = slideIndex !== 0;
  if (prevBtn) prevBtn.hidden = slideIndex === 0;
  if (nextBtn) nextBtn.hidden = onFinal;
  if (startBtn) {
    startBtn.hidden = !onFinal;
    startBtn.disabled = !onFinal || !active || running;
  }
}

const MYGO_EASE_OUT = "cubic-bezier(0.33, 1, 0.68, 1)"; // 1 - (1 - t)^3
const MYGO_SWITCH_OUT_MS = 140;
const MYGO_SWITCH_IN_DELAY_MS = 55;
const MYGO_SWITCH_IN_MS = 180;
const MYGO_SWITCH_OFFSET_PX = 14;
const MYGO_SWITCH_BLUR_PX = 6;
const slideAnims = new WeakMap();

function stopSlideAnim(el) {
  const anim = slideAnims.get(el);
  if (anim) {
    anim.cancel();
    slideAnims.delete(el);
  }
  el.classList.remove("is-exiting");
}

function renderPagerUI(prevIdx, animate = false) {
  const slides = [...form.querySelectorAll(".slide")];
  const dots = [...form.querySelectorAll(".dot")];
  const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
  const shouldAnimate = animate && !reduced && prevIdx !== slideIndex && prevIdx >= 0 && prevIdx < slides.length;
  const dir = slideIndex > prevIdx ? 1 : -1;

  slides.forEach((el, i) => {
    stopSlideAnim(el);
    const current = i === slideIndex;
    el.classList.toggle("is-active", current);
    el.setAttribute("aria-hidden", current ? "false" : "true");
    if (current) el.removeAttribute("inert");
    else el.setAttribute("inert", "");
  });

  if (shouldAnimate && typeof slides[slideIndex].animate === "function") {
    const outEl = slides[prevIdx];
    const inEl = slides[slideIndex];
    // Outgoing layer: 140ms EaseOut fade + progressive blur (6px) + shift -dir*14px.
    outEl.classList.add("is-exiting");
    const outAnim = outEl.animate([
      { opacity: 1, filter: "blur(0px)", transform: "translateX(0px)" },
      { opacity: 0, filter: `blur(${MYGO_SWITCH_BLUR_PX}px)`, transform: `translateX(${-dir * MYGO_SWITCH_OFFSET_PX}px)` },
    ], {
      duration: MYGO_SWITCH_OUT_MS,
      easing: MYGO_EASE_OUT,
      fill: "forwards",
    });
    slideAnims.set(outEl, outAnim);
    outAnim.onfinish = () => {
      if (slideAnims.get(outEl) === outAnim) {
        outEl.classList.remove("is-exiting");
        outAnim.cancel();
        slideAnims.delete(outEl);
      }
    };

    // Incoming layer: wait 55ms, then enter crisp (zero blur) over 180ms EaseOut from +dir*14px.
    const inAnim = inEl.animate([
      { opacity: 0, transform: `translateX(${dir * MYGO_SWITCH_OFFSET_PX}px)` },
      { opacity: 1, transform: "translateX(0px)" },
    ], {
      duration: MYGO_SWITCH_IN_MS,
      delay: MYGO_SWITCH_IN_DELAY_MS,
      easing: MYGO_EASE_OUT,
      fill: "backwards",
    });
    slideAnims.set(inEl, inAnim);
    inAnim.onfinish = () => {
      if (slideAnims.get(inEl) === inAnim) slideAnims.delete(inEl);
    };
  }

  dots.forEach((dot, i) => {
    const isActive = i === slideIndex;
    const isRead = i <= maxReached && !isActive;
    const isLocked = i > maxReached;
    dot.classList.toggle("is-active", isActive);
    dot.classList.toggle("is-read", isRead);
    dot.setAttribute("aria-current", isActive ? "step" : "false");
    dot.disabled = isLocked;
    if (isLocked) dot.setAttribute("aria-disabled", "true");
    else dot.removeAttribute("aria-disabled");
  });
  syncLaunchButton();
}

function goTo(target) {
  const clamped = Math.max(0, Math.min(totalSlides - 1, target));
  // Non-skippable invariant: cannot jump past maxReached.
  if (clamped > maxReached || clamped === slideIndex) return;
  const prev = slideIndex;
  slideIndex = clamped;
  renderPagerUI(prev, true);
}

function advanceOne() {
  if (slideIndex >= totalSlides - 1) return;
  const next = slideIndex + 1;
  if (next > maxReached) maxReached = next;
  goTo(next);
}

function unlockToFinal() {
  const prev = slideIndex;
  maxReached = totalSlides - 1;
  slideIndex = totalSlides - 1;
  renderPagerUI(prev);
}

function bindPager() {
  const slides = [...form.querySelectorAll(".slide")];
  const dots = [...form.querySelectorAll(".dot")];
  const prevBtn = $("prev-slide");
  const nextBtn = $("next-slide");
  if (!slides.length) return;
  totalSlides = slides.length;
  slideIndex = 0;
  maxReached = 0;
  renderPagerUI(0);

  prevBtn?.addEventListener("click", () => goTo(slideIndex - 1));
  nextBtn?.addEventListener("click", () => advanceOne());
  dots.forEach((dot, i) => dot.addEventListener("click", () => goTo(i)));
  document.addEventListener("keydown", event => {
    if ($("welcome").hidden || running) return;
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    const tag = event.target?.tagName;
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return;
    if (event.key === "ArrowRight") {
      event.preventDefault();
      advanceOne();
    } else if (event.key === "ArrowLeft") {
      event.preventDefault();
      goTo(slideIndex - 1);
    }
  });
}

async function cached(b) {
  try {
    const cache = await caches.open(cacheName);
    const uiHit = await cache.match(cacheKey(b));
    if (!uiHit) return null;
    if (b.split) {
      const workerHit = await cache.match(backendCacheKey(b));
      if (!workerHit) return null;
    }
    return uiHit;
  } catch { return null; }
}

async function deleteBuildCache(id) {
  if (!id) return;
  try {
    const cache = await caches.open(cacheName);
    await Promise.all([
      cache.delete(`${location.origin}/_wasm/${id}`),
      cache.delete(`${location.origin}/_wasm/${id}/backend`),
    ]);
  } catch (error) {
    console.warn("WASM cache cleanup unavailable", error);
  }
}

async function choose(b) {
  active = b;
  syncLaunchButton();
  if (!b) {
    $("status").textContent = t("missing");
    return null;
  }
  const hit = await cached(b);
  if (active !== b || running) return hit;
  if (updatePrompt && b === expectedLatest()) {
    const detail = hit ? t("cached") : `${(b.bytes / 1e6).toFixed(2)} MB`;
    $("status").textContent = `${t("update", title(b))} · ${detail}`;
    $("start").lastElementChild.textContent = t("updateStart");
    $("start").firstElementChild.hidden = !!hit;
    syncLaunchButton();
    return hit;
  }
  if (hit) {
    $("status").textContent = t("cached");
    $("start").lastElementChild.textContent = t("open");
    $("start").firstElementChild.hidden = true;
    syncLaunchButton();
    return hit;
  }
  $("status").textContent = t("size", (b.bytes / 1e6).toFixed(2));
  $("start").lastElementChild.textContent = t("start");
  $("start").firstElementChild.hidden = false;
  syncLaunchButton();
  return null;
}

async function loadWasm(file) {
  const cache = await caches.open(cacheName).catch(() => null);
  const hit = cache ? await cache.match(cacheKey(active)).catch(() => null) : null;
  if (hit) return hit;
  $("status").textContent = t("download");
  const res = await fetch(file);
  if (!res.ok) throw Error(`WASM: HTTP ${res.status}`);
  // Cache the module separately from the shell. Never auto-start on a
  // preference alone: eviction must bring back the size/consent screen.
  if (cache) {
    const copy = res.clone();
    cache.put(cacheKey(active), copy).catch(error => console.warn("WASM cache unavailable", error));
  }
  return res;
}

function failed(error) {
  console.error(pageTitle, error);
  const detail = String(error?.message || (typeof error === "string" ? error : "")).replace(/\s+/g, " ").trim();
  const mismatch = parseNewerSchemaError(detail);
  if (mismatch && active) {
    recordBuildSchema(localStorage, active.id, mismatch.supportedVersion);
    const targetDB = schemaDatabase(mismatch.supportedVersion);
    const token = `${active.id}:${mismatch.supportedVersion}`;
    if (activeDatabase !== targetDB && pendingSchemaFallback !== token) {
      try {
        sessionStorage.setItem("amdl:schemaFallback", token);
        sessionStorage.setItem("amdl:launch", activeChannel ? `channel:${activeChannel}` : active.id);
      } catch {}
      try { window.__amdlBackendBridge?.close(); } catch {}
      location.replace("/");
      return;
    }
  }
  running = false;
  delete document.documentElement.dataset.demoBoot;
  unlockToFinal();
  $("welcome").hidden = false;
  $("progress").hidden = true;
  $("status").textContent = t("failed");
  $("status").title = detail || "";
  $("start").disabled = false;
  $("start").lastElementChild.textContent = t("retry");
  $("start").onclick = event => { event.preventDefault(); location.replace("/?welcome"); };
  if (active && !detail.includes("open database:")) deleteBuildCache(active.id);
}

async function launch() {
  if (running || !active) return;
  running = true;
  const primary = profileDatabase(localStorage, last.id);
  const preferred = isValidProfileDatabase(pendingDatabase)
    ? pendingDatabase
    : (isValidProfileDatabase(last.db) ? last.db : primary);
  const targetSchema = await probeSQLiteUserVersion(preferred);
  let { database } = selectDatabaseForBuild(localStorage, last.id, active.id, targetSchema, preferred);
  if (pendingSchemaFallback.startsWith(`${active.id}:`)) {
    const ver = Number(pendingSchemaFallback.slice(active.id.length + 1));
    if (Number.isInteger(ver) && ver > 0) database = schemaDatabase(ver);
  }
  activeDatabase = database;
  rememberDatabase(localStorage, database);
  // SQLite lives in memory between IDB flushes. Two writers would silently
  // replace each other's changes, even if each IDB transaction is atomic.
  return navigator.locks.request(`${profileLock}:${database}`, { ifAvailable: true }, async lock => {
    if (!lock) {
      running = false;
      delete document.documentElement.dataset.demoBoot;
      unlockToFinal();
      $("welcome").hidden = false;
      $("status").textContent = t("blocked");
      return;
    }
    await bootApp(database);
    // Keep the lock until the document is destroyed, not just until boot.
    await new Promise(() => {});
  });
}

async function bootApp(database) {
  const b = active;
  form.querySelectorAll("input, button").forEach(el => { el.disabled = true; });
  $("status").textContent = t("loading");
  if (!$("welcome").hidden) {
    $("progress").hidden = false;
  }
  $("start").lastElementChild.textContent = t("loading");
  const databaseChoices = await discoverDatabases(database);
  const response = await fetch(path(b) + "index.html");
  if (!response.ok) throw Error(`Shell: HTTP ${response.status}`);
  const shell = new DOMParser().parseFromString(await response.text(), "text/html");
  const scripts = [...shell.scripts];
  for (const s of scripts) s.remove();
  // The standalone app must never interpret shared URLs as remote, Wisp or
  // demo flags. Only locally edited settings may opt in to a relay, while an
  // explicit #wrapper-connect? handoff fragment is preserved for app.wasm to
  // consume and scrub after displaying the confirmation dialog.
  const connectHash = /^#wrapper[-/]connect\?/i.test(location.hash) ? location.hash : "";
  history.replaceState(null, "", "/" + connectHash);
  const base = document.createElement("base");
  base.href = path(b);
  document.head.prepend(base);
  document.head.append(...shell.head.querySelectorAll("meta[name^=amdl-],style,link"));
  document.body.append(...shell.body.children);
  const customWisp = last.wisp || "";
  const wisp = customWisp || resolveDefaultWisp();
  const chanPrefix = "channel:";
  const currentOption = activeChannel && configuredChannels.includes(activeChannel)
    ? `${chanPrefix}${activeChannel}`
    : b.id;
  const buildVersionChoices = () => {
    const channelEntries = channelOptions(builds, configuredChannels).map(({ channel, build }) => ({
      id: `${chanPrefix}${channel}`,
      label: `${t(channel)} · ${title(build)}` + (build.id === b.id ? "" : ` · ${(build.bytes / 1e6).toFixed(2)} MB`),
    }));
    return currentOption === b.id
      ? [{ id: b.id, label: title(b) }, ...channelEntries]
      : channelEntries;
  };
  const wispNote = customWisp ? t("wisp") : (wisp === "disabled" ? t("wispOff") : t("default"));
  const sidebarLabel = activeChannel
    ? `${t(activeChannel)} · ${title(b)}` + (customWisp || wisp === "disabled" ? ` · ${wispNote}` : "")
    : `${title(b)} · ${wispNote}`;
  window.__amdlDemo = {
    mode: instanceMode,
    wisp, database, databases: databaseChoices, loadWasm, failed,
    cacheName,
    backendCacheKey: b.split ? backendCacheKey(b) : "",
    seedConfig,
    wrapperUrl,
    dpopPrivateKey: demoSession ? await demoSession.getDpopPrivateKey() : null,
    onWrapperActivity: demoSession?.noteActivity,
    refreshWrapperSession: demoSession?.refreshSession,
    wrapperRateLimit,
    defaultTheme,
    defaultAtmos,
    current: currentOption, apply, clear, welcome: () => leave("/?welcome"),
    versions: buildVersionChoices(),
    availableUpdate,
    onUpdate(fn) {
      if (typeof fn !== "function") return () => {};
      updateListeners.add(fn);
      if (availableUpdate) queueMicrotask(() => { try { fn(availableUpdate); } catch {} });
      return () => { updateListeners.delete(fn); };
    },
    installUpdate() {
      if (!availableUpdate || !activeChannel) return false;
      return apply(`${chanPrefix}${activeChannel}`, customWisp);
    },
    label: sidebarLabel,
  };
  const notifyUpdate = () => {
    if (window.__amdlDemo) {
      window.__amdlDemo.availableUpdate = availableUpdate;
      window.__amdlDemo.versions = buildVersionChoices();
    }
    for (const fn of updateListeners) {
      try { fn(availableUpdate); } catch {}
    }
  };
  const checkForUpdate = async () => {
    if (checkingUpdate || !activeChannel || !configuredChannels.includes(activeChannel)) return;
    checkingUpdate = true;
    lastCheckAt = Date.now();
    try {
      const latestList = await versions();
      builds = latestList;
      const next = resolveChannel(builds, activeChannel, configuredChannels);
      const nextUpdate = next && next.id !== b.id
        ? { id: next.id, version: title(next), label: `${title(next)} · ${(next.bytes / 1e6).toFixed(2)} MB` }
        : null;
      const changed = (availableUpdate?.id || "") !== (nextUpdate?.id || "");
      availableUpdate = nextUpdate;
      if (changed) notifyUpdate();
    } catch (error) {
      console.warn("Background update check failed", error);
    } finally {
      checkingUpdate = false;
    }
  };
  const startUpdateWatcher = () => {
    if (updateWatcherStarted) return;
    const intervalMs = checkIntervalMs(activeChannel, updateCheckIntervals);
    if (!intervalMs) return;
    updateWatcherStarted = true;
    // Quiet startup check once the UI settles, then periodic per-channel checks
    // while the tab is visible (plus catch-up when returning to a background tab).
    setTimeout(() => {
      if (document.visibilityState === "visible") checkForUpdate();
    }, 5000);
    setInterval(() => {
      if (document.visibilityState === "visible" && Date.now() - lastCheckAt >= intervalMs) {
        checkForUpdate();
      }
    }, Math.min(intervalMs, 60_000));
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "visible" && Date.now() - lastCheckAt >= intervalMs) {
        checkForUpdate();
      }
    });
  };
  const meter = new MutationObserver(() => {
    const fill = $("boot-fill")?.style.transform.match(/scaleX\(([\d.]+)\)/);
    if (fill) {
      $("progress").value = Number(fill[1]);
      $("status").textContent = Number(fill[1]) < 1 ? `${t("download")} · ${Math.floor(Number(fill[1]) * 100)}%` : t("loading");
    }
  });
  if ($("boot-fill")) {
    meter.observe($("boot-fill"), { attributes: true, attributeFilter: ["style"] });
  }
  const boot = new MutationObserver(() => {
    if (!document.querySelector("body > .mygo-window:not([data-mygo-pending])")) return;
    boot.disconnect();
    meter.disconnect();
    $("welcome").hidden = true;
    document.title = `${title(b)} · ${pageTitle}`;
    const persistedDB = /^amdl-demo-v\d+$/.test(database) ? (last.db || "") : database;
    save({ channel: activeChannel, id: b.id, wisp: customWisp, db: persistedDB });
    startUpdateWatcher();
  });
  boot.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ["data-mygo-pending"] });
  for (const script of scripts) {
    await new Promise((resolve, reject) => {
      const node = document.createElement("script");
      node.onload = resolve;
      node.onerror = () => reject(Error(script.getAttribute("src")));
      node.src = script.getAttribute("src");
      document.body.append(node);
    });
  }
}

async function leave(url) {
  try {
    await window.__amdlFS?.flush();
    window.__amdlBackendBridge?.close();
    location.replace(url);
  } catch (error) {
    console.error("Storage flush failed", error);
    sessionStorage.removeItem("amdl:launch");
    sessionStorage.removeItem("amdl:clear");
    alert(t("failed"));
  }
}

function apply(target, value, nextDatabase) {
  let nextChannel = "";
  let nextBuild = null;
  if (typeof target === "string" && target.startsWith("channel:")) {
    const ch = target.slice("channel:".length);
    if (!configuredChannels.includes(ch)) return false;
    nextBuild = resolveChannel(builds, ch, configuredChannels);
    if (!nextBuild) return false;
    nextChannel = ch;
  } else {
    nextBuild = builds.find(b => b.id === target) || null;
    if (!nextBuild) return false;
  }
  let chosenDB = /^amdl-demo-v\d+$/.test(activeDatabase) && nextBuild.id !== active?.id
    ? (isValidProfileDatabase(last.db) ? last.db : profileDatabase(localStorage, last.id))
    : activeDatabase;
  if (typeof nextDatabase === "string" && nextDatabase.trim() && nextDatabase !== activeDatabase) {
    if (nextDatabase === "__new__") {
      chosenDB = nextProfileDatabase(knownDatabases);
      rememberDatabase(localStorage, chosenDB);
    } else if (isValidProfileDatabase(nextDatabase)) {
      chosenDB = nextDatabase;
    } else {
      return false;
    }
  }
  try {
    const wisp = relay(value);
    sessionStorage.setItem("amdl:launch", nextChannel ? `channel:${nextChannel}` : nextBuild.id);
    if (chosenDB) sessionStorage.setItem("amdl:db", chosenDB);
    const persistedDB = /^amdl-demo-v\d+$/.test(chosenDB) ? (last.db || "") : chosenDB;
    if (!save({ channel: nextChannel, id: nextBuild.id, wisp, db: persistedDB })) {
      sessionStorage.removeItem("amdl:launch");
      sessionStorage.removeItem("amdl:db");
      return false;
    }
  } catch { return false; }
  leave("/");
  return true;
}

function expectedLatest() {
  if (activeChannel && configuredChannels.includes(activeChannel)) {
    return resolveChannel(builds, activeChannel, configuredChannels) || builds[0] || null;
  }
  return builds[0] || null;
}

function clear() {
  if (!confirm(t(instanceMode === "self-hosted" ? "confirmSelfHosted" : "confirm"))) return;
  try { sessionStorage.setItem("amdl:clear", window.__amdlDemo.database); }
  catch { alert(t("failed")); return; }
  leave("/?welcome");
}

form.onsubmit = event => {
  event.preventDefault();
  // Non-skippable guard: never allow launching before reaching the final slide.
  if (slideIndex < totalSlides - 1 || maxReached < totalSlides - 1) return;
  launch().catch(failed);
};

async function init() {
  const state = readStaticState();
  if (state?.title) pageTitle = state.title;
  if (state?.mode) instanceMode = state.mode;
  if (state && Array.isArray(state.channels) && state.channels.length) configuredChannels = state.channels;
  if (state && typeof state.wispUrl === "string") defaultWispSetting = state.wispUrl;
  if (state && typeof state.wrapperUrl === "string") wrapperUrl = state.wrapperUrl;
  if (state?.turnstileSiteKey && wrapperUrl) {
    const sheet = $("demo-verification");
    const manager = createDemoSessionManager({
      siteKey: state.turnstileSiteKey,
      wrapperUrl,
      container: $("demo-turnstile"),
      requireActivity: true,
      onInteractiveChange(visible) { if (sheet) sheet.hidden = !visible; },
    });
    if (manager.enabled) {
      demoSession = manager;
      manager.startLifecycle();
      window.addEventListener("pagehide", event => {
        if (!event.persisted) manager.dispose();
      });
    }
  }
  if (state && typeof state.wrapperRateLimit === "number") wrapperRateLimit = state.wrapperRateLimit;
  if (state && typeof state.defaultTheme === "string") defaultTheme = state.defaultTheme;
  if (state && typeof state.defaultAtmos === "string") defaultAtmos = state.defaultAtmos;
  if (state && state.updateCheckIntervals && typeof state.updateCheckIntervals === "object") {
    updateCheckIntervals = state.updateCheckIntervals;
  }
  if (state && state.seedConfig && typeof state.seedConfig === "object") seedConfig = state.seedConfig;
  let clearDB, start;
  try {
    clearDB = sessionStorage.getItem("amdl:clear");
    start = sessionStorage.getItem("amdl:launch");
    pendingDatabase = sessionStorage.getItem("amdl:db") || "";
    pendingSchemaFallback = sessionStorage.getItem("amdl:schemaFallback") || "";
    sessionStorage.removeItem("amdl:clear");
    sessionStorage.removeItem("amdl:launch");
    sessionStorage.removeItem("amdl:db");
    sessionStorage.removeItem("amdl:schemaFallback");
  } catch { /* First visits work without persistent storage. */ }
  // Explicit update/channel relaunches always consult live /versions.json so
  // short-TTL self-hosted SSR pages never bounce the user back to the old build.
  builds = (!start && state?.builds?.length) ? state.builds : await versions();
  if (clearDB && isValidProfileDatabase(clearDB)) {
    await navigator.locks.request(`${profileLock}:${clearDB}`, { ifAvailable: true }, async lock => {
      if (!lock) { alert(t("blocked")); return; }
      await new Promise((resolve, reject) => {
        const req = indexedDB.deleteDatabase(clearDB);
        req.onsuccess = resolve;
        req.onerror = () => reject(req.error);
        req.onblocked = () => { $("status").textContent = t("blocked"); };
      });
      if (clearDB !== profileDatabase(localStorage, last.id)) {
        forgetDatabase(localStorage, clearDB);
      }
      await deleteBuildCache(last.id);
      try { localStorage.removeItem("amdl:wasm:setupDone"); } catch { /* ignore */ }
      save({ channel: last.channel || "", wisp: last.wisp });
    });
  }

  bindRadios();
  bindPager();
  const knownId = last.id || "";
  const knownBuild = builds.find(b => b.id === knownId) || null;
  const savedChannel = typeof last.channel === "string"
    ? (configuredChannels.includes(last.channel) ? last.channel : "")
    : (knownBuild && configuredChannels.includes(knownBuild.channel) ? knownBuild.channel : configuredChannels[0] || "stable");
  const isWelcomeQuery = query.has("welcome");
  const hasVersionQuery = ["channel", "version", "commit"].some(k => query.has(k));

  if (hasVersionQuery) {
    if (query.has("channel") && !query.has("version") && !query.has("commit") && query.getAll("channel").length === 1) {
      const ch = query.get("channel");
      activeChannel = configuredChannels.includes(ch) ? ch : "";
      active = activeChannel ? resolveChannel(builds, activeChannel, configuredChannels) : null;
    } else {
      activeChannel = "";
      active = selectBuild(builds, query, knownId) || null;
    }
  } else if (savedChannel) {
    activeChannel = savedChannel;
    active = resolveChannel(builds, activeChannel, configuredChannels) || builds[0] || null;
  } else {
    activeChannel = "";
    active = knownBuild || builds[0] || null;
  }

  let launchTargetMatch = false;
  if (start) {
    if (start.startsWith("channel:")) {
      const ch = start.slice("channel:".length);
      const target = configuredChannels.includes(ch) ? resolveChannel(builds, ch, configuredChannels) : null;
      if (target) {
        activeChannel = ch;
        active = target;
        launchTargetMatch = true;
      }
    } else {
      const target = builds.find(b => b.id === start);
      if (target) {
        activeChannel = "";
        active = target;
        launchTargetMatch = true;
      }
    }
  }

  const channelLatest = expectedLatest();
  updatePrompt = !!(knownId && activeChannel && channelLatest && knownId !== channelLatest.id);

  // Sync checked radio with selected build (e.g. explicit ?commit=... or settings switch).
  if (active) {
    const radio = form.querySelector(`input[name="build"][value="${active.id}"]`);
    if (radio) {
      radio.checked = true;
      const older = $("older");
      if (older && older.contains(radio)) $("history").open = true;
    }
  }

  if (!active || running) {
    if (!isWelcomeQuery) unlockToFinal();
    delete document.documentElement.dataset.demoBoot;
    $("welcome").hidden = false;
    await choose(active);
    return;
  }

  // Explicit settings switch: enter immediately without showing welcome page.
  if (launchTargetMatch && !query.size) {
    $("welcome").hidden = true;
    return launch();
  }

  const hit = await cached(active);

  // Returning visitor on latest build: auto-enter directly without showing welcome.
  // If browser evicted WASM cache, reveal page 4 for download consent (they already read onboarding).
  const canAutoEnter = !query.size && !updatePrompt && knownId === active.id;
  if (canAutoEnter && hit) {
    $("welcome").hidden = true;
    return launch();
  }
  if ((canAutoEnter && !hit) || (updatePrompt && !isWelcomeQuery)) {
    unlockToFinal();
  }

  // Reveal welcome screen (first visit, update available, cache evicted, or ?welcome).
  await choose(active);
  delete document.documentElement.dataset.demoBoot;
  $("welcome").hidden = false;
}

init().catch(failed);
