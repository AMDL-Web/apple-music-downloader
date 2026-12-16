package ui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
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

	// The same add button owns creation with zero or more saved rules.
	checkList := func() {
		t.Helper()
		for _, label := range []string{"Custom rule", "Import JSON", "Copy AI prompt", "AI guide"} {
			if _, found := tt.Find(label); found {
				t.Fatalf("creation shortcut %q leaked onto the rules list", label)
			}
		}
	}
	checkList()
	clickRule(t, tt, "Add rule", "Remove - Single / - EP from albums")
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

	// Reorder the date rule above the album rule.
	checkList()
	clickRule(t, tt, "Add rule", "Keep only the year in DATE")
	if tt.HasText("Artist Name/Midnight [1440857781]") {
		t.Fatal("saved rule unexpectedly included by default")
	}
	clickRule(t, tt, "All rules")
	if !tt.HasText("Artist Name/Midnight [1440857781]") {
		t.Fatal("combined preview omitted saved cleanup")
	}
	clickRule(t, tt, "This rule")
	if tt.HasText("Artist Name/Midnight [1440857781]") {
		t.Fatal("isolated preview retained saved cleanup")
	}
	if !tt.HasText("2026") {
		t.Errorf("live preview missing YYYY date output: %q", tt.Texts())
	}
	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Add second rule: %v", err)
	}
	run(func() bool { _, ok := ruleByIDInStore(a, "format-date-tag"); return ok })
	tt.Frame()

	// Move second rule up.
	if err := tt.Click("Move Keep only the year in DATE up"); err != nil {
		t.Fatalf("move rule up: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		rs := a.Store.Server.Rules
		return rs != nil && len(rs.Rules) == 2 && rs.Rules[0].ID == "format-date-tag"
	})
	tt.Frame()

	// Disabling the album rule clears the collision hint.
	a.Store.SwitchRule("strip-album-suffix", "Remove - Single / - EP from albums", false)
	run(func() bool {
		r, ok := ruleByIDInStore(a, "strip-album-suffix")
		return ok && !r.Enabled
	})
	a.Sync()
	tt.Frame()
	r, _ := ruleByIDInStore(a, "strip-album-suffix")
	if len(r.Actions) != 1 || r.Actions[0].Processor != outputrule.ProcessorTextReplace || r.Enabled {
		t.Fatalf("expected strip-album-suffix disabled, got %+v", r)
	}
}

