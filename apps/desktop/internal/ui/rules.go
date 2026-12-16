package ui

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/outputrule"
)

// ruleSnap is the comparable snapshot of one rule row reconciled into rulesStore.
type ruleSnap struct {
	ID      string
	Name    string
	Enabled bool
	Kind    string
	Summary string
	Index   int
	Total   int
}

func (a *App) snapshotRules() []ruleSnap {
	rs := a.Store.Server.Rules
	if rs == nil || len(rs.Rules) == 0 {
		return nil
	}
	total := len(rs.Rules)
	out := make([]ruleSnap, total)
	for i, r := range rs.Rules {
		kind := "cleanup"
		if len(r.Actions) > 0 {
			if p, ok := a.findRuleProcessor(r.Actions[0].Processor); ok {
				kind = p.Kind
			}
		}
		r.Name = ruleDisplayName(r.Name)
		out[i] = ruleSnap{
			ID:      r.ID,
			Name:    r.Name,
			Enabled: r.Enabled,
			Kind:    kind,
			Summary: ruleSummaryLine(r),
			Index:   i,
			Total:   total,
		}
	}
	return out
}

// ruleSheet holds the state of the modal sheet that adds or edits a rule.
type ruleSheet struct {
	open        bool
	editing     string
	copyEnabled *bool
	picking     bool
	name        string
	nameSig     *ui.Signal[string]
	match       string
	conditions  []outputrule.Condition
	actions     []outputrule.Action
	tests       []outputrule.TestCase
	seed        string
	jsonMode    bool
	text        *ui.Signal[string]
	allRules    bool
	sourceName  string
	notice      string
	layout      int
	busy        bool
	since       time.Time
	err         string
}

func ruleLook(kind string) (*ui.SVG, style.Color) {
	if kind == "tags" {
		return icNote, adaptiveInk.TileSystem
	}
	return icSliders, adaptiveInk.TileDisk
}

func ruleProcessorLabel(id, fallback string) string {
	switch id {
	case "strip_album_suffix":
		return locales.RuleProcStripAlbumSuffix()
	case outputrule.ProcessorTextReplace:
		return locales.RuleProcTextReplace()
	case outputrule.ProcessorFormatDateTag:
		return locales.RuleProcFormatDateTag()
	case "tag_on_alac_damage":
		return locales.RuleProcTagOnALACDamage()
	case outputrule.ProcessorArtistSeparator:
		return locales.FieldArtistSepLabel()
	case outputrule.ProcessorTemplate:
		return locales.RuleProcTemplate()
	case outputrule.ProcessorWriteTag:
		return locales.RuleProcWriteTag()
	case outputrule.ProcessorRemoveTag:
		return locales.RuleProcRemoveTag()
	case "preserve_album":
		return locales.RulePreserveAlbum()
	case "album_year":
		return locales.RuleAlbumYear()
	default:
		if fallback != "" {
			return fallback
		}
		return id
	}
}

func ruleFieldLabel(key, fallback string) string {
	switch key {
	case "separator":
		return locales.RuleFieldSeparator()
	case "targets":
		return locales.RuleFieldTargetField()
	case "template":
		return locales.RuleFieldTemplate()
	case "apply_to":
		return locales.RuleFieldApplyTo()
	case "field":
		return locales.RuleFieldTargetField()
	case "match_mode":
		return locales.RuleFieldMatchMode()
	case "pattern":
		return locales.RuleFieldPattern()
	case "replacement":
		return locales.RuleFieldReplacement()
	case "format":
		return locales.RuleFieldDateFormat()
	case "tag_key":
		return locales.RuleFieldTagKey()
	case "value":
		return locales.RuleFieldValue()
	case "mode":
		return locales.RuleFieldWriteMode()
	default:
		if fallback != "" {
			return fallback
		}
		return key
	}
}

func ruleChoiceLabel(fieldKey, val string) string {
	switch fieldKey {
	case "targets":
		return ruleConditionLabel(val)
	case "apply_to":
		switch val {
		case outputrule.ApplyBoth:
			return locales.RuleScopeBoth()
		case outputrule.ApplyTags:
			return locales.RuleScopeTags()
		case outputrule.ApplyPaths:
			return locales.RuleScopePaths()
		}
	case "match_mode":
		switch val {
		case "suffix":
			return locales.RuleModeSuffix()
		case "prefix":
			return locales.RuleModePrefix()
		case "literal":
			return locales.RuleModeLiteral()
		case "regex":
			return locales.RuleModeRegex()
		}
	case "mode":
		switch val {
		case "set":
			return locales.RuleWriteSet()
		case "append":
			return locales.RuleWriteAppend()
		case "if_empty":
			return locales.RuleOverwriteEmpty()
		}
	case "field":
		if val == "album_artist" {
			return "ALBUMARTIST"
		}
		return strings.ToUpper(val)
	}
	return val
}

