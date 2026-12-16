package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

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

func TestProcessingRulesSmallWindowZeroJitterAndRenameLabels(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	a.GoSettings("rules")
	tt := stillTester(a.View, 1280, 560)
	run(func() bool { return a.Store.Server.Rules != nil && len(a.Store.Server.RuleCatalog) > 0 })
	for range 4 {
		tt.Frame()
	}

	// Open Text replace in a compact 1280x560 window: Add button must remain inside
	// the viewport and clickable, and changing pattern text must not vertically jump it.
	if err := tt.Click("Text replace"); err != nil {
		t.Fatalf("open Text replace: %v", err)
	}
	tt.Frame()
	addBefore, ok := tt.Find("Add")
	if !ok {
		t.Fatalf("Add button not found in 1280x560 sheet")
	}
	if addBefore.Y+addBefore.H > 560 {
		t.Fatalf("Add button clipped outside 1280x560 viewport: rect=%+v", addBefore)
	}

	// Mutate pattern from non-matching to matching; fixed-height preview keeps Add Y steady.
	a.ruleAsk.actions[0].Params["pattern"] = " - Single"
	a.Sync()
	tt.Frame()
	addAfter, ok := tt.Find("Add")
	if !ok {
		t.Fatalf("Add button missing after preview update")
	}
	if addAfter.Y != addBefore.Y {
		t.Fatalf("Add button jumped vertically on preview change: before=%.1f after=%.1f", addBefore.Y, addAfter.Y)
	}

	// Click Add cleanly in 1280x560.
	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Add in 1280x560: %v", err)
	}
	run(func() bool { _, ok := ruleByIDInStore(a, "text-replace"); return ok })
	tt.Frame()

	// Rename the rule and verify accessibility labels update to the new name.
	newName := "Clean Single"
	a.Store.PutRule("text-replace", client.RuleWrite{Name: &newName}, func(string) {})
	run(func() bool {
		r, ok := ruleByIDInStore(a, "text-replace")
		return ok && r.Name == newName
	})
	a.Sync()
	tt.Frame()
	if _, ok := tt.Find("Clean Single on"); !ok {
		t.Errorf("switch accessibility label did not update after rename")
	}
	if _, ok := tt.Find("More actions for Clean Single"); !ok {
		t.Errorf("more-actions accessibility label did not update after rename")
	}
}

func TestRuleEditorCustomRoundtrip(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := rulesApp(t)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, menu %v, text %v", label, err, tt.Menu(), tt.Texts())
		}
		tt.Frame()
		tt.Advance(300 * time.Millisecond)
	}
	click("Custom rule")
	click("Add condition")
	click("Value")
	tt.Type("Single")
	tt.Frame()
	click("Add action")
	click("Multi-artist separator")
	click("Add action")
	click("Strip album suffix")
	click("Move Strip album suffix up")
	click("Add")
	run(func() bool { _, ok := ruleByIDInStore(a, "strip-album-suffix"); return ok })
	r, _ := ruleByIDInStore(a, "strip-album-suffix")
	if len(r.Conditions) != 1 || r.Conditions[0].Value != "Single" || len(r.Actions) != 1 || r.Actions[0].Params["separator"] != "; " {
		t.Fatalf("saved custom rule lost order or whitespace: %+v", r)
	}
	tt.Frame()
	a.EditRule(r.ID)
	tt.Frame()
	click("Remove · Conditions 1")
	click("Remove · Multi-artist separator")
	if len(r.Actions) != 1 || r.Actions[0].Params["separator"] != "; " || r.Conditions[0].Value != "Single" {
		t.Fatal("editing draft mutated saved rule")
	}
	click("Save")
	run(func() bool {
		r, ok := ruleByIDInStore(a, "strip-album-suffix")
		return ok && len(r.Conditions) == 0 && len(r.Actions) == 0
	})
}

func TestRuleTemplateInsertionAndPreview(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := rulesApp(t)
	a.Store.Config.Values["download"].(map[string]any)["library_path_format"] = "my library/{AlbumName}/{SongName}"
	a.Sync()
	tt.Frame()
	for _, label := range []string{"Format with template", "Insert variable", "{release_year}"} {
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, menu %v", label, err, tt.Menu())
		}
		tt.Frame()
		tt.Advance(300 * time.Millisecond)
	}
	pattern := a.ruleAsk.actions[0].Params["template"]
	if strings.Count(pattern, "{release_year}") != 2 {
		t.Fatalf("insertion lost existing pattern: %q", pattern)
	}
	if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, "my library/") && strings.Count(s, "2026") == 2 }) {
		t.Fatalf("preview did not use saved path format and current template: %v", tt.Texts())
	}
}
