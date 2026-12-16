package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/outputrule"
)

func ruleConditionLabel(key string) string {
	switch key {
	case "album":
		return locales.RuleAlbumTitle()
	case "title":
		return locales.RuleTrackTitle()
	case "artist":
		return locales.RuleFieldArtist()
	case "album_artist":
		return locales.RuleFieldAlbumArtist()
	case "genre":
		return locales.RuleGenre()
	case "release_date":
		return locales.RuleDate()
	case "release_year":
		return locales.RuleYear()
	case "album_id":
		return "Album ID"
	case "artist_count":
		return locales.RuleArtistCount()
	case "album_artist_count":
		return locales.RuleAlbumArtistCount()
	case "codec":
		return locales.RuleCodec()
	case "quality":
		return locales.RuleQuality()
	case "alac_status":
		return locales.RuleALACStatus()
	case "alac_broken":
		return "ALACBROKEN"
	case "bad_frames":
		return locales.RuleBadFrames()
	case "bit_depth":
		return locales.RuleBitDepth()
	case "sample_rate":
		return locales.RuleRate()
	case "label":
		return locales.RuleLabel()
	case "composer":
		return locales.RuleComposer()
	case "eq":
		return locales.RuleOpEqual()
	case "ne":
		return locales.RuleOpNotEqual()
	case "contains":
		return locales.RuleOpContains()
	case "prefix":
		return locales.RuleOpPrefix()
	case "suffix":
		return locales.RuleOpSuffix()
	case "regex":
		return locales.RuleModeRegex()
	case "empty":
		return locales.RuleOpEmpty()
	case "not_empty":
		return locales.RuleOpNotEmpty()
	case "gt":
		return locales.RuleOpGreater()
	case "lt":
		return locales.RuleOpLess()
	}
	return strings.ToUpper(key)
}

// Editing text and updating the preview must preserve focus, selection and
// scroll position. Rebuild the lists only on structural edits.
func (a *App) ruleForm(d *ruleSheet) {
	ui.Column().Style(style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
			ruleFieldTitle(locales.RuleName())
			in := field("rule-name", d.nameSig, locales.RuleName(), false)
			in.OnChange(func() { d.name = d.nameSig.Peek(); a.ruleFormChanged(d) })
		})
		ui.DynamicOn(func() int { _ = a.sig.revRuleForm.Get(); return d.layout }, func(_ int) {
			a.ruleConditions(d)
			a.ruleActions(d)
		})
	})
}

func (a *App) ruleFormChanged(d *ruleSheet) {
	d.err, d.notice = "", ""
	a.Sync()
}

func ruleFieldTitle(text string) {
	ui.Text(text).Style(style.Width(124), style.NoShrink(true), style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
}

func ruleSection(title string, build func()) {
	ui.Row().Style(style.Gap(8), style.Height(40), style.Align(style.Center), style.BorderWidth(1, 0, 0, 0), style.BorderColor(adaptiveInk.Line), style.Padding(8, 0, 0, 0)).Children(func() {
		ui.Text(title).Style(style.FontSize(13), style.FontWeight(650), style.Grow(1))
		build()
	})
}

func (a *App) ruleConditions(d *ruleSheet) {
	ruleSection(locales.RuleConditions(), func() {
		if len(d.conditions) == 0 {
			metaText(locales.RuleAlways(), 12)
		}
		if len(d.conditions) > 1 {
			match := ui.NewSignal(pick(d.match == "any", 1, 0))
			selector, _ := segmented("rule-match", match, []string{locales.RuleAll(), locales.RuleAny()}, nil)
			selector.OnChange(func() { d.match = pick(match.Peek() == 1, "any", "all"); a.ruleFormChanged(d) })
		}
		button(buttonPlain, locales.RuleAddCondition(), icPlus).Key("rule-add-condition").OnClick(func() {
			d.conditions = append(d.conditions, outputrule.Condition{Field: "album", Op: "contains"})
			a.rebuildRule(d)
		})
	})
	for i := range d.conditions {
		c := &d.conditions[i]
		key := fmt.Sprintf("rule-condition-%d", i)
		ui.Row().Key(key).Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ruleSelect(key+"-field", locales.RuleFieldTargetField(), c.Field, outputrule.ConditionFields, ruleConditionLabel, func(v string) {
				c.Field = v
				a.ruleFormChanged(d)
			}).Style(style.Width(205), style.NoShrink(true))
			ruleSelect(key+"-op", locales.RuleFieldMatchMode(), c.Op, outputrule.ConditionOps, ruleConditionLabel, func(v string) {
				c.Op = v
				if v == "empty" || v == "not_empty" {
					c.Value = ""
				}
				a.rebuildRule(d)
			}).Style(style.Width(152), style.NoShrink(true))
			if c.Op == "empty" || c.Op == "not_empty" {
				ui.Box().Style(style.Grow(1))
			} else {
				val := ui.NewSignal(c.Value)
				box, in := fieldBox(key+"-value", val, locales.RuleFieldValue(), true)
				box.Style(style.Shrink(1), style.MinWidth(0))
				in.OnChange(func() { c.Value = val.Peek(); a.ruleFormChanged(d) })
			}
			ruleIcon(key+"-remove", fmt.Sprintf("%s · %s %d", locales.ActionRemove(), locales.RuleConditions(), i+1), icMinus, false, func() {
				d.conditions = slices.Delete(d.conditions, i, i+1)
				a.rebuildRule(d)
			})
		})
	}
}