func ruleSummaryLine(r client.Rule) string {
	if len(r.Actions) == 0 {
		return ""
	}
	if len(r.Actions) > 1 || len(r.Conditions) > 0 {
		parts := []string{}
		if len(r.Conditions) > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", locales.RuleConditions(), len(r.Conditions)))
		}
		parts = append(parts, fmt.Sprintf("%s %d", locales.RuleActions(), len(r.Actions)))
		for _, act := range r.Actions {
			detail := ruleProcessorLabel(act.Processor, act.Processor)
			if act.Processor == outputrule.ProcessorWriteTag {
				detail = act.Params["tag_key"]
			}
			if !slices.Contains(parts, detail) {
				parts = append(parts, detail)
			}
		}
		return strings.Join(parts, " · ")
	}
	action := r.Actions[0]
	proc := ruleProcessorLabel(action.Processor, action.Processor)
	join := func(detail string) string {
		if strings.EqualFold(strings.TrimSpace(r.Name), proc) {
			return detail
		}
		return proc + " · " + detail
	}
	switch action.Processor {
	case outputrule.ProcessorArtistSeparator:
		var targets []string
		for _, target := range strings.Split(action.Params["targets"], ",") {
			targets = append(targets, ruleConditionLabel(target))
		}
		return join(fmt.Sprintf("%q · %s · %s", action.Params["separator"], strings.Join(targets, ", "), ruleChoiceLabel("apply_to", action.Params["apply_to"])))
	case outputrule.ProcessorTemplate:
		return join(ruleChoiceLabel("field", action.Params["field"]) + " ← " + action.Params["template"] + " · " + ruleChoiceLabel("apply_to", action.Params["apply_to"]))
	case outputrule.ProcessorWriteTag:
		return join(action.Params["tag_key"] + " ← " + action.Params["template"])
	case outputrule.ProcessorRemoveTag:
		return join(action.Params["tag_key"])
	case outputrule.ProcessorTextReplace:
		fld := ruleChoiceLabel("field", action.Params["field"])
		scope := ruleChoiceLabel("apply_to", action.Params["apply_to"])
		if pat := action.Params["pattern"]; pat != "" {
			return join(fmt.Sprintf("%s %q · %s", fld, pat, scope))
		}
	case outputrule.ProcessorFormatDateTag:
		if f := action.Params["format"]; f != "" {
			return join("DATE → " + f)
		}

	}
	return proc
}

func (a *App) ruleCatalogList() []client.RuleProcessor {
	if len(a.Store.Server.RuleCatalog) > 0 {
		return a.Store.Server.RuleCatalog
	}
	// Fallback to embedded catalog metadata before the first server fetch settles.
	out := make([]client.RuleProcessor, len(outputrule.All))
	for i, p := range outputrule.All {
		fields := make([]client.RuleField, len(p.Fields))
		for j, f := range p.Fields {
			var sw *client.RuleShowWhen
			if f.ShowWhen != nil {
				sw = &client.RuleShowWhen{Key: f.ShowWhen.Key, Value: f.ShowWhen.Value}
			}
			fields[j] = client.RuleField{
				Key: f.Key, Label: f.Label, Type: string(f.Type),
				Placeholder: f.Placeholder, Default: f.Default,
				Optional: f.Optional, Choices: f.Choices, ShowWhen: sw,
			}
		}
		out[i] = client.RuleProcessor{
			ID: p.ID, Name: p.Name, Description: p.Description,
			Kind: string(p.Kind), Stage: string(p.Stage), Fields: fields,
		}
	}
	return out
}

func (a *App) findRuleProcessor(id string) (client.RuleProcessor, bool) {
	ps := a.ruleCatalogList()
	if i := slices.IndexFunc(ps, func(p client.RuleProcessor) bool { return p.ID == id }); i >= 0 {
		return ps[i], true
	}
	return client.RuleProcessor{}, false
}

func (a *App) ruleByID(id string) (client.Rule, bool) {
	if rs := a.Store.Server.Rules; rs != nil {
		if i := slices.IndexFunc(rs.Rules, func(r client.Rule) bool { return r.ID == id }); i >= 0 {
			return rs.Rules[i], true
		}
	}
	return client.Rule{}, false
}

