import assert from 'node:assert/strict';
import test from 'node:test';

import {
  carryOverMainGpuStatus,
  findTrustedGpuVisualStatus,
  formatGpuVisualStatusDescription,
  GPU_VISUAL_STATUS_CONTEXT,
  isUiGpuStampFile,
  parseGitHubRepoSlug,
  parseGpuVisualStatusDescription,
  verifyPullRequestGpuGate,
} from './gpu-visual-gate.mjs';

const SAMPLE_FP = '0123456789abcdef89abcdef0123456789abcdef0123456789abcdef01234567';
const SAMPLE_FP16 = '0123456789abcdef';

test('isUiGpuStampFile covers desktop UI, golden, motion, theme, preview, and locale inputs while excluding docs and non-UI tests', () => {
  for (const f of [
    'apps/desktop/internal/ui/home.go',
    'apps/desktop/internal/ui/home_test.go',
    'apps/desktop/internal/golden/golden_test.go',
    'apps/desktop/internal/golden/testdata/home_dark.png',
    'apps/desktop/internal/motion/spring.go',
    'apps/desktop/internal/widgets/backdrop.go',
    'apps/desktop/internal/app/preview.go',
    'apps/desktop/internal/app/gpu_motion_test.go',
    'apps/desktop/locales/zh-Hans.json',
    'internal/themes/palette.go',
  ]) {
    assert.equal(isUiGpuStampFile(f), true, f);
  }
  for (const f of [
    'apps/desktop/internal/app/player_test.go',
    'apps/desktop/internal/ui/AGENTS.md',
    'internal/themes/themes_test.go',
    'internal/demo/api_test.go',
    'internal/api/server.go',
    'apps/console/static/app.js',
    'README.md',
  ]) {
    assert.equal(isUiGpuStampFile(f), false, f);
  }
});

test('formatGpuVisualStatusDescription respects GitHub 140-char limit and round-trips through parser', () => {
  const normal = formatGpuVisualStatusDescription({
    gpu: 'Vulkan (NVIDIA GeForce RTX 5080)',
    fingerprint: SAMPLE_FP,
  });
  assert.equal(normal, 'Verified on Vulkan (NVIDIA GeForce RTX 5080) (ui-tree=0123456789abcdef)');
  assert.ok(normal.length <= 140);
  assert.deepEqual(parseGpuVisualStatusDescription(normal), {
    gpu: 'Vulkan (NVIDIA GeForce RTX 5080)',
    fp16: SAMPLE_FP16,
    prNumber: null,
  });

  const withPr = formatGpuVisualStatusDescription({
    gpu: 'Metal (Apple M4 Max)',
    fingerprint: SAMPLE_FP,
    prNumber: 629,
  });
  assert.equal(withPr, 'Verified on Metal (Apple M4 Max) (ui-tree=0123456789abcdef, PR #629)');
  assert.deepEqual(parseGpuVisualStatusDescription(withPr), {
    gpu: 'Metal (Apple M4 Max)',
    fp16: SAMPLE_FP16,
    prNumber: 629,
  });

  const hugeGpu = 'Vulkan (' + 'VeryLongAdapterName '.repeat(10) + ')';
  const truncated = formatGpuVisualStatusDescription({
    gpu: hugeGpu,
    fingerprint: SAMPLE_FP,
    prNumber: 12345,
  });
  assert.ok(truncated.length <= 140, `length ${truncated.length} exceeded 140`);
  const parsedTrunc = parseGpuVisualStatusDescription(truncated);
  assert.equal(parsedTrunc?.fp16, SAMPLE_FP16);
  assert.equal(parsedTrunc?.prNumber, 12345);
});

test('findTrustedGpuVisualStatus enforces allowed creator, latest state, and exact ui-tree prefix', () => {
  const validDesc = formatGpuVisualStatusDescription({
    gpu: 'Vulkan (NVIDIA GeForce RTX 5080)',
    fingerprint: SAMPLE_FP,
  });

  // Untrusted creator is ignored even with matching fingerprint.
  assert.equal(
    findTrustedGpuVisualStatus(
      [
        {
          id: 1,
          context: GPU_VISUAL_STATUS_CONTEXT,
          state: 'success',
          description: validDesc,
          creator: { login: 'random-fork-user' },
          created_at: '2026-12-21T10:00:00Z',
        },
      ],
      { expectedFp16: SAMPLE_FP16, allowedActors: 'LYJW131' },
    ).ok,
    false,
  );

  // Stale fingerprint fails closed.
  const stale = findTrustedGpuVisualStatus(
    [
      {
        id: 2,
        context: GPU_VISUAL_STATUS_CONTEXT,
        state: 'success',
        description: 'Verified on Vulkan (RTX 5080) (ui-tree=ffffffffffffffff)',
        creator: { login: 'LYJW131' },
        created_at: '2026-12-21T10:00:00Z',
      },
    ],
    { expectedFp16: SAMPLE_FP16, allowedActors: 'LYJW131' },
  );
  assert.equal(stale.ok, false);
  assert.match(stale.reason, /mismatch/);

  // Newer revocation (failure) overrides older success from a trusted maintainer.
  const revoked = findTrustedGpuVisualStatus(
    [
      {
        id: 3,
        context: GPU_VISUAL_STATUS_CONTEXT,
        state: 'success',
        description: validDesc,
        creator: { login: 'LYJW131' },
        created_at: '2026-12-21T10:00:00Z',
      },
      {
        id: 4,
        context: GPU_VISUAL_STATUS_CONTEXT,
        state: 'failure',
        description: 'revoked',
        creator: { login: 'LYJW131' },
        created_at: '2026-12-21T10:05:00Z',
      },
    ],
    { expectedFp16: SAMPLE_FP16, allowedActors: 'LYJW131' },
  );
  assert.equal(revoked.ok, false);
  assert.match(revoked.reason, /failure/);

  // Matching trusted success passes.
  const ok = findTrustedGpuVisualStatus(
    [
      {
        id: 5,
        context: GPU_VISUAL_STATUS_CONTEXT,
        state: 'success',
        description: validDesc,
        creator: { login: 'lyjw131' },
        created_at: '2026-12-21T10:06:00Z',
      },
    ],
    { expectedFp16: SAMPLE_FP16, allowedActors: 'LYJW131' },
  );
  assert.equal(ok.ok, true);
  assert.equal(ok.gpu, 'Vulkan (NVIDIA GeForce RTX 5080)');
});

