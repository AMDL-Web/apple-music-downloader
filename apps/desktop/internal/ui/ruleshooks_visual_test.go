package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func paintedBorderlessCapsule(t *testing.T, tt *ui.Tester, role ui.AccessRole, label string) (ui.Rect, style.Color) {
	t.Helper()
	r := visibleTarget(t, tt, role, label)
	face := checkPaintedCapsule(t, tt, label, r)
	if face.border != [4]float32{} {
		t.Errorf("%q: unexpected outline %v", label, face.border)
	}
	return r, face.color
}

func smallCapsLabel(s string) string {
	if uitheme.IsCJK() {
		return s
	}
	return strings.ToUpper(s)
}

func assertHoveredCircleIcon(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	r := visibleTarget(t, tt, ui.RoleButton, label)
	if abs32(r.W-r.H) > .6 {
		t.Errorf("%q icon button should be square-bounded for circular hover, got %v", label, r)
	}
	tt.MoveTo(r.Center())
	tt.Frame()
	paintedBorderlessCapsule(t, tt, ui.RoleButton, label)
}

func TestRulesAndHooksPickersShareLightweightVisualLanguage(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// 1. Inline empty Hooks preset picker: borderless capsule options, compact Custom item.
	ha, htt, _ := hooksApp(t)
	defer htt.Close()
	ha.Store.Server.Hooks = &client.Hooks{Enabled: true}
	ha.Sync()
	htt.SetScale(2)
	htt.Frame()

	ntfyInline, _ := paintedBorderlessCapsule(t, htt, ui.RoleButton, "ntfy")
	plexInline, _ := paintedBorderlessCapsule(t, htt, ui.RoleButton, "Plex")
	// Both surfaces should place six notification services in two rows
	// of three and four media services in two rows of two.
	checkSecondRow := func(first ui.Rect, label string) {
		t.Helper()
		second := visibleTarget(t, htt, ui.RoleButton, label)
		if second.Y < first.Y+first.H || abs32(first.X-second.X) > .5 || abs32(first.W-second.W) > .5 {
			t.Errorf("%q should start an aligned second row, first=%v second=%v", label, first, second)
		}
	}
	checkSecondRow(ntfyInline, "Discord")
	checkSecondRow(plexInline, "Emby")
	customInline, _ := paintedBorderlessCapsule(t, htt, ui.RoleButton, locales.HookCustom())
	notifyHeading, ok := htt.Find(smallCapsLabel(locales.HookGroupNotify()))
	if !ok {
		t.Fatalf("missing hook group label %q", locales.HookGroupNotify())
	}
	hookLabelGap := ntfyInline.Y - (notifyHeading.Y + notifyHeading.H)
	if customInline.W > 220 {
		t.Errorf("standalone Custom hook preset in Settings card stretched too wide: %.1f DIP", customInline.W)
	}
	if abs32(ntfyInline.H-plexInline.H) > .5 || abs32(ntfyInline.H-customInline.H) > .5 {
		t.Errorf("hook preset heights differ: ntfy=%.1f plex=%.1f custom=%.1f", ntfyInline.H, plexInline.H, customInline.H)
	}

	// 2. Hooks picker dialog: borderless capsules and non-stretched Custom option.
	ha.OpenHookSheet("")
	htt.Frame()
	dlg, ok := htt.AccessByRole(ui.RoleDialog, locales.HookAddHook())
	if !ok {
		t.Fatal("missing Add hook dialog")
	}
	ntfyModal, _ := paintedBorderlessCapsule(t, htt, ui.RoleButton, "ntfy")
	checkSecondRow(ntfyModal, "Discord")
	checkSecondRow(visibleTarget(t, htt, ui.RoleButton, "Plex"), "Emby")
	customModal, _ := paintedBorderlessCapsule(t, htt, ui.RoleButton, locales.HookCustom())
	if customModal.W >= dlg.Bounds.W*0.5 {
		t.Errorf("Custom hook preset in modal stretched to %.1f DIP (dialog width %.1f DIP)", customModal.W, dlg.Bounds.W)
	}

	// 3. Rules picker dialog: shares exact preset height, borderless capsule style,
	//    consistent group label gap, and aligned two-column desktop grid.
	ra, rtt, _ := rulesApp(t)
	defer rtt.Close()
	rtt.SetScale(2)
	ra.OpenRuleSheet("")
	rtt.Frame()

	rulePresetsHeading, ok := rtt.Find(smallCapsLabel(locales.RulePresets()))
	if !ok {
		t.Fatalf("missing rule presets heading %q", locales.RulePresets())
	}
	p0, _ := paintedBorderlessCapsule(t, rtt, ui.RoleButton, locales.RulePresetStripAlbumSuffix())
	p1, _ := paintedBorderlessCapsule(t, rtt, ui.RoleButton, locales.FieldArtistSepLabel())
	p2, _ := paintedBorderlessCapsule(t, rtt, ui.RoleButton, locales.RulePresetYearOnly())
	p3, _ := paintedBorderlessCapsule(t, rtt, ui.RoleButton, locales.RulePresetHideFeatured())

	if abs32(p0.H-ntfyModal.H) > .5 {
		t.Errorf("rule preset height %.1f differs from hook preset height %.1f", p0.H, ntfyModal.H)
	}
	ruleLabelGap := p0.Y - (rulePresetsHeading.Y + rulePresetsHeading.H)
	if abs32(ruleLabelGap-hookLabelGap) > 1.5 {
		t.Errorf("group label-to-options gap mismatch: rules=%.1f hooks=%.1f", ruleLabelGap, hookLabelGap)
	}
	if abs32(p0.X-p2.X) > .5 || abs32(p1.X-p3.X) > .5 || abs32(p0.Y-p1.Y) > .5 || abs32(p2.Y-p3.Y) > .5 {
		t.Errorf("rule preset 2x2 grid misaligned: p0=%v p1=%v p2=%v p3=%v", p0, p1, p2, p3)
	}
}

