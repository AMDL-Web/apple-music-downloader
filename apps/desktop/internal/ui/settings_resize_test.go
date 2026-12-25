//go:build !js

package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/drm"
)

func TestSettingsCategoryRoundTrip(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := settingsWindowApp()
	a.GoSettings("")
	tt := stillTester(a.View, 390, 844)
	defer tt.Close()
	mobileSettleFrames(tt, 4)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		mobileSettleFrames(tt, 4)
	}
	resize := func(w float32) { tt.Resize(w, 800); mobileSettleFrames(tt, 12) }
	click(locales.SettingsNavAccount())
	resize(1280)
	f := &a.set
	if b := f.secEls["account"].Bounds(); f.page != "account" || f.pin != "account" || !f.pinSet || abs32(b.Y-f.areaTop-settingsPinRoom) > 0.5 {
		t.Errorf("account not pinned: page %q pin %q, heading %v area %g", f.page, f.pin, b, f.areaTop)
	}
	click(locales.SettingsNavAppearance())
	resize(390)
	if got := a.mobileSettingsSection(); got != "appearance" || !tt.HasText(locales.SettingsThemeDark()) {
		t.Errorf("expected General on phone, got %q", got)
	}
	click(locales.NavSettings())
	resize(1048)
	resize(390)
	if got := a.mobileSettingsSection(); got != "" {
		t.Errorf("index reopened %q", got)
	}
}

func TestStatusAccountsStayInsideCard(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := settingsWindowApp()
	sv := &a.Store.Server
	sv.Wrapper = &client.WrapperStatus{Ready: true}
	for i := range 4 {
		sv.Accounts = append(sv.Accounts, client.Account{ID: fmt.Sprint(i), Name: fmt.Sprintf("Listening account number %d", i), Region: "jp"})
	}
	a.GoSettings("status")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	for _, w := range []float32{1280, 1440, 1048, 390, 1280} {
		tt.Resize(w, 800)
		if w == 390 {
			a.setMobileSettingsSection("status")
		}
		mobileSettleFrames(tt, 8)
		var card ui.Rect
		for _, el := range tt.AccessAll() {
			if el.Name == locales.SettingsNavAccount() && el.Bounds.H == statusCardHeight {
				card = el.Bounds
				break
			}
		}
		if card.W == 0 {
			t.Fatalf("%g: account card missing", w)
		}
		rows := map[float32]bool{}
		for _, acc := range sv.Accounts {
			r, ok := tt.Find(accountLabel(acc))
			if !ok || r.Y < card.Y || r.Y+r.H > card.Y+card.H || r.X+r.W > card.X+card.W {
				t.Errorf("%g: account %s outside %v: %v", w, acc.ID, card, r)
			}
			rows[r.Y] = true
		}
		if len(rows) > 1 && w >= 640 || len(rows) > 2 {
			t.Errorf("%g: account rows %v", w, rows)
		}
		if note, ok := tt.Find(accountState(sv.Wrapper, "").note); !ok || note.Y+note.H > card.Y+card.H {
			t.Errorf("%g: footer %v outside %v", w, note, card)
		}
	}
	tt.Resize(390, 844)
	a.setMobileSettingsSection("status")
	sv.Accounts = []client.Account{{ID: "1", Name: "JP", Region: "jp"}, {ID: "2", Name: "US", Region: "us"}}
	a.Sync()
	mobileSettleFrames(tt, 6)
	left, lok := tt.Find(accountLabel(sv.Accounts[0]))
	right, rok := tt.Find(accountLabel(sv.Accounts[1]))
	if !lok || !rok || left.Y != right.Y {
		t.Errorf("two short phone labels should fit side by side: %v %v", left, right)
	}
}

func TestMigrationCaptionDesktopLineBox(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := settingsWindowApp()
	a.GoSettings("migrations")
	tt := stillTester(a.View, 1440, 900)
	defer tt.Close()
	mobileSettleFrames(tt, 8)
	sub := a.toolSubText(client.UpgradeToolFaststartM4A)
	r, ok := tt.Find(sub)
	if !ok || r.H > 15 {
		t.Errorf("desktop migration caption has extra line spacing: %v", r)
	}
}