func ruleAffectsAlbumFolder(r client.Rule) bool {
	if !r.Enabled {
		return false
	}
	touches := func(action outputrule.Action) bool {
		if action.Params["apply_to"] == outputrule.ApplyTags {
			return false
		}
		switch action.Processor {
		case outputrule.ProcessorArtistSeparator:
			return multiChoiceHas(action.Params["targets"], "album_artist")
		case outputrule.ProcessorTextReplace, outputrule.ProcessorTemplate:
			f := action.Params["field"]
			return f == "album" || f == "album_artist"
		}
		return false
	}
	return slices.ContainsFunc(r.Actions, touches)
}

// rulesList renders Settings -> Processing rules: no redundant master switch
// (empty list means off), balanced preset picker when empty, ordered rule
// cards with per-rule switches, up/down ordering, collision note, and inline
// retry when GET /api/v1/rules fails.
func (a *App) rulesList() {
	ui.Show(func() bool {
		_ = a.sig.revRules.Get()
		_ = a.sig.revServer.Get()
		return a.Store.Server.Rules == nil && a.Store.Server.RulesErr != ""
	}, func() {
		ui.Row().Key("rule-load-err").Style(
			style.Padding(12, padCard), style.Radius(radiusCard), style.Background(adaptiveInk.Raise),
			style.Gap(12), style.Align(style.Center),
		).Children(func() {
			ui.Text(func() string {
				_ = a.sig.revRules.Get()
				_ = a.sig.revServer.Get()
				return a.Store.Server.RulesErr
			}).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Bad), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			button(buttonPlain, locales.ActionRetry(), icSync).OnClick(func() {
				a.Store.RefreshRules()
			})
		})
	})
	ui.Show(func() bool {
		_ = a.sig.revRules.Get()
		_ = a.sig.revServer.Get()
		return a.Store.Server.Rules != nil
	}, func() {
		ui.Column().Key("rule-section").Style(style.Gap(10)).Children(func() {
			ui.Text(locales.RuleSectionIntro()).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.4))
			ui.Column().Key("rule-list").Style(style.Padding(4, padCard), style.Radius(radiusCard), style.Background(adaptiveInk.Raise)).Dividers(style.Rule{Width: 1, Color: adaptiveInk.Line}).Children(func() {
				ui.Show(func() bool {
					_ = a.sig.revRules.Get()
					_ = a.sig.revServer.Get()
					rs := a.Store.Server.Rules
					return rs == nil || len(rs.Rules) == 0
				}, func() {
					ui.Column().Key("rule-presets").Style(style.Padding(14, 0, 14, 0)).Children(func() {
						a.rulePresetGrid(func(id string) { a.openRuleSheet(nil, id) })
					})
				}, func() {
					ui.Row().Key("rule-head-row").Style(style.Gap(12), style.Padding(10, 0), style.MinHeight(46), style.Align(style.Center)).Children(func() {
						ui.Text(locales.SettingsNavRules()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
						a.ruleGuideButton()
						button(buttonPlain, locales.RuleImport(), nil).OnClick(func() { a.OpenRuleSheet(importRuleChoice) })
						button(buttonPlain, locales.RuleAddRule(), icPlus).OnClick(func() {
							a.openRuleSheet(nil, "")
						})
					})
					ui.ForStore(a.rulesListStore(), func(r ruleSnap) string {
						return r.ID
					}, func(item *ui.Store[ruleSnap]) {
						a.ruleRow(item)
					})
				})
			})
			ui.Show(func() bool {
				_ = a.sig.revRules.Get()
				_ = a.sig.revServer.Get()
				rs := a.Store.Server.Rules
				if rs == nil {
					return false
				}
				return slices.ContainsFunc(rs.Rules, ruleAffectsAlbumFolder)
			}, func() {
				ui.Row().Key("rule-collision-hint").Style(style.Gap(6), style.Align(style.Center), a.revealMotion()).Children(func() {
					ui.Icon(icInfo).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
					ui.Text(locales.RuleCollisionNote()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
				})
			})
		})
	})
}