func ruleIcon(key, title string, ic *ui.SVG, disabled bool, fn func()) {
	ui.ButtonBase().Key(key).Label(title).Tooltip(title).Disabled(disabled).Style(
		style.Width(26), style.Height(26), style.Radius(radiusControl),
		style.Align(style.Center), style.Justify(style.Center),
		style.Cursor(pick(disabled, style.CursorDefault, style.CursorPointer)),
		style.Opacity(pick[float32](disabled, 0.3, 1)), style.Hover(style.Background(adaptiveInk.Track)),
	).OnClick(fn).Children(func() { ui.Icon(ic).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted)) })
}

func (a *App) ruleActions(d *ruleSheet) {
	ruleSection(locales.RuleActions(), func() {
		button(buttonPlain, locales.RuleAddAction(), icPlus).Key("rule-add-action").PopoverMenuButton(func(m *ui.Menu) {
			tagsOnly := slices.ContainsFunc(d.conditions, func(c outputrule.Condition) bool { return !outputrule.IsOutputField(c.Field) })
			track := slices.ContainsFunc(d.conditions, func(c outputrule.Condition) bool { return slices.Contains(outputrule.TrackFields, c.Field) })
			for _, p := range a.ruleCatalogList() {
				m.Item(ruleProcessorLabel(p.ID, p.Name)).OnClick(func() {
					initial := map[string]string{}
					if tagsOnly && p.Stage == string(outputrule.StageTarget) {
						initial["field"] = outputrule.FieldTag
					}
					fillRuleDefaults(p, initial)
					act := outputrule.Action{Processor: p.ID, Params: initial}
					if track && act.AffectsAlbumFolder() {
						if act.Processor == outputrule.ProcessorJoin {
							act.Params["targets"] = "artist"
						} else {
							act.Params["apply_to"] = outputrule.ApplyTags
						}
					}
					d.actions = append(d.actions, act)
					a.orderRuleActions(d)
				})
			}
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: style.End}})
	})
	for i, act := range d.actions {
		p, _ := a.findRuleProcessor(act.Processor)
		title := ruleProcessorLabel(act.Processor, p.Name)
		key := fmt.Sprintf("rule-action-%d-%s", i, act.Processor)
		ui.Column().Key(key).Style(style.Gap(8)).Children(func() {
			ui.Row().Style(style.Gap(5), style.Height(26), style.Align(style.Center)).Children(func() {
				ui.Text(fmt.Sprintf("%d. %s", i+1, title)).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
				if len(d.actions) > 1 {
					move := func(delta int, ic *ui.SVG, aria string) {
						j := i + delta
						blocked := j < 0 || j >= len(d.actions) || d.actions[j].IsTag() != act.IsTag()
						ruleIcon(fmt.Sprintf("%s-move-%d", key, delta), aria, ic, blocked, func() {
							if !blocked {
								d.actions[i], d.actions[j] = d.actions[j], d.actions[i]
								a.rebuildRule(d)
							}
						})
					}
					move(-1, icChevronUp, locales.RuleMoveUp(title))
					move(1, icChevron, locales.RuleMoveDown(title))
				}
				ruleIcon(key+"-remove", locales.ActionRemove()+" · "+title, icMinus, false, func() {
					d.actions = slices.Delete(d.actions, i, i+1)
					a.rebuildRule(d)
				})
			})
			for _, f := range p.Fields {
				build := func() { a.ruleActionField(d, i, key, p, f, act.Params) }
				if f.ShowWhen == nil {
					build()
					continue
				}
				ui.Show(func() bool {
					_ = a.sig.revRuleForm.Get()
					return f.ShowWhen.Visible(act.Params)
				}, build)
			}
		})
	}
}

// Keep relative order within each stage, including when a user switches
// between an output field and a final tag halfway through a rule.
func (a *App) orderRuleActions(d *ruleSheet) {
	slices.SortStableFunc(d.actions, func(left, right outputrule.Action) int {
		if left.IsTag() == right.IsTag() {
			return 0
		}
		if left.IsTag() {
			return 1
		}
		return -1
	})
	a.rebuildRule(d)
}