test('verifyPullRequestGpuGate polls until background post-push status lands, and fails with maintainer checkout instructions on timeout', async () => {
  let calls = 0;
  const verdict = await verifyPullRequestGpuGate({
    repo: 'AMDL-Web/apple-music-downloader',
    headSha: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
    prNumber: '629',
    expectedFp16: SAMPLE_FP16,
    allowedActorsRaw: 'LYJW131',
    pollTimeoutMs: 1000,
    pollIntervalMs: 10,
    sleep: async () => {},
    fetchStatuses: async () => {
      calls++;
      if (calls < 3) return [];
      return [
        {
          id: 10,
          context: GPU_VISUAL_STATUS_CONTEXT,
          state: 'success',
          description: formatGpuVisualStatusDescription({
            gpu: 'Vulkan (NVIDIA GeForce RTX 5080)',
            fingerprint: SAMPLE_FP,
          }),
          creator: { login: 'LYJW131' },
          created_at: '2026-12-21T10:00:00Z',
        },
      ];
    },
  });
  assert.equal(verdict.ok, true);
  assert.equal(calls, 3);

  await assert.rejects(
    () =>
      verifyPullRequestGpuGate({
        repo: 'AMDL-Web/apple-music-downloader',
        headSha: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
        prNumber: '700',
        expectedFp16: SAMPLE_FP16,
        allowedActorsRaw: 'LYJW131',
        pollTimeoutMs: 0,
        fetchStatuses: async () => [],
      }),
    /gh pr checkout 700 && make verify-gpu-publish/,
  );
});

test('carryOverMainGpuStatus propagates verified PR status onto squash-merged main commits and skips non-UI pushes', async () => {
  const posted = [];
  const skipRes = await carryOverMainGpuStatus({
    repo: 'AMDL-Web/apple-music-downloader',
    headSha: 'main1111',
    changedFiles: ['internal/api/server.go', 'docs/api.md'],
    mainFp16: SAMPLE_FP16,
    fetchStatuses: async () => [],
    fetchPullsForCommit: async () => [],
    postStatus: async (sha, body) => posted.push({ sha, body }),
  });
  assert.equal(skipRes.action, 'skipped');
  assert.equal(posted.length, 0);

  const carryRes = await carryOverMainGpuStatus({
    repo: 'AMDL-Web/apple-music-downloader',
    headSha: 'main2222',
    changedFiles: ['apps/desktop/internal/ui/home.go'],
    mainFp16: SAMPLE_FP16,
    allowedActorsRaw: 'LYJW131',
    fetchStatuses: async (sha) => {
      if (sha === 'main2222') return [];
      if (sha === 'prhead2222') {
        return [
          {
            id: 20,
            context: GPU_VISUAL_STATUS_CONTEXT,
            state: 'success',
            description: formatGpuVisualStatusDescription({
              gpu: 'Vulkan (NVIDIA GeForce RTX 5080)',
              fingerprint: SAMPLE_FP,
            }),
            creator: { login: 'LYJW131' },
            created_at: '2026-12-21T10:00:00Z',
          },
        ];
      }
      return [];
    },
    fetchPullsForCommit: async () => [
      {
        number: 629,
        merged_at: '2026-12-21T10:10:00Z',
        merge_commit_sha: 'main2222',
        html_url: 'https://github.com/AMDL-Web/apple-music-downloader/pull/629',
        head: { sha: 'prhead2222' },
      },
    ],
    postStatus: async (sha, body) => posted.push({ sha, body }),
  });
  assert.equal(carryRes.action, 'carried-over');
  assert.equal(posted.length, 1);
  assert.equal(posted[0].sha, 'main2222');
  assert.equal(posted[0].body.context, GPU_VISUAL_STATUS_CONTEXT);
  assert.equal(posted[0].body.target_url, 'https://github.com/AMDL-Web/apple-music-downloader/pull/629');
  assert.equal(
    posted[0].body.description,
    'Verified on Vulkan (NVIDIA GeForce RTX 5080) (ui-tree=0123456789abcdef, PR #629)',
  );
});

test('parseGitHubRepoSlug parses HTTPS and SSH remote URLs', () => {
  assert.equal(parseGitHubRepoSlug('https://github.com/AMDL-Web/apple-music-downloader.git'), 'AMDL-Web/apple-music-downloader');
  assert.equal(parseGitHubRepoSlug('git@github.com:AMDL-Web/apple-music-downloader.git'), 'AMDL-Web/apple-music-downloader');
  assert.equal(parseGitHubRepoSlug('ssh://git@github.com/AMDL-Web/apple-music-downloader'), 'AMDL-Web/apple-music-downloader');
});
