import test from 'node:test';
import assert from 'node:assert/strict';

import { renderDownloadsFooter } from './render-release-notes.mjs';

test('renderDownloadsFooter lists full 6-platform desktop targets for stable releases', () => {
  const footer = renderDownloadsFooter({
    version: 'v2.5.4',
    prerelease: false,
    docker: true,
    repo: 'AMDL-Web/apple-music-downloader',
  });
  assert.match(footer, /Apple Silicon `arm64` \/ Intel `amd64`/);
  assert.match(footer, /Windows \(`-setup-\*\.exe`, portable `\.tar\.gz`, `amd64` \/ `arm64`\)/);
  assert.match(footer, /Linux \(`\.deb`, `\.tar\.gz`, `amd64` \/ `arm64`/);
  assert.match(footer, /Docker: `ghcr\.io\/amdl-web\/apple-music-downloader:2\.5\.4`/);
  assert.doesNotMatch(footer, /Prerelease install/);
});

test('renderDownloadsFooter narrows desktop targets to darwin/arm64, windows/amd64, linux/amd64 for prereleases', () => {
  const footer = renderDownloadsFooter({
    version: 'v2.5.4-rc.1',
    prerelease: true,
    docker: false,
    repo: 'AMDL-Web/apple-music-downloader',
  });
  assert.match(footer, /Desktop app \/ 桌面端 \(RC\)/);
  assert.match(footer, /macOS \(`\.dmg`, Apple Silicon `arm64`\)/);
  assert.match(footer, /Windows \(`-setup-\*\.exe`, portable `\.tar\.gz`, `amd64`\)/);
  assert.match(footer, /Linux \(`\.deb`, `\.tar\.gz`, `amd64`, requires GTK 4\.14\+\)/);
  assert.match(footer, /Intel macOS \(`amd64`\) and `arm64` Windows\/Linux desktop packages are built for stable releases/);
  assert.doesNotMatch(footer, /Docker: `ghcr\.io/);
  assert.match(footer, /Prerelease install/);
});

test('renderDownloadsFooter lists full 6-platform desktop targets for RC when fullDesktopMatrix=true', () => {
  const footer = renderDownloadsFooter({
    version: 'v2.5.4-rc.1',
    prerelease: true,
    docker: true,
    fullDesktopMatrix: true,
    repo: 'AMDL-Web/apple-music-downloader',
  });
  assert.match(footer, /Apple Silicon `arm64` \/ Intel `amd64`/);
  assert.match(footer, /Windows \(`-setup-\*\.exe`, portable `\.tar\.gz`, `amd64` \/ `arm64`\)/);
  assert.match(footer, /Linux \(`\.deb`, `\.tar\.gz`, `amd64` \/ `arm64`/);
  assert.doesNotMatch(footer, /built for stable releases/);
  assert.match(footer, /Docker: `ghcr\.io\/amdl-web\/apple-music-downloader:2\.5\.4-rc\.1`/);
  assert.match(footer, /Prerelease install/);
});