func (a *App) ruleActionField(d *ruleSheet, index int, prefix string, p client.RuleProcessor, f client.RuleField, params map[string]string) {
	key := prefix + "-" + f.Key
	title := ruleFieldLabel(f.Key, f.Label)
	update := func(v string) {
		wasTag := d.actions[index].IsTag()
		params[f.Key] = v
		if f.Key == "field" {
			fillRuleDefaults(p, params)
			// Only a change of stage can move a step or change its neighbours' controls.
			if len(d.actions) > 1 && d.actions[index].IsTag() != wasTag {
				a.orderRuleActions(d)
				return
			}
		}
		a.ruleFormChanged(d)
	}
	row := ui.Row().Key(key+"-row").Style(style.Gap(10), style.Align(style.Center))
	if f.ShowWhen != nil {
		if f.Key == "mode" || f.Key == "on_empty" {
			row.Style(a.revealMotion())
		} else {
			row.Style(style.Height(32))
			if a.PageMotion {
				c := ui.Current()
				row.Style(style.Dynamic(func() style.Attr {
					_ = a.sig.revTune.Get()
					if c.Preferences().ReduceMotion {
						return style.Attr{}
					}
					return a.scaledAttr(stageBlurEnterFadeAttr, stageSwitchEnterTransition, style.Enter(fadePresenceGone), style.Exit(searchExitBlur))
				}))
			}
		}
	}
	row.Children(func() {
		ruleFieldTitle(title)
		switch f.Type {
		case string(outputrule.FieldMultiChoice):
			for _, tok := range f.Choices {
				choiceChip(key+"-"+tok, ruleChoiceLabel(f.Key, tok), func() bool {
					_ = a.sig.revRuleForm.Get()
					return multiChoiceHas(params[f.Key], tok)
				}, func() { update(multiChoiceToggle(params[f.Key], f.Choices, tok)) })
			}
		case string(outputrule.FieldChoice):
			name := func(v string) string { return ruleChoiceLabel(f.Key, v) }
			if len(f.Choices) <= 4 {
				idx := ui.NewSignal(max(0, slices.Index(f.Choices, params[f.Key])))
				labels := make([]string, len(f.Choices))
				for i, ch := range f.Choices {
					labels[i] = name(ch)
				}
				// Finish the selection in one pass with the destination rows.
				track, _ := segmentedWithMotion(key, idx, labels, labels, nil, nil, ui.Animation{Duration: switchIn.Duration, Ease: ui.EaseOut})
				track.OnChange(func() {
					if i := idx.Peek(); i >= 0 && i < len(f.Choices) {
						update(f.Choices[i])
					}
				})
			} else {
				ruleSelect(key, title, params[f.Key], f.Choices, name, update).Style(style.Grow(1))
			}
		default:
			v := ui.NewSignal(params[f.Key])
			box, in := fieldBox(key, v, f.Placeholder, true)
			box.Style(style.MinWidth(0), style.Shrink(1))
			in.Label(title)
			in.OnChange(func() { update(v.Peek()) })
			if f.Key == "template" {
				ruleVariables(key, in, d.actions[index])
			}
		}
	})
}

func ruleVariables(key string, in *ui.TextInputElement, action outputrule.Action) {
	button(buttonPlain, locales.FieldVariables(), icPlus).Key(key+"-insert").PopoverMenuButton(func(m *ui.Menu) {
		add := func(menu *ui.Menu, name string) {
			token := "{" + name + "}"
			menu.Item(token).OnClick(func() {
				start, end := in.TextSelection()
				in.ReplaceText(start, end, token)
				in.Focus()
			})
		}
		var extra []string
		for _, k := range outputrule.TemplateFields {
			if action.AffectsAlbumFolder() && slices.Contains(outputrule.TrackFields, strings.TrimSuffix(k, "_raw")) {
				continue
			}
			if !outputrule.IsOutputField(k) {
				if action.IsTag() {
					extra = append(extra, k)
				}
				continue
			}
			if strings.HasSuffix(k, "_raw") {
				extra = append(extra, k)
				continue
			}
			add(m, k)
		}
		m.Submenu(locales.ActionMoreActions(), func(sub *ui.Menu) {
			for _, k := range extra {
				add(sub, k)
			}
		})
	}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: style.End}})
}

func ruleSelect(key, title, value string, options []string, name func(string) string, change func(string)) ui.Element {
	v := ui.NewSignal(value)
	sel := ui.SelectBase(v)
	trigger := sel.Trigger.Key(key).Label(title).Style(
		style.Height(32), style.Padding(0, 10, 0, 10), style.Gap(8),
		style.Radius(radiusControl), style.Background(adaptiveInk.Raise2), style.BorderWidth(1),
		style.BorderColor(func() style.Color {
			if sel.Open() {
				return adaptiveInk.Accent
			}
			return adaptiveInk.Line2
		}),
		style.Align(style.Center), style.Justify(style.SpaceBetween), style.Cursor(style.CursorPointer))
	trigger.Children(func() {
		ui.Text(func() string { return name(v.Get()) }).Style(style.FontSize(12.5), style.SingleLine(true), style.Shrink(1), style.Ellipsis("…"))
		ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
	})
	sel.Popup(func(panel ui.Element) {
		panel.Style(style.MinWidth(210), style.Padding(padControl), style.Gap(1), style.Radius(radiusMenu), style.Background(adaptiveInk.Raise2), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}))
		for _, o := range options {
			styleSelectItem(sel.Item(o), name(o), func() bool { return v.Get() == o })
		}
	})
	trigger.OnChange(func() { change(v.Peek()) })
	return trigger
}
