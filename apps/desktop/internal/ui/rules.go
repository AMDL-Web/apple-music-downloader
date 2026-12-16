package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/outputrule"
)

// ruleSnap is the comparable snapshot of one rule row reconciled into rulesStore.
type ruleSnap struct {
	ID        string
	Name      string
	Enabled   bool
	Processor string
	Kind      string
	Summary   string
	Index     int
	Total     int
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
		if p, ok := a.findRuleProcessor(r.Processor); ok {
			kind = p.Kind
		}
		out[i] = ruleSnap{
			ID:        r.ID,
			Name:      r.Name,
			Enabled:   r.Enabled,
			Processor: r.Processor,
			Kind:      kind,
			Summary:   ruleSummaryLine(r),
			Index:     i,
			Total:     total,
		}
	}
	return out
}

// ruleSheet holds the state of the modal sheet that adds or edits a rule.
type ruleSheet struct {
	open      bool
	editing   string // existing rule ID, "" when adding
	processor string // chosen processor ID, "" when picking from catalog
	name      string
	params    map[string]string
	busy      bool
	since     time.Time
	err       string

	nameSig   *ui.Signal[string]
	textSigs  map[string]*ui.Signal[string]
	choiceSig map[string]*ui.Signal[int]
	selectSig map[string]*ui.Signal[string]
}

func (d *ruleSheet) ensureSignals() {
	if d.nameSig == nil {
		d.nameSig = ui.NewSignal(d.name)
	}
	if d.params == nil {
		d.params = map[string]string{}
	}
	if d.textSigs == nil {
		d.textSigs = map[string]*ui.Signal[string]{}
	}
	if d.choiceSig == nil {
		d.choiceSig = map[string]*ui.Signal[int]{}
	}
	if d.selectSig == nil {
		d.selectSig = map[string]*ui.Signal[string]{}
	}
}

func ruleLook(kind string) (*ui.SVG, style.Color) {
	if kind == "tags" {
		return icNote, adaptiveInk.TileSystem
	}
	return icSliders, adaptiveInk.TileDisk
}

func ruleProcessorLabel(id, fallback string) string {
	switch id {
	case outputrule.ProcessorStripAlbumSuffix:
		return locales.RuleProcStripAlbumSuffix()
	case outputrule.ProcessorTextReplace:
		return locales.RuleProcTextReplace()
	case outputrule.ProcessorFormatDateTag:
		return locales.RuleProcFormatDateTag()
	case outputrule.ProcessorTagOnALACDamage:
		return locales.RuleProcTagOnALACDamage()
	case outputrule.ProcessorMapTag:
		return locales.RuleProcMapTag()
	default:
		if fallback != "" {
			return fallback
		}
		return id
	}
}

func ruleFieldLabel(key, fallback string) string {
	switch key {
	case "suffixes":
		return locales.RuleFieldSuffixes()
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
	case "source":
		return locales.RuleFieldSource()
	case "static_value":
		return locales.RuleFieldStaticValue()
	case "target_key":
		return locales.RuleFieldTargetKey()
	case "overwrite":
		return locales.RuleFieldOverwrite()
	default:
		if fallback != "" {
			return fallback
		}
		return key
	}
}

func ruleChoiceLabel(fieldKey, val string) string {
	switch fieldKey {
	case "suffixes":
		switch val {
		case "single":
			return " - Single"
		case "ep":
			return " - EP"
		}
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
		}
	case "overwrite":
		switch val {
		case "if_empty":
			return locales.RuleOverwriteEmpty()
		case "always":
			return locales.RuleOverwriteAlways()
		}
	case "field", "source":
		switch val {
		case "album":
			return "ALBUM"
		case "album_raw":
			return "ALBUM (Apple raw)"
		case "title":
			return "TITLE"
		case "artist":
			return "ARTIST"
		case "album_artist":
			return "ALBUMARTIST"
		case "genre":
			return "GENRE"
		case "date":
			return "DATE"
		case "release_time":
			return "RELEASETIME"
		case "label":
			return "LABEL"
		case "isrc":
			return "ISRC"
		case "upc":
			return "UPC"
		case "copyright":
			return "COPYRIGHT"
		case "codec":
			return "CODEC"
		case "quality":
			return "QUALITY"
		case "alac_broken":
			return "ALACBROKEN"
		case "static":
			return locales.RuleFieldStaticValue()
		}
	}
	return val
}

