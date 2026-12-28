import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { createHash, generateKeyPairSync, sign } from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  formatGitHubOutputs,
  resolveDesktopReleasePlan,
  validateMainDesktopContext,
} from './desktop-release-matrix.mjs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, '..', '..');
const darwinActionDir = path.join(repoRoot, '.github/actions/desktop-darwin-linux');
const matrixScript = path.join(__dirname, 'desktop-release-matrix.mjs');

const MAIN_CASES = [
  {
    version: 'v2.8.2-main.763.g4da745a4',
    commit: '4da745a4d1111111111111111111111111111111',
  },
  {
    version: 'v2.8.2-rc.1.main.766.g560fe9bf',
    commit: '560fe9bf3f716754e86d02e66f9d1f2c15f402c6',
  },
];
const BUILD_DATE = '2026-12-27T17:19:09Z';

function readNormalized(relPath) {
  return fs.readFileSync(path.join(repoRoot, relPath), 'utf8').replace(/\r\n/g, '\n');
}

function extractActionStepScript(relPath, stepName) {
  const yml = readNormalized(relPath);
  const start = yml.indexOf(`- name: ${stepName}`);
  assert.ok(start > 0, `${stepName} not found in ${relPath}`);
  const runIdx = yml.indexOf('      run: |\n', start);
  assert.ok(runIdx > start, `run block not found in ${stepName}`);
  const bodyStart = runIdx + '      run: |\n'.length;
  const nextStepIdx = yml.indexOf('\n    - name: ', bodyStart);
  const bodyEnd = nextStepIdx > bodyStart ? nextStepIdx : yml.length;
  return yml
    .slice(bodyStart, bodyEnd)
    .split('\n')
    .map((line) => (line.startsWith('        ') ? line.slice(8) : line))
    .join('\n');
}

function makeEd25519Pair() {
  const { privateKey, publicKey } = generateKeyPairSync('ed25519');
  const seed = privateKey.export({ type: 'pkcs8', format: 'der' }).subarray(-32);
  const pub = publicKey.export({ type: 'spki', format: 'der' }).subarray(-32);
  return {
    privateKey,
    publicKey,
    pubRaw: pub,
    pubB64: pub.toString('base64'),
    privB64: Buffer.concat([seed, pub]).toString('base64'),
  };
}

function signManifest(archivePath, target, versionNoV, url, privateKey, extra = {}) {
  const bytes = fs.readFileSync(archivePath);
  const digest = createHash('sha256').update(bytes).digest();
  const statement = [
    'mygo-update-file-2',
    'app me.lyjw.amdl',
    'kind archive',
    `target ${target}`,
    `version ${versionNoV}`,
    'from ',
    `sha256 ${digest.toString('hex')}`,
    '',
  ].join('\n');
  return {
    version: versionNoV,
    size: bytes.length,
    url,
    signature: sign(null, digest, privateKey).toString('base64'),
    signature2: sign(null, Buffer.from(statement), privateKey).toString('base64'),
    ...extra,
  };
}

test('resolveDesktopReleasePlan main mode ships only linux/amd64 and darwin/arm64 with no DMG, deb, or Windows', () => {
  for (const { version } of MAIN_CASES) {
    for (const fullMatrix of [false, true]) {
      const plan = resolveDesktopReleasePlan(version, { main: true, fullMatrix });
      assert.equal(plan.main, true);
      assert.equal(plan.prerelease, true);
      assert.equal(plan.fullMatrix, false);
      assert.equal(plan.macosOnLinux, true);
      assert.deepEqual(plan.macosArches, ['arm64']);
      assert.deepEqual(plan.artifactDirs, ['desktop-macOS-arm64', 'desktop-Linux-amd64']);
      assert.deepEqual(plan.updateTargets, ['darwin-arm64', 'linux-amd64']);
      assert.deepEqual(plan.buildMatrix, {
        include: [
          {
            name: 'Linux (amd64)',
            target_os: 'Linux',
            arch: 'amd64',
            os: 'ubuntu-latest',
            platforms: 'linux/amd64',
            files: '*/*.tar.gz',
            count: 1,
            artifact_name: 'desktop-Linux-amd64',
            cache_scope: 'desktop-Linux-amd64',
          },
        ],
      });
      assert.deepEqual(plan.expectedCounts, {
        dmg: 0,
        exe: 0,
        linuxTarGz: 1,
        linuxDeb: 0,
        manifests: 2,
      });
    }
  }

  for (const bad of [
    'v2.8.2',
    'v2.8.2-rc.1',
    'v2.8.2-main.763',
    'v2.8.2-main.763.g4da745a',
    'v2.8.2-main.763.g4DA745A4',
    'v2.8.2-beta.1.main.763.g4da745a4',
  ]) {
    assert.throws(() => resolveDesktopReleasePlan(bad, { main: true }), /main/i, bad);
  }

  assert.throws(
    () => resolveDesktopReleasePlan(MAIN_CASES[0].version, { main: true, sourceRef: 'v2.8.1' }),
    /source_ref/i,
  );
});

