#!/usr/bin/env node
// Single source of truth for the AMDL Desktop release matrix and publish
// verification expectations shared by desktop.yml and release.yml.
//
// Tracks:
//   - Stable releases (vX.Y.Z): full 6-platform matrix
//     (darwin/{arm64,amd64}, windows/{amd64,arm64}, linux/{amd64,arm64}).
//   - Prereleases / RCs (vX.Y.Z-<pre>, e.g. v2.5.4-rc.1): narrowed 3-platform
//     desktop matrix (darwin/arm64, windows/amd64, linux/amd64).
import { appendFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const VERSION_RE = /^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$/;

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

export function isPrereleaseVersion(version) {
  if (typeof version !== 'string' || !VERSION_RE.test(version)) {
    throw new Error(
      `Version "${version}" is not vX.Y.Z (an optional suffix like -pre.1 or -rc.1 is allowed).`,
    );
  }
  return version.includes('-');
}

export function resolveDesktopReleasePlan(version) {
  const prerelease = isPrereleaseVersion(version);
  const targets = prerelease ? DESKTOP_TARGETS_PRERELEASE : DESKTOP_TARGETS_STABLE;

  const buildMatrix = {
    include: [
      {
        name: 'Windows',
        os: 'ubuntu-latest',
        platforms: targets.windows.map((arch) => `windows/${arch}`).join(','),
        files: '*/*-setup-*.exe',
        count: targets.windows.length,
      },
      {
        name: 'Linux',
        os: 'ubuntu-latest',
        platforms: targets.linux.map((arch) => `linux/${arch}`).join(','),
        files: '*/*.tar.gz */*.deb',
        count: targets.linux.length * 2,
      },
    ],
  };

  const macosArches = [...targets.darwin];
  const artifactDirs = [
    ...targets.darwin.map((arch) => `desktop-macOS-${arch}`),
    'desktop-Linux',
    'desktop-Windows',
  ];
  const updateTargets = [
    ...targets.darwin.map((arch) => `darwin-${arch}`),
    ...targets.linux.map((arch) => `linux-${arch}`),
    ...targets.windows.map((arch) => `windows-${arch}`),
  ];

  const expectedCounts = {
    dmg: targets.darwin.length,
    exe: targets.windows.length,
    linuxTarGz: targets.linux.length,
    linuxDeb: targets.linux.length,
    manifests: updateTargets.length,
  };

  return {
    version,
    prerelease,
    targets,
    buildMatrix,
    macosArches,
    artifactDirs,
    updateTargets,
    expectedCounts,
  };
}

export function formatGitHubOutputs(plan) {
  return (
    [
      `prerelease=${plan.prerelease ? 'true' : 'false'}`,
      `build_matrix=${JSON.stringify(plan.buildMatrix)}`,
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

function parseVersionArg(argv, env = process.env) {
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === '--version') {
      const value = argv[i + 1];
      if (value === undefined) {
        throw new Error('--version requires a value');
      }
      return value;
    }
  }
  return env.VERSION || '';
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  try {
    const version = parseVersionArg(process.argv.slice(2));
    const plan = resolveDesktopReleasePlan(version);
    const out = formatGitHubOutputs(plan);
    if (process.env.GITHUB_OUTPUT) {
      appendFileSync(process.env.GITHUB_OUTPUT, out);
    }
    console.log(
      `desktop-release-matrix: version=${plan.version} prerelease=${plan.prerelease} targets=${plan.updateTargets.join(',')}`,
    );
  } catch (err) {
    console.error(`::error::${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}