func ruleSummaryLine(r client.Rule) string {
	proc := ruleProcessorLabel(r.Processor, r.Processor)
	sameAsTitle := strings.EqualFold(strings.TrimSpace(r.Name), proc)
	join := func(detail string) string {
		if sameAsTitle {
			return detail
		}
		return proc + " · " + detail
	}
	switch r.Processor {
	case outputrule.ProcessorStripAlbumSuffix:
		var parts []string
		for _, tok := range strings.Split(r.Params["suffixes"], ",") {
			if tok = strings.TrimSpace(tok); tok != "" {
				parts = append(parts, strings.TrimSpace(ruleChoiceLabel("suffixes", tok)))
			}
		}
		scope := ruleChoiceLabel("apply_to", r.Params["apply_to"])
		if len(parts) > 0 && scope != "" {
			return join(strings.Join(parts, ", ") + " · " + scope)
		}
	case outputrule.ProcessorTextReplace:
		fld := ruleChoiceLabel("field", r.Params["field"])
		scope := ruleChoiceLabel("apply_to", r.Params["apply_to"])
		if pat := r.Params["pattern"]; pat != "" {
			return join(fmt.Sprintf("%s %q · %s", fld, pat, scope))
		}
	case outputrule.ProcessorFormatDateTag:
		if f := r.Params["format"]; f != "" {
			return join("DATE → " + f)
		}
	case outputrule.ProcessorTagOnALACDamage:
		if k := r.Params["tag_key"]; k != "" {
			return join(k + " = " + r.Params["value"])
		}
	case outputrule.ProcessorMapTag:
		src := ruleChoiceLabel("source", r.Params["source"])
		if tgt := r.Params["target_key"]; tgt != "" {
			return join(src + " → " + tgt)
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
	scope := r.Params["apply_to"]
	if scope != outputrule.ApplyBoth && scope != outputrule.ApplyPaths {
		return false
	}
	if r.Processor == outputrule.ProcessorStripAlbumSuffix {
		return true
	}
	if r.Processor == outputrule.ProcessorTextReplace {
		f := r.Params["field"]
		return f == "album" || f == "album_artist"
	}
	return false
}

// rulesList renders Settings -> Processing rules: no redundant master switch
// (empty list means off), balanced processor picker when empty, ordered rule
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
						a.ruleProcessorGrid(func(id string) { a.openRuleSheet(nil, id) })
					})
				}, func() {
					ui.Row().Key("rule-head-row").Style(style.Gap(12), style.Padding(10, 0), style.MinHeight(46), style.Align(style.Center)).Children(func() {
						ui.Text(locales.SettingsNavRules()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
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
		ic, tile := ruleLook(initR.Kind)
		ui.Box().Style(style.Width(30), style.Height(30), style.Radius(radiusInner), style.Background(tile.Alpha(0.16)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Icon(ic).Style(style.FontSize(15), style.TextColor(tile))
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
						if r, ok := a.ruleByID(ruleID); ok {
							a.openRuleSheet(&r, "")
						}
					})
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

func (a *App) ruleProcessorGrid(pickFn func(id string)) {
	catalog := a.ruleCatalogList()
	groups := []struct {
		label string
		kind  string
	}{
		{locales.RuleGroupCleanup(), string(outputrule.KindCleanup)},
		{locales.RuleGroupTags(), string(outputrule.KindTags)},
	}
	ui.Column().Style(style.Gap(14)).Children(func() {
		for _, g := range groups {
			var items []client.RuleProcessor
			for _, p := range catalog {
				if p.Kind == g.kind {
					items = append(items, p)
				}
			}
			if len(items) == 0 {
				continue
			}
			ui.Column().Style(style.Gap(8)).Children(func() {
				label(g.label)
				cols := presetGridCols(len(items))
				ui.Box().Style(style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(8)).Children(func() {
					for _, p := range items {
						proc := p
						ic, tile := ruleLook(proc.Kind)
						title := ruleProcessorLabel(proc.ID, proc.Name)
						b := ui.ButtonBase().Key("rule-proc-"+proc.ID).Label(title).Style(
							style.Height(36), style.Padding(0, 12, 0, 12), style.Gap(8),
							style.Radius(radiusControl), style.Align(style.Center),
							style.Background(adaptiveInk.Raise2), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
							style.Cursor(style.CursorPointer),
							style.Hover(style.Background(adaptiveInk.Track)),
						)
						b.OnClick(func() { pickFn(proc.ID) })
						b.Children(func() {
							ui.Icon(ic).Style(style.FontSize(14), style.TextColor(tile))
							ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
						})
					}
				})
			})
		}
	})
}

// OpenRuleSheet opens the processing-rule editor sheet for processorID (or the
// processor picker when processorID is empty).
func (a *App) OpenRuleSheet(processorID string) {
	a.openRuleSheet(nil, processorID)
}

func (a *App) openRuleSheet(existing *client.Rule, processorID string) {
	d := &ruleSheet{open: true}
	d.ensureSignals()
	if existing != nil {
		d.editing = existing.ID
		d.processor = existing.Processor
		d.name = existing.Name
		for k, v := range existing.Params {
			d.params[k] = v
		}
		a.initRuleSheetControls(d)
	} else if processorID != "" {
		a.chooseRuleProcessor(d, processorID)
	}
	d.nameSig.Set(d.name)
	a.ruleAsk = d
	a.Sync()
}

func (a *App) chooseRuleProcessor(d *ruleSheet, id string) {
	p, ok := a.findRuleProcessor(id)
	if !ok {
		return
	}
	d.processor = p.ID
	d.err = ""
	d.params = map[string]string{}
	for _, f := range p.Fields {
		d.params[f.Key] = f.Default
	}
	if d.editing == "" {
		d.name = ruleProcessorLabel(p.ID, p.Name)
		if d.nameSig != nil {
			d.nameSig.Set(d.name)
		}
	}
	a.initRuleSheetControls(d)
	a.Sync()
}

func (a *App) initRuleSheetControls(d *ruleSheet) {
	d.ensureSignals()
	p, ok := a.findRuleProcessor(d.processor)
	if !ok {
		return
	}
	d.textSigs = map[string]*ui.Signal[string]{}
	d.choiceSig = map[string]*ui.Signal[int]{}
	d.selectSig = map[string]*ui.Signal[string]{}
	for _, f := range p.Fields {
		val, present := d.params[f.Key]
		if !present {
			val = f.Default
			d.params[f.Key] = val
		}
		switch f.Type {
		case string(outputrule.FieldChoice):
			idx := max(0, slices.Index(f.Choices, val))
			d.choiceSig[f.Key] = ui.NewSignal(idx)
			d.selectSig[f.Key] = ui.NewSignal(ruleChoiceLabel(f.Key, f.Choices[idx]))
		case string(outputrule.FieldText):
			d.textSigs[f.Key] = ui.NewSignal(val)
		}
	}
}

func (a *App) freeRuleID(processorID string) string {
	base := strings.ReplaceAll(processorID, "_", "-")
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
		d.ensureSignals()
		panel.Key("rule-sheet").Style(
			style.Width(500), style.MaxHeight(style.Percent(90)),
			style.Padding(padCard+4), style.Gap(16),
			style.Radius(radiusCard), style.Background(adaptiveInk.Raise),
			style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		isPicking := func() bool {
			_ = a.sig.revRules.Get()
			_ = a.sig.revRuleForm.Get()
			return d.processor == "" && d.editing == ""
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
					d.processor, d.err = "", ""
					a.Sync()
				})
				b.Children(func() {
					ui.Icon(icBack).Style(style.FontSize(14), style.TextColor(adaptiveInk.Muted))
				})
			})
			ui.Text(func() string {
				_ = a.sig.revRuleForm.Get()
				if d.editing != "" {
					return d.name
				}
				if p, ok := a.findRuleProcessor(d.processor); ok {
					return ruleProcessorLabel(p.ID, p.Name)
				}
				return locales.RuleAddRule()
			}).Style(style.FontSize(15), style.FontWeight(650), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
		})

		type ruleBodyKey struct {
			picking   bool
			editing   string
			processor string
		}
		ui.ScrollView().Key("rule-sheet-scroll").Style(style.Shrink(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			ui.DynamicOn(func() ruleBodyKey {
				return ruleBodyKey{picking: isPicking(), editing: d.editing, processor: d.processor}
			}, func(bk ruleBodyKey) {
				if bk.picking {
					a.ruleProcessorGrid(func(id string) { a.chooseRuleProcessor(d, id) })
				} else {
					a.ruleForm(d)
				}
			})
		})

		ui.Row().Style(style.NoShrink(true), style.Gap(8), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
			ui.Text(func() string {
				_ = a.sig.revRuleForm.Get()
				return d.err
			}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.MaxLines(2), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
				if d.busy {
					return
				}
				d.open = false
				a.ruleAsk = nil
				a.sig.ruleOpen.Set(false)
				a.Sync()
			})
			ui.Show(func() bool { return !isPicking() }, func() {
				slowFn := func() bool {
					_ = a.sig.revRuleForm.Get()
					return a.waited(d.busy, d.since)
				}
				ui.DynamicOn(slowFn, func(slow bool) {
					idle := pick(d.editing == "", locales.ActionAdd(), locales.ActionSave())
					saving := pick(d.editing == "", locales.LibraryAddingEllipsis(), locales.FieldSaving())
					verb := pick(slow, saving, idle)
					buttonRooms(buttonPrimary, verb, nil, slow, idle, saving).OnClick(func() {
						a.saveRule(d)
					})
				})
			})
		})
	})
}

