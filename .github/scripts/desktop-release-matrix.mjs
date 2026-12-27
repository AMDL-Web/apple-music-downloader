#!/usr/bin/env node
// Single source of truth for the AMDL Desktop release matrix and publish
// verification expectations shared by desktop.yml and publish-release.yml.
//
// Tracks:
//   - Stable releases (vX.Y.Z): full 6-platform matrix
//     (darwin/{arm64,amd64}, windows/{amd64,arm64}, linux/{amd64,arm64}).
//   - Prereleases / RCs (vX.Y.Z-<pre>, e.g. v2.5.4-rc.1): narrowed 3-platform
//     desktop matrix (darwin/arm64, windows/amd64, linux/amd64) by default, or
//     the full 6-platform matrix when opted in via --full-matrix / FULL_DESKTOP_MATRIX=true.
import { appendFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const RELEASE_TAG_RE = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-rc\.(?:0|[1-9]\d*))?$/;
export const VERSION_RE = /^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$/;
export const MAIN_VERSION_RE =
  /^v[0-9]+\.[0-9]+\.[0-9]+-(?:rc\.[0-9]+\.)?main\.[0-9]+\.g([0-9a-f]{8})$/;

const FULL_SHA_RE = /^[0-9a-f]{40}$/;
const UTC_RFC3339_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/;
const OFFICIAL_REPOSITORY = 'AMDL-Web/apple-music-downloader';

export const DESKTOP_TARGETS_STABLE = Object.freeze({
  darwin: Object.freeze(['arm64', 'amd64']),
  windows: Object.freeze(['amd64', 'arm64']),
  linux: Object.freeze(['amd64', 'arm64']),
});

export const DESKTOP_TARGETS_PRERELEASE = Object.freeze({
  darwin: Object.freeze(['arm64']),
  windows: Object.freeze(['amd64']),
  linux: Object.freeze(['amd64']),
});

export const DESKTOP_TARGETS_MAIN = Object.freeze({
  darwin: Object.freeze(['arm64']),
  windows: Object.freeze([]),
  linux: Object.freeze(['amd64']),
});

export function isPrereleaseVersion(version) {
  if (typeof version !== 'string' || !VERSION_RE.test(version)) {
    throw new Error(
      `Version "${version}" is not vX.Y.Z (an optional suffix like -pre.1 or -rc.1 is allowed).`,
    );
  }
  return version.includes('-');
}

export function isMainVersion(version) {
  return typeof version === 'string' && MAIN_VERSION_RE.test(version);
}

export function validateMainDesktopContext({
  version,
  commit = '',
  buildDate = '',
  sourceRef = '',
  eventName = '',
  ref = '',
  sha = '',
  repository = '',
} = {}) {
  const match = typeof version === 'string' ? MAIN_VERSION_RE.exec(version) : null;
  if (!match) {
    throw new Error(
      `Main desktop builds require version vX.Y.Z-[rc.N.]main.<N>.g<8hex> (got "${version}").`,
    );
  }
  if (repository !== OFFICIAL_REPOSITORY) {
    throw new Error(
      `Main desktop builds are restricted to ${OFFICIAL_REPOSITORY} (got "${repository}").`,
    );
  }
  if (eventName !== 'push' || ref !== 'refs/heads/main') {
    throw new Error(
      `Main desktop builds require a push to refs/heads/main (got event="${eventName}", ref="${ref}").`,
    );
  }
  if (sourceRef !== '') {
    throw new Error('Main desktop builds do not allow source_ref.');
  }
  if (!FULL_SHA_RE.test(sha) || !FULL_SHA_RE.test(commit) || commit !== sha) {
    throw new Error(
      `Main desktop builds require 40-char commit matching github.sha (got commit="${commit}", sha="${sha}").`,
    );
  }
  if (!commit.startsWith(match[1])) {
    throw new Error(
      `Main desktop build commit "${commit}" does not match version suffix ".g${match[1]}".`,
    );
  }
  if (
    !UTC_RFC3339_RE.test(buildDate) ||
    Number.isNaN(Date.parse(buildDate)) ||
    new Date(buildDate).toISOString().replace(/\.\d{3}Z$/, 'Z') !== buildDate
  ) {
    throw new Error(
      `Main desktop builds require a valid UTC RFC3339 build_date (got "${buildDate}").`,
    );
  }
}

