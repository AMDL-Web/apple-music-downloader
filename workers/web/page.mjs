import { locales, translator } from "./public/strings.js";
import { channelHeads, channels as allChannels, visibleBuilds } from "./public/versions.js";

const DEFAULT_INSTANCE = Object.freeze({
  schema: 1,
  mode: "demo",
  title: "AMDL Demo",
  origin: "https://demo.amdl.dev",
  repoUrl: "https://github.com/AMDL-Web/apple-music-downloader",
  onboarding: "privacy",
  channels: ["main", "stable", "rc"],
  wrapperUrl: "",
  turnstileSiteKey: "",
  wrapperRateLimit: null,
  defaultTheme: "album-glass",
  defaultAtmos: "",
  updateCheckIntervals: { stable: 7200, rc: 1800, main: 900 },
  wisp: {
    enabled: true,
    url: "same-origin",
    allowedHosts: ["*.apple.com", "s.mzstatic.com", "amp.shazam.com"],
    allowedOrigins: ["same-origin"],
  },
  seedConfig: null,
});

const escapeHTML = value => String(value ?? "").replace(/[&<>"']/g, ch => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
}[ch]));

const escapeJSON = value => JSON.stringify(value)
  .replace(/</g, "\\u003c")
  .replace(/>/g, "\\u003e")
  .replace(/&/g, "\\u0026")
  .replace(/\u2028/g, "\\u2028")
  .replace(/\u2029/g, "\\u2029");

// Exact 16x16 stroke icons from apps/desktop/internal/ui/icons.go
const ICONS = {
  note: `<path d="M6 12V4l7-1.5V10"/><circle cx="4.5" cy="12" r="1.6"/><circle cx="11.5" cy="10" r="1.6"/>`,
  laptop: `<rect x="2" y="2.7" width="12" height="8" rx="1"/><path d="M5.3 13.3h5.4M8 10.7v2.6"/>`,
  lock: `<rect x="4" y="7" width="8" height="6" rx="1.2"/><path d="M5.7 7V5.3a2.3 2.3 0 0 1 4.6 0V7"/>`,
  server: `<rect x="2" y="2.7" width="12" height="4" rx="1"/><rect x="2" y="9.3" width="12" height="4" rx="1"/><path d="M4.7 4.7h.01M4.7 11.3h.01"/>`,
  disk: `<rect x="2.5" y="4" width="11" height="8" rx="1.5"/><path d="M5 10h3"/>`,
  globe: `<circle cx="8" cy="8" r="5.8"/><ellipse cx="8" cy="8" rx="2.6" ry="5.8"/><path d="M2.2 8h11.6"/>`,
  down: `<path d="M8 2.7v8M4.7 7.7 8 11l3.3-3.3"/>`,
  info: `<circle cx="8" cy="8" r="5.5"/><path d="M8 7.5v3.5M8 5h.01"/>`,
  bolt: `<path d="M9 2 3.8 9H8l-.9 5 5.2-7H8.1L9 2z"/>`,
  sliders: `<path d="M2.5 5h1.7M7.8 5h5.7M2.5 11h5.7M11.8 11h1.7"/><circle cx="6" cy="5" r="1.8"/><circle cx="10" cy="11" r="1.8"/>`,
  back: `<path d="M10 3 5 8l5 5"/>`,
  arrow: `<path d="M5.5 3.5 10.5 8l-5 4.5"/>`,
};

const GITHUB_MARK = `<svg class="ic-btn" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true"><path fill-rule="evenodd" d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.013 8.013 0 0016 8c0-4.42-3.58-8-8-8z"/></svg>`;

const iconSVG = (name, cls = "ic") =>
  `<svg class="${cls}" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${ICONS[name]}</svg>`;