func TestHookSheetDescriptionOrderChipsAndCircularBack(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, tc := range []struct {
		name string
		dark bool
	}{
		{"dark", true},
		{"light", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, tt, _ := hooksApp(t)
			defer tt.Close()
			a.Settings.Theme = "system"
			tt.SetDark(tc.dark)
			a.Sync()
			tt.SetScale(2)
			a.OpenHookSheet("plex")
			tt.Frame()

			// Title -> Description -> Control order on Runs when.
			titleR, ok := tt.Find(locales.HookRunsWhen())
			if !ok {
				t.Fatalf("missing %q", locales.HookRunsWhen())
			}
			hintR, ok := tt.Find(locales.HookQueuedExclusiveHint())
			if !ok {
				t.Fatalf("missing %q", locales.HookQueuedExclusiveHint())
			}
			finishedBefore, colOn := paintedBorderlessCapsule(t, tt, ui.RoleToggleButton, locales.HookEventFinished())
			failedBefore, colOff := paintedBorderlessCapsule(t, tt, ui.RoleToggleButton, locales.HookEventFailed())

			if !(titleR.Y+titleR.H <= hintR.Y+1 && hintR.Y+hintR.H <= finishedBefore.Y+1) {
				t.Errorf("Runs when order must be Title -> Description -> Control: title=%v hint=%v chip=%v", titleR, hintR, finishedBefore)
			}
			if colOn == colOff {
				t.Errorf("selected and unselected ChoiceChip share identical fill %v in %s mode", colOn, tc.name)
			}

			// Toggling a ChoiceChip preserves geometry with zero horizontal shift.
			tt.ClickAt(failedBefore.Center())
			tt.Frame()
			finishedAfter, _ := paintedBorderlessCapsule(t, tt, ui.RoleToggleButton, locales.HookEventFinished())
			failedAfter, colAfter := paintedBorderlessCapsule(t, tt, ui.RoleToggleButton, locales.HookEventFailed())
			if finishedAfter != finishedBefore || failedAfter != failedBefore {
				t.Errorf("ChoiceChip toggle shifted geometry: finished %v->%v failed %v->%v", finishedBefore, finishedAfter, failedBefore, failedAfter)
			}
			if colAfter != colOn {
				t.Errorf("toggled ChoiceChip fill = %v, want selected fill %v", colAfter, colOn)
			}

			// Form input stays compact rounded (not full capsule).
			nameInput := visibleTarget(t, tt, ui.RoleTextField, locales.HookName())
			scene := tt.Scene()
			for _, op := range scene.Ops {
				if op.Border[0] == 0 || op.Radii[0] == 0 {
					continue
				}
				b := ui.Rect(op.Transform.Bounds(op.Rect))
				if b.Contains(ui.Point{X: nameInput.Center().X * scene.Scale, Y: nameInput.Center().Y * scene.Scale}) && b.H <= 42*scene.Scale {
					if op.Radii[0] >= b.H/2 {
						t.Errorf("hook name input should stay compact rounded, got capsule radii %v on %v", op.Radii, b)
					}
					break
				}
			}

			// Back button renders a circular hover face, not a square box.
			assertHoveredCircleIcon(t, tt, locales.ActionBack())

			// Editing an existing webhook keeps its target summary row borderless.
			a.CloseHookSheet()
			tt.Frame()
			entry, ok := hookNamed(a, "jellyfin")
			if !ok {
				t.Fatal("missing jellyfin hook")
			}
			a.openHookSheet(&entry, "")
			tt.Frame()
			replaceBtn := visibleTarget(t, tt, ui.RoleButton, locales.ActionReplaceEllipsis())
			editScene := tt.Scene()
			for _, op := range editScene.Ops {
				if op.Border[0] == 0 && op.Border[1] == 0 && op.Border[2] == 0 && op.Border[3] == 0 {
					continue
				}
				b := ui.Rect(op.Transform.Bounds(op.Rect))
				if b.Contains(ui.Point{X: replaceBtn.Center().X * editScene.Scale, Y: replaceBtn.Center().Y * editScene.Scale}) && b.H <= 64*editScene.Scale {
					t.Errorf("editing webhook target InsetRow painted unexpected border %v on %v", op.Border, b)
				}
			}
		})
	}
}

