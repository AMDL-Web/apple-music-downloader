package updater

import (
	"strings"
	"testing"
)

func TestParseReleaseNotesStructuredBilingualBreaking(t *testing.T) {
	t.Parallel()
	raw := `<!-- amdl-release: {"schema":1,"version":"v2.8.0","level":"breaking","auto_install":false,"summary":{"en":"Config v2 schema migration.","zh-Hans":"配置 v2 结构迁移。"}} -->
# v2.8.0

[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.0...v2.8.0)

## English

AMDL 2.8.0 introduces config v2.

### Fixes

- Fixed a minor queue glitch (#701).

### Breaking Changes

- Removed legacy v1 config keys (#700).

### Upgrade & Migration

- Back up ` + "`config.yaml`" + ` before upgrading.

### New Features

- In-app release notes viewer (#702).

---

## 简体中文

AMDL 2.8.0 引入配置 v2。

### 问题修复

- 修复队列小问题（#701）。

### 破坏性改动

- 移除旧版 v1 配置项（#700）。

### 升级与迁移说明

- 升级前请先备份 ` + "`config.yaml`" + `。

### 新功能

- 桌面端内置发版日志查看器（#702）。

---
<!-- amdl-downloads-footer -->

### Packages & Install

| Platform | File |
| --- | --- |
| macOS | dmg |
`

	parsed := ParseReleaseNotes("v2.8.0", raw)
	if parsed.Version != "2.8.0" {
		t.Fatalf("Version = %q, want 2.8.0", parsed.Version)
	}
	if parsed.Level != LevelBreaking {
		t.Fatalf("Level = %q, want breaking", parsed.Level)
	}
	if parsed.AutoInstall || !parsed.RequiresManualInstall() || !parsed.HasBreaking() {
		t.Fatalf("expected manual install required: autoInstall=%v", parsed.AutoInstall)
	}
	if parsed.CompareURL != "https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.0...v2.8.0" {
		t.Fatalf("CompareURL = %q", parsed.CompareURL)
	}
	avail := parsed.AvailableLocales()
	if len(avail) != 2 || avail[0] != "en" || avail[1] != "zh-Hans" {
		t.Fatalf("AvailableLocales = %v, want [en zh-Hans]", avail)
	}

	en := parsed.ForLocale("en")
	if en == nil || !strings.Contains(en.Summary, "AMDL 2.8.0 introduces config v2.") {
		t.Fatalf("en summary = %+v", en)
	}
	if len(en.Sections) != 4 {
		t.Fatalf("en sections len = %d, want 4", len(en.Sections))
	}
	wantKinds := []ChangeKind{ChangeBreaking, ChangeMigration, ChangeFeatures, ChangeFixes}
	for i, want := range wantKinds {
		if en.Sections[i].Kind != want {
			t.Fatalf("en.Sections[%d].Kind = %q, want %q (title=%q)", i, en.Sections[i].Kind, want, en.Sections[i].Title)
		}
	}
	for _, sec := range en.Sections {
		if strings.Contains(sec.Markdown, "Packages & Install") {
			t.Fatalf("downloads footer leaked into section %q", sec.Title)
		}
	}

	// zh-Hant falls back to zh-Hans; ja falls back to en.
	zh := parsed.ForLocale("zh-Hant")
	if zh == nil || zh.Locale != "zh-Hans" || len(zh.Sections) != 4 || zh.Sections[0].Kind != ChangeBreaking {
		t.Fatalf("zh-Hant selection = %+v", zh)
	}
	ja := parsed.ForLocale("ja")
	if ja == nil || ja.Locale != "en" {
		t.Fatalf("ja fallback = %+v, want en", ja)
	}
}

