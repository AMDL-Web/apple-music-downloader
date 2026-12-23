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