test('validateMainDesktopContext and CLI enforce trusted push-to-main boundary', (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-main-matrix-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));

  const base = {
    version: MAIN_CASES[1].version,
    commit: MAIN_CASES[1].commit,
    buildDate: BUILD_DATE,
    sourceRef: '',
    eventName: 'push',
    ref: 'refs/heads/main',
    sha: MAIN_CASES[1].commit,
    repository: 'AMDL-Web/apple-music-downloader',
  };
  assert.doesNotThrow(() => validateMainDesktopContext(base));

  for (const [label, patch] of [
    ['pull_request event', { eventName: 'pull_request' }],
    ['workflow_dispatch event', { eventName: 'workflow_dispatch' }],
    ['non-main branch', { ref: 'refs/heads/feat/test' }],
    ['tag ref', { ref: 'refs/tags/v2.8.2-rc.1' }],
    ['fork repository', { repository: 'someone/apple-music-downloader' }],
    ['explicit sourceRef', { sourceRef: MAIN_CASES[1].commit }],
    ['short commit', { commit: MAIN_CASES[1].commit.slice(0, 8) }],
    ['commit != sha', { commit: 'a'.repeat(40) }],
    ['version sha mismatch', { version: MAIN_CASES[0].version }],
    ['bad buildDate format', { buildDate: '2026-12-27' }],
    ['invalid calendar date', { buildDate: '2026-02-30T00:00:00Z' }],
  ]) {
    assert.throws(() => validateMainDesktopContext({ ...base, ...patch }), label);
  }

  const outPath = path.join(dir, 'github_output.txt');
  execFileSync(process.execPath, [matrixScript, '--check-main-context'], {
    env: {
      ...process.env,
      VERSION: base.version,
      MAIN: 'true',
      FULL_DESKTOP_MATRIX: 'false',
      SOURCE_REF: '',
      COMMIT: base.commit,
      BUILD_DATE: base.buildDate,
      GITHUB_EVENT_NAME: base.eventName,
      GITHUB_REF: base.ref,
      GITHUB_SHA: base.sha,
      GITHUB_REPOSITORY: base.repository,
      GITHUB_OUTPUT: outPath,
    },
  });
  assert.equal(
    fs.readFileSync(outPath, 'utf8'),
    formatGitHubOutputs(resolveDesktopReleasePlan(base.version, { main: true })),
  );

  // Untrusted event fails CLI with --check-main-context.
  const bad = spawnSync(process.execPath, [matrixScript, '--check-main-context'], {
    encoding: 'utf8',
    env: {
      ...process.env,
      VERSION: base.version,
      MAIN: 'true',
      SOURCE_REF: '',
      COMMIT: base.commit,
      BUILD_DATE: base.buildDate,
      GITHUB_EVENT_NAME: 'pull_request',
      GITHUB_REF: 'refs/pull/1/merge',
      GITHUB_SHA: base.sha,
      GITHUB_REPOSITORY: base.repository,
    },
  });
  assert.notEqual(bad.status, 0);

  // RC with MAIN=false still passes CLI with --check-main-context regardless of push/main.
  const rcOut = path.join(dir, 'rc_output.txt');
  execFileSync(process.execPath, [matrixScript, '--check-main-context'], {
    env: {
      ...process.env,
      VERSION: 'v2.8.2-rc.1',
      MAIN: 'false',
      FULL_DESKTOP_MATRIX: 'false',
      SOURCE_REF: '',
      GITHUB_EVENT_NAME: 'workflow_dispatch',
      GITHUB_REF: 'refs/heads/feat/test',
      GITHUB_OUTPUT: rcOut,
    },
  });
  assert.equal(
    fs.readFileSync(rcOut, 'utf8'),
    formatGitHubOutputs(resolveDesktopReleasePlan('v2.8.2-rc.1')),
  );
});

