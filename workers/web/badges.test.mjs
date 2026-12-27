import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  DYNAMIC_BADGE_NAMES,
  formatDownloads,
  normalizeCiStatus,
  parseGoVersion,
  renderBadge,
  renderDynamicBadge,
  renderStaticBadges,
} from "./badges.mjs";

const repoRoot = new URL("../../", import.meta.url);

test("formatDownloads matches Shields.io metric() formatting across k and M boundaries", () => {
  assert.equal(formatDownloads(0), "0");
  assert.equal(formatDownloads(999), "999");
  assert.equal(formatDownloads(1000), "1k");
  assert.equal(formatDownloads(1500), "1.5k");
  assert.equal(formatDownloads(9940), "9.9k");
  assert.equal(formatDownloads(13400), "13k");
  assert.equal(formatDownloads(13540), "14k");
  assert.equal(formatDownloads(125400), "125k");
  assert.equal(formatDownloads(1_250_000), "1.3M");
  assert.equal(formatDownloads(2_000_000), "2M");
  assert.throws(() => formatDownloads(-1));
  assert.throws(() => formatDownloads(Number.NaN));
});

test("parseGoVersion reads the go directive from go.mod", () => {
  assert.equal(parseGoVersion("module amdl\n\n// comment\ngo 1.27.5\n"), "1.27.5");
  assert.equal(parseGoVersion("module x\ngo 1.26\n"), "1.26");
  assert.throws(() => parseGoVersion("module amdl\n"));
  const liveGoMod = readFileSync(new URL("go.mod", repoRoot), "utf8");
  assert.match(parseGoVersion(liveGoMod), /^\d+\.\d+(?:\.\d+)?$/);
});

test("normalizeCiStatus maps GitHub workflow conclusions and rejects unknown tokens", () => {
  assert.equal(normalizeCiStatus("success"), "passing");
  assert.equal(normalizeCiStatus("passing"), "passing");
  assert.equal(normalizeCiStatus("failure"), "failing");
  assert.equal(normalizeCiStatus("timed_out"), "failing");
  assert.equal(normalizeCiStatus("cancelled"), "unknown");
  assert.equal(normalizeCiStatus(""), "unknown");
  assert.throws(() => normalizeCiStatus("bogus"));
});

test("renderDynamicBadge matches Shields.io flat geometry, colors, and escaping", () => {
  const rel = renderDynamicBadge("release", "v2.8.1");
  assert.match(rel, /^<svg xmlns="http:\/\/www\.w3\.org\/2000\/svg"/);
  assert.ok(rel.includes('fill="#d63863"'));
  assert.ok(rel.includes('rx="3"'));
  assert.ok(rel.includes(">Release</text>"));
  assert.ok(rel.includes(">v2.8.1</text>"));

  // Exact Shields.io Downloads: 13k geometry (width=102, left=71, right=31, x=365 / 855).
  const dl13k = renderDynamicBadge("downloads", 13400);
  assert.ok(dl13k.includes('width="102" height="20"'));
  assert.ok(dl13k.includes('<rect width="71" height="20" fill="#24292f"/><rect x="71" width="31" height="20" fill="#b46a05"/>'));
  assert.ok(dl13k.includes('x="365" y="140" textLength="610">Downloads</text>'));
  assert.ok(dl13k.includes('x="855" y="140" textLength="210">13k</text>'));

  const go = renderDynamicBadge("go", "1.27.5");
  assert.ok(go.includes('fill="#087cb8"'));
  assert.ok(go.includes(">1.27.5</text>"));

  const ciPass = renderDynamicBadge("ci", "success");
  assert.ok(ciPass.includes('fill="#4b0"'));
  assert.ok(ciPass.includes(">passing</text>"));

  const ciFail = renderDynamicBadge("ci", "failure");
  assert.ok(ciFail.includes('fill="#dd4343"'));
  assert.ok(ciFail.includes(">failing</text>"));

  const escaped = renderBadge({ label: "A & B", value: "<1>", color: "#123456" });
  assert.ok(escaped.includes("A &amp; B"));
  assert.ok(escaped.includes("&lt;1&gt;"));

  assert.throws(() => renderDynamicBadge("release", "v2.8.1-rc.1"));
  assert.throws(() => renderDynamicBadge("go", "latest"));
  assert.throws(() => renderDynamicBadge("other", "x"));
});

test("committed static badges match Shields.io 1:1 and both READMEs use self-hosted badges", () => {
  const staticBadges = renderStaticBadges();
  assert.ok(staticBadges.get("ui-mygo").svg.includes('width="64" height="20"'));
  assert.ok(staticBadges.get("license").svg.includes('width="112" height="20"'));
  for (const { file, svg } of staticBadges.values()) {
    const onDisk = readFileSync(new URL(file, repoRoot), "utf8");
    assert.equal(onDisk, svg, `${file} is out of sync with workers/web/badges.mjs`);
  }

  for (const readmeFile of ["README.md", "README.zh-CN.md"]) {
    const text = readFileSync(new URL(readmeFile, repoRoot), "utf8");
    const imgHosts = Array.from(text.matchAll(/<img\b[^>]*\bsrc="([^"]+)"/g), ([, src]) => {
      try {
        return new URL(src).hostname.toLowerCase();
      } catch {
        return "";
      }
    }).filter(Boolean);
    assert.equal(
      imgHosts.some(host => host === "shields.io" || host.endsWith(".shields.io")),
      false,
      `${readmeFile} should not depend on shields.io`,
    );
    const dynamicMatches = Array.from(text.matchAll(/https:\/\/amdl\.dev\/badge\/([a-z0-9-]+)\.svg/g), m => m[1]);
    assert.deepEqual(new Set(dynamicMatches), new Set(DYNAMIC_BADGE_NAMES), readmeFile);
    for (const { file } of staticBadges.values()) {
      assert.ok(text.includes(`./${file}`), `${readmeFile} missing ./${file}`);
    }
  }
});