func (a *App) ruleRow(item *ui.Store[ruleSnap]) {
	initR := item.Peek()
	ruleID := initR.ID
	activeMemo := item.Select(func(r *ruleSnap) bool { return r.Enabled })
	nameMemo := item.Select(func(r *ruleSnap) string { return r.Name })
	subMemo := item.Select(func(r *ruleSnap) string { return r.Summary })
	posMemo := item.Select(func(r *ruleSnap) [2]int { return [2]int{r.Index, r.Total} })

	ui.Row().Key("rule-"+ruleID).Style(style.Height(58), style.Gap(12), style.Align(style.Center)).Children(func() {
		kind := item.Select(func(r *ruleSnap) string { return r.Kind })
		ui.DynamicOn(kind.Get, func(k string) {
			ic, tile := ruleLook(k)
			ui.Box().Style(style.Width(30), style.Height(30), style.Radius(radiusInner), style.Background(tile.Alpha(0.16)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Icon(ic).Style(style.FontSize(15), style.TextColor(tile))
			})
		})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(120), style.Gap(3)).Children(func() {
			ui.Text(nameMemo.Get).Style(
				style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"),
				style.TextColor(func() style.Color {
					if !activeMemo.Get() {
						return adaptiveInk.Faint
					}
					return adaptiveInk.Fg
				}),
			)
			ui.DynamicOn(subMemo.Get, func(sub string) {
				metaText(sub, 11).Style(style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
			})
		})
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			type moveKey struct {
				idx, total int
				name       string
			}
			ui.DynamicOn(func() moveKey {
				pos := posMemo.Get()
				return moveKey{idx: pos[0], total: pos[1], name: nameMemo.Get()}
			}, func(mk moveKey) {
				if mk.total <= 1 {
					return
				}
				moveBtn := func(key, aria string, glyph *ui.SVG, disabled bool, delta int) {
					b := ui.ButtonBase().Key(key).Label(aria).Disabled(disabled).Style(
						style.Width(26), style.Height(26), style.Radius(radiusControl),
						style.Align(style.Center), style.Justify(style.Center),
						style.Cursor(pick(disabled, style.CursorDefault, style.CursorPointer)),
						style.Opacity(pick[float32](disabled, 0.3, 1)),
						style.Hover(style.Background(adaptiveInk.Track)),
					)
					b.OnClick(func() {
						if !disabled {
							a.moveRule(ruleID, delta)
						}
					})
					b.Children(func() {
						ui.Icon(glyph).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
					})
				}
				moveBtn("up-"+ruleID, locales.RuleMoveUp(mk.name), icChevronUp, mk.idx <= 0, -1)
				moveBtn("down-"+ruleID, locales.RuleMoveDown(mk.name), icChevron, mk.idx >= mk.total-1, 1)
			})
			onSig := ui.NewSignal(initR.Enabled)
			ui.Watch(activeMemo.Get, func(v, _ bool) { onSig.Set(v) })
			ui.DynamicOn(nameMemo.Get, func(curName string) {
				toggle("rule-on-"+ruleID, onSig, locales.RuleToggleOn(curName)).OnChange(func() {
					a.Store.SwitchRule(ruleID, item.Peek().Name, onSig.Peek())
					a.Sync()
				})
				moreIconButton("rule-more-"+ruleID, func(m *ui.Menu) {
					m.Item(locales.HookEditEllipsis()).OnClick(func() {
						a.EditRule(ruleID)
					})
					a.ruleShareMenu(m, ruleID)
					m.Separator()
					m.Item(locales.HookDeleteEllipsis()).OnClick(func() {
						titleName := item.Peek().Name
						a.openConfirm(&pendingChange{
							open:   true,
							danger: true,
							verb:   locales.ActionDelete(),
							title:  locales.RuleDeleteTitle(titleName),
							body:   locales.RuleDeleteBody(),
							apply:  func() { a.Store.DeleteRule(ruleID, titleName) },
						})
					})
				}).Label(locales.AccountMoreActionsFor(curName))
			})
		})
	})
}

func (a *App) moveRule(id string, delta int) {
	rs := a.Store.Server.Rules
	if rs == nil || len(rs.Rules) < 2 {
		return
	}
	idx := slices.IndexFunc(rs.Rules, func(r client.Rule) bool { return r.ID == id })
	next := idx + delta
	if idx < 0 || next < 0 || next >= len(rs.Rules) {
		return
	}
	ids := make([]string, len(rs.Rules))
	for i, r := range rs.Rules {
		ids[i] = r.ID
	}
	ids[idx], ids[next] = ids[next], ids[idx]
	a.Store.ReorderRules(ids)
	a.Sync()
}

// Documents are cloned before being opened as editable drafts.
var rulePresets = sync.OnceValue(outputrule.Presets)

