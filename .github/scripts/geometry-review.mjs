import { appendFileSync, lstatSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { BOT_LOGIN, REPO_FULL_NAME, githubRest, listAllIssueComments } from './issue-intake/common.mjs';

const marker = '<!-- amdl-desktop-geometry -->';
const rules = new Set(['nested-insets', 'line-insets', 'row-axis', 'strip-axis', 'media-edges', 'handle-axis', 'caption-overlap']);
const positive = n => Number.isSafeInteger(n) && n > 0;

function groups(report) {
  if (report?.Scale !== 2 || report.Locale !== 'en' || !Array.isArray(report.Themes) || report.Themes.length !== 1 || report.Themes[0] !== 'dark' ||
      !Array.isArray(report.Frames) || !report.Frames.length || !Array.isArray(report.Groups) ||
      report.Findings !== report.Groups.reduce((n, g) => n + g.Scenes.length, 0)) {
    throw new Error('Incomplete or incompatible geometry report');
  }
  const frames = new Set(report.Frames);
  return report.Groups.filter(g => g.Rule !== 'caption-axis').map(g => {
    if (!rules.has(g.Rule) || !Number.isFinite(g.DeltaDIP) || g.DeltaDIP <= 0 || g.DeltaDIP > 10000 ||
        typeof g.Detail !== 'string' || g.Detail.length > 2048 || !Array.isArray(g.Scenes) || !g.Scenes.length ||
        !g.Scenes.every(s => typeof s === 'string' && /^[a-zA-Z0-9_.-]{1,150}$/.test(s) && frames.has(s))) {
      throw new Error('Invalid geometry observation');
    }
    // Match controls across translations of the layout. Actual measurements
    // change with the defect, so only use quoted control names for identity.
    const names = g.Detail.match(/"(?:[^"\\]|\\.)*"/g) ?? [];
    return { ...g, key: JSON.stringify([g.Rule, ...names]) };
  });
}

export function changes(report, base) {
  const current = groups(report).sort((a, b) => b.DeltaDIP - a.DeltaDIP);
  if (!current.length) return [];
  const previous = groups(base).sort((a, b) => a.DeltaDIP - b.DeltaDIP);
  const result = [];
  for (const g of current) {
    const scenes = g.Scenes.filter(scene => {
      const index = previous.findIndex(old => old.key === g.key && old.Scenes.includes(scene) &&
        old.DeltaDIP + 0.5 >= g.DeltaDIP);
      if (index === -1) return true;
      // One previous observation can only account for one current control.
      const old = previous[index];
      old.Scenes = old.Scenes.filter(s => s !== scene);
      return false;
    });
    if (scenes.length) result.push({ ...g, Scenes: scenes });
  }
  return result;
}

function commentBody(run, context, findings) {
  const link = 'https://github.com/' + REPO_FULL_NAME + '/actions/runs/' + run.id;
  const lines = [marker, '### Desktop geometry · advisory', '',
    'Checked `' + run.head_sha.slice(0, 9) + '` against `' + context.base.slice(0, 9) + '`.'];
  if (!findings.length) {
    lines.push('', 'No new or larger geometry hints remain in the sampled scenes.');
  } else {
    lines.push('', 'These measurements are new or larger in the sampled scenes. Check the intended layout before treating them as regressions.', '',
      '| Scene | Check and measurement | Deviation |', '| --- | --- | ---: |');
    for (const g of findings.slice(0, 8)) {
      const more = g.Scenes.length > 1 ? ' (+' + (g.Scenes.length - 1) + ')' : '';
      const detail = g.Detail.replace(/[^a-zA-Z0-9 .,:+()/"_-]/g, ' ').slice(0, 180);
      lines.push('| `' + g.Scenes[0] + '`' + more + ' | ' + g.Rule + ' · `' + detail + '` | ' + g.DeltaDIP.toFixed(2) + ' DIP |');
    }
    if (findings.length > 8) lines.push('', 'Showing 8 of ' + findings.length + ' groups.');
    lines.push('', 'Open `index.html` in the [desktop-geometry artifact](' + link + '#artifacts) for annotated diagrams and measurements. Cyan marks the reference, orange the subject.');
  }
  return lines.join('\n');
}

export async function review({ run, context, report, base, token, bot, fetchImpl = fetch }) {
  const n = context.number;
  if (!positive(n) || !positive(run.id) || !positive(run.head_repository?.id) ||
      !/^[a-f0-9]{40}$/.test(context.base) || !/^[a-f0-9]{40}$/.test(run.head_sha) ||
      run.head_sha !== context.head || (run.pull_requests?.length && !run.pull_requests.some(p => p.number === n))) {
    throw new Error('CI report does not match its workflow run');
  }
  const repo = '/repos/' + REPO_FULL_NAME;
  const res = await githubRest(repo + '/pulls/' + n, { token, fetchImpl });
  if (!res.ok) throw new Error('Could not read pull request: HTTP ' + res.status);
  const pr = res.json;
  if (pr.state !== 'open' || pr.draft || pr.base.ref !== 'main' || pr.head.sha !== run.head_sha ||
      pr.head.repo?.id !== run.head_repository.id || pr.head.ref !== run.head_branch) return 'stale';
  // Render only bounded plain text. Never pass through report HTML or Markdown.
  const findings = changes(report, base);
  const comments = await listAllIssueComments(REPO_FULL_NAME, n, token, fetchImpl);
  const old = comments.find(c => c.user?.login === BOT_LOGIN && c.body?.startsWith(marker + '\n'));
  if (!old && !findings.length) return 'clean';
  const body = commentBody(run, context, findings);
  if (old?.body === body) return 'unchanged';
  if (!bot) return 'prepare';
  const path = old ? '/issues/comments/' + old.id : '/issues/' + n + '/comments';
  const response = await githubRest(repo + path, {
    method: old ? 'PATCH' : 'POST', token: bot, body: { body }, fetchImpl,
  });
  if (!response.ok) throw new Error('Could not publish geometry review: HTTP ' + response.status);
  return old ? 'updated' : 'created';
}

if (import.meta.main) {
  const env = process.env;
  const dir = join(env.RUNNER_TEMP, 'geometry', 'desktop-geometry');
  function load(file) {
    const path = join(dir, file);
    const stat = lstatSync(path);
    if (!stat.isFile() || stat.size > 4 * 1024 * 1024) throw new Error('Invalid report file');
    return JSON.parse(readFileSync(path, 'utf8'));
  }
  const publish = process.argv[2] === 'publish';
  if (publish && !env.BOT_TOKEN) throw new Error('Missing bot token');
  const report = load('report.json');
  const status = await review({
    run: JSON.parse(readFileSync(env.GITHUB_EVENT_PATH, 'utf8')).workflow_run,
    context: load('context.json'), report, base: groups(report).length ? load('base.json') : null,
    token: env.GH_TOKEN, bot: publish ? env.BOT_TOKEN : null,
  });
  console.log('Geometry review:', status);
  if (status === 'prepare') appendFileSync(env.GITHUB_OUTPUT, 'publish=true\n');
}