// Official AMDL five-mark squircle (MyGO!!!!!) on an adaptive ceramic-light /
// anodized-dark surface (matching apps/site/build.mjs & desktop internal/brand).
const appMark = (mini = false) =>
  `<svg class="${mini ? "mini-mark" : "app-mark"}" viewBox="0 0 256 256" width="${mini ? 20 : 44}" height="${mini ? 20 : 44}" aria-hidden="true" focusable="false"><path class="mark-bg" d="M128 0 L176 0 C214 0 229.5 3.8 240.8 15.2 C252.2 26.5 256 42 256 80 L256 176 C256 214 252.2 229.5 240.8 240.8 C229.5 252.2 214 256 176 256 L80 256 C42 256 26.5 252.2 15.2 240.8 C3.8 229.5 0 214 0 176 L0 80 C0 42 3.8 26.5 15.2 15.2 C26.5 3.8 42 0 80 0 Z"/><g transform="translate(-2 0)"><g class="mark-b1" transform="rotate(6 48 205)"><path d="M36.85 128.98A11.20 11.20 0 1 1 59.15 128.98L54.77 172.62A6.80 6.80 0 0 1 41.23 172.62Z"/><circle cx="48" cy="205" r="10.2"/></g><g class="mark-b2" transform="rotate(10 85 191)"><path d="M73.42 88.55A11.60 11.60 0 1 1 96.58 88.55L91.99 158.03A7.00 7.00 0 0 1 78.01 158.03Z"/><circle cx="85" cy="191" r="10.4"/></g><g class="mark-b3" transform="rotate(7 124 183)"><path d="M112.02 69.42A12.00 12.00 0 1 1 135.98 69.42L131.19 149.60A7.20 7.20 0 0 1 116.81 149.60Z"/><circle cx="124" cy="183" r="10.6"/></g><g class="mark-b4" transform="rotate(12 162 197)"><path d="M151.02 103.64A11.00 11.00 0 1 1 172.98 103.64L168.79 164.53A6.80 6.80 0 0 1 155.21 164.53Z"/><circle cx="162" cy="197" r="10.1"/></g><g class="mark-b5" transform="rotate(9 197 181)"><path d="M185.63 95.53A11.40 11.40 0 1 1 208.37 95.53L203.98 148.23A7.00 7.00 0 0 1 190.02 148.23Z"/><circle cx="197" cy="181" r="10.3"/></g></g><path class="mark-ring" d="M128 3 L176 3 C212.5 3 227.6 6.6 238.5 17.5 C249.4 28.4 253 43.5 253 80 L253 176 C253 212.5 249.4 227.6 238.5 238.5 C227.6 249.4 212.5 253 176 253 L80 253 C43.5 253 28.4 249.4 17.5 238.5 C6.6 227.6 3 212.5 3 176 L3 80 C3 43.5 6.6 28.4 17.5 17.5 C28.4 6.6 43.5 3 80 3 Z" fill="none" stroke-width="6"/></svg>`;

function renderFact(icon, tone, titleText, bodyText) {
  return `<div class="fact">
    <span class="fact-icon tone-${tone}">${iconSVG(icon)}</span>
    <div class="fact-copy">
      <div class="fact-title">${escapeHTML(titleText)}</div>
      <div class="fact-body">${escapeHTML(bodyText)}</div>
    </div>
  </div>`;
}

function renderFlowNode({ mark = false, icon = "", label, tone = "wash", faded = false }) {
  const lead = mark ? appMark(true) : (icon ? iconSVG(icon, "ic-sm") : "");
  return `<span class="flow-node tone-${tone}${faded ? " is-faded" : ""}">${lead}<span>${escapeHTML(label)}</span></span>`;
}

function renderFlowConn(tone = "accent") {
  return `<span class="flow-conn tone-${tone}" aria-hidden="true"><span class="flow-line"></span>${iconSVG("arrow", "ic-arrow")}</span>`;
}

function hostDisplay(instance) {
  if (instance.origin) {
    try { return new URL(instance.origin).host; } catch { /* ignore */ }
  }
  return instance.title || "AMDL Web";
}

function relayNodeLabel(instance, t) {
  const url = instance.wisp?.url || "";
  if (!url || url === "same-origin") return t("diagRelayNode");
  try { return new URL(url).host; } catch { return t("diagRelayNode"); }
}

function renderPrivacyDiagram(t, instance) {
  return `<div class="flow-diagram" role="img" aria-label="${escapeHTML(t("privacyTitle"))}">
    <div class="flow-group">
      <div class="flow-meta">
        <span class="flow-badge">${escapeHTML(t("diagLocalBadge"))}</span>
        <span class="flow-tag tone-ok">${escapeHTML(t("diagLocalTag"))}</span>
      </div>
      <div class="flow-row">
        ${renderFlowNode({ mark: true, label: t("diagUI"), tone: "accent" })}
        ${renderFlowConn("accent")}
        ${renderFlowNode({ icon: "server", label: t("diagWorker"), tone: "accent" })}
        ${renderFlowConn("accent")}
        ${renderFlowNode({ icon: "disk", label: t("diagLocalStore"), tone: "ok" })}
      </div>
    </div>
    <div class="flow-group">
      <div class="flow-meta">
        <span class="flow-badge is-muted">${escapeHTML(t("diagSiteBadge", hostDisplay(instance)))}</span>
        <span class="flow-tag tone-faint">${escapeHTML(t("diagSiteTag"))}</span>
      </div>
      <div class="flow-row">
        ${renderFlowNode({ icon: "globe", label: t("diagWorkers"), tone: "wash", faded: true })}
        ${renderFlowConn("muted")}
        ${renderFlowNode({ icon: "down", label: t("diagBundle"), tone: "wash", faded: true })}
      </div>
    </div>
  </div>`;
}