func TestMediaCDNPresetColumnsFollowSettingsWidth(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := settingsWindowApp()
	a.ensureSignals()
	snap := &a.Store.Config.MediaCDNOptimize.Snapshot
	snap.State = "completed"
	a.set.cdnOptNodesOpen, a.set.cdnOptAlternativesOpen = true, true
	snap.Nodes = []client.MediaCDNNodeResult{{IP: "192.0.2.1", SpeedMBps: 55.8}}
	snap.Alternatives = []client.MediaCDNPreset{{ID: "single", Value: "192.0.2.2", PoolMBps: 45.9}}
	for i, id := range []string{"dns", "balanced", "stable"} {
		rate := float64(122 + i)
		snap.Presets = append(snap.Presets, client.MediaCDNPreset{ID: id, PoolMBps: rate, Samples: []float64{rate}})
	}
	tt := stillTester(func() {
		a.sig.ctx = ui.Current()
		ui.Column().Style(style.Width(func() style.Length { return style.Px(a.settingsWidth()) })).Children(func() {
			off := func() bool { return false }
			a.mediaCDNOptimizerPresets(off, false)
			a.mediaCDNOptimizerNodes(off)
		})
	}, 1280, 800)
	defer tt.Close()
	for _, tc := range []struct {
		w    float32
		cols int
	}{{1280, 3}, {1048, 2}, {1440, 3}, {390, 1}, {1280, 3}} {
		tt.Resize(tc.w, 800)
		mobileSettleFrames(tt, 3)
		node, ok := tt.AccessByRole(ui.RoleButton, "192.0.2.1")
		route, hasIP := tt.Find("192.0.2.2")
		speed, hasRate := tt.Find("45.9 MiB/s")
		if !ok || !hasIP || !hasRate || (node.Bounds.H > 28) != (tc.w == 390) || (route.Y > speed.Y+10) != (tc.w == 390) {
			t.Errorf("%g: node and alternative rows failed to reflow: %v %v %v", tc.w, node.Bounds, route, speed)
		}
		first, ok := tt.Find("122.0")
		if !ok {
			t.Fatalf("missing first speed %q", tt.Texts())
		}
		for i := 1; i < 3; i++ {
			b, ok := tt.Find(fmt.Sprintf("%d.0", 122+i))
			if !ok || (b.Y == first.Y) != (i < tc.cols) || b.W < first.W-1 {
				t.Errorf("%g: want %d columns, speed %d at %v vs %v", tc.w, tc.cols, i, b, first)
			}
		}
	}
}

func TestDesktopRuleEditorGeometryAfterResize(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := settingsWindowApp()
	a.GoSettings("rules")
	a.OpenRuleSheet("")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	mobileSettleFrames(tt, 6)
	clickRule(t, tt, locales.RuleCustom())
	for _, size := range [][2]float32{{1280, 800}, {1048, 800}, {390, 844}, {1048, 800}, {1440, 900}} {
		w, h := size[0], size[1]
		tt.Resize(w, h)
		mobileSettleFrames(tt, 6)
		panel, ok := tt.AccessByRole(ui.RoleDialog, "")
		name, found := tt.AccessByRole(ui.RoleTextField, locales.RuleName())
		preview, visible := tt.Find(strings.ToUpper(locales.RulePreviewHeading()))
		if !ok || !found || name.Offscreen || !visible {
			t.Fatalf("%g: missing editor, name or preview", w)
		}
		if w == 390 {
			assertNoHorizontalOverflowAccess(t, tt, "rule-editor", w)
			continue
		}
		// Centers relative to the top of the original desktop sheet, including
		// the stacked preview used below the split layout breakpoint.
		top := panel.Bounds.Y
		wantPreview := float32(86)
		if w == 1048 {
			wantPreview = 495
		}
		if abs32(name.Bounds.Y+name.Bounds.H/2-top-84) > .1 || abs32(preview.Y+preview.H/2-top-wantPreview) > .1 {
			t.Errorf("%g: sheet %v, name %v, preview %v", w, panel.Bounds, name.Bounds, preview)
		}
		add, ok := tt.AccessByRole(ui.RoleButton, locales.RuleAddCondition())
		if !ok || abs32(add.Bounds.Y+add.Bounds.H/2-top-136.5) > .1 {
			t.Errorf("%g: condition row moved in %v: %v", w, panel.Bounds, add.Bounds)
		}
	}
}