func (a *App) rulePresetGrid(pickFn func(id string)) {
	ui.Column().Style(style.Gap(14)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			button(buttonPlain, locales.RuleCustom(), icPlus).Key("rule-custom").OnClick(func() { pickFn(customRuleChoice) })
			button(buttonPlain, locales.RuleImport(), nil).Key("rule-import").OnClick(func() { pickFn(importRuleChoice) })
			ui.Box().Style(style.Grow(1))
			a.ruleGuideButton()
		})
		label(locales.RulePresets())
		ui.Box().Style(style.Columns(style.Repeat(2, style.Fr(1))), style.Gap(8)).Children(func() {
			for _, p := range rulePresets() {
				title := ruleProcessorLabel(p.ID, p.Document.Name)
				ic, tile := ruleLook(string(outputrule.KindCleanup))
				if len(p.Document.Actions) > 0 {
					if proc, ok := a.findRuleProcessor(p.Document.Actions[0].Processor); ok {
						ic, tile = ruleLook(proc.Kind)
					}
				}
				b := ui.ButtonBase().Key("rule-preset-"+p.ID).Label(title).Style(
					style.Height(40), style.Padding(0, 12), style.Gap(8), style.Radius(radiusControl), style.Align(style.Center),
					style.Background(adaptiveInk.Raise2), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2), style.Cursor(style.CursorPointer), style.Hover(style.Background(adaptiveInk.Track)))
				b.OnClick(func() { pickFn(p.ID) })
				b.Children(func() {
					ui.Icon(ic).Style(style.FontSize(14), style.TextColor(tile))
					ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
				})
			}
		})
	})
}

func ruleDisplayName(name string) string {
	for _, p := range rulePresets() {
		if name == p.Document.Name {
			return ruleProcessorLabel(p.ID, name)
		}
	}
	return name
}

// OpenRuleSheet shows the preset picker, a preset or a blank editor.
func (a *App) OpenRuleSheet(id string) { a.openRuleSheet(nil, id) }

// EditRule opens a saved rule, retaining all actions and conditions.
func (a *App) EditRule(id string) {
	if r, ok := a.ruleByID(id); ok {
		a.openRuleSheet(&r, "")
	}
}

// CloseRuleSheet discards the current draft.
func (a *App) CloseRuleSheet() {
	if d := a.ruleAsk; d != nil && !d.busy {
		d.open = false
		a.ruleAsk = nil
		a.sig.ruleOpen.Set(false)
		a.Sync()
	}
}

const (
	customRuleChoice = "_custom"
	importRuleChoice = "_import"
)

func (a *App) openRuleSheet(existing *client.Rule, id string) {
	d := &ruleSheet{open: true, picking: true, match: "all", nameSig: ui.NewSignal(""), text: ui.NewSignal("")}
	if existing != nil {
		d.seed = "rule"
		d.editing = existing.ID
		d.load(existing.Clone())
		if existing.ID == "" {
			d.copyEnabled = new(existing.Enabled)
		}
		if id == importRuleChoice {
			d.jsonMode = true
			d.text.Set(existing.Document().JSON())
		}
	} else if id != "" {
		d.start(id)
	}
	a.ruleAsk = d
	a.Sync()
}

func (d *ruleSheet) load(r outputrule.Rule) {
	d.picking = false
	d.sourceName = r.Name
	d.name = ruleDisplayName(r.Name)
	d.nameSig.Set(d.name)
	d.match = r.Match
	if d.match == "" {
		d.match = "all"
	}
	d.conditions = r.Conditions
	d.actions = r.Actions
	d.tests = r.Tests
}

func defaultRuleAction(p client.RuleProcessor) outputrule.Action {
	act := outputrule.Action{Processor: p.ID, Params: map[string]string{}}
	for _, f := range p.Fields {
		act.Params[f.Key] = f.Default
	}
	return act
}

func (d *ruleSheet) start(id string) {
	d.seed, d.err, d.notice = id, "", ""
	d.copyEnabled = nil
	d.jsonMode = id == importRuleChoice
	d.allRules = false
	d.text.Set("")
	switch id {
	case customRuleChoice, importRuleChoice:
		d.load(outputrule.Rule{Name: locales.RuleCustom()})
		d.seed = "rule"
	default:
		for _, p := range rulePresets() {
			if p.ID == id {
				d.load(p.Document.Rule("", true))
				break
			}
		}
	}
}

func (a *App) rebuildRule(d *ruleSheet) {
	d.layout++
	a.ruleFormChanged(d)
}

// Editing localized default names should not rewrite their shared spelling.
func (d *ruleSheet) draft() outputrule.Rule {
	name := d.name
	if name == ruleDisplayName(d.sourceName) {
		name = d.sourceName
	}
	return outputrule.Rule{ID: d.editing, Name: name, Enabled: true, Match: d.match, Conditions: d.conditions, Actions: d.actions, Tests: d.tests}
}