test('desktop.yml wires workflow_call main input without leaking secrets or altering workflow_dispatch', () => {
  const desktopYml = readNormalized('.github/workflows/desktop.yml');
  const [triggerSection, jobsSection] = desktopYml.split('\njobs:\n');
  const [callSection, dispatchSection] = triggerSection.split('\n  workflow_dispatch:\n');

  assert.match(callSection, /\n      main:\n[\s\S]*?type: boolean\n[\s\S]*?default: false\b/);
  assert.doesNotMatch(dispatchSection, /\n      main:/);

  const jobs = jobsSection.split(/(?=^  \w+:$)/m);
  const job = (name) => jobs.find((block) => block.startsWith(`  ${name}:\n`));

  assert.match(job('prepare'), /MAIN: \$\{\{ inputs\.main == true \}\}/);
  assert.match(job('prepare'), /COMMIT: \$\{\{ inputs\.commit \}\}/);
  assert.match(job('prepare'), /BUILD_DATE: \$\{\{ inputs\.build_date \}\}/);
  assert.match(job('prepare'), /desktop-release-matrix\.mjs --check-main-context/);

  assert.match(job('build'), /persist-credentials: false/);
  assert.match(job('build'), /main: \$\{\{ inputs\.main == true \}\}/);
  assert.doesNotMatch(job('build'), /secrets\.(?:APPLE_|MACOS_)/);

  assert.match(job('macos_linux'), /main: \$\{\{ inputs\.main == true \}\}/);
  assert.match(job('macos_linux'), /persist-credentials: false/);
  assert.doesNotMatch(job('macos_linux'), /github\.token|MACOS_RUNNER_PROBE_TOKEN|inputs\.source_ref/);
});

