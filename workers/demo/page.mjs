import { locales, translator } from "./public/strings.js";
import { channels, visibleBuilds } from "./public/versions.js";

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

const iconSVG = (name, cls = "ic") =>
  `<svg class="${cls}" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${ICONS[name]}</svg>`;

const appMark = (mini = false) =>
  `<span class="${mini ? "mini-mark" : "app-mark"}" aria-hidden="true"><i></i><i></i><i></i><i></i></span>`;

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

function renderPrivacyDiagram(t) {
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
        <span class="flow-badge is-muted">${escapeHTML(t("diagSiteBadge"))}</span>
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

function renderRelayDiagram(t) {
  return `<div class="flow-diagram" role="img" aria-label="${escapeHTML(t("relayTitle"))}">
    <div class="flow-group">
      <div class="flow-meta">
        <span class="flow-badge">${escapeHTML(t("diagControlBadge"))}</span>
        <span class="flow-tag tone-accent">${escapeHTML(t("diagControlTag"))}</span>
      </div>
      <div class="flow-row">
        ${renderFlowNode({ mark: true, label: t("diagWasmBackend"), tone: "accent" })}
        ${renderFlowConn("accent")}
        ${renderFlowNode({ icon: "server", label: t("diagRelayNode"), tone: "warn" })}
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

function renderOption(b, active, note, t) {
  const checked = active && b.id === active.id ? " checked" : "";
  const code = b.version === "main" ? b.commit.slice(0, 8) : b.version;
  return `<label class="option"><input type="radio" name="build" value="${escapeHTML(b.id)}"${checked}><b>${escapeHTML(t(b.channel))}</b><code>${escapeHTML(code)}</code><small>${escapeHTML(note)}</small></label>`;
}

export function serializeBuilds(liveBuilds) {
  const visible = visibleBuilds(liveBuilds);
  const heads = channels.map(c => visible.find(b => b.channel === c)).filter(Boolean);
  const headIds = new Set(heads.map(b => b.id));
  const older = visible.filter(b => !headIds.has(b.id));
  return [...heads, ...older].map(({ id, channel, version, commit, date, bytes, files }) => ({
    id, channel, version, commit, date, bytes,
    split: Array.isArray(files) && files.filter(f => f.endsWith(".wasm.br")).length > 1,
  }));
}

export function renderStaticPage(localeIndex, liveBuilds) {
  const lang = locales[localeIndex] || "en";
  const t = translator(localeIndex);
  const builds = serializeBuilds(liveBuilds);

  const heads = channels.map(c => builds.find(b => b.channel === c)).filter(Boolean);
  const headIds = new Set(heads.map(b => b.id));
  const older = builds.filter(b => !headIds.has(b.id));
  const primary = heads[0] || null;

  const headRows = heads.map(b => renderOption(b, primary, b.channel === "main" ? "main" : b.version, t)).join("");
  const olderRows = older.map(b => renderOption(b, primary, b.date.slice(0, 10), t)).join("");
  const historyHidden = older.length ? "" : " hidden";
  const statusText = primary ? t("size", (primary.bytes / 1e6).toFixed(2)) : t("missing");

  const tabs = [t("tabOverview"), t("tabPrivacy"), t("tabRelay"), t("tabDeploy")];
  const dots = tabs.map((label, i) => {
    const isActive = i === 0;
    const cls = `dot${isActive ? " is-active" : ""}`;
    const disabledAttr = i > 0 ? ` disabled aria-disabled="true"` : "";
    return `<button type="button" class="${cls}" data-slide="${i}" aria-label="${escapeHTML(label)}" aria-current="${isActive ? "step" : "false"}"${disabledAttr}></button>`;
  }).join("");

  const slideAttrs = idx => {
    const isActive = idx === 0;
    return `class="slide${isActive ? " is-active" : ""}" data-slide="${idx}" aria-hidden="${isActive ? "false" : "true"}"${isActive ? "" : " inert"}`;
  };

  const state = {
    builds,
    latestId: primary ? primary.id : "",
    lang,
    tabs,
  };

  return `<!doctype html>
<html lang="${escapeHTML(lang)}">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="referrer" content="no-referrer">
  <title>AMDL Demo</title>
  <link rel="icon" href="/icon.png">
  <link rel="stylesheet" href="/demo.css">
  <script id="demo-state" type="application/json">${escapeJSON(state)}</script>
  <script src="/preboot.js"></script>
  <script type="module" src="/demo.js"></script>
</head>
<body>
  <main id="welcome" class="demo">
    <div class="inner">
      <form id="launcher">
        <div class="stage" aria-label="${escapeHTML(t("pagerLabel"))}">
          <section ${slideAttrs(0)}>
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
                ${renderFact("lock", "warn", t("ovTitle3"), t("ovBody3"))}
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
              ${renderPrivacyDiagram(t)}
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
              ${renderRelayDiagram(t)}
              <div class="fact-list">
                ${renderFact("lock", "accent", t("relayTitle1"), t("relayBody1"))}
                ${renderFact("bolt", "ok", t("relayTitle2"), t("relayBody2"))}
                ${renderFact("sliders", "muted", t("relayTitle3"), t("relayBody3"))}
              </div>
            </div>
          </section>

          <section ${slideAttrs(3)}>
            <div class="slide-body">
              <header class="slide-head">
                <div class="eyebrow">${escapeHTML(t("eyebrow4"))}</div>
                <h1>${escapeHTML(t("deployTitle"))}</h1>
                <p class="lead">${escapeHTML(t("deployLead"))}</p>
              </header>
              <div class="fact-list">
                ${renderFact("globe", "accent", t("depTitle1"), t("depBody1"))}
                ${renderFact("server", "muted", t("depTitle2"), t("depBody2"))}
              </div>
              <nav class="source-links" aria-label="Source code">
                <a href="https://github.com/AMDL-Web/apple-music-downloader" target="_blank" rel="noopener noreferrer">${escapeHTML(t("linkRepo"))}</a>
                <span class="sep" aria-hidden="true">·</span>
                <a href="https://github.com/AMDL-Web/apple-music-downloader/tree/main/workers/wisp" target="_blank" rel="noopener noreferrer">${escapeHTML(t("linkWisp"))}</a>
                <span class="sep" aria-hidden="true">·</span>
                <a href="https://github.com/AMDL-Web/apple-music-downloader/tree/main/workers/demo" target="_blank" rel="noopener noreferrer">${escapeHTML(t("linkDemo"))}</a>
              </nav>
              <div class="build-section">
                <fieldset id="choices">
                  <legend class="section-label">${escapeHTML(t("choose"))}</legend>
                  ${headRows}
                </fieldset>
                <details id="history"${historyHidden}>
                  <summary>${escapeHTML(t("history"))}</summary>
                  <div id="older">${olderRows}</div>
                </details>
                <div id="status" class="status-line" role="status">${escapeHTML(statusText)}</div>
              </div>
            </div>
          </section>
        </div>

        <footer class="pager-bar">
          <div class="pager-left">
            <button type="button" id="prev-slide" class="btn-ghost" hidden>
              ${iconSVG("back", "ic-btn")}
              <span>${escapeHTML(t("prev"))}</span>
            </button>
          </div>
          <div class="dots" role="tablist" aria-label="${escapeHTML(t("pagerLabel"))}">${dots}</div>
          <div class="pager-right">
            <button type="button" id="next-slide" class="btn-primary">
              <span>${escapeHTML(t("next"))}</span>
            </button>
            <button type="submit" id="start" class="btn-primary" hidden disabled>
              ${iconSVG("down", "ic-btn")}
              <span>${escapeHTML(t("start"))}</span>
            </button>
          </div>
        </footer>
        <progress id="progress" hidden></progress>
      </form>
      <noscript>AMDL Demo requires JavaScript and WebAssembly.</noscript>
    </div>
  </main>
</body>
</html>
`;
}

export function renderStaticPages(liveBuilds) {
  const pages = new Map();
  locales.forEach((lang, idx) => {
    pages.set(lang, renderStaticPage(idx, liveBuilds));
  });
  return pages;
}