func (a *App) freeRuleID(seed string) string {
	base := strings.ReplaceAll(seed, "_", "-")
	taken := func(id string) bool {
		rs := a.Store.Server.Rules
		return rs != nil && slices.ContainsFunc(rs.Rules, func(r client.Rule) bool { return r.ID == id })
	}
	id := base
	for i := 2; taken(id); i++ {
		id = fmt.Sprintf("%s-%d", base, i)
	}
	return id
}

func (a *App) ruleDialog() {
	a.ensureSignals()
	ui.Watch(a.sig.ruleOpen.Get, func(open, prev bool) {
		if prev && !open && a.ruleAsk != nil {
			a.ruleAsk.open = false
		}
	})
	ui.Dialog(a.sig.ruleOpen, func(panel ui.Element) {
		c := ui.Current()
		d := a.ruleAsk
		if d == nil {
			return
		}
		ui.OnCleanup(func() {
			c.Post(func() {
				if a.ruleAsk == d && !d.open {
					a.ruleAsk = nil
				}
			})
		})

		wide := func() bool {
			_ = a.sig.revRuleForm.Get()
			return !d.picking && c.Size().Get().Width >= 1110
		}
		panel.Key("rule-sheet").Style(
			style.Width(func() style.Length { return style.Px(pick[float32](wide(), 1060, 700)) }), style.MaxWidth(style.Percent(96)), style.MaxHeight(style.Percent(90)),
			style.Padding(padCard+4), style.Gap(16),
			style.Radius(radiusCard), style.Background(adaptiveInk.Raise),
			style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		isPicking := func() bool {
			_ = a.sig.revRules.Get()
			_ = a.sig.revRuleForm.Get()
			return d.picking
		}
		ui.Row().Style(style.Height(28), style.NoShrink(true), style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Show(func() bool {
				return !isPicking() && d.editing == ""
			}, func() {
				b := ui.ButtonBase().Key("rule-back").Label(locales.ActionBack()).Style(
					style.Width(28), style.Height(28), style.Radius(radiusControl),
					style.Align(style.Center), style.Justify(style.Center),
					style.Cursor(style.CursorPointer),
					style.Hover(style.Background(adaptiveInk.Track)),
				)
				b.OnClick(func() {
					if d.busy {
						return
					}
					d.picking, d.err, d.notice = true, "", ""
					a.Sync()
				})
				b.Children(func() {
					ui.Icon(icBack).Style(style.FontSize(14), style.TextColor(adaptiveInk.Muted))
				})
			})
			ui.Text(func() string {
				_ = a.sig.revRuleForm.Get()
				if d.editing != "" {
					return locales.RuleEditing()
				}
				if !d.picking && d.jsonMode {
					return locales.RuleImport()
				}
				return locales.RuleAddRule()
			}).Style(style.FontSize(15), style.FontWeight(650), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.Grow(1))
			ui.Show(func() bool { return !isPicking() }, func() { a.ruleModeButtons(d) })
		})

		validation := ui.NewMemo(func() *ruleValidation {
			_ = a.sig.revRuleForm.Get()
			return d.validate()
		})
		ui.DynamicOn(isPicking, func(picking bool) {
			if picking {
				ui.ScrollView().Key("rule-picker-scroll").Style(style.Shrink(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
					a.rulePresetGrid(func(id string) { d.start(id); a.rebuildRule(d) })
				})
				return
			}
			ui.DynamicOn(wide, func(split bool) {
				render := func() {
					ui.DynamicOn(func() bool { _ = a.sig.revRuleForm.Get(); return d.jsonMode }, func(raw bool) {
						if raw {
							a.ruleJSONEditor(d)
							return
						}
						ui.ScrollView().Key("rule-sheet-scroll").Style(style.Shrink(1), style.MinHeight(0), style.MinWidth(0), style.Grow(1)).Children(func() {
							ui.Column().Style(style.Padding(3, 4, 3, 3)).Children(func() { a.ruleForm(d) })
						})
					})
					a.ruleLivePreview(d, split, validation.Get)
				}
				if split {
					ui.Row().Style(style.Align(style.Stretch), style.Gap(20), style.Height(542), style.MinHeight(0), style.Shrink(1)).Children(render)
				} else {
					ui.Column().Style(style.Gap(16), style.Height(542), style.MinHeight(0), style.Shrink(1)).Children(render)
				}
			})
		})

		ui.Row().Style(style.NoShrink(true), style.Gap(8), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
			ui.Show(func() bool { return !isPicking() }, func() {
				ui.DynamicOn(func() bool { return validation.Get().empty }, func(empty bool) {
					buttonOff(buttonPlain, locales.RuleCopyJSON(), nil, empty).OnClick(func() {
						if check, err := d.check(); err == nil {
							a.copyRuleText(check.Document.JSON())
						} else if d.jsonMode {
							a.copyRuleText(d.text.Peek())
						} else {
							a.copyRuleText(d.draft().Document().JSON())
						}
					})
				})
			})
			ui.Text(func() string {
				_ = a.sig.revRuleForm.Get()
				if d.err != "" {
					return d.err
				}
				return d.notice
			}).Tooltip(func() string { _ = a.sig.revRuleForm.Get(); return d.err }).Style(style.FontSize(12), style.TextColor(func() style.Color {
				_ = a.sig.revRuleForm.Get()
				return pick(d.err != "", adaptiveInk.Bad, adaptiveInk.Muted)
			}), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			button(buttonPlain, locales.ActionCancel(), nil).OnClick(a.CloseRuleSheet)
			ui.Show(func() bool { return !isPicking() }, func() {
				type saveState struct{ slow, disabled bool }
				ui.DynamicOn(func() saveState {
					v := validation.Get()
					return saveState{a.waited(d.busy, d.since), d.busy || v.empty || v.summary.failed}
				}, func(state saveState) {
					slow := state.slow
					idle := pick(d.editing == "", locales.ActionAdd(), locales.ActionSave())
					saving := pick(d.editing == "", locales.LibraryAddingEllipsis(), locales.FieldSaving())
					verb := pick(slow, saving, idle)
					buttonRooms(buttonPrimary, verb, nil, state.disabled, idle, saving).OnClick(func() {
						a.saveRule(d)
					})
				})
			})
		})
	})
}