func TestParseReleaseNotesLegacyUpgradeQuoteAndFooter(t *testing.T) {
	t.Parallel()
	raw := `# v2.7.0

[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.6.7...v2.7.0)

## English

AMDL 2.7.0 introduces Music Videos.

> **Upgrade notes from ` + "`v2.6.x`" + `**
>
> - Automatic SQLite backup & migration (Schema v15 → v17, #637).

### Music Video downloads

- Classic and 4K HLS MV pipeline.

---

## 简体中文

AMDL 2.7.0 正式带来音乐视频下载。

> **从 ` + "`v2.6.x`" + ` 升级说明**
>
> - SQLite 自动备份与结构迁移。

### 音乐视频下载

- 支持经典与 4K HLS。

---

### Packages & Install

Some legacy footer without marker.
`

	parsed := ParseReleaseNotes("2.7.0", raw)
	if parsed.Level != LevelImportant {
		t.Fatalf("legacy upgrade-note release Level = %q, want important", parsed.Level)
	}
	if !parsed.AutoInstall || parsed.RequiresManualInstall() {
		t.Fatalf("legacy important release should still allow auto-install")
	}
	en := parsed.ForLocale("en")
	if en == nil || len(en.Sections) != 2 {
		t.Fatalf("en = %+v, want 2 sections", en)
	}
	if en.Sections[0].Kind != ChangeMigration || !strings.Contains(en.Sections[0].Markdown, "SQLite backup") {
		t.Fatalf("expected extracted migration section first, got %+v", en.Sections[0])
	}
	if en.Sections[1].Kind != ChangeOther || en.Sections[1].Title != "Music Video downloads" {
		t.Fatalf("second section = %+v", en.Sections[1])
	}
	zh := parsed.ForLocale("zh-Hans")
	if zh == nil || len(zh.Sections) != 2 || zh.Sections[0].Kind != ChangeMigration {
		t.Fatalf("zh = %+v", zh)
	}
	for _, sec := range zh.Sections {
		if strings.Contains(sec.Markdown, "legacy footer") {
			t.Fatalf("legacy footer leaked into %+v", sec)
		}
	}
}

func TestParseReleaseNotesMultiVersionNotesSinceEscalatesBreaking(t *testing.T) {
	t.Parallel()
	// Format produced by mygo's Manifest.NotesSince when jumping 2.7.0 -> 2.8.1 over breaking 2.8.0.
	raw := `## 2.8.1

<!-- amdl-release: {"schema":1,"version":"v2.8.1","level":"standard","auto_install":true} -->
## English

Patch release with bug fixes.

### Fixes

- Fixed tray icon scaling (#710).

## 2.8.0

<!-- amdl-release: {"schema":1,"version":"v2.8.0","level":"breaking","auto_install":false} -->
## English

Major schema update.

### Breaking Changes

- Dropped legacy API v0 endpoints (#700).

### New Features

- Added structured release notes (#702).
`

	parsed := ParseReleaseNotes("2.8.1", raw)
	if parsed.Level != LevelBreaking {
		t.Fatalf("Level = %q, want breaking", parsed.Level)
	}
	if parsed.AutoInstall || !parsed.RequiresManualInstall() {
		t.Fatalf("expected multi-version jump across breaking release to require manual install")
	}
	if len(parsed.Versions) != 2 || parsed.Versions[0] != "2.8.1" || parsed.Versions[1] != "2.8.0" {
		t.Fatalf("Versions = %v, want [2.8.1 2.8.0]", parsed.Versions)
	}
	en := parsed.ForLocale("en")
	if en == nil || len(en.Sections) != 3 {
		t.Fatalf("en sections = %+v, want 3", en)
	}
	if en.Sections[0].Kind != ChangeBreaking || en.Sections[0].Version != "2.8.0" {
		t.Fatalf("first section should be 2.8.0 breaking change, got %+v", en.Sections[0])
	}
	if en.Sections[1].Kind != ChangeFeatures || en.Sections[1].Version != "2.8.0" {
		t.Fatalf("second section = %+v", en.Sections[1])
	}
	if en.Sections[2].Kind != ChangeFixes || en.Sections[2].Version != "2.8.1" {
		t.Fatalf("third section = %+v", en.Sections[2])
	}
}

