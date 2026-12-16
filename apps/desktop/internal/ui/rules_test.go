package ui

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/internal/client"
	"amdl/internal/outputrule"
)

func rulesApp(t *testing.T) (*App, *ui.Tester, func(until func() bool)) {
	t.Helper()
	a, run := demoApp(t)
	a.GoSettings("rules")
	tt := stillTester(a.View, 1280, 900)
	run(func() bool { return a.Store.Server.Rules != nil && len(a.Store.Server.RuleCatalog) > 0 })
	for range 4 {
		tt.Frame()
	}
	return a, tt, run
}

func ruleByIDInStore(a *App, id string) (client.Rule, bool) {
	rs := a.Store.Server.Rules
	if rs == nil {
		return client.Rule{}, false
	}
	i := slices.IndexFunc(rs.Rules, func(r client.Rule) bool { return r.ID == id })
	if i < 0 {
		return client.Rule{}, false
	}
	return rs.Rules[i], true
}

func TestProcessingRulesAddPreviewReorderAndToggle(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := rulesApp(t)

	// Empty state shows the balanced processor picker with Strip album suffix.
	if !tt.HasText("Strip album suffix") || !tt.HasText("Format date tag") {
		t.Fatalf("empty rules view missing processor picker: %q", tt.Texts())
	}

	// Click Strip album suffix -> sheet opens with instant before/after & collision preview.
	if err := tt.Click("Strip album suffix"); err != nil {
		t.Fatalf("open strip_album_suffix sheet: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Artist Name/Midnight") || !tt.HasText("Artist Name/Midnight [1440857781]") {
		t.Fatalf("live preview missing stripped folder or collision folder: %q", tt.Texts())
	}
	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Add: %v", err)
	}
	run(func() bool { _, ok := ruleByIDInStore(a, "strip-album-suffix"); return ok })
	tt.Frame()

	// Section now displays the saved rule and the inline collision hint.
	if !tt.HasText("Same-name albums auto-append [AlbumId] to avoid folder collisions.") {
		t.Errorf("missing collision hint after adding path-modifying rule: %q", tt.Texts())
	}

	// Add a second rule (Format date tag) and reorder it above the first rule.
	if err := tt.Click("Add rule"); err != nil {
		t.Fatalf("click Add rule: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Format date tag"); err != nil {
		t.Fatalf("choose Format date tag: %v", err)
	}
	tt.Frame()
	if !tt.HasText("2026") {
		t.Errorf("live preview missing YYYY date output: %q", tt.Texts())
	}
	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Add second rule: %v", err)
	}
	run(func() bool { _, ok := ruleByIDInStore(a, "format-date-tag"); return ok })
	tt.Frame()

	// Move second rule up.
	if err := tt.Click("Move Format date tag up"); err != nil {
		t.Fatalf("move rule up: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		rs := a.Store.Server.Rules
		return rs != nil && len(rs.Rules) == 2 && rs.Rules[0].ID == "format-date-tag"
	})
	tt.Frame()

	// Toggle Strip album suffix off -> collision hint disappears cleanly.
	a.Store.SwitchRule("strip-album-suffix", "Strip album suffix", false)
	run(func() bool {
		r, ok := ruleByIDInStore(a, "strip-album-suffix")
		return ok && !r.Enabled
	})
	a.Sync()
	tt.Frame()
	r, _ := ruleByIDInStore(a, "strip-album-suffix")
	if r.Processor != outputrule.ProcessorStripAlbumSuffix || r.Enabled {
		t.Fatalf("expected strip-album-suffix disabled, got %+v", r)
	}
}