func (a *App) ruleForm(d *ruleSheet) {
	d.ensureSignals()
	p, ok := a.findRuleProcessor(d.processor)
	if !ok {
		return
	}
	formLabel := func(s string) {
		ui.Text(s).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(adaptiveInk.Muted))
	}
	ui.Column().Style(style.Gap(12)).Children(func() {
		ui.Column().Style(style.Gap(5)).Children(func() {
			formLabel(locales.RuleName())
			in := field("rule-name", d.nameSig, ruleProcessorLabel(p.ID, p.Name), true)
			in.OnChange(func() {
				d.name = d.nameSig.Peek()
				a.Sync()
			})
		})
		for _, pf := range p.Fields {
			f := pf
			renderField := func() {
				ui.Column().Key("rf-" + f.Key).Style(style.Gap(5)).Children(func() {
					formLabel(ruleFieldLabel(f.Key, f.Label))
					key := "rule-" + p.ID + "-" + f.Key
					switch f.Type {
					case string(outputrule.FieldMultiChoice):
						ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
							for _, ch := range f.Choices {
								tok := ch
								choiceChip(key+"-"+tok, ruleChoiceLabel(f.Key, tok), func() bool {
									_ = a.sig.revRuleForm.Get()
									return multiChoiceHas(d.params[f.Key], tok)
								}, func() {
									d.params[f.Key] = multiChoiceToggle(d.params[f.Key], f.Choices, tok)
									d.err = ""
									a.Sync()
								})
							}
						})
					case string(outputrule.FieldChoice):
						if len(f.Choices) <= 4 {
							chSig := d.choiceSig[f.Key]
							if chSig == nil {
								idx := max(0, slices.Index(f.Choices, d.params[f.Key]))
								chSig = ui.NewSignal(idx)
								d.choiceSig[f.Key] = chSig
							}
							labels := make([]string, len(f.Choices))
							for i, ch := range f.Choices {
								labels[i] = ruleChoiceLabel(f.Key, ch)
							}
							ui.Row().Children(func() {
								track, _ := segmented(key, chSig, labels, nil)
								track.OnChange(func() {
									idx := chSig.Peek()
									if idx >= 0 && idx < len(f.Choices) {
										d.params[f.Key] = f.Choices[idx]
										d.err = ""
										a.Sync()
									}
								})
							})
						} else {
							selSig := d.selectSig[f.Key]
							if selSig == nil {
								selSig = ui.NewSignal(ruleChoiceLabel(f.Key, d.params[f.Key]))
								d.selectSig[f.Key] = selSig
							}
							sel := ui.SelectBase(selSig)
							trigger := sel.Trigger.Key(key).Label(ruleFieldLabel(f.Key, f.Label)).Style(
								style.Width(style.Fill), style.Height(32), style.Padding(0, 10, 0, 10), style.Gap(8),
								style.Radius(radiusControl), style.Background(adaptiveInk.Raise2), style.BorderWidth(1),
								style.BorderColor(func() style.Color {
									if sel.Open() {
										return adaptiveInk.Accent
									}
									return adaptiveInk.Line2
								}),
								style.Align(style.Center), style.Justify(style.SpaceBetween),
								style.Cursor(style.CursorPointer),
							)
							trigger.Children(func() {
								ui.Text(selSig).Style(style.FontSize(12.5), style.SingleLine(true))
								ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
							})
							sel.Popup(func(panel ui.Element) {
								panel.Style(
									style.MinWidth(220), style.Padding(padControl), style.Gap(1),
									style.Radius(radiusMenu), style.Background(adaptiveInk.Raise2),
									style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
									style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
								)
								for _, ch := range f.Choices {
									lbl := ruleChoiceLabel(f.Key, ch)
									styleSelectItem(sel.Item(lbl), lbl, func() bool { return selSig.Get() == lbl })
								}
							})
							trigger.OnChange(func() {
								chosen := selSig.Peek()
								for _, ch := range f.Choices {
									if ruleChoiceLabel(f.Key, ch) == chosen {
										d.params[f.Key] = ch
										d.err = ""
										break
									}
								}
								a.Sync()
							})
						}
					default:
						tSig := d.textSigs[f.Key]
						if tSig == nil {
							tSig = ui.NewSignal(d.params[f.Key])
							d.textSigs[f.Key] = tSig
						}
						in := field(key, tSig, f.Placeholder, true)
						in.OnChange(func() {
							d.params[f.Key] = tSig.Peek()
							d.err = ""
							a.Sync()
						})
					}
				})
			}
			if f.ShowWhen != nil {
				sw := *f.ShowWhen
				ui.Show(func() bool {
					_ = a.sig.revRuleForm.Get()
					return d.params[sw.Key] == sw.Value
				}, func() {
					ui.Column().Style(a.revealMotion()).Children(renderField)
				})
			} else {
				renderField()
			}
		}

		// Live instant preview (pure Go outputrule.Preview — 0ms latency, no nested boxes).
		a.ruleLivePreview(d)
	})
}