func TestParseReleaseNotesSafetyEscalatesUnmarkedBreakingHeading(t *testing.T) {
	t.Parallel()
	raw := `## Breaking Changes

- ` + "`amdl serve`" + ` now requires ` + "`--token`" + ` on non-loopback addresses.

## Bug Fixes

- Fixed startup race.
`
	parsed := ParseReleaseNotes("2.9.0-rc.1", raw)
	if parsed.Level != LevelBreaking || parsed.AutoInstall || !parsed.RequiresManualInstall() {
		t.Fatalf("unmarked Breaking Changes heading must escalate to breaking + manual install: %+v", parsed)
	}
}

func TestParseReleaseNotesRawYAMLFrontmatter(t *testing.T) {
	t.Parallel()
	raw := `---
level: important
auto_install: false
summary:
  en: Important migration ahead.
---
## English

### Improvements

- Faster startup.
`
	parsed := ParseReleaseNotes("2.8.0", raw)
	if parsed.Level != LevelImportant {
		t.Fatalf("Level = %q, want important", parsed.Level)
	}
	if parsed.AutoInstall || !parsed.RequiresManualInstall() {
		t.Fatalf("auto_install: false must force RequiresManualInstall()")
	}
	en := parsed.ForLocale("en")
	if en == nil || en.Summary != "Important migration ahead." {
		t.Fatalf("fallback frontmatter summary = %+v", en)
	}
}

func TestParseReleaseNotesMatchesAllCanonicalHeadings(t *testing.T) {
	t.Parallel()
	doc := `---
level: breaking
summary:
  en: Full canonical tier check.
  zh-Hans: 全部 6 个标准分级小节校验。
---
# v9.9.9

## English

### Breaking Changes

- Breaking item.

### Upgrade & Migration

- Migration item.

### Security

- Security item.

### New Features

- Feature item.

### Improvements

- Improvement item.

### Fixes

- Fix item.

---

## 简体中文

### 破坏性改动

- 破坏性条目。

### 升级与迁移

- 升级迁移条目。

### 安全更新

- 安全条目。

### 新功能

- 新功能条目。

### 优化与改进

- 优化条目。

### 问题修复

- 修复条目。
`
	parsed := ParseReleaseNotes("v9.9.9", doc)
	want := []ChangeKind{
		ChangeBreaking,
		ChangeMigration,
		ChangeSecurity,
		ChangeFeatures,
		ChangeImprovements,
		ChangeFixes,
	}
	if parsed.Level != LevelBreaking || !parsed.RequiresManualInstall() {
		t.Fatalf("parsed level=%q manual=%v, want breaking + manual", parsed.Level, parsed.RequiresManualInstall())
	}
	for _, locKey := range []string{"en", "zh-Hans"} {
		loc := parsed.Locales[locKey]
		if loc == nil || len(loc.Sections) != len(want) {
			t.Fatalf("[%s] got %+v, want %d sections", locKey, loc, len(want))
		}
		for i, k := range want {
			if loc.Sections[i].Kind != k {
				t.Errorf("[%s] section[%d] (%q) = %q, want %q", locKey, i, loc.Sections[i].Title, loc.Sections[i].Kind, k)
			}
		}
	}
}