test('desktop-build action enforces main inputs, rejects .deb/.delta/bad manifests, and verifies dual signatures', { skip: process.platform !== 'linux' }, (t) => {
  const checkScript = extractActionStepScript('.github/actions/desktop-build/action.yml', 'Check the version');
  const collectScript = extractActionStepScript('.github/actions/desktop-build/action.yml', 'Collect the packages');
  const verifyScript = extractActionStepScript('.github/actions/desktop-build/action.yml', 'Verify desktop packages');

  const { version, commit } = MAIN_CASES[1];
  const verNoV = version.slice(1);
  const keys = makeEd25519Pair();

  const runCheck = (envPatch = {}) => spawnSync('bash', ['-c', checkScript], {
    encoding: 'utf8',
    env: {
      PATH: process.env.PATH,
      VERSION: version,
      MAIN: 'true',
      TARGET_OS: 'Linux',
      PLATFORMS: 'linux/amd64',
      COMMIT: commit,
      BUILD_DATE,
      SOURCE_REF: '',
      HAS_UPDATER_KEY: 'true',
      ...envPatch,
    },
  });

  assert.equal(runCheck().status, 0);
  for (const [label, patch] of [
    ['missing updater key', { HAS_UPDATER_KEY: 'false' }],
    ['wrong target OS', { TARGET_OS: 'Windows', PLATFORMS: 'windows/amd64' }],
    ['wrong arch', { PLATFORMS: 'linux/arm64' }],
    ['RC version on main', { VERSION: 'v2.8.2-rc.1' }],
    ['source-ref set', { SOURCE_REF: commit }],
    ['short commit', { COMMIT: commit.slice(0, 8) }],
    ['commit mismatch', { COMMIT: 'f'.repeat(40) }],
    ['bad build date', { BUILD_DATE: 'not-a-date' }],
  ]) {
    assert.notEqual(runCheck(patch).status, 0, label);
  }

  // Test Collect + Verify on an isolated workspace mimicking apps/desktop/build -> apps/desktop/out.
  const work = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-linux-main-'));
  t.after(() => fs.rmSync(work, { recursive: true, force: true }));
  const buildDir = path.join(work, 'apps/desktop/build');
  const stageDir = path.join(buildDir, 'linux-amd64');
  fs.mkdirSync(stageDir, { recursive: true });
  fs.writeFileSync(path.join(stageDir, 'amdl-desktop'), 'elf');

  const archiveName = `amdl-desktop-${verNoV}-linux-amd64.tar.gz`;
  const archivePath = path.join(stageDir, archiveName);
  assert.equal(spawnSync('tar', ['czf', archivePath, '-C', stageDir, 'amdl-desktop']).status, 0);

  const manifestPath = path.join(stageDir, 'update-linux-amd64.json');
  const expectedUrl = `https://amdl.dev/updates/desktop/builds/${commit}/${archiveName}`;
  const validManifest = signManifest(archivePath, 'linux-amd64', verNoV, expectedUrl, keys.privateKey);
  fs.writeFileSync(manifestPath, JSON.stringify(validManifest, null, 2));

  const runCollect = (envPatch = {}) => spawnSync('bash', ['-c', collectScript], {
    cwd: buildDir,
    encoding: 'utf8',
    env: {
      PATH: process.env.PATH,
      FILES: '*/*.tar.gz',
      COUNT: '1',
      PLATFORMS: 'linux/amd64',
      VERSION: version,
      MAIN: 'true',
      SIGNED_UPDATES: 'true',
      ...envPatch,
    },
  });
  const runVerify = (envPatch = {}) => spawnSync('bash', ['-c', verifyScript], {
    cwd: work,
    encoding: 'utf8',
    env: {
      PATH: process.env.PATH,
      TARGET_OS: 'Linux',
      PLATFORMS: 'linux/amd64',
      VERSION: version,
      COMMIT: commit,
      MAIN: 'true',
      SIGNED_UPDATES: 'true',
      MACOS_SIGNED: 'false',
      MACOS_PROVISIONING_ENABLED: 'false',
      GITHUB_ACTION_PATH: path.join(repoRoot, '.github/actions/desktop-build'),
      MYGO_UPDATER_PUBLIC_KEY: keys.pubB64,
      MYGO_UPDATER_PRIVATE_KEY: keys.privB64,
      ...envPatch,
    },
  });

  const collected = runCollect();
  assert.equal(collected.status, 0, collected.stderr);
  assert.deepEqual(fs.readdirSync(path.join(work, 'apps/desktop/out/packages')), [archiveName]);
  assert.deepEqual(fs.readdirSync(path.join(work, 'apps/desktop/out/manifests')), ['update-linux-amd64.json']);

  const verified = runVerify();
  assert.equal(verified.status, 0, verified.stderr);

  // Verify works when only MYGO_UPDATER_PRIVATE_KEY is set (public key derived from last 32 bytes).
  assert.equal(runVerify({ MYGO_UPDATER_PUBLIC_KEY: '' }).status, 0);

  // Reject mismatched public key.
  const otherKeys = makeEd25519Pair();
  assert.notEqual(runVerify({ MYGO_UPDATER_PUBLIC_KEY: otherKeys.pubB64 }).status, 0);

  // Reject unexpected .deb in out/packages.
  const strayDeb = path.join(work, 'apps/desktop/out/packages', `amdl-desktop_${verNoV}_amd64.deb`);
  fs.writeFileSync(strayDeb, 'deb');
  assert.notEqual(runVerify().status, 0);
  fs.rmSync(strayDeb);

  // Reject .delta in stage during collect.
  const deltaFile = path.join(stageDir, `amdl-desktop-2.8.1-to-${verNoV}-linux-amd64.delta`);
  fs.writeFileSync(deltaFile, 'delta');
  fs.rmSync(path.join(work, 'apps/desktop/out'), { recursive: true, force: true });
  assert.notEqual(runCollect().status, 0);
  fs.rmSync(deltaFile);

  // Reject manifest with GitHub URL, deltas, or tampered signature2.
  for (const [label, mutated] of [
    ['github url', { ...validManifest, url: `https://github.com/AMDL-Web/apple-music-downloader/releases/download/${version}/${archiveName}` }],
    ['deltas present', { ...validManifest, deltas: [{ from: '2.8.1', url: 'https://amdl.dev/x.delta' }] }],
    ['bad signature2', { ...validManifest, signature2: sign(null, Buffer.from('wrong'), keys.privateKey).toString('base64') }],
  ]) {
    fs.writeFileSync(manifestPath, JSON.stringify(mutated, null, 2));
    fs.rmSync(path.join(work, 'apps/desktop/out'), { recursive: true, force: true });
    assert.equal(runCollect().status, 0);
    assert.notEqual(runVerify().status, 0, label);
  }
});