func (a *App) ruleLivePreview(d *ruleSheet) {
	type previewSnap struct {
		err        string
		beforeDir  string
		afterDir   string
		beforeFile string
		afterFile  string
		collDir    string
		pathChg    bool
		affectsAl  bool
		tagsKey    string
		tags       [][2]string
	}
	compute := func() previewSnap {
		_ = a.sig.revRules.Get()
		_ = a.sig.revRuleForm.Get()
		var base []outputrule.Rule
		if rs := a.Store.Server.Rules; rs != nil {
			for _, r := range rs.Rules {
				base = append(base, outputrule.Rule{
					ID: r.ID, Name: r.Name, Enabled: r.Enabled,
					Processor: r.Processor, Params: r.Params,
				})
			}
		}
		params := make(map[string]string, len(d.params))
		for k, v := range d.params {
			params[k] = v
		}
		draft := outputrule.Rule{
			ID: d.editing, Name: d.name, Enabled: true,
			Processor: d.processor, Params: params,
		}
		res, err := outputrule.Preview(base, outputrule.PreviewInput{DraftRule: &draft})
		if err != nil {
			return previewSnap{err: err.Error()}
		}
		var tags [][2]string
		var sb strings.Builder
		for _, k := range res.ChangedTags {
			v := res.AfterTags[k]
			tags = append(tags, [2]string{k, v})
			sb.WriteString(k)
			sb.WriteByte('=')
			sb.WriteString(v)
			sb.WriteByte(';')
		}
		return previewSnap{
			beforeDir:  res.BeforeAlbumFolder,
			afterDir:   res.AfterAlbumFolder,
			beforeFile: res.BeforeTrackFile,
			afterFile:  res.AfterTrackFile,
			collDir:    res.CollisionFolder,
			pathChg:    res.PathChanged,
			affectsAl:  res.AffectsAlbumPath,
			tagsKey:    sb.String(),
			tags:       tags,
		}
	}
	type previewKey struct {
		err, beforeDir, afterDir, beforeFile, afterFile, collDir, tagsKey string
		pathChg, affectsAl                                                bool
	}
	// Reserve a stable preview box height so typing patterns never jumps the
	// form fields above or the action buttons below.
	ui.Column().Style(style.Padding(10, 0, 0, 0), style.BorderWidth(1, 0, 0, 0), style.BorderColor(adaptiveInk.Line), style.Gap(6)).Children(func() {
		label(locales.RulePreviewHeading())
		ui.ScrollView().Key("rule-preview-scroll").Style(style.Height(104), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Gap(5)).Children(func() {
				ui.DynamicOn(func() previewKey {
					s := compute()
					return previewKey{s.err, s.beforeDir, s.afterDir, s.beforeFile, s.afterFile, s.collDir, s.tagsKey, s.pathChg, s.affectsAl}
				}, func(_ previewKey) {
					s := compute()
					if s.err != "" {
						ui.Text(s.err).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Bad), style.MaxLines(2), style.Ellipsis("…"))
						return
					}
					folderChg := s.beforeDir != s.afterDir
					fileChg := s.beforeFile != "" && s.afterFile != "" && s.beforeFile != s.afterFile
					if !folderChg && !fileChg && len(s.tags) == 0 && !s.affectsAl {
						metaText(locales.RulePreviewNoChange(), 11.5)
						return
					}
					if folderChg {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							metaText(locales.RulePreviewFolder(), 11.5).Style(style.Width(96), style.NoShrink(true))
							mono(s.afterDir, 11.5).Style(style.TextColor(adaptiveInk.Fg), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						})
					}
					if fileChg {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							metaText(locales.RulePreviewFile(), 11.5).Style(style.Width(96), style.NoShrink(true))
							mono(s.afterFile, 11.5).Style(style.TextColor(adaptiveInk.Fg), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						})
					}
					if s.affectsAl && s.collDir != "" {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							metaText(locales.RulePreviewCollision(), 11.5).Style(style.Width(96), style.NoShrink(true))
							mono(s.collDir, 11.5).Style(style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						})
					}
					for i, kv := range s.tags {
						if i >= 4 {
							break
						}
						ui.Row().Key("pt-"+kv[0]).Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							mono(kv[0], 11).Style(style.Width(96), style.NoShrink(true), style.TextColor(adaptiveInk.Muted))
							mono(kv[1], 11.5).Style(style.TextColor(adaptiveInk.Fg), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						})
					}
					if s.affectsAl {
						ui.Text(locales.RuleCollisionNote()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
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
	id := d.editing
	if id == "" {
		id = a.freeRuleID(d.processor)
	}
	name := strings.TrimSpace(d.name)
	proc := d.processor
	params := make(map[string]string, len(d.params))
	for k, v := range d.params {
		params[k] = v
	}
	enabled := true
	if d.editing != "" {
		if existing, ok := a.ruleByID(d.editing); ok {
			enabled = existing.Enabled
		}
	}
	w := client.RuleWrite{
		Name:      &name,
		Enabled:   &enabled,
		Processor: &proc,
		Params:    params,
	}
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