function renderRelayDiagram(t, instance) {
  return `<div class="flow-diagram" role="img" aria-label="${escapeHTML(t("relayTitle"))}">
    <div class="flow-group">
      <div class="flow-meta">
        <span class="flow-badge">${escapeHTML(t("diagControlBadge"))}</span>
        <span class="flow-tag tone-accent">${escapeHTML(t("diagControlTag"))}</span>
      </div>
      <div class="flow-row">
        ${renderFlowNode({ mark: true, label: t("diagWasmBackend"), tone: "accent" })}
        ${renderFlowConn("accent")}
        ${renderFlowNode({ icon: "server", label: relayNodeLabel(instance, t), tone: "warn" })}
        ${renderFlowConn("accent")}
        ${renderFlowNode({ icon: "lock", label: t("diagApple"), tone: "neutral" })}
      </div>
    </div>
    <div class="flow-group">
      <div class="flow-meta">
        <span class="flow-badge">${escapeHTML(t("diagMediaBadge"))}</span>
        <span class="flow-tag tone-ok">${escapeHTML(t("diagMediaTag"))}</span>
      </div>
      <div class="flow-row">
        ${renderFlowNode({ mark: true, label: t("diagFetch"), tone: "ok" })}
        ${renderFlowConn("ok")}
        ${renderFlowNode({ icon: "note", label: t("diagCDN"), tone: "ok" })}
      </div>
    </div>
  </div>`;
}

function renderOption(b, active, note, t, trackChannel = "") {
  const checked = active && b.id === active.id ? " checked" : "";
  const channelAttr = trackChannel ? ` data-channel="${escapeHTML(trackChannel)}"` : "";
  const code = b.version === "main" ? b.commit.slice(0, 8) : b.version;
  return `<label class="option"><input type="radio" name="build" value="${escapeHTML(b.id)}"${channelAttr}${checked}><b>${escapeHTML(t(b.channel))}</b><code>${escapeHTML(code)}</code><small>${escapeHTML(note)}</small></label>`;
}

export function serializeBuilds(liveBuilds, allowedChannels = allChannels) {
  const channelOrder = Array.isArray(allowedChannels) && allowedChannels.length ? allowedChannels : allChannels;
  const visible = visibleBuilds(liveBuilds, channelOrder);
  const heads = channelHeads(visible, channelOrder);
  const headIds = new Set(heads.map(b => b.id));
  const older = visible.filter(b => !headIds.has(b.id));
  return [...heads, ...older].map(({ id, channel, version, commit, date, bytes, files, split }) => ({
    id, channel, version, commit, date, bytes,
    split: typeof split === "boolean" ? split : (Array.isArray(files) && files.filter(f => f.endsWith(".wasm.br")).length > 1),
  }));
}

function renderBuildSection(headRows, olderRows, historyHidden, statusText, t) {
  return `<div class="build-section">
    <fieldset id="choices">
      <legend class="section-label">${escapeHTML(t("choose"))}</legend>
      ${headRows}
    </fieldset>
    <details id="history"${historyHidden}>
      <summary>${escapeHTML(t("history"))}</summary>
      <div id="older">${olderRows}</div>
    </details>
    <div id="status" class="status-line" role="status">${escapeHTML(statusText)}</div>
  </div>`;
}

function renderGithubLink(repoUrl, t) {
  if (!repoUrl) return "";
  return `<a id="github-link" class="btn-ghost" href="${escapeHTML(repoUrl)}" target="_blank" rel="noopener noreferrer">
    ${GITHUB_MARK}
    <span>${escapeHTML(t("github"))}</span>
  </a>`;
}

const OG_LOCALES = Object.freeze({
  "zh-Hans": "zh_CN",
  "zh-Hant": "zh_TW",
  ja: "ja_JP",
  en: "en_US",
});