func TestDesktopRulePickerFooterGap(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a := settingsWindowApp()
	a.GoSettings("rules")
	a.OpenRuleSheet("")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	for _, w := range []float32{1280, 1048, 1440, 390, 1280} {
		tt.Resize(w, 800)
		mobileSettleFrames(tt, 6)
		cancel, ok := tt.AccessByRole(ui.RoleButton, locales.ActionCancel())
		if !ok || cancel.Offscreen {
			t.Fatalf("%g: missing cancel", w)
		}
		if w == 390 {
			continue
		}
		picker, ok := tt.AccessByRole(ui.RoleScroll, "")
		// dialogScroll expands the scroll clip box by dialogFocusRingBleed on each side
		// without moving the inner preset cards.
		pickerContentBottom := picker.Bounds.Y + picker.Bounds.H - dialogFocusRingBleed
		if !ok || abs32(cancel.Bounds.Y-pickerContentBottom-18) > .5 {
			t.Errorf("%g: picker %v (content bottom %.1f) to footer %v, want 16 DIP gap plus 2 DIP inset", w, picker.Bounds, pickerContentBottom, cancel.Bounds)
		}
	}
}

func assertNoSettingsTextControlOverlap(t *testing.T, tt *ui.Tester, tag string, winH float32) {
	t.Helper()
	var texts, ctrls []ui.AccessInfo
	for _, info := range tt.AccessAll() {
		if info.Offscreen || info.Bounds.W <= 0 || info.Bounds.H <= 0 || info.Bounds.Y+info.Bounds.H <= 0 || info.Bounds.Y >= winH {
			continue
		}
		switch info.Role {
		case ui.RoleText, ui.RoleHeading:
			texts = append(texts, info)
		case ui.RoleButton, ui.RoleSwitch, ui.RolePopUpButton, ui.RoleComboBox, ui.RoleTextField:
			ctrls = append(ctrls, info)
		}
	}
	for _, tx := range texts {
		for _, ct := range ctrls {
			if tx.Bounds.X >= ct.Bounds.X-2 && tx.Bounds.Y >= ct.Bounds.Y-2 &&
				tx.Bounds.X+tx.Bounds.W <= ct.Bounds.X+ct.Bounds.W+2 && tx.Bounds.Y+tx.Bounds.H <= ct.Bounds.Y+ct.Bounds.H+2 {
				continue
			}
			ox := min(tx.Bounds.X+tx.Bounds.W, ct.Bounds.X+ct.Bounds.W) - max(tx.Bounds.X, ct.Bounds.X)
			oy := min(tx.Bounds.Y+tx.Bounds.H, ct.Bounds.Y+ct.Bounds.H) - max(tx.Bounds.Y, ct.Bounds.Y)
			if ox > 2 && oy > 2 {
				t.Errorf("[%s] text %q %v overlaps %v %q %v by %.1fx%.1f", tag, tx.Name, tx.Bounds, ct.Role, ct.Name, ct.Bounds, ox, oy)
			}
		}
	}
}