export function resolveDesktopReleasePlan(
  version,
  { fullMatrix = false, sourceRef = '', main = false } = {},
) {
  const prerelease = isPrereleaseVersion(version);
  const isMain = Boolean(main);
  let useFullMatrix;
  let targets;
  let macosOnLinux;

  if (isMain) {
    if (!isMainVersion(version)) {
      throw new Error(
        `Main desktop builds require version vX.Y.Z-[rc.N.]main.<N>.g<8hex> (got "${version}").`,
      );
    }
    if (sourceRef !== '') {
      throw new Error('Main desktop builds do not allow source_ref.');
    }
    useFullMatrix = false;
    targets = DESKTOP_TARGETS_MAIN;
    macosOnLinux = true;
  } else {
    useFullMatrix = !prerelease || Boolean(fullMatrix);
    targets = useFullMatrix ? DESKTOP_TARGETS_STABLE : DESKTOP_TARGETS_PRERELEASE;
    // Historical sources may predate the Linux packaging tools. Keep those on
    // native macOS regardless of the version or the requested target matrix.
    macosOnLinux = sourceRef === '' && /^v\d+\.\d+\.\d+-rc\.\d+$/.test(version);
  }

  const buildMatrix = {
    include: [
      ...targets.windows.map((arch) => ({
        name: `Windows (${arch})`,
        target_os: 'Windows',
        arch,
        os: 'ubuntu-latest',
        platforms: `windows/${arch}`,
        files: '*/*-setup-*.exe',
        count: 1,
        artifact_name: `desktop-Windows-${arch}`,
        cache_scope: `desktop-Windows-${arch}`,
      })),
      ...targets.linux.map((arch) => ({
        name: `Linux (${arch})`,
        target_os: 'Linux',
        arch,
        os: 'ubuntu-latest',
        platforms: `linux/${arch}`,
        files: isMain ? '*/*.tar.gz' : '*/*.tar.gz */*.deb',
        count: isMain ? 1 : 2,
        artifact_name: `desktop-Linux-${arch}`,
        cache_scope: `desktop-Linux-${arch}`,
      })),
    ],
  };

  const macosArches = [...targets.darwin];
  const artifactDirs = [
    ...targets.darwin.map((arch) => `desktop-macOS-${arch}`),
    ...targets.linux.map((arch) => `desktop-Linux-${arch}`),
    ...targets.windows.map((arch) => `desktop-Windows-${arch}`),
  ];
  const updateTargets = [
    ...targets.darwin.map((arch) => `darwin-${arch}`),
    ...targets.linux.map((arch) => `linux-${arch}`),
    ...targets.windows.map((arch) => `windows-${arch}`),
  ];

  const expectedCounts = {
    dmg: isMain ? 0 : targets.darwin.length,
    exe: targets.windows.length,
    linuxTarGz: targets.linux.length,
    linuxDeb: isMain ? 0 : targets.linux.length,
    manifests: updateTargets.length,
  };

  return {
    version,
    prerelease,
    main: isMain,
    fullMatrix: useFullMatrix,
    targets,
    buildMatrix,
    macosOnLinux,
    macosArches,
    artifactDirs,
    updateTargets,
    expectedCounts,
  };
}

export function formatGitHubOutputs(plan) {
  return (
    [
      `channel_release=${RELEASE_TAG_RE.test(plan.version)}`,
      `prerelease=${plan.prerelease ? 'true' : 'false'}`,
      `full_matrix=${plan.fullMatrix ? 'true' : 'false'}`,
      `build_matrix=${JSON.stringify(plan.buildMatrix)}`,
      `macos_on_linux=${plan.macosOnLinux ? 'true' : 'false'}`,
      `macos_arches=${JSON.stringify(plan.macosArches)}`,
      `artifact_dirs=${plan.artifactDirs.join(' ')}`,
      `update_targets=${plan.updateTargets.join(' ')}`,
      `expected_dmg=${plan.expectedCounts.dmg}`,
      `expected_exe=${plan.expectedCounts.exe}`,
      `expected_linux_tgz=${plan.expectedCounts.linuxTarGz}`,
      `expected_linux_deb=${plan.expectedCounts.linuxDeb}`,
      `expected_manifests=${plan.expectedCounts.manifests}`,
    ].join('\n') + '\n'
  );
}

function parseBoolFlag(raw, name) {
  if (raw === undefined || raw === '' || raw === 'auto' || raw === 'false' || raw === '0') {
    return false;
  }
  if (raw === 'true' || raw === '1') {
    return true;
  }
  throw new Error(`${name} must be true, false, or auto (got "${raw}")`);
}

function parseCliArgs(argv, env = process.env) {
  let version = env.VERSION || '';
  let fullMatrix = parseBoolFlag(env.FULL_DESKTOP_MATRIX, 'FULL_DESKTOP_MATRIX');
  let main = parseBoolFlag(env.MAIN, 'MAIN');
  let checkMainContext = false;

  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === '--version') {
      const value = argv[i + 1];
      if (value === undefined) {
        throw new Error('--version requires a value');
      }
      version = value;
      i++;
    } else if (argv[i] === '--full-matrix') {
      const next = argv[i + 1];
      if (next !== undefined && !next.startsWith('-')) {
        fullMatrix = parseBoolFlag(next, '--full-matrix');
        i++;
      } else {
        fullMatrix = true;
      }
    } else if (argv[i] === '--main') {
      const next = argv[i + 1];
      if (next !== undefined && !next.startsWith('-')) {
        main = parseBoolFlag(next, '--main');
        i++;
      } else {
        main = true;
      }
    } else if (argv[i] === '--check-main-context') {
      checkMainContext = true;
    }
  }
  return { version, fullMatrix, main, sourceRef: env.SOURCE_REF || '', checkMainContext };
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  try {
    const { version, checkMainContext, ...options } = parseCliArgs(process.argv.slice(2));
    if (checkMainContext && options.main) {
      validateMainDesktopContext({
        version,
        commit: process.env.COMMIT || '',
        buildDate: process.env.BUILD_DATE || '',
        sourceRef: options.sourceRef,
        eventName: process.env.GITHUB_EVENT_NAME || '',
        ref: process.env.GITHUB_REF || '',
        sha: process.env.GITHUB_SHA || '',
        repository: process.env.GITHUB_REPOSITORY || '',
      });
    }
    const plan = resolveDesktopReleasePlan(version, options);
    const out = formatGitHubOutputs(plan);
    if (process.env.GITHUB_OUTPUT) {
      appendFileSync(process.env.GITHUB_OUTPUT, out);
    }
    console.log(
      `desktop-release-matrix: version=${plan.version} prerelease=${plan.prerelease} main=${plan.main} full_matrix=${plan.fullMatrix} targets=${plan.updateTargets.join(',')}`,
    );
  } catch (err) {
    console.error(`::error::${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}