func TestRulePickerBackPreservesInputModality(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, tt, _ := rulesApp(t)
	defer tt.Close()
	clickRule(t, tt, locales.RuleAddRule())
	for _, keyboard := range []bool{false, true} {
		clickRule(t, tt, locales.RulePresetYearOnly())
		if keyboard {
			if err := tt.Focus(locales.ActionBack()); err != nil {
				t.Fatal(err)
			}
			tt.Key(0, ui.KeyEnter)
			tt.Advance(300 * time.Millisecond)
		} else {
			clickRule(t, tt, locales.ActionBack())
		}
		target := locales.RuleCustom()
		if !tt.Focused(target) {
			t.Fatalf("keyboard=%t: missing focus on picker after Back", keyboard)
		}
		r := visibleTarget(t, tt, ui.RoleButton, target)
		sc := tt.Scene()
		ring := false
		for _, op := range sc.Ops {
			b := op.Transform.Bounds(op.Rect)
			if op.Border[0] > 0 && op.Color.A == 0 && b.W > r.W*sc.Scale && b.W < (r.W+10)*sc.Scale &&
				b.Contains(r.Center().X*sc.Scale, r.Center().Y*sc.Scale) {
				ring = true
			}
		}
		if ring != keyboard {
			t.Errorf("keyboard=%t: focus ring after Back=%t", keyboard, ring)
		}
	}
}

func TestRuleEditorAndListCircularIconActions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, run := rulesApp(t)
	defer tt.Close()
	tt.SetScale(2)

	// Open a preset -> verify circular back and step remove icon actions.
	clickRule(t, tt, locales.RuleAddRule(), locales.RulePresetStripAlbumSuffix())
	assertHoveredCircleIcon(t, tt, locales.ActionBack())
	assertHoveredCircleIcon(t, tt, locales.ActionRemove()+" · "+locales.RuleProcTextReplace())

	// Add two rules so row reorder buttons mount and verify circular hover faces.
	if err := tt.Click(locales.ActionAdd()); err != nil {
		t.Fatal(err)
	}
	run(func() bool { _, ok := ruleByIDInStore(a, "strip-album-suffix"); return ok })
	tt.Frame()
	clickRule(t, tt, locales.RuleAddRule(), locales.RulePresetYearOnly())
	if err := tt.Click(locales.ActionAdd()); err != nil {
		t.Fatal(err)
	}
	run(func() bool { _, ok := ruleByIDInStore(a, "format-date-tag"); return ok })
	tt.Frame()
	tt.Advance(300 * time.Millisecond)

	assertHoveredCircleIcon(t, tt, locales.RuleMoveUp(locales.RulePresetYearOnly()))
	assertHoveredCircleIcon(t, tt, locales.RuleMoveDown(locales.RulePresetStripAlbumSuffix()))
}

