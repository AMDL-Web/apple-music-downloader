import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  classifyUiSurface,
  evaluateUiEvidence,
  extractNoVisualChangeReason,
  hasVisualEvidence,
} from './pr-ui-evidence.mjs';

test('classifyUiSurface detects visible Desktop, Console, and Site files and ignores tests/docs', () => {
  assert.equal(classifyUiSurface('apps/desktop/internal/ui/accounts.go'), 'Desktop');
  assert.equal(classifyUiSurface('apps/desktop/internal/ui/fonts/JetBrainsMono-Medium.ttf'), 'Desktop');
  assert.equal(classifyUiSurface('apps/desktop/internal/widgets/cover.go'), 'Desktop');
  assert.equal(classifyUiSurface('apps/desktop/locales/zh-Hans.json'), 'Desktop');
  assert.equal(classifyUiSurface('apps/desktop/locales/catalog_gen.go'), 'Desktop');
  assert.equal(classifyUiSurface('apps/console/static/js/views/settings-account.js'), 'Console');
  assert.equal(classifyUiSurface('apps/console/static/css/settings.css'), 'Console');
  assert.equal(classifyUiSurface('apps/site/static/site.css'), 'Site');
  assert.equal(classifyUiSurface('apps/site/content/en.json'), 'Site');
  assert.equal(classifyUiSurface('apps/site/blocks.mjs'), 'Site');

  for (const ignored of [
    'apps/desktop/internal/ui/accounts_test.go',
    'apps/desktop/internal/ui/fonts/JetBrainsMono-OFL.txt',
    'apps/desktop/internal/ui/testdata/fixture.json',
    'apps/desktop/internal/widgets/cover_test.go',
    'apps/desktop/internal/store/account.go',
    'apps/desktop/internal/golden/golden_test.go',
    'apps/console/jstest/settings.test.mjs',
    'apps/console/e2e/queue.spec.mjs',
    'apps/site/build.test.mjs',
    'apps/site/README.md',
    'apps/site/serve.mjs',
    'internal/accounts/accounts.go',
    'AGENTS.md',
  ]) {
    assert.equal(classifyUiSurface(ignored), null, ignored);
  }
});

test('hasVisualEvidence recognizes real media while ignoring HTML comments and Markdown code contexts', () => {
  assert.equal(
    hasVisualEvidence('## UI / Visual Evidence\n![shot](https://previews.amdl.dev/amdl/pr-425/zh.png)'),
    true,
  );
  assert.equal(
    hasVisualEvidence('<img src="https://previews.amdl.dev/amdl/pr-425/en.png" width="600" />'),
    true,
  );
  assert.equal(
    hasVisualEvidence('<video src=\'https://previews.amdl.dev/amdl/pr-425/anim.mp4\'></video>'),
    true,
  );
  assert.equal(
    hasVisualEvidence('https://github.com/user-attachments/assets/12345678-1234-1234-1234-123456789abc'),
    true,
  );
  assert.equal(
    hasVisualEvidence('<!-- ![example](https://example.com/placeholder.png) -->\nNo real image here.'),
    false,
  );
  assert.equal(
    hasVisualEvidence('```md\n![example](https://example.com/in-fence.png)\n```'),
    false,
  );
  assert.equal(
    hasVisualEvidence('Use `![alt](https://example.com/inline.png)` or `<img src="https://example.com/a.png">` in docs.'),
    false,
  );
  assert.equal(
    hasVisualEvidence('Verified locally with headless Desktop screenshot verification.'),
    false,
  );
});

test('extractNoVisualChangeReason requires a non-empty reason outside Markdown code blocks and spans', () => {
  assert.equal(
    extractNoVisualChangeReason('<!-- no-visual-change: pure state sync refactor -->'),
    'pure state sync refactor',
  );
  assert.equal(extractNoVisualChangeReason('<!-- no-visual-change:    -->'), null);
  assert.equal(
    extractNoVisualChangeReason('Declare `<!-- no-visual-change: example -->` when needed.'),
    null,
  );
  assert.equal(
    extractNoVisualChangeReason('```html\n<!-- no-visual-change: in fenced block -->\n```'),
    null,
  );
  assert.equal(extractNoVisualChangeReason('no comment'), null);
});

test('evaluateUiEvidence blocks ready UI PRs without evidence and allows non-UI, draft, verified, or waived PRs', () => {
  const nonUi = evaluateUiEvidence({
    files: ['internal/db/accounts.go', 'apps/desktop/internal/ui/accounts_test.go'],
    body: 'Backend change only.',
  });
  assert.equal(nonUi.ok, true);
  assert.equal(nonUi.status, 'not_applicable');

  const missing = evaluateUiEvidence({
    files: ['apps/desktop/internal/ui/accounts.go', 'apps/console/static/js/views/settings-account.js'],
    body: 'Adds a per-account scheduling toggle.',
  });
  assert.equal(missing.ok, false);
  assert.equal(missing.status, 'missing_evidence');
  assert.deepEqual(missing.surfaces, ['Desktop', 'Console']);
  assert.match(missing.message, /Desktop, Console/);

  const draft = evaluateUiEvidence({
    files: ['apps/desktop/internal/ui/accounts.go'],
    body: 'WIP',
    draft: true,
  });
  assert.equal(draft.ok, true);
  assert.equal(draft.status, 'deferred_draft');

  const verified = evaluateUiEvidence({
    files: ['apps/desktop/internal/ui/accounts.go'],
    body: '![Desktop](https://previews.amdl.dev/amdl/pr-425/settings.png)',
  });
  assert.equal(verified.ok, true);
  assert.equal(verified.status, 'verified');

  const waived = evaluateUiEvidence({
    files: ['apps/desktop/internal/ui/accounts.go'],
    body: '<!-- no-visual-change: rename internal helper without layout/text impact -->',
  });
  assert.equal(waived.ok, true);
  assert.equal(waived.status, 'waived');
});