test('desktop-darwin-linux main mode skips DMG while keeping bundle, entitlements, Share Extension, and dual-signature checks', { skip: process.platform !== 'linux' }, (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-darwin-main-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));

  const { version, commit } = MAIN_CASES[1];
  const verNoV = version.slice(1);
  const team = '2VTXNMR2GL';
  const keys = makeEd25519Pair();

  // Build a minimal AMDL.app bundle with thin arm64 Mach-O magic, plists, profile, ticket.
  const app = path.join(dir, 'AMDL.app');
  const contents = path.join(app, 'Contents');
  const extContents = path.join(contents, 'PlugIns/AMDLShareExtension.appex/Contents');
  fs.mkdirSync(path.join(contents, 'MacOS'), { recursive: true });
  fs.mkdirSync(path.join(extContents, 'MacOS'), { recursive: true });

  const arm64Magic = Buffer.from('cffaedfe0c0000010000000000000000', 'hex');
  fs.writeFileSync(path.join(contents, 'MacOS/AMDL'), arm64Magic);
  fs.writeFileSync(path.join(extContents, 'MacOS/AMDLShareExtension'), arm64Magic);
  fs.writeFileSync(path.join(contents, 'CodeResources'), 'stapled-ticket-bytes');
  fs.writeFileSync(path.join(contents, 'embedded.provisionprofile'), 'profile-bytes');
  fs.writeFileSync(path.join(dir, 'embedded.provisionprofile'), 'profile-bytes');

  const plist = (entries) => `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>${entries}</dict></plist>`;
  fs.writeFileSync(
    path.join(contents, 'Info.plist'),
    plist(`
      <key>CFBundleIdentifier</key><string>me.lyjw.amdl</string>
      <key>CFBundleShortVersionString</key><string>${verNoV}</string>
      <key>CFBundleVersion</key><string>${verNoV}</string>
      <key>NSMotionUsageDescription</key><string>Head tracking.</string>
    `),
  );
  fs.writeFileSync(
    path.join(extContents, 'Info.plist'),
    plist(`
      <key>CFBundleIdentifier</key><string>me.lyjw.amdl.share</string>
      <key>CFBundleShortVersionString</key><string>${verNoV}</string>
      <key>CFBundleVersion</key><string>${verNoV}</string>
      <key>NSExtension</key><dict><key>NSExtensionPointIdentifier</key><string>com.apple.share-services</string></dict>
    `),
  );

  // Stub rcodesign and go in dir/bin so check_bundle runs end-to-end without Apple.
  const binDir = path.join(dir, 'bin');
  fs.mkdirSync(binDir);
  const rcodesignPath = path.join(dir, 'rcodesign');
  fs.writeFileSync(rcodesignPath, `#!/usr/bin/env bash
path="$4"
if [[ "$path" == *AMDLShareExtension ]]; then
  cat <<'EOF'
identifier: me.lyjw.amdl.share
team_name: ${team}
flags: CodeSignatureFlags(RUNTIME)
slot: CMS Signature
designated(3): 0: (identifier "me.lyjw.amdl.share") and anchor apple generic
<key>com.apple.security.app-sandbox</key>
EOF
else
  cat <<'EOF'
identifier: me.lyjw.amdl
team_name: ${team}
flags: CodeSignatureFlags(RUNTIME)
slot: CMS Signature
designated(3): 0: (identifier "me.lyjw.amdl") and anchor apple generic
<key>keychain-access-groups</key>
<string>${team}.me.lyjw.amdl</string>
EOF
fi
`, { mode: 0o755 });
  fs.writeFileSync(path.join(binDir, 'go'), '#!/usr/bin/env bash\necho "amdl: go1.26"\n', { mode: 0o755 });

  const archiveName = `amdl-desktop-${verNoV}-darwin-arm64.tar.gz`;
  const archivePath = path.join(dir, archiveName);
  assert.equal(spawnSync('tar', ['czf', archivePath, '-C', dir, 'AMDL.app']).status, 0);
  const urlBase = `https://amdl.dev/updates/desktop/builds/${commit}`;
  const manifestPath = path.join(dir, 'update-darwin-arm64.json');
  const validManifest = signManifest(archivePath, 'darwin-arm64', verNoV, `${urlBase}/${archiveName}`, keys.privateKey);
  fs.writeFileSync(manifestPath, JSON.stringify(validManifest, null, 2));
  fs.writeFileSync(path.join(dir, 'public'), keys.pubRaw);

  const runPy = (code) => spawnSync('python3', ['-B', '-c', code], {
    cwd: dir,
    encoding: 'utf8',
    env: {
      PATH: `${binDir}:${process.env.PATH}`,
      PYTHONPATH: darwinActionDir,
    },
  });

  // Valid main bundle (dmg=None) + valid main update manifest passes.
  const ok = runPy(`
from pathlib import Path
from verify import check_bundle, check_update
check_bundle(Path.cwd(), Path('AMDL.app'), None, 'arm64', '${verNoV}', '${team}')
check_update(Path.cwd(), Path('AMDL.app'), Path('${archiveName}'), Path('update-darwin-arm64.json'),
             Path('public').read_bytes(), 'darwin-arm64', '${verNoV}', url_base='${urlBase}')
`);
  assert.equal(ok.status, 0, ok.stderr);

  // Reject missing stapled ticket even without DMG.
  fs.writeFileSync(path.join(contents, 'CodeResources'), '');
  assert.notEqual(runPy(`
from pathlib import Path
from verify import check_bundle
check_bundle(Path.cwd(), Path('AMDL.app'), None, 'arm64', '${verNoV}', '${team}')
`).status, 0);
  fs.writeFileSync(path.join(contents, 'CodeResources'), 'stapled-ticket-bytes');

  // Reject wrong URL (GitHub URL when url_base is amdl.dev) or deltas present.
  for (const [label, mutated] of [
    ['wrong url', { ...validManifest, url: `https://github.com/AMDL-Web/apple-music-downloader/releases/download/${version}/${archiveName}` }],
    ['deltas present', { ...validManifest, deltas: [{ from: '2.8.1' }] }],
  ]) {
    fs.writeFileSync(manifestPath, JSON.stringify(mutated, null, 2));
    assert.notEqual(runPy(`
from pathlib import Path
from verify import check_update
check_update(Path.cwd(), Path('AMDL.app'), Path('${archiveName}'), Path('update-darwin-arm64.json'),
             Path('public').read_bytes(), 'darwin-arm64', '${verNoV}', url_base='${urlBase}')
`).status, 0, label);
  }

  // package.py input validation: reject wrong arch, RC version on main, main version on RC, short/mismatched commit, missing keys.
  const baseEnv = {
    PATH: process.env.PATH,
    ARCH: 'arm64',
    VERSION: version,
    COMMIT: commit,
    BUILD_DATE,
    MAIN: 'true',
    WORK: dir,
    MYGO_UPDATER_PRIVATE_KEY: keys.privB64,
    MACOS_SIGNING_IDENTITY: `Developer ID Application: Test (${team})`,
    MACOS_CERTIFICATE: Buffer.from('cert').toString('base64'),
    MACOS_CERTIFICATE_PASSWORD: 'pw',
    MACOS_PROVISIONING_PROFILE: Buffer.from('prof').toString('base64'),
    APPLE_NOTARY_KEY: Buffer.from('key').toString('base64'),
    APPLE_NOTARY_KEY_ID: 'KEYID',
    APPLE_NOTARY_ISSUER_ID: 'ISSUER',
  };
  for (const [label, patch, pattern] of [
    ['wrong arch amd64 on main', { ARCH: 'amd64' }, /arm64/i],
    ['RC version on main', { VERSION: 'v2.8.2-rc.1' }, /main/i],
    ['main version on RC', { MAIN: 'false' }, /rc/i],
    ['short commit on main', { COMMIT: commit.slice(0, 8) }, /commit|identity/i],
    ['mismatched commit on main', { COMMIT: 'a'.repeat(40) }, /commit|match/i],
    ['missing updater private key', { MYGO_UPDATER_PRIVATE_KEY: '' }, /MYGO_UPDATER_PRIVATE_KEY/],
    ['missing Apple cert', { MACOS_CERTIFICATE: '' }, /MACOS_CERTIFICATE/],
    ['missing notary key', { APPLE_NOTARY_KEY: '' }, /APPLE_NOTARY_KEY/],
    ['missing provisioning profile', { MACOS_PROVISIONING_PROFILE: '' }, /MACOS_PROVISIONING_PROFILE/],
  ]) {
    const res = spawnSync('python3', ['-B', path.join(darwinActionDir, 'package.py')], {
      encoding: 'utf8',
      env: { ...baseEnv, ...patch },
    });
    assert.notEqual(res.status, 0, label);
    assert.match(res.stderr, pattern, label);
  }

  // action.yml skips ImageMagick on MAIN=true and fails fast if ARCH != arm64.
  const actionYml = readNormalized('.github/actions/desktop-darwin-linux/action.yml');
  assert.match(actionYml, /if \[ "\$MAIN" = "true" \] && \[ "\$ARCH" != "arm64" \]/);
  assert.match(actionYml, /if \[ "\$MAIN" != "true" \]; then/);
});