function normalizeOrigin(raw) {
  if (typeof raw !== "string" || !raw.trim()) return "";
  try {
    const u = new URL(raw.trim());
    if (u.protocol !== "https:" && u.protocol !== "http:") return "";
    return u.origin;
  } catch {
    return "";
  }
}

export function renderStaticPage(localeIndex, liveBuilds, instance = DEFAULT_INSTANCE, options = {}) {
  const cfg = { ...DEFAULT_INSTANCE, ...(instance || {}), wisp: { ...DEFAULT_INSTANCE.wisp, ...(instance?.wisp || {}) } };
  const lang = locales[localeIndex] || "en";
  const t = translator(localeIndex, Boolean(cfg.turnstileSiteKey));
  const channelOrder = Array.isArray(cfg.channels) && cfg.channels.length ? cfg.channels : allChannels;
  const builds = serializeBuilds(liveBuilds, channelOrder);

  const heads = channelHeads(builds, channelOrder);
  const headIds = new Set(heads.map(b => b.id));
  const older = builds.filter(b => !headIds.has(b.id));
  const primary = heads[0] || null;

  const headRows = heads.map(b => renderOption(b, primary, b.channel === "main" ? "main" : b.version, t, b.channel)).join("");
  const olderRows = older.map(b => renderOption(b, primary, b.date.slice(0, 10), t, "")).join("");
  const historyHidden = older.length ? "" : " hidden";
  const statusText = primary ? t("size", (primary.bytes / 1e6).toFixed(2)) : t("missing");
  const buildSectionHTML = renderBuildSection(headRows, olderRows, historyHidden, statusText, t);
  const githubHTML = renderGithubLink(cfg.repoUrl, t);
  const allowlistSummary = (cfg.wisp.allowedHosts || DEFAULT_INSTANCE.wisp.allowedHosts).join(", ");
  const wrapperHost = (() => {
    if (!cfg.wrapperUrl) return "";
    try { return new URL(cfg.wrapperUrl).host; } catch { return ""; }
  })();
  const ov3Title = wrapperHost ? t("ovTitle3Proxy") : t("ovTitle3");
  const ov3Body = wrapperHost ? t("ovBody3Proxy") : t("ovBody3");
  const dep2Title = wrapperHost ? t("depTitle2Proxy") : t("depTitle2");
  const dep2Body = wrapperHost ? t("depBody2Proxy", wrapperHost) : t("depBody2");

  const isPrivacyWalkthrough = cfg.onboarding === "privacy";
  const tabs = isPrivacyWalkthrough
    ? [t("tabOverview"), t("tabPrivacy"), t("tabRelay"), t("tabDeploy")]
    : [t("tabDeploy")];

  const dots = isPrivacyWalkthrough
    ? tabs.map((label, i) => {
        const isActive = i === 0;
        const cls = `dot${isActive ? " is-active" : ""}`;
        const disabledAttr = i > 0 ? ` disabled aria-disabled="true"` : "";
        return `<button type="button" class="${cls}" data-slide="${i}" aria-label="${escapeHTML(label)}" aria-current="${isActive ? "step" : "false"}"${disabledAttr}></button>`;
      }).join("")
    : "";

  const slideAttrs = idx => {
    const isActive = idx === 0;
    return `class="slide${isActive ? " is-active" : ""}" data-slide="${idx}" aria-hidden="${isActive ? "false" : "true"}"${isActive ? "" : " inert"}`;
  };

  const repoBase = (cfg.repoUrl || "https://github.com/AMDL-Web/apple-music-downloader").replace(/\/+$/, "");
  const stageHTML = isPrivacyWalkthrough
    ? `<section ${slideAttrs(0)}>
        <div class="slide-body is-intro">
          <header class="slide-head">
            ${appMark(false)}
            <div class="eyebrow">${escapeHTML(t("eyebrow1"))}</div>
            <h1>${escapeHTML(t("title"))}</h1>
            <p class="lead">${escapeHTML(t("lead1"))}</p>
          </header>
          <div class="fact-list is-airy">
            ${renderFact("note", "accent", t("ovTitle1"), t("ovBody1"))}
            ${renderFact("laptop", "ok", t("ovTitle2"), t("ovBody2"))}
            ${renderFact(wrapperHost ? "bolt" : "lock", "warn", ov3Title, ov3Body)}
          </div>
        </div>
      </section>

      <section ${slideAttrs(1)}>
        <div class="slide-body">
          <header class="slide-head">
            <div class="eyebrow">${escapeHTML(t("eyebrow2"))}</div>
            <h1>${escapeHTML(t("privacyTitle"))}</h1>
            <p class="lead">${escapeHTML(t("privacyLead"))}</p>
          </header>
          ${renderPrivacyDiagram(t, cfg)}
          <div class="fact-list">
            ${renderFact("lock", "accent", t("privTitle1"), t("privBody1"))}
            ${renderFact("disk", "ok", t("privTitle2"), t("privBody2"))}
            ${renderFact("info", "muted", t("privTitle3"), t("privBody3"))}
          </div>
        </div>
      </section>

      <section ${slideAttrs(2)}>
        <div class="slide-body">
          <header class="slide-head">
            <div class="eyebrow">${escapeHTML(t("eyebrow3"))}</div>
            <h1>${escapeHTML(t("relayTitle"))}</h1>
            <p class="lead">${escapeHTML(t("relayLead"))}</p>
          </header>
          ${renderRelayDiagram(t, cfg)}
          <div class="fact-list">
            ${renderFact("lock", "accent", t("relayTitle1"), t("relayBody1"))}
            ${renderFact("bolt", "ok", t("relayTitle2"), t("relayBody2"))}
            ${renderFact("sliders", "muted", t("relayTitle3"), t("relayBody3", allowlistSummary))}
          </div>
        </div>
      </section>

      <section ${slideAttrs(3)}>
        <div class="slide-body">
          <header class="slide-head">
            <div class="eyebrow-row">
              <div class="eyebrow">${escapeHTML(t("eyebrow4"))}</div>
              ${cfg.repoUrl ? `<nav class="source-links" aria-label="Source code">
                <a href="${escapeHTML(repoBase)}" target="_blank" rel="noopener noreferrer">${escapeHTML(t("linkRepo"))}</a>
                <span class="sep" aria-hidden="true">·</span>
                <a href="${escapeHTML(repoBase)}/tree/main/workers/web" target="_blank" rel="noopener noreferrer">${escapeHTML(t("linkDemo"))}</a>
              </nav>` : ""}
            </div>
            <h1>${escapeHTML(t("deployTitle"))}</h1>
            <p class="lead">${escapeHTML(t("deployLead"))}</p>
          </header>
          <div class="fact-list">
            ${renderFact("globe", "accent", t("depTitle1"), t("depBody1"))}
            ${renderFact("server", "muted", dep2Title, dep2Body)}
          </div>
          ${buildSectionHTML}
        </div>
      </section>`
    : `<section ${slideAttrs(0)}>
        <div class="slide-body is-intro">
          <header class="slide-head">
            ${appMark(false)}
            <h1>${escapeHTML(cfg.title || t("selfHostedTitle"))}</h1>
            <p class="lead">${escapeHTML(t("selfHostedLead"))}</p>
          </header>
          ${buildSectionHTML}
        </div>
      </section>`;

  const state = {
    builds,
    latestId: primary ? primary.id : "",
    lang,
    tabs,
    title: cfg.title,
    mode: cfg.mode,
    onboarding: cfg.onboarding,
    channels: channelOrder,
    wispUrl: cfg.wisp.url,
    wrapperUrl: cfg.wrapperUrl || "",
    turnstileSiteKey: cfg.turnstileSiteKey || "",
    wrapperRateLimit: typeof cfg.wrapperRateLimit === "number" ? cfg.wrapperRateLimit : null,
    defaultTheme: cfg.defaultTheme || "",
    defaultAtmos: cfg.defaultAtmos || "",
    updateCheckIntervals: cfg.updateCheckIntervals || DEFAULT_INSTANCE.updateCheckIntervals,
    seedConfig: cfg.seedConfig || null,
  };

  const siteOrigin = normalizeOrigin(cfg.origin) || normalizeOrigin(options?.requestOrigin);
  const ogLocale = OG_LOCALES[lang] || "en_US";
  const isDemoBranding = cfg.mode === "demo" || isPrivacyWalkthrough;
  const ogTitle = isDemoBranding
    ? (cfg.title && cfg.title !== "AMDL Demo" ? `${cfg.title} — ${t("title")}` : t("ogDemoTitle"))
    : (cfg.title || t("selfHostedTitle"));
  const ogDescription = isDemoBranding ? t("ogDemoDesc") : t("ogSelfHostedDesc");
  const ogAlt = isDemoBranding ? t("ogDemoAlt") : t("ogSelfHostedAlt");
  const ogImageUrl = siteOrigin ? `${siteOrigin}/og.png` : "";
  const canonicalUrl = siteOrigin ? `${siteOrigin}/` : "";
  const socialMetaTags = [
    `<meta name="description" content="${escapeHTML(ogDescription)}">`,
    `<meta name="color-scheme" content="light dark">`,
    `<meta name="theme-color" media="(prefers-color-scheme: light)" content="#f6f7fa">`,
    `<meta name="theme-color" media="(prefers-color-scheme: dark)" content="#111219">`,
    ...(canonicalUrl ? [`<link rel="canonical" href="${escapeHTML(canonicalUrl)}">`] : []),
    `<meta property="og:type" content="website">`,
    `<meta property="og:site_name" content="${escapeHTML(cfg.title || "AMDL")}">`,
    `<meta property="og:title" content="${escapeHTML(ogTitle)}">`,
    `<meta property="og:description" content="${escapeHTML(ogDescription)}">`,
    `<meta property="og:locale" content="${escapeHTML(ogLocale)}">`,
    ...(canonicalUrl ? [`<meta property="og:url" content="${escapeHTML(canonicalUrl)}">`] : []),
    ...(ogImageUrl ? [
      `<meta property="og:image" content="${escapeHTML(ogImageUrl)}">`,
      `<meta property="og:image:type" content="image/png">`,
      `<meta property="og:image:width" content="1200">`,
      `<meta property="og:image:height" content="630">`,
      `<meta property="og:image:alt" content="${escapeHTML(ogAlt)}">`,
    ] : []),
    `<meta name="twitter:card" content="summary_large_image">`,
    `<meta name="twitter:title" content="${escapeHTML(ogTitle)}">`,
    `<meta name="twitter:description" content="${escapeHTML(ogDescription)}">`,
    ...(ogImageUrl ? [
      `<meta name="twitter:image" content="${escapeHTML(ogImageUrl)}">`,
      `<meta name="twitter:image:alt" content="${escapeHTML(ogAlt)}">`,
    ] : []),
  ].join("\n  ");

  return `<!doctype html>
<html lang="${escapeHTML(lang)}">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="referrer" content="no-referrer">
  <title>${escapeHTML(cfg.title)}</title>
  ${socialMetaTags}
  <link rel="icon" href="/icon.png">
  <link rel="stylesheet" href="/demo.css">
  <script id="demo-state" type="application/json">${escapeJSON(state)}</script>
  <script src="/preboot.js"></script>
  <script type="module" src="/demo.js"></script>
</head>
<body>
  <main id="welcome" class="demo${isPrivacyWalkthrough ? "" : " is-single"}">
    <div class="inner">
      <form id="launcher">
        <div class="stage" aria-label="${escapeHTML(t("pagerLabel"))}">
          ${stageHTML}
        </div>

        <footer class="pager-bar">
          <div class="pager-left">
            ${githubHTML}
            <button type="button" id="prev-slide" class="btn-ghost" hidden>
              ${iconSVG("back", "ic-btn")}
              <span>${escapeHTML(t("prev"))}</span>
            </button>
          </div>
          <div class="dots" role="tablist" aria-label="${escapeHTML(t("pagerLabel"))}">${dots}</div>
          <div class="pager-right">
            <button type="button" id="next-slide" class="btn-primary"${isPrivacyWalkthrough ? "" : " hidden"}>
              <span>${escapeHTML(t("next"))}</span>
            </button>
            <button type="submit" id="start" class="btn-primary"${isPrivacyWalkthrough ? " hidden disabled" : (primary ? "" : " disabled")}>
              ${iconSVG("down", "ic-btn")}
              <span>${escapeHTML(t("start"))}</span>
            </button>
          </div>
        </footer>
        <progress id="progress" hidden></progress>
      </form>
      <noscript>${escapeHTML(cfg.title)} requires JavaScript and WebAssembly.</noscript>
    </div>
  </main>${cfg.turnstileSiteKey ? `
  <aside id="demo-verification" role="dialog" aria-labelledby="verification-title" hidden>
    <div id="verification-title">${escapeHTML(t("verifySession"))}</div>
    <div id="demo-turnstile"></div>
  </aside>` : ""}
</body>
</html>
`;
}

export function renderStaticPages(liveBuilds, instance = DEFAULT_INSTANCE) {
  const pages = new Map();
  locales.forEach((lang, idx) => {
    pages.set(lang, renderStaticPage(idx, liveBuilds, instance));
  });
  return pages;
}