func TestParseReleaseNotesSocialLeadFormat(t *testing.T) {
	t.Parallel()
	// Matches the rendered GitHub Release body produced by render-release-notes.mjs:
	// no `# vX.Y.Z`, concise English lead before the nav bar and `## English`,
	// and mirrored Chinese summary under `## 简体中文`.
	raw := `<!-- amdl-release: {"schema":1,"version":"v2.7.2","level":"important","auto_install":true,"summary":{"en":"Encrypts credentials with OS keychains and speeds up playback.","zh-Hans":"新增系统钥匙串凭据加密并提升播放性能。"}} -->
Encrypts credentials with OS keychains and speeds up playback.

[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.1...v2.7.2)

## English

### Security

- OS keychain encryption (#691).

<!-- amdl-downloads-footer -->
### Packages & Install

| Target | Packages |
| --- | --- |
| macOS | dmg |

---

## 简体中文

新增系统钥匙串凭据加密并提升播放性能。

### 安全更新

- 系统钥匙串凭据加密（#691）。

### 安装包与说明

| 平台 | 安装包 |
| --- | --- |
| macOS | dmg |
`
	// Also verify manifest form (downloads footer stripped by inject-manifest-notes.mjs).
	manifestNotes := strings.Split(raw, "<!-- amdl-downloads-footer -->")[0] + "\n---\n\n" +
		strings.Split(strings.Split(raw, "\n---\n\n")[1], "\n### 安装包与说明")[0]

	parsed := ParseReleaseNotes("v2.7.2", manifestNotes)
	if parsed.Level != LevelImportant || !parsed.AutoInstall {
		t.Fatalf("level=%q autoInstall=%v, want important + true", parsed.Level, parsed.AutoInstall)
	}
	if parsed.CompareURL != "https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.1...v2.7.2" {
		t.Fatalf("CompareURL = %q", parsed.CompareURL)
	}
	en := parsed.ForLocale("en")
	if en == nil || en.Summary != "Encrypts credentials with OS keychains and speeds up playback." {
		t.Fatalf("en = %+v", en)
	}
	if len(en.Sections) != 1 || en.Sections[0].Kind != ChangeSecurity {
		t.Fatalf("en.Sections = %+v", en.Sections)
	}
	zh := parsed.ForLocale("zh-Hans")
	if zh == nil || zh.Summary != "新增系统钥匙串凭据加密并提升播放性能。" {
		t.Fatalf("zh = %+v", zh)
	}
	if len(zh.Sections) != 1 || zh.Sections[0].Kind != ChangeSecurity {
		t.Fatalf("zh.Sections = %+v", zh.Sections)
	}
}

func TestParseReleaseNotesStripsAutoChangelog(t *testing.T) {
	t.Parallel()
	raw := `<!-- amdl-release: {"schema":1,"version":"v2.8.0","level":"important","auto_install":true,"summary":{"en":"Adds Cloud Library and Recognize.","zh-Hans":"新增云端资料库与听歌识曲。"}} -->
Adds Cloud Library and Recognize.

[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.2...v2.8.0)

## English

### Upgrade & Migration

- SQLite upgrades automatically to v21.

---

## 简体中文

新增云端资料库与听歌识曲。

### 升级与迁移

- SQLite 自动升级至 v21。

<!-- amdl-auto-changelog -->
---

<details>
<summary>Auto-generated changelog / 自动生成变更记录 (v2.7.2...v2.8.0 · 2 entries)</summary>

## Breaking Changes

- **internal**: raw commit heading that must not escalate desktop level (#999)

## Fixes

- **desktop**: raw fix line (#998)

</details>
`
	parsed := ParseReleaseNotes("v2.8.0", raw)
	if parsed.Level != LevelImportant || !parsed.AutoInstall {
		t.Fatalf("level=%q autoInstall=%v, want important + true (auto-changelog must not escalate breaking)", parsed.Level, parsed.AutoInstall)
	}
	zh := parsed.ForLocale("zh-Hans")
	if zh == nil || len(zh.Sections) != 1 || zh.Sections[0].Kind != ChangeMigration {
		t.Fatalf("zh = %+v, want only 1 migration section", zh)
	}
	if strings.Contains(zh.Raw, "raw commit heading") || strings.Contains(zh.Raw, "raw fix line") {
		t.Fatalf("auto-changelog leaked into zh-Hans raw body: %q", zh.Raw)
	}
}