test('Linux installers keep the control archive and exact tar stream when switching to XZ',
  { skip: process.platform !== 'linux' }, (t) => {
    const script = extractActionStepScript('.github/actions/desktop-build/action.yml', 'Compress Debian installer payloads');
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-deb-'));
    t.after(() => fs.rmSync(cwd, { recursive: true, force: true }));
    const run = (cmd, ...args) => execFileSync(cmd, args, { cwd });
    const deb = 'amdl-desktop_2.8.1_arm64.deb';
    fs.writeFileSync(path.join(cwd, 'debian-binary'), '2.0\n');
    fs.writeFileSync(path.join(cwd, 'control'), 'Package: amdl-desktop\nArchitecture: arm64\n');
    fs.writeFileSync(path.join(cwd, 'amdl-desktop'), 'executable', { mode: 0o755 });
    run('tar', 'czf', 'control.tar.gz', 'control');
    run('tar', 'czf', 'data.tar.gz', 'amdl-desktop');
    run('ar', 'rc', deb, 'debian-binary', 'control.tar.gz', 'data.tar.gz');
    const update = 'amdl-desktop-2.8.1-linux-arm64.tar.gz';
    fs.copyFileSync(path.join(cwd, 'data.tar.gz'), path.join(cwd, update));

    run('bash', '-c', script);
    assert.deepEqual(run('ar', 'p', deb, 'control.tar.gz'), fs.readFileSync(path.join(cwd, 'control.tar.gz')));
    assert.deepEqual(run('ar', 'p', deb, 'debian-binary'), Buffer.from('2.0\n'));
    const data = execFileSync('xz', ['-dc'], { input: run('ar', 'p', deb, 'data.tar.xz') });
    assert.deepEqual(data, run('gzip', '-dc', 'data.tar.gz'));
    assert.deepEqual(fs.readFileSync(path.join(cwd, update)), fs.readFileSync(path.join(cwd, 'data.tar.gz')));

    // Never strip an unknown member (for example a future package signature).
    fs.rmSync(path.join(cwd, deb));
    run('ar', 'rc', deb, 'debian-binary', 'control.tar.gz', 'data.tar.gz', 'control');
    const original = fs.readFileSync(path.join(cwd, deb));
    assert.notEqual(spawnSync('bash', ['-c', script], { cwd }).status, 0);
    assert.deepEqual(fs.readFileSync(path.join(cwd, deb)), original);
  });