func TestRulesAndHooksPickersFourLocalesAndNarrowLayouts(t *testing.T) {
	ui.TakeTurn(t)

	for _, loc := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		t.Run(loc, func(t *testing.T) {
			// Desktop 1280x800: verify Rules picker 2-column options and Hook sheet hint stay cleanly bounded.
			ra, rRun := demoApp(t)
			ra.GoSettings("rules")
			rtt := stillTester(ra.View, 1280, 800)
			t.Cleanup(func() {
				rtt.SetLocale("")
				rtt.Close()
			})
			rtt.SetLocale(loc)
			rRun(func() bool { return ra.Store.Server.Rules != nil && len(ra.Store.Server.RuleCatalog) > 0 })
			for range 4 {
				rtt.Frame()
			}
			ra.OpenRuleSheet("")
			rtt.Frame()
			dlg, ok := rtt.AccessByRole(ui.RoleDialog, locales.RuleAddRule())
			if !ok {
				t.Fatalf("%s: missing rule picker dialog", loc)
			}
			for _, label := range []string{
				locales.RulePresetStripAlbumSuffix(),
				locales.FieldArtistSepLabel(),
				locales.RulePresetYearOnly(),
				locales.RulePresetHideFeatured(),
			} {
				r := visibleTarget(t, rtt, ui.RoleButton, label)
				if r.X < dlg.Bounds.X || r.X+r.W > dlg.Bounds.X+dlg.Bounds.W+0.5 {
					t.Errorf("%s desktop: preset %q overflows dialog %v: %v", loc, label, dlg.Bounds, r)
				}
			}

			// Phone 390x844: rule presets stack in 1 column cleanly inside dialog,
			// and hook picker + hook sheet fit inside viewport without horizontal overflow.
			rtt.Resize(390, 844)
			rtt.Frame()
			dlgPhone, ok := rtt.AccessByRole(ui.RoleDialog, locales.RuleAddRule())
			if !ok {
				t.Fatalf("%s phone: missing rule picker dialog", loc)
			}
			p0 := visibleTarget(t, rtt, ui.RoleButton, locales.RulePresetStripAlbumSuffix())
			p1 := visibleTarget(t, rtt, ui.RoleButton, locales.FieldArtistSepLabel())
			if abs32(p0.X-p1.X) > 1 || p1.Y <= p0.Y+p0.H-1 {
				t.Errorf("%s phone: expected single-column stack, got p0=%v p1=%v", loc, p0, p1)
			}
			if p0.X+p0.W > dlgPhone.Bounds.X+dlgPhone.Bounds.W+0.5 {
				t.Errorf("%s phone: rule preset overflows dialog %v: %v", loc, dlgPhone.Bounds, p0)
			}

			ha, hRun := demoApp(t)
			ha.GoSettings("hooks")
			htt := stillTester(ha.View, 390, 844)
			t.Cleanup(func() {
				htt.SetLocale("")
				htt.Close()
			})
			htt.SetLocale(loc)
			hRun(func() bool { return ha.Store.Server.Hooks != nil && len(ha.Store.Server.HookPresets) > 0 })
			for range 4 {
				htt.Frame()
			}
			ha.OpenHookSheet("")
			htt.Frame()
			hdlg, ok := htt.AccessByRole(ui.RoleDialog, locales.HookAddHook())
			if !ok {
				t.Fatalf("%s phone: missing hook picker dialog", loc)
			}
			customR := visibleTarget(t, htt, ui.RoleButton, locales.HookCustom())
			if customR.X+customR.W > hdlg.Bounds.X+hdlg.Bounds.W+0.5 {
				t.Errorf("%s phone: Custom preset overflows dialog %v: %v", loc, hdlg.Bounds, customR)
			}
			if err := htt.Click("Plex"); err != nil {
				t.Fatalf("%s phone: click Plex preset: %v", loc, err)
			}
			htt.Frame()
			titleR, ok1 := htt.Find(locales.HookRunsWhen())
			hintR, ok2 := htt.Find(locales.HookQueuedExclusiveHint())
			chipR := visibleTarget(t, htt, ui.RoleToggleButton, locales.HookEventFinished())
			if !ok1 || !ok2 {
				t.Fatalf("%s phone: missing Runs when title (%v) or hint (%v)", loc, ok1, ok2)
			}
			if !(titleR.Y+titleR.H <= hintR.Y+1 && hintR.Y+hintR.H <= chipR.Y+1) {
				t.Errorf("%s phone: expected Title -> Description -> Control, got title=%v hint=%v chip=%v", loc, titleR, hintR, chipR)
			}
			// On a standard desktop both final controls must clear the fixed
			// footer, even when a localized set of choices wraps.
			htt.Resize(1280, 800)
			htt.Frame()
			debounce := visibleTarget(t, htt, ui.RoleTextField, locales.HookDebounceSeconds())
			skip := visibleTarget(t, htt, ui.RoleSwitch, locales.HookSkipEmpty())
			skipLabel, skipOK := htt.Find(locales.HookSkipEmpty())
			debounceLabel, delayOK := htt.Find(locales.HookDebounceSeconds())
			// The text node can grow into empty layout space. Measure its ink.
			skipW := ui.ShapeText(locales.HookSkipEmpty(), style.Of(style.FontSize(13), style.FontWeight(500)), 0).Width
			if !skipOK || !delayOK || skip.X-(skipLabel.X+skipW) >= debounceLabel.X-(skip.X+skip.W) {
				t.Errorf("%s: skip switch %v should be closer to %v than to the delay label %v", loc, skip, skipLabel, debounceLabel)
			}
			cancel := visibleTarget(t, htt, ui.RoleButton, locales.ActionCancel())
			if debounce.Y+debounce.H+8 > cancel.Y {
				t.Errorf("last field %v clipped by the hook dialog footer at %v", debounce, cancel)
			}
			htt.ClickAt(debounce.Center())
			htt.Type("2")
			htt.Frame()
			if !strings.Contains(ha.HookAsk.Debounce, "2") {
				t.Error("last field did not accept input")
			}

		})
	}
}
