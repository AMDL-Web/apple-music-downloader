import { esc, tabs } from './blocks.mjs';

// A continuous waveform. All strokes share one path, fanning out around its baseline.
function wave() {
  return `<svg class="wave" viewBox="0 -110 560 220" aria-hidden="true">
    <defs>
      <linearGradient id="spectrum"><stop stop-color="#ff5049"/><stop offset=".4" stop-color="#ffa45c"/><stop offset=".72" stop-color="#79cbb9"/><stop offset="1" stop-color="#6199fc"/></linearGradient>
      <path id="signal" d="M0 0 C50 0 69 -57 122 0 S184 142 241 0 S309 -100 359 0 S421 66 457 0 S521 0 560 0"/>
    </defs>
    <g fill="none" stroke="url(#spectrum)" stroke-width="1.5">
      ${Array.from({length: 36}, (_, i) => `<use href="#signal" transform="scale(1 ${(1 - i / 17.5).toFixed(3)})"/>`).join('')}
    </g>
  </svg>`;
}

const cover = (id) => `<img alt="" src="../art/${id}.webp" loading="lazy">`;

// The album names, track positions and CLI response are from the same JP
// catalog as the hero. See README for the query used to refresh them.
function collection(s) {
  return `<div class="collection">
    <div class="fan">${['awake', 'dive', 'simulcast', 'weather'].map(cover).join('')}</div>
    <strong>Tycho</strong><small>${esc(s.selection)}</small>
  </div>`;
}

function detail(name, image) {
  return `<div class="closeup ${name}">${cover(image)}<div class="lens">${cover(image)}</div></div>`;
}

function folder() {
  return `<div class="filing">
    <div class="folder">${cover('simulcast')}<span>Tycho</span></div>
    <div class="directory"><strong>Simulcast</strong>
      ${['01. Weather', '02. Alright', '03. Outer Sunset', '04. Into the Woods', '05. Easy', '06. PCH', '07. Cypress', '08. Stress'].map((song) =>
        `<div><svg viewBox="0 0 24 24" fill="currentColor"><path d="M10 3 21 1v14a4 3 0 1 1-2-2.6V6l-7 1.3V17a4 3 0 1 1-2-2.6z"/></svg>${song}<span>.m4a</span></div>`).join('')}
    </div>
  </div>`;
}

function sync(s, mark) {
  return `<div class="relay">
    <div class="handset">${cover('simulcast')}<b>Cypress</b><span>Tycho</span>
      <svg viewBox="0 0 30 30"><circle cx="15" cy="15" r="15" fill="currentColor"/><path d="m8 15 5 5 9-10" fill="none" stroke="white" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"/></svg>
    </div>
    <div class="route">${mark}</div>
    <div class="server">
      <div class="drive"><i></i><i></i><i></i><i></i></div>
      <strong>${esc(s.home)}</strong><span>Simulcast · ${esc(s.tracks)}</span>
    </div>
  </div>`;
}

function terminal() {
  return `<div class="terminal">
    <div class="terminal-bar"><i></i>amdl</div>
    <code><b>$</b> amdl albums get <em>1494184995</em> \\
  --fields artist_name,title,track_count</code>
    <code class="response">{
  "artist_name": <em>"Tycho"</em>,
  "title": <em>"Simulcast"</em>,
  "track_count": <b>8</b>
}</code>
  </div>`;
}

export function features(s, { docs, demo, mark, link }) {
  // Both close-ups use the same real frames as the gallery above.
  const views = {
    sound: [`<div class="sound">${esc(s.quality)}<div class="rate">24<span>bit</span> / 192<span>kHz</span></div>${wave()}</div>`, 'download-pipeline.md#integrity-check'],
    catalog: [collection(s), 'download-pipeline.md#concurrency'],
    player: [detail('room', 'desktop-player-spatial'), null],
    extras: [detail('words', 'desktop-player'), 'download-pipeline.md#lyrics'],
    files: [folder(), 'processing-rules.md'],
    sync: [sync(s, mark), 'automation.md#library-sync'],
    connect: [terminal(), 'cli.md#mcp-server'],
  };
  const chapters = Object.entries(views).map(([id, [illustration, path]], index) => {
    const c = s[id];
    return {
      id: 'feature-' + id,
      labelHtml: `<span aria-hidden="true">0${index + 1}</span><b>${esc(c.tab)}</b><em>${esc(c.short)}</em>`,
      html: `<div class="chapter">
        <div class="illustration" aria-hidden="true">${illustration}</div>
        <div class="story">
          <h2>${esc(c.title)}</h2>
          <dl>${c.rows.map(([name, detail]) => `<div><dt>${esc(name)}</dt><dd>${esc(detail)}</dd></div>`).join('')}</dl>
          ${link(path ? docs + path : demo, c.guide)}
        </div>
      </div>`,
    };
  });
  return `<section class="wrap feature" id="formats" aria-label="${esc(s.title)}">
    <div class="stage" id="how">
      ${tabs(s.title, chapters, { cls: 'chapters', listCls: 'rail' })}
      <a class="skip-tour" href="#install">${esc(s.skip)}<svg viewBox="0 0 18 18" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.6" aria-hidden="true"><path d="M9 2v13m-5-5 5 5 5-5"/></svg></a>
    </div>
  </section>`;
}