func TestRuleFilenamePresetKeepsTagScopeOptIn(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := rulesApp(t)
	clickRule(t, tt, "Add rule", "Remove (feat. …) from filenames")
	if !tt.HasText("01. Midnight (feat. Luna).m4a") || !tt.HasText("01. Midnight.m4a") || tt.HasText("TITLE") {
		t.Fatalf("expected only a filename change: %q", tt.Texts())
	}
	clickRule(t, tt, "Tags only")
	if !tt.HasText("TITLE") || tt.HasText("01. Midnight.m4a") {
		t.Fatalf("editing scope did not update the preview: %q", tt.Texts())
	}
	clickRule(t, tt, "Back", "Remove (feat. …) from filenames", "Add")
	run(func() bool { _, ok := ruleByIDInStore(a, "hide-featured-artist"); return ok })
	saved, _ := ruleByIDInStore(a, "hide-featured-artist")
	if len(saved.Actions) != 1 || saved.Actions[0].Params["apply_to"] != outputrule.ApplyPaths {
		t.Fatalf("an abandoned edit changed the preset: %+v", saved)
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
	for _, label := range []string{"Add rule", "Custom rule", "Add action", "Text replace"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		tt.Advance(300 * time.Millisecond)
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
	run(func() bool { _, ok := ruleByIDInStore(a, "rule"); return ok })
	tt.Frame()

	// Rename the rule and verify accessibility labels update to the new name.
	newName := "Clean Single"
	a.Store.PutRule("rule", client.RuleWrite{Name: &newName}, func(string) {})
	run(func() bool {
		r, ok := ruleByIDInStore(a, "rule")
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
	click("Add rule")
	click("Custom rule")
	click("Add condition")
	click("Value")
	tt.Type("Single")
	tt.Frame()
	click("Add action")
	click("Join list")
	click("Add action")
	click("Set value")
	click("Template")
	tt.Type("{album} [{release_year}]")
	tt.Frame()
	click("Move Set value up")
	click("Add")
	run(func() bool { _, ok := ruleByIDInStore(a, "rule"); return ok })
	r, _ := ruleByIDInStore(a, "rule")
	if len(r.Conditions) != 1 || r.Conditions[0].Value != "Single" || len(r.Actions) != 2 || r.Actions[0].Processor != outputrule.ProcessorSet || r.Actions[1].Params["separator"] != "; " {
		t.Fatalf("saved custom rule lost order or whitespace: %+v", r)
	}
	tt.Frame()
	a.EditRule(r.ID)
	tt.Frame()
	click("Remove · Conditions 1")
	click("Remove · Join list")
	if len(r.Actions) != 2 || r.Actions[0].Processor != outputrule.ProcessorSet || r.Actions[1].Params["separator"] != "; " || r.Conditions[0].Value != "Single" {
		t.Fatal("editing draft mutated saved rule")
	}
	click("Save")
	run(func() bool {
		r, ok := ruleByIDInStore(a, "rule")
		return ok && len(r.Conditions) == 0 && len(r.Actions) == 1
	})
}

func TestRuleSwitchTargetAndStage(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := rulesApp(t)
	clickRule(t, tt, "Add rule", "Multi-artist separator", "Add action", "Text replace", "Pattern")
	tt.Type(" - EP")
	tt.Frame()
	clickRule(t, tt, "Named tag")
	// The tag step is now last. Reveal its final input above the sheet footer.
	tt.Scroll(ui.Point{X: 480, Y: 520}, 0, 150)
	tt.Frame()
	tt.Advance(300 * time.Millisecond)
	clickRule(t, tt, "Tag key")
	tt.Type("CREDITS")
	tt.Frame()
	check, err := a.ruleAsk.check()
	if err != nil {
		t.Fatal(err)
	}
	joins := check.Document.Actions[1]
	if joins.Processor != "join" || joins.Params["source"] != "artist" || joins.Params["tag_key"] != "CREDITS" || joins.Params["apply_to"] != "" {
		t.Fatalf("wrong tag action after switching targets: %+v", check.Document.Actions)
	}
	clickRule(t, tt, "In place")
	check, err = a.ruleAsk.check()
	if err != nil || check.Document.Actions[1].Params["tag_key"] != "" || check.Document.Actions[1].Params["targets"] != "artist,album_artist" {
		t.Fatalf("switching back left inactive parameters: %+v %v", check.Document.Actions, err)
	}
	clickRule(t, tt, "Named tag")
	check, err = a.ruleAsk.check()
	if err != nil || check.Document.Actions[1].Params["tag_key"] != "CREDITS" {
		t.Fatalf("switching targets lost the tag draft: %+v %v", check.Document.Actions, err)
	}
}

func TestRuleTargetKeepsSeparatorAndIncompleteDraftLocal(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := rulesApp(t)
	clickRule(t, tt, "Add rule", "Multi-artist separator")
	before, ok := tt.Find("Separator")
	if !ok {
		t.Fatal("separator not found")
	}
	clickRule(t, tt, "Named tag")
	if after, ok := tt.Find("Separator"); !ok || before != after {
		t.Fatalf("separator moved when switching destinations: %v -> %v", before, after)
	}
	v := a.ruleAsk.validate()
	if !v.empty || v.summary.detail != "" || v.result.Verified {
		t.Fatalf("unfinished form was submitted for checking: %+v", v.summary)
	}
	clickRule(t, tt, "JSON")
	v = a.ruleAsk.validate()
	if !v.summary.invalid || !strings.Contains(v.summary.detail, "/actions/0/params/tag_key") {
		t.Fatalf("JSON editor lost the error position: %+v", v.summary)
	}
}

func TestRuleTemplateInsertionAndPreview(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := rulesApp(t)
	a.Store.Config.Values["download"].(map[string]any)["library_path_format"] = "my library/{AlbumName}/{SongName}"
	a.Sync()
	tt.Frame()
	clickRule(t, tt, "Add rule", "Custom rule", "Add action", "Set value", "Template")
	tt.Type("{album} - ")
	tt.Frame()
	clickRule(t, tt, "Insert variable", "{release_year}")
	pattern := a.ruleAsk.actions[0].Params["template"]
	if pattern != "{album} - {release_year}" {
		t.Fatalf("insertion lost existing pattern: %q", pattern)
	}
	if !tt.HasText("my library/Midnight - Single - 2026") {
		t.Fatalf("preview did not use saved path format and current template: %v", tt.Texts())
	}
}

func clickRule(t *testing.T, tt *ui.Tester, labels ...string) {
	t.Helper()
	for _, label := range labels {
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q failed, menu %v: %.200v", label, tt.Menu(), err)
		}
		tt.Frame()
		tt.Advance(300 * time.Millisecond)
	}
}

func pasteRule(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	clickRule(t, tt, "Paste one rule or a JSON code block")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.SetClipboard(text)
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
}

const duoRuleJSON = `{
  "version":1,
  "name":"Duo",
  "actions":[{"processor":"join","params":{"field":"source","separator":"; ","targets":"artist,album_artist","apply_to":"both"}}],
  "tests":[{"name":"Duo","input":{"artist":"A & B","artists":["A","B"]},"expect":{"tags":{"ARTIST":"A; B"}}}]
}`

func TestRuleJSONImportAndCheck(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := rulesApp(t)
	clickRule(t, tt, "Add rule", "Import JSON")
	pasteRule(t, tt, "{")
	clickRule(t, tt, "Visual", "Add")
	if d := a.ruleAsk; d == nil || d.busy || !d.jsonMode || d.text.Peek() != "{" || d.err == "" {
		t.Fatalf("invalid document lost on visual switch: %+v", d)
	}
	pasteRule(t, tt, strings.Replace(duoRuleJSON, "A; B", "A | B", 1))
	if !tt.HasText("Tests failed · 0/1") {
		t.Fatalf("missing failed result, text %q, summary %+v", a.ruleAsk.text.Peek(), summarizeRuleCheck(a.ruleAsk.check()))
	}
	clickRule(t, tt, "Copy differences", "Add")
	if d := a.ruleAsk; d == nil || d.busy || len(a.Store.Server.Rules.Rules) != 0 || !strings.Contains(tt.Clipboard(), "A; B") || !strings.Contains(tt.Clipboard(), "A | B") {
		t.Fatalf("failed test submitted or incomplete diff: %q", tt.Clipboard())
	}
	fenced := "```json\n" + duoRuleJSON + "\n```"
	pasteRule(t, tt, fenced)
	if !tt.HasText("Tests passed · 1/1") {
		t.Fatalf("missing verified result: %+v", summarizeRuleCheck(a.ruleAsk.check()))
	}
	tt.FailClipboard(errors.New("clipboard blocked"))
	clickRule(t, tt, "Copy JSON")
	if d := a.ruleAsk; d.err != "clipboard blocked" || d.text.Peek() != fenced {
		t.Fatalf("clipboard error did not preserve source: %+v", d)
	}
	tt.FailClipboard(nil)
	clickRule(t, tt, "Copy JSON")
	if !strings.HasPrefix(tt.Clipboard(), "{") || !strings.Contains(tt.Clipboard(), `"tests"`) {
		t.Fatalf("copy from JSON draft retained code fence or dropped tests: %q", tt.Clipboard())
	}
	clickRule(t, tt, "Visual", "JSON")
	if d := a.ruleAsk; !d.jsonMode || len(d.tests) != 1 || len(d.actions) != 1 || d.actions[0].Params["separator"] != "; " || !strings.Contains(d.text.Peek(), `"tests"`) {
		t.Fatalf("lost test or separator on roundtrip: %+v", d)
	}
	clickRule(t, tt, "Add")
	run(func() bool { _, ok := ruleByIDInStore(a, "rule"); return ok })
	r, _ := ruleByIDInStore(a, "rule")
	if len(r.Tests) != 1 || r.Actions[0].Params["separator"] != "; " {
		t.Fatalf("wrong saved rule: %+v", r)
	}
}

func TestRulePromptFollowsAppLanguage(t *testing.T) {
	// SetLocale changes MyGo's process-wide tester locale.
	ui.TakeTurn(t)
	_, tt, _ := rulesApp(t)
	defer tt.SetLocale("")
	seen := make(map[string]string)
	for _, tag := range locales.Supported {
		tt.SetLocale(tag)
		msg := locales.In(tag)
		clickRule(t, tt, msg.RuleAddRule(), msg.RuleAICopy())
		prompt := tt.Clipboard()
		if prompt != outputrule.AgentPrompt(tag) || !strings.HasSuffix(prompt, outputrule.GuideURL) || strings.Count(prompt, "https://") != 1 || !strings.Contains(prompt, "JSON") {
			t.Fatalf("wrong clipboard prompt for %s: %q", tag, prompt)
		}
		if other, ok := seen[prompt]; ok {
			t.Fatalf("%s reused the %s clipboard prompt", tag, other)
		}
		seen[prompt] = tag
		clickRule(t, tt, msg.RuleImport())
		tt.SetClipboard("")
		clickRule(t, tt, msg.RuleAICopy())
		if tt.Clipboard() != prompt {
			t.Fatalf("editor and picker used different languages for %s", tag)
		}
		clickRule(t, tt, msg.ActionCancel())
	}
}

func TestRuleShareAndDuplicate(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := rulesApp(t)
	clickRule(t, tt, "Add rule", "Copy AI prompt")
	prompt := tt.Clipboard()
	if !strings.HasSuffix(prompt, outputrule.GuideURL) || strings.Count(prompt, "https://") != 1 || !strings.Contains(prompt, "JSON") || strings.Contains(prompt, "```") {
		t.Fatalf("expected a prompt with one guide link: %.150q", prompt)
	}
	clickRule(t, tt, "Import JSON")
	pasteRule(t, tt, duoRuleJSON)
	tt.SetClipboard("")
	clickRule(t, tt, "Copy AI prompt")
	if tt.Clipboard() != prompt || a.ruleAsk.text.Peek() != duoRuleJSON {
		t.Fatal("copying the prompt in the editor changed the draft or clipboard content")
	}
	clickRule(t, tt, "Cancel")
	disabled := false
	txt := duoRuleJSON
	a.Store.PutRule("rule", client.RuleWrite{Enabled: &disabled, Document: &txt}, func(reason string) {
		if reason != "" {
			t.Error(reason)
		}
	})
	run(func() bool { _, ok := ruleByIDInStore(a, "rule"); return ok })
	tt.Frame()
	src, _ := ruleByIDInStore(a, "rule")
	clickRule(t, tt, "More actions for Duo", "Copy JSON")
	if tt.Clipboard() != src.Document().JSON() {
		t.Fatalf("unexpected clipboard: %q", tt.Clipboard())
	}
	var filename, data string
	a.Act.(*fakeActions).exportRuleFn = func(n, s string, done func(bool, error)) { filename, data = n, s; done(true, nil) }
	clickRule(t, tt, "More actions for Duo", "Export JSON")
	if filename != "amdl-rule.json" || data != tt.Clipboard() {
		t.Fatalf("unexpected export: %q, %q", filename, data)
	}
	clickRule(t, tt, "More actions for Duo", "Duplicate rule")
	if d := a.ruleAsk; d.editing != "" || len(d.tests) != 1 || len(a.Store.Server.Rules.Rules) != 1 {
		t.Fatal("duplicate saved prematurely or lost tests")
	}
	clickRule(t, tt, "Add")
	run(func() bool { _, ok := ruleByIDInStore(a, "rule-2"); return ok })
	tt.Frame()
	if cloned, _ := ruleByIDInStore(a, "rule-2"); cloned.Enabled {
		t.Error("duplicating a disabled rule must keep it disabled")
	}
	a.EditRuleJSON("rule")
	tt.Frame()
	clickRule(t, tt, "Visual")
	if a.ruleAsk.jsonMode {
		t.Fatal("opening JSON directly left the wrong segment selected")
	}
	clickRule(t, tt, "JSON")
	pasteRule(t, tt, strings.Replace(duoRuleJSON, "Duo", "Edited", 1))
	clickRule(t, tt, "Save")
	run(func() bool { r, ok := ruleByIDInStore(a, "rule"); return ok && r.Name == "Edited" })
	r, _ := ruleByIDInStore(a, "rule")
	if r.Enabled || len(r.Tests) != 1 {
		t.Fatalf("editing changed enabled flag or lost tests: %+v", r)
	}
}

func TestRuleImportCompactPaste(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := rulesApp(t)
	tt.Resize(1024, 570)
	tt.Frame()
	clickRule(t, tt, "Add rule", "Import JSON")
	before, found := tt.Find("Add")
	if !found {
		t.Fatal("missing add button")
	}
	text := outputrule.Presets()[0].Document.JSON() + strings.Repeat("\n", 32)
	tt.SetClipboard(text)
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	after, found := tt.Find("Add")
	if !found || after.Y != before.Y || after.Y+after.H > 570 {
		t.Fatalf("paste moved or clipped save button: %+v -> %+v", before, after)
	}
	if a.ruleAsk.text.Peek() != text || !tt.HasText("Valid format · No tests") || tt.HasText("Tests passed") {
		t.Fatalf("import focus or no-test status lost: %+v", a.ruleAsk)
	}
	box, found := tt.Find("Paste one rule or a JSON code block")
	end, active := tt.TextCaret()
	if !found || !active || end.Y < box.Y-1 || end.Y+end.H > box.Y+box.H+1 {
		t.Fatalf("editor did not reveal pasted text caret: box=%+v caret=%+v active=%t", box, end, active)
	}
	tt.Scroll(ui.Point{X: box.X + 20, Y: box.Y + 20}, 0, -128)
	if caret, _ := tt.TextCaret(); caret.Y == end.Y {
		t.Fatalf("multiline document did not scroll: %+v -> %+v", end, caret)
	}
	clickRule(t, tt, "Cancel")
	if len(a.Store.Server.Rules.Rules) != 0 {
		t.Fatal("cancelled draft was saved")
	}
}