func TestSettingsNarrowAndTabletRowLayout(t *testing.T) {
	ui.TakeTurn(t)
	newApp := func(withDRM bool) *App {
		a := settingsWindowApp()
		a.PageMotion = false
		a.PickDRMFile = func(func(string, []byte, string)) {}
		a.Player = NewPlayback()
		a.Player.Available.Set(true)
		a.Settings.AudioPreferences.Stream.Level, a.Settings.AudioPreferences.Stream.Atmos = "hires", "ec3"
		a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "jp@example.com", Region: "jp", Enabled: true, State: client.AccountActive}}
		a.Store.Config.Values = map[string]any{
			"catalog": map[string]any{"album_track_url_mode": "song"},
			"download": map[string]any{
				"quality_priority": []any{"alac", "aac"}, "lossless_format": "flac",
				"check_integrity": true, "alac_escape_repair": "end_only", "replaygain": "album",
				"disc_folder_format": "CD{DiscNumber}", "music_video_quality": "2160p",
				"music_video_codec": "hevc", "music_video_dynamic_range": "hdr", "music_video_audio": "aac",
			},
		}
		a.Store.DRM.Loaded = true
		if withDRM {
			a.Store.DRM.Credentials = []drm.Credential{{ID: "k1", Kind: drm.KindPlayReady, Enabled: true, Name: "EXPRESSLUCK M53", SecurityLevel: "SL3000", Status: drm.StatusVerified, MaxQuality: drm.Quality2160p}}
			a.Store.DRM.Capabilities = drm.ComputeCapabilities(a.Store.DRM.Credentials)
		}
		return a
	}

	for _, loc := range locales.Supported {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			sample := "Ag"
			if locales.IsCJK(loc) {
				sample = "中文"
			}
			var refEl ui.Element
			mtt := stillTester(func() { refEl = ui.Text(sample).Style(style.FontSize(12), style.LineHeight(1.4)) }, 400, 80)
			mtt.SetLocale(loc)
			mtt.Frame()
			refH := refEl.LayoutBounds().H
			mtt.SetLocale("")
			mtt.Close()

			// 1. Phone (320, 360, 639): MV stacked rows, non-zero help, rich select & popup item height parity, DRM legibility.
			for _, w := range []float32{320, 360, 639} {
				a := newApp(false)
				a.GoSettings("music_video")
				tt := stillTester(a.View, w, 1200)
				tt.SetLocale(loc)
				mobileSettleFrames(tt, 5)
				tag := fmt.Sprintf("%s/mv-%.0f", loc, w)
				for _, help := range []string{locales.FieldMVQualityHelpNoKey(), locales.FieldMVCodecHelpHEVC(), locales.FieldMVRangeHelpHDR(), locales.FieldMVAudioHelpAAC()} {
					if r, ok := tt.Find(help); !ok || r.W < 100 || r.H <= 0 {
						t.Errorf("[%s] MV help collapsed: %q bounds=%v ok=%v", tag, help, r, ok)
					}
				}
				assertNoSettingsTextControlOverlap(t, tt, tag, 1200-a.pageBottomInset())
				qBtn, okQ := tt.AccessByRole(ui.RolePopUpButton, locales.FieldMVQualityLabel())
				cBtn, okC := tt.AccessByRole(ui.RolePopUpButton, locales.FieldMVCodecLabel())
				if !okQ || !okC || abs32(qBtn.Bounds.W-cBtn.Bounds.W) > 1 || abs32(qBtn.Bounds.H-40) > 1 || abs32(cBtn.Bounds.H-40) > 1 {
					t.Errorf("[%s] rich select %v != sibling %v (want full width, h=40)", tag, qBtn.Bounds, cBtn.Bounds)
				}
				if imp, ok := tt.AccessByRole(ui.RoleButton, locales.DrmPoolImport()); !ok || imp.Offscreen || imp.Bounds.W > 240 {
					t.Errorf("[%s] empty DRM import button bad bounds: %+v ok=%v", tag, imp, ok)
				}
				tt.ClickAt(qBtn.Bounds.Center())
				mobileSettleFrames(tt, 3)
				var richH, plainH float32
				for _, info := range tt.AccessAll() {
					if !info.Offscreen && (info.Role == ui.RoleOption || info.Role == ui.RoleListItem || info.Role == ui.RoleMenuItem) {
						if info.Disabled {
							richH = info.Bounds.H
						} else if plainH == 0 {
							plainH = info.Bounds.H
						}
					}
				}
				if abs32(richH-42) > 1 || abs32(plainH-42) > 1 {
					t.Errorf("[%s] phone popup item heights rich=%.1f plain=%.1f, want 42", tag, richH, plainH)
				}
				tt.SetLocale("")
				tt.Close()

				if w == 360 {
					ad := newApp(true)
					ad.GoSettings("music_video")
					td := stillTester(ad.View, w, 1200)
					td.SetLocale(loc)
					mobileSettleFrames(td, 5)
					assertNoSettingsTextControlOverlap(t, td, tag+"/drm", 1200-ad.pageBottomInset())
					if nr, ok := td.AccessByRole(ui.RoleText, "EXPRESSLUCK M53"); !ok || nr.Bounds.W < 40 {
						t.Errorf("[%s/drm] credential name crushed: %v ok=%v", tag, nr.Bounds, ok)
					}
					for _, bn := range []string{locales.DrmPoolImport(), locales.DrmPoolVerifyAll()} {
						if b, ok := td.AccessByRole(ui.RoleButton, bn); !ok || b.Offscreen || b.Bounds.X+b.Bounds.W > w+1 {
							t.Errorf("[%s/drm] button %q unreachable: %+v ok=%v", tag, bn, b, ok)
						}
					}
					// The page can scroll behind the floating tabs. At the end of
					// the scroll, even the last row must clear the navigation.
					scroll := ad.scrollState("settings-mobile-detail-music_video")
					scroll.ScrollTo(0, scroll.MaxY())
					mobileSettleFrames(td, 6)
					assertNoSettingsTextControlOverlap(t, td, tag+"/end", 1200)
					td.SetLocale("")
					td.Close()
				}
			}

			// 2. Tablet 640 & zoomed min desktop 820@1.25x: zero label/control overlap.
			for _, vp := range []struct {
				name       string
				w, h, zoom float32
			}{{"640", 640, 1200, 1}, {"738", 738, 900, 1}, {"820z125", 820, 720, 1.25}} {
				a := newApp(false)
				a.GoSettings("jobs")
				tt := stillTester(a.View, vp.w, vp.h)
				tt.SetLocale(loc)
				if vp.zoom != 1 {
					tt.SetZoom(vp.zoom)
				}
				for _, sec := range []string{"jobs", "files", "music_video"} {
					a.GoSettings(sec)
					mobileSettleFrames(tt, 5)
					assertNoSettingsTextControlOverlap(t, tt, fmt.Sprintf("%s/%s/%s", loc, vp.name, sec), vp.h)
				}
				tt.SetLocale("")
				tt.Close()
			}

			// 3. Compact 1048 vs Standard 1280: zero silent ellipsis at 1048; stable 796 DIP single-line layout at 1280.
			for _, w := range []float32{1048, 1280} {
				a := newApp(false)
				a.GoSettings("quality")
				tt := stillTester(a.View, w, 12000)
				tt.SetLocale(loc)
				mobileSettleFrames(tt, 6)
				if w == 1280 && abs32(a.settingsWidth()-796) > 0.5 {
					t.Errorf("[%s/1280] settingsWidth = %.1f, want stable 796", loc, a.settingsWidth())
				}
				for _, help := range []string{locales.FieldMVCodecHelpHEVC(), locales.FieldReplayGainHelpAlbum(), locales.PlayerSpatialOutputHelp(), locales.SettingsPortableConfigHelp()} {
					r, ok := tt.Find(help)
					if !ok {
						t.Errorf("[%s/%.0f] missing help %q", loc, w, help)
						continue
					}
					nat := ui.ShapeText(help, style.FontSize(12), 0).Width
					if w == 1280 && (r.H > refH*1.45 || nat > r.W+1.5) {
						t.Errorf("[%s/1280] desktop help should stay single-line untruncated: w=%.1f nat=%.1f h=%.1f %q", loc, r.W, nat, r.H, help)
					} else if w == 1048 && nat > r.W+1.5 && r.H <= refH*1.45 {
						t.Errorf("[%s/1048] compact help silently truncated: w=%.1f nat=%.1f h=%.1f %q", loc, r.W, nat, r.H, help)
					}
				}
				tt.SetLocale("")
				tt.Close()
			}
		})
	}
}