func (a *App) ruleLivePreview(d *ruleSheet, split bool, validate func() *ruleValidation) {
	type row struct{ key, before, after string }
	type testRow struct {
		name   string
		passed bool
	}
	type preview struct {
		tests   []testRow
		summary ruleCheckSummary
		match   string
		rows    []row
	}
	result := ui.NewMemoFunc(func() preview {
		_ = a.sig.revRules.Get()
		_ = a.sig.revRuleForm.Get()
		v := validate()
		out := preview{summary: v.summary}
		if v.empty || v.summary.invalid {
			return out
		}
		check := v.result
		for _, tc := range check.Results {
			out.tests = append(out.tests, testRow{name: tc.Name, passed: tc.Passed})
		}
		var base []outputrule.Rule
		if a.Store.Server.Rules != nil {
			base = a.Store.Server.Rules.Rules
		}
		draft := check.Document.Rule(d.editing, true)
		res, err := outputrule.Preview(base, outputrule.PreviewInput{
			DraftRule: &draft, Isolated: !d.allRules, LibraryPathFormat: valueText(a.configVal("download.library_path_format")),
			DisabledTags: strs(a.configVal("download.disabled_tags")),
		})
		if err != nil {
			out.summary = summarizeRuleCheck(check, err)
			return out
		}
		if len(draft.Conditions) > 0 && res.Matched != nil {
			out.match = pick(*res.Matched, locales.RuleMatched(), locales.RuleUnmatched())
		}
		if res.BeforeAlbumFolder != res.AfterAlbumFolder {
			out.rows = append(out.rows, row{locales.RulePreviewFolder(), res.BeforeAlbumFolder, res.AfterAlbumFolder})
		}
		if res.BeforeTrackFile != res.AfterTrackFile {
			out.rows = append(out.rows, row{locales.RulePreviewFile(), res.BeforeTrackFile, res.AfterTrackFile})
		}
		if res.CollisionFolder != "" {
			out.rows = append(out.rows, row{locales.RulePreviewCollision(), "", res.CollisionFolder})
		}
		for _, k := range res.ChangedTags {
			out.rows = append(out.rows, row{k, res.BeforeTags[k], res.AfterTags[k]})
		}
		return out
	}, func(a, b preview) bool {
		return a.summary == b.summary && a.match == b.match && slices.Equal(a.rows, b.rows) && slices.Equal(a.tests, b.tests)
	})
	pane := ui.Column().Style(style.NoShrink(true), style.BorderColor(adaptiveInk.Line), style.Gap(10))
	if split {
		pane.Style(style.Padding(6, 0, 0, 18), style.BorderWidth(0, 0, 0, 1), style.Width(388))
	} else {
		pane.Style(style.Padding(10, 0, 0, 0), style.BorderWidth(1, 0, 0, 0), style.Height(138))
	}
	pane.Children(func() {
		ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
			label(locales.RulePreviewHeading())
			ui.Box().Style(style.Grow(1))
			scope := ui.NewSignal(pick(d.allRules, 1, 0))
			toggle, _ := segmented("rule-preview-scope", scope, []string{locales.RuleCurrent(), locales.RuleCombined()}, nil)
			toggle.OnChange(func() { d.allRules = scope.Peek() == 1; a.Sync() })
		})
		ui.ScrollView().Key("rule-preview-scroll").Style(style.MinHeight(0), style.Shrink(1), style.Grow(1)).Children(func() {
			ui.Column().Style(style.Gap(13)).Children(func() {
				ui.Dynamic(func() {
					s := result.Get()
					ui.Row().Style(style.Height(28), style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(s.summary.status).Tooltip(s.summary.status).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(pick(s.summary.failed, adaptiveInk.Bad, adaptiveInk.Fg)), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.Grow(1))
						if s.summary.detail != "" {
							button(buttonPlain, pick(s.summary.invalid, locales.RuleCopyError(), locales.RuleCopyDiff()), nil).OnClick(func() { a.copyRuleText(s.summary.detail) })
						} else if s.match != "" {
							metaText(s.match, 12)
						}
					})
					if len(s.tests) > 0 {
						ui.Column().Style(style.Gap(5)).Children(func() {
							for _, tc := range s.tests {
								ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
									ui.Icon(pick(tc.passed, icCheck, icWarn)).Style(style.NoShrink(true), style.FontSize(13), style.TextColor(pick(tc.passed, adaptiveInk.OK, adaptiveInk.Bad)))
									ui.Text(tc.name).Tooltip(tc.name).Style(style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.FontSize(12), style.TextColor(adaptiveInk.Fg))
								})
							}
						})
					}
					if s.summary.detail != "" {
						ui.Text(s.summary.detail).Tooltip(s.summary.detail).Style(style.FontSize(12), style.Font(MonoFont), style.TextColor(adaptiveInk.Bad))
					}
					if s.summary.invalid || validate().empty {
						return
					}
					if len(s.rows) == 0 {
						metaText(locales.RulePreviewNoChange(), 12)
						return
					}
					for _, r := range s.rows {
						ui.Column().Style(style.Gap(3)).Children(func() {
							ui.Text(r.key).Tooltip(r.key).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(adaptiveInk.Fg), style.SingleLine(true), style.Ellipsis("…"))
							if r.before != "" {
								mono(r.before, 11.5).Tooltip(r.before).Style(style.TextColor(adaptiveInk.Muted), style.SingleLine(false), style.MaxLines(3), style.Ellipsis("…"))
							}
							after := r.after
							if after == "" {
								after = "—"
							}
							mono(after, 12).Tooltip(after).Style(style.TextColor(adaptiveInk.Fg), style.SingleLine(false), style.MaxLines(3), style.Ellipsis("…"))
						})
					}
				})
			})
		})
	})
}

