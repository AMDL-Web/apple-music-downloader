//go:build !js && !race

package ui

import (
	"reflect"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/updater"
	"amdl/internal/client"
)

func init() {
	gpuDiffRegisterExtraSuite(runGPUDiffUpdatesSuites)
}

// runGPUDiffUpdatesSuites covers the in-app structured Release Notes dialog and
// breaking-update Settings/Sidebar presentation.
func runGPUDiffUpdatesSuites(sess *gpuDiffSession, theme string) {
	scale := sess.scale

	if sess.wantSuite("desktop", []string{"core", "settings", "updates"}, "update-notes-breaking-dialog-1280") {
		a, _ := newTestApp(remoteSettings())
		a.Theme = theme
		a.Settings.AutoDownloadUpdates = true
		a.Store.Conn.Phase = client.Live
		a.Store.Server.Read = gpuDiffFixedNow
		u := updater.New(func(fn func()) { fn() }, updater.Deps{
			Enabled:        func() bool { return true },
			CurrentVersion: func() string { return "2.7.0" },
		})
		sess.t.Cleanup(u.Close)
		u.ApplyPreferences(updater.Preferences{AutoCheck: true, AutoDownload: true})
		u.State = updater.PhaseAvailable
		u.Available = &updater.Release{
			Version: "3.0.0",
			Date:    time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
			Notes: `<!-- amdl-release: {"schema":1,"version":"v3.0.0","level":"breaking","auto_install":false} -->
## English

AMDL 3.0.0 upgrades the configuration schema and introduces in-app structured release notes.

### Breaking Changes

- Removed legacy ` + "`config.v1`" + ` keys and deprecated REST v0 endpoints (#700).
- Non-loopback ` + "`amdl serve`" + ` instances now require an explicit API token (#701).

### Upgrade & Migration

- Automatic backup writes ` + "`amdl.db.v17.bak`" + ` before migrating to Schema v18 (#702).

### New Features

- Structured in-app release notes viewer with severity tiers and bilingual toggle (#703).

### Fixes

- Resolved rare tray icon scaling mismatch on mixed-DPI displays (#704).

---

## 简体中文

AMDL 3.0.0 升级了配置结构并引入桌面端内置结构化发版日志。

### 破坏性改动

- 移除旧版 ` + "`config.v1`" + ` 配置项与已废弃的 REST v0 接口（#700）。
- 非本机回环地址监听 ` + "`amdl serve`" + ` 现在必须显式配置 API Token（#701）。

### 升级与迁移说明

- 首次启动会自动备份 ` + "`amdl.db.v17.bak`" + ` 再升级至 Schema v18（#702）。

### 新功能

- 桌面端内置结构化发版日志查看器，支持变更分级高亮与中英切换（#703）。

### 问题修复

- 修复混合 DPI 显示器下托盘图标偶发缩放异常（#704）。
`,
			ReleaseURL: "https://github.com/AMDL-Web/apple-music-downloader/releases/tag/v3.0.0",
		}
		u.AutoInstallBlocked = true
		gpuUpdateInstaller(u.Available)
		a.Updater = u
		a.GoSettings("updates")
		a.OpenUpdateNotes()

		tt := ui.NewTester(a.View, 1280, 800)
		gpuDiffConfigureTester(tt, theme, scale, true)
		gpuDiffSettle(tt, 6)
		sess.capture(tt, gpuDiffCaptureOpts{
			ID:          "update-notes-breaking-dialog-1280",
			Group:       "desktop",
			Kind:        "screen",
			Tags:        []string{"core", "settings", "updates"},
			Description: "Desktop 1280x800 in-app structured Release Notes dialog (breaking update, auto-install paused)",
			Width:       1280,
			Height:      800,
			Theme:       theme,
		})
		tt.Close()
	}

	if sess.wantSuite("desktop", []string{"core", "settings", "updates"}, "settings-updates-channels-1280") {
		a, _ := newTestApp(remoteSettings())
		a.Theme = theme
		// The same probe runs against the pre-channel revision. Only that
		// revision lacks these fields and renders the old prerelease switch.
		setChannel := func(dst any, field string) {
			if v := reflect.ValueOf(dst).Elem().FieldByName(field); v.IsValid() {
				v.SetString("main")
			}
		}
		setChannel(&a.Settings, "UpdateChannel")
		a.Store.Conn.Phase = client.Live
		a.Store.Server.Read = gpuDiffFixedNow
		u := updater.New(func(fn func()) { fn() }, updater.Deps{
			Enabled:        func() bool { return true },
			CurrentVersion: func() string { return "2.8.2-main.763.g4da745a4" },
		})
		sess.t.Cleanup(u.Close)
		prefs := updater.Preferences{AutoCheck: true}
		setChannel(&prefs, "Channel")
		u.ApplyPreferences(prefs)
		u.State = updater.PhaseAvailable
		u.Available = &updater.Release{
			Version: "2.8.2-rc.1.main.766.g560fe9bf",
			Date:    time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC),
		}
		gpuUpdateInstaller(u.Available)
		a.Updater = u
		a.GoSettings("updates")

		tt := ui.NewTester(a.View, 1280, 800)
		gpuDiffConfigureTester(tt, theme, scale, true)
		gpuDiffSettle(tt, 6)
		sess.capture(tt, gpuDiffCaptureOpts{
			ID:          "settings-updates-channels-1280",
			Group:       "desktop",
			Kind:        "screen",
			Tags:        []string{"core", "settings", "updates"},
			Description: "Desktop 1280x800 Settings -> Updates with Stable/RC/Main channel selector and Main build status",
			Width:       1280,
			Height:      800,
			Theme:       theme,
		})
		tt.Close()
	}
}

// The same probe runs against the older, immediate-install API.
func gpuUpdateInstaller(r *updater.Release) {
	for _, name := range []string{"Prepare", "Install"} {
		if f := reflect.ValueOf(r).Elem().FieldByName(name); f.IsValid() {
			f.Set(reflect.MakeFunc(f.Type(), func([]reflect.Value) []reflect.Value { panic("visual probe cannot install") }))
			return
		}
	}
}