func (a *App) saveRule(d *ruleSheet) {
	if d.busy {
		return
	}
	check, err := d.check()
	if err != nil {
		d.err = err.Error()
		a.Sync()
		return
	}
	if len(check.Results) > 0 && !check.Verified {
		d.err = locales.RuleTestsFailed()
		a.Sync()
		return
	}
	id := d.editing
	if id == "" {
		id = a.freeRuleID(d.seed)
	}
	text := check.Document.JSON()
	w := client.RuleWrite{Document: &text, CreateOnly: d.editing == "", Enabled: d.copyEnabled}
	sheet := d
	d.busy, d.since, d.err = true, time.Now(), ""
	a.Sync()
	a.Store.PutRule(id, w, func(reason string) {
		sheet.busy = false
		if a.ruleAsk != sheet {
			a.Sync()
			return
		}
		if reason != "" {
			sheet.err = reason
			a.Sync()
			return
		}
		sheet.open = false
		a.ruleAsk = nil
		a.sig.ruleOpen.Set(false)
		a.Sync()
	})
}

func multiChoiceHas(raw, token string) bool {
	for _, part := range strings.Split(raw, ",") {
		if strings.TrimSpace(part) == token {
			return true
		}
	}
	return false
}

func multiChoiceToggle(raw string, order []string, token string) string {
	have := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			have[v] = true
		}
	}
	if have[token] {
		delete(have, token)
	} else {
		have[token] = true
	}
	var out []string
	for _, c := range order {
		if have[c] {
			out = append(out, c)
		}
	}
	return strings.Join(out, ",")
}
