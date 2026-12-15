package ui

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// fieldEdit is what Settings remembers about the fields between frames.
type fieldEdit struct {
	// text is what a text field shows while it differs from the saved
	// value; focus names the fields that had the keyboard last frame.
	text  map[string]string
	focus map[string]bool
	// errs is why a value was not sent, by key.
	errs map[string]string
	// custom names the selects showing their Custom… box.
	custom map[string]bool
	// confirm is the change its dialog asks about, or nil.
	confirm    *pendingChange
	confirmSig *ui.Signal[bool]
}

// pendingChange is a change that waits for its dialog's confirmation.
type pendingChange struct {
	title, body, verb string
	// detail is the new value, shown under the body.
	detail string
	danger bool
	apply  func()
	// open is the dialog's: Escape and a click beside it clear it too.
	open bool
}

// openConfirm opens the confirmation dialog for pc.
func (a *App) openConfirm(pc *pendingChange) {
	e := &a.set.edit
	e.init()
	pc.open = true
	e.confirm = pc
	e.confirmSig.Set(true)
	a.Sync()
}

// confirmField asks before f takes value: a downloads folder or file names
// that tracks saved under the old one are not found by.
func (a *App) confirmField(f *configField, value string) {
	e := &a.set.edit
	e.init()
	e.text[f.key] = value
	pc := &pendingChange{detail: value, open: true,
		title: locales.FieldConfirmNamesTitle(), verb: locales.FieldConfirmNamesVerb(),
		body: locales.FieldConfirmNamesBody()}
	if f.kind == fieldPath {
		pc.title, pc.verb = locales.FieldConfirmFolderTitle(), locales.FieldConfirmFolderVerb()
		pc.body = locales.FieldConfirmFolderBody()
	}
	pc.apply = func() {
		delete(e.text, f.key)
		a.Store.SetConfig(f.key, value)
	}
	a.openConfirm(pc)
}

// confirmMoveTempDir asks before updating download.temp_dir to a suggested
// same-volume folder.
func (a *App) confirmMoveTempDir(target string) {
	e := &a.set.edit
	e.init()
	a.openConfirm(&pendingChange{
		title:  locales.StorageConfirmMoveTitle(),
		body:   locales.StorageConfirmMoveBody(),
		verb:   locales.StorageConfirmMoveVerb(),
		detail: target,
		open:   true,
		apply: func() {
			delete(e.text, "download.temp_dir")
			a.Store.SetConfig("download.temp_dir", target)
		},
	})
}

func (e *fieldEdit) init() {
	if e.text == nil {
		e.text, e.focus, e.errs, e.custom = map[string]string{}, map[string]bool{}, map[string]string{}, map[string]bool{}
	}
	if e.confirmSig == nil {
		e.confirmSig = ui.NewSignal(e.confirm != nil && e.confirm.open)
	}
}

// valueText writes a configuration value as a field shows it.
func valueText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// strs is a list value as strings: as the server sends it, or as a change
// waiting for its answer holds it.
func strs(v any) []string {
	if l, ok := v.([]string); ok {
		return l
	}
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		out = append(out, valueText(x))
	}
	return out
}

// fieldOff reports a field that applies only while another value allows
// it: shown dimmed, never hidden, so the section keeps its height.
func (a *App) fieldOff(f *configField) bool {
	switch f.key {
	case "download.alac_max_sample_rate", "download.alac_max_bit_depth", "download.lossless_format":
		return !slices.Contains(strs(a.configVal("download.quality_priority")), "alac")
	case "download.alac_escape_repair":
		on, _ := a.configVal("download.check_integrity").(bool)
		return !on
	case "download.embed_cover_size", "download.embed_cover_format":
		on, _ := a.configVal("download.embed_cover").(bool)
		return !on
	case "download.motion_cover_quality":
		return len(strs(a.configVal("download.motion_cover_files"))) == 0
	case "download.lyrics_timing", "download.lyrics_extras":
		on, _ := a.configVal("download.embed_lyrics").(bool)
		override := "download.lyrics_file_timing"
		if f.key == "download.lyrics_extras" {
			override = "download.lyrics_file_extras"
		}
		return !on && (!slices.Contains(strs(a.configVal("download.lyrics_files")), "lrc") || valueText(a.configVal(override)) != "")
	case "download.lyrics_file_timing", "download.lyrics_file_extras":
		return !slices.Contains(strs(a.configVal("download.lyrics_files")), "lrc")
	case "library_sync.interval_minutes":
		on, _ := a.configVal("library_sync.enabled").(bool)
		return !on
	}
	return false
}

// fieldHidden reports a field that has nothing to set now. The storefront
// applies only while no account is known, so it shows only once the
// accounts list is read and empty, together with the sign-in.
func (a *App) fieldHidden(f *configField) bool {
	if f.key == "catalog.default_storefront" {
		sv := &a.Store.Server
		return sv.Wrapper == nil || sv.Accounts == nil || len(sv.Accounts) > 0
	}
	return false
}

// lockLabel returns the short badge text for an override lock source.
func lockLabel(src string) string {
	switch src {
	case "file":
		return "config.yaml"
	case "env":
		return "env"
	case "cli":
		return "CLI"
	default:
		return src
	}
}

// lockTooltip explains why a field is locked and how to unlock it.
func lockTooltip(src string) string {
	switch src {
	case "file":
		return locales.SettingsLockedTooltipFile()
	case "env":
		return locales.SettingsLockedTooltipEnv()
	case "cli":
		return locales.SettingsLockedTooltipCLI()
	default:
		return ""
	}
}

// lockChip renders the read-only source chip shown beside a locked field's label.
func lockChip(src string) {
	row := ui.Row().Style(style.NoShrink(true), style.Gap(4), style.Align(style.Center))
	if tip := lockTooltip(src); tip != "" {
		row = row.Tooltip(tip)
	}
	row.Children(func() {
		ui.Icon(icLock).Style(style.FontSize(11), style.TextColor(adaptiveInk.Faint))
		mono(lockLabel(src), 10.5).Style(style.TextColor(adaptiveInk.Faint))
	})
}

// fieldRow is one field: its label, and its help where it has one, on the
// left, the control on the right, or under them for the wide ones.
func (a *App) fieldRow(f *configField) {
	c := ui.Current()
	a.ensureSignals()
	a.set.edit.init()
	cf := &a.Store.Config
	lockedBy := func() string {
		_ = a.sig.revConfig.Get()
		return cf.LockedBy(f.key)
	}
	off := a.controlOff(f)
	wide := f.kind == fieldPath || f.kind == fieldTemplate || f.kind == fieldText || f.kind == fieldToken || f.kind == fieldList
	row := ui.Column().Key(f.key).Style(
		style.Gap(10), style.Padding(12, 0, 12, 0),
		ui.LiveOpacity(func() float32 {
			if off() {
				return 0.45
			}
			return 1
		}),
	)
	row.Children(func() {
		var header ui.Element
		var expanded *ui.Signal[bool]
		if f.kind == fieldTags {
			expanded = ui.NewSignal(false)
			header = ui.ButtonBase().Label(f.Label()).Checked(expanded.Get).OnClick(func() {
				expanded.Set(!expanded.Peek())
			}).Style(style.Cursor(style.CursorPointer), style.Width(style.Fill))
		} else {
			header = ui.Row()
		}
		header.Style(style.Gap(16), style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(3)).Children(func() {
				help := f.Help()
				renderProbe := func() {
					type probeRowKey struct {
						hasProbe  bool
						succeeded bool
						latency   int64
						detail    string
						err       string
					}
					ui.DynamicOn(func() probeRowKey {
						_ = a.sig.revConfig.Get()
						_ = a.sig.revSettingsForm.Get()
						curVal := valueText(a.configVal(f.key))
						if draft, edited := a.set.edit.text[f.key]; edited {
							curVal = draft
						}
						if p, ok := cf.Probes[f.key]; ok && p.Done && p.Value == curVal {
							return probeRowKey{
								hasProbe:  true,
								succeeded: p.Succeeded,
								latency:   p.LatencyMS,
								detail:    p.Detail,
								err:       p.Err,
							}
						}
						return probeRowKey{}
					}, func(pk probeRowKey) {
						if !pk.hasProbe {
							return
						}
						if pk.succeeded {
							msg := strconv.FormatInt(pk.latency, 10) + " ms"
							if pk.detail != "" {
								msg += " · " + pk.detail
							}
							ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Tooltip(msg).Children(func() {
								ui.Icon(icCheck).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.OK), style.NoShrink(true))
								ui.Text(msg).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.OK), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
							})
							return
						}
						ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Tooltip(pk.err).Children(func() {
							ui.Icon(icCross).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Bad), style.NoShrink(true))
							ui.Text(pk.err).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Bad), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.MinWidth(0))
						})
					})
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(f.Label()).Style(style.FontSize(13), style.FontWeight(600), style.NoShrink(true))
					ui.DynamicOn(lockedBy, func(src string) {
						if src != "" {
							lockChip(src)
						}
					})
					// A save that lands quickly shows nothing: the word would
					// only flash.
					ui.Show(func() bool {
						_ = a.sig.revConfig.Get()
						since, ok := cf.SavingFor(f.key, c.Now())
						if !ok {
							return false
						}
						return a.waited(true, c.Now().Add(-since))
					}, func() {
						ui.Text(locales.FieldSaving()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
					})
					if f.probeTarget != "" {
						renderProbe()
					}
				})
				if f.key == "download.downloads_dir" || f.key == "download.temp_dir" {
					a.folderState(f.key)
				} else if f.key == mediaCDNAutoKey {
					ui.Text(a.mediaCDNAutoHelp).Tooltip(a.mediaCDNAutoHelp).Style(
						style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.LineHeight(1.45),
						style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0))
				} else if f.helpValFn != nil {
					ui.Text(func() string {
						return f.helpValFn(a.configVal(f.key))
					}).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.LineHeight(1.45))
				} else if help != "" {
					ui.Text(help).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.LineHeight(1.45))
				}
			})
			if expanded != nil {
				ui.Text(func() string {
					total := len(f.options)
					return fmt.Sprintf("%d / %d", total-len(strs(a.configVal(f.key))), total)
				}).Style(monoStyle(12), style.TextColor(adaptiveInk.Muted))
				ui.DynamicOn(expanded.Get, func(open bool) {
					ui.Icon(pick(open, icChevronUp, icChevron)).Style(style.FontSize(14), style.TextColor(adaptiveInk.Muted))
				})
			} else if !wide {
				a.fieldControl(f, off)
			}
		})
		if expanded != nil {
			ui.Show(expanded.Get, func() {
				ui.Column().Style(a.revealMotion()).Children(func() { a.tagField(f, off) })
			})
		} else if wide {
			a.fieldControl(f, off)
		}
		if f.kind == fieldTemplate {
			a.templateExample(f)
		}
		errMsg := func() string {
			_ = a.sig.revConfig.Get()
			_ = a.sig.revSettingsForm.Get()
			if msg := a.set.edit.errs[f.key]; msg != "" {
				return msg
			}
			return cf.Failed[f.key]
		}
		ui.Show(func() bool { return errMsg() != "" }, func() {
			ui.Text(errMsg).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad), style.LineHeight(1.45), a.revealMotion())
		})
		if f.key == "download.lossless_format" || f.key == "download.embed_cover_format" {
			a.flacPNGWarningBanner(f.key)
		}
		if f.key == "download.lossless_format" {
			a.flacMigrationPromptBanner(f)
		}
	})
}

func (a *App) flacPNGWarningBanner(fieldKey string) {
	ui.Show(func() bool {
		_ = a.sig.revConfig.Get()
		_ = a.sig.revSettingsForm.Get()
		if a.set.flacPNGWarnDismissed {
			return false
		}
		if !strings.EqualFold(valueText(a.configVal("download.lossless_format")), "flac") {
			return false
		}
		effectiveFmt := valueText(a.configVal("download.embed_cover_format"))
		if effectiveFmt == "" {
			effectiveFmt = valueText(a.configVal("download.cover_format"))
		}
		if !strings.EqualFold(effectiveFmt, "png") {
			return false
		}
		if embed, ok := a.configVal("download.embed_cover").(bool); ok && !embed {
			return false
		}
		return true
	}, func() {
		ui.Row().Key("flac-png-warn-"+fieldKey).Style(
			style.Width(style.Fill), style.Radius(8), style.Background(adaptiveInk.WarnSoft),
			style.Padding(7, 10, 7, 11), style.Gap(10), style.Align(style.Center),
			a.revealMotion(),
		).Children(func() {
			ui.Icon(icWarn).Style(style.FontSize(13.5), style.TextColor(adaptiveInk.Warn), style.NoShrink(true))
			ui.Text(locales.FieldFLACPNGWarning()).Style(
				style.Grow(1), style.Shrink(1), style.MinWidth(0),
				style.FontSize(12), style.TextColor(adaptiveInk.Warn), style.LineHeight(1.45),
			)
			ui.Show(func() bool {
				_ = a.sig.revConfig.Get()
				return a.Store.Config.LockedBy("download.embed_cover_format") == ""
			}, func() {
				button(buttonPlain, locales.FieldFLACPNGSwitchJPEG(), nil).Key("switch-cover-jpeg-"+fieldKey).Style(
					style.Height(28), style.Padding(0, 10), style.NoShrink(true),
				).OnClick(func() {
					a.Store.SetConfig("download.embed_cover_format", "jpg")
					a.Sync()
				})
			})
			ui.ButtonBase().Key("dismiss-flac-png-warn-"+fieldKey).Label(locales.ActionClose()).Style(
				style.Width(26), style.Height(26), style.Radius(radiusInner),
				style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
				style.Cursor(style.CursorPointer), style.Hover(style.Background(adaptiveInk.Wash)),
			).OnClick(func() {
				a.set.flacPNGWarnDismissed = true
				a.Sync()
			}).Children(func() {
				ui.Icon(icCross).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
			})
		})
	})
}

func (a *App) flacMigrationPromptBanner(f *configField) {
	show := func() bool {
		_ = a.sig.revConfig.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revSettingsForm.Get()
		if !strings.EqualFold(valueText(a.configVal("download.lossless_format")), "flac") {
			return false
		}
		if a.fieldOff(f) {
			return false
		}
		t := a.upgradeTool(client.UpgradeToolALACToFLAC)
		if t != nil && (t.State == client.UpgradeStateRunning || t.State == client.UpgradeStateScanning) {
			return true
		}
		if !a.set.flacMigratePrompt {
			return false
		}
		if t != nil && (t.State == client.UpgradeStateDone || (t.Probe != nil && t.Probe.Actionable == 0)) {
			return false
		}
		return true
	}
	ui.Show(show, func() {
		ui.Row().Key("flac-migrate-prompt").Style(
			style.Width(style.Fill), style.Radius(8), style.Background(adaptiveInk.AccentSoft),
			style.Padding(7, 10, 7, 11), style.Gap(10), style.Align(style.Center),
			a.revealMotion(),
		).Children(func() {
			ui.Icon(icBolt).Style(style.FontSize(13.5), style.TextColor(adaptiveInk.Accent), style.NoShrink(true))
			ui.Text(func() string {
				_ = a.sig.revServer.Get()
				if t := a.upgradeTool(client.UpgradeToolALACToFLAC); t != nil {
					if t.State == client.UpgradeStateRunning || t.State == client.UpgradeStateScanning {
						return locales.FieldFLACMigrateRunning()
					}
					if t.Probe != nil && t.Probe.Actionable > 0 {
						return locales.FieldFLACMigratePromptCount(t.Probe.Actionable)
					}
				}
				return locales.FieldFLACMigratePrompt()
			}).Style(
				style.Grow(1), style.Shrink(1), style.MinWidth(0),
				style.FontSize(12), style.TextColor(adaptiveInk.Fg), style.LineHeight(1.45),
			)
			ui.DynamicOn(func() bool {
				_ = a.sig.revServer.Get()
				t := a.upgradeTool(client.UpgradeToolALACToFLAC)
				return t != nil && (t.State == client.UpgradeStateRunning || t.State == client.UpgradeStateScanning)
			}, func(active bool) {
				openLbl := locales.FieldFLACMigrateOpenGuide()
				progLbl := locales.SettingsMigrationsViewProgress()
				lbl := openLbl
				if active {
					lbl = progLbl
				}
				buttonRooms(buttonPlain, lbl, nil, false, openLbl, progLbl).Key("open-flac-migration-guide").Style(
					style.Height(28), style.Padding(0, 10), style.NoShrink(true),
				).OnClick(func() {
					a.OpenUpgradeToolGuide(client.UpgradeToolALACToFLAC, false)
				})
				if !active {
					ui.ButtonBase().Key("dismiss-flac-migrate-prompt").Label(locales.ActionClose()).Style(
						style.Width(26), style.Height(26), style.Radius(radiusInner),
						style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
						style.Cursor(style.CursorPointer), style.Hover(style.Background(adaptiveInk.Wash)),
					).OnClick(func() {
						a.set.flacMigratePrompt = false
						a.Sync()
					}).Children(func() {
						ui.Icon(icCross).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
					})
				}
			})
		})
	})
}

func (a *App) fieldControl(f *configField, off func() bool) {
	cf := &a.Store.Config
	switch f.kind {
	case fieldSwitch:
		initOn, _ := cf.Value(f.key).(bool)
		sig := ui.NewSignal(initOn)
		ui.Watch(func() bool {
			on, _ := a.configVal(f.key).(bool)
			return on
		}, func(v, _ bool) {
			sig.Set(v)
		})
		toggle(f.key, sig, f.Label()).Disabled(off).OnChange(func() {
			next := sig.Peek()
			if f.key == "library_sync.enabled" && next {
				sig.Set(false)
				a.openSyncGuide(syncGuideFromMaster, "")
				return
			}
			if f.key == "download.embed_cover" {
				a.set.flacPNGWarnDismissed = false
			}
			a.Store.SetConfig(f.key, next)
			a.Sync()
		})
	case fieldSelect:
		a.selectField(f, off, 0)
	case fieldNumber:
		a.textField(f, func() string {
			return valueText(a.configVal(f.key))
		}, numberWidth(f), off, func(s string) {
			n, err := strconv.Atoi(s)
			switch {
			case err != nil || n < f.min || (f.max > 0 && n > f.max):
				a.set.edit.errs[f.key] = rangeText(f)
			default:
				a.Store.SetConfig(f.key, n)
			}
		})
	case fieldPath, fieldTemplate, fieldText:
		a.pathField(f, off)
	case fieldToken:
		a.tokenField(f, off)
	case fieldList:
		a.orderField(f, off)
	case fieldSet:
		a.setField(f, off)
	}
}

// numberWidth is a number field's width: room for the digits of its
// largest value (numberDigits without one) and its unit, which it holds at
// its right, so its edge lines up with the switches and menus above it.
func numberWidth(f *configField) float32 {
	digits := numberDigits
	if f.max > 0 {
		digits = len(strconv.Itoa(f.max))
	}
	w := ui.ShapeText(strings.Repeat("0", digits), style.Of(style.Font(MonoFont), style.FontSize(12)), 0).Width
	w += 2*fieldPadX + 4
	if unit := f.Unit(); unit != "" {
		u := ui.ShapeText(unit, style.FontSize(12), 0).Width
		w += fieldUnitGap + u
	}
	return float32(math.Ceil(float64(w)))
}

// numberDigits is the digits a number field without a largest value has
// room for.
const numberDigits = 6

func rangeText(f *configField) string {
	if f.max > 0 {
		return locales.FieldRangeBetween(f.min, f.max)
	}
	return locales.FieldRangeAtLeast(f.min)
}

// textField is a one-line input that sends its text with commit on Return
// or when it loses the keyboard, unless it is the saved value. While it is
// not edited it shows saved, or the change the backend refused, whose reason
// shows under it until the text is edited.
func (a *App) textField(f *configField, savedFn func() string, width float32, off func() bool, commit func(string)) *ui.TextInputElement {
	e, cf := &a.set.edit, &a.Store.Config
	currentText := func() string {
		if txt, editing := e.text[f.key]; editing {
			return txt
		}
		if v, refused := cf.Refused[f.key]; refused {
			return valueText(v)
		}
		return savedFn()
	}
	sig := ui.NewSignal(ui.Untrack(currentText))
	ui.Watch(func() string {
		_ = a.sig.revConfig.Get()
		_ = a.sig.revSettingsForm.Get()
		return currentText()
	}, func(v, _ string) {
		sig.Set(v)
	})
	box, in := fieldBoxUnit(f.key, sig, f.placeholder, true, f.Unit())
	if width > 0 {
		box.Style(style.Grow(0), style.Width(width))
	}
	doCommit := func() {
		if txt, edited := e.text[f.key]; edited {
			delete(e.text, f.key)
			if txt != ui.Untrack(savedFn) {
				commit(txt)
			}
			a.Sync()
		}
	}
	in.OnChange(func() {
		e.text[f.key] = sig.Peek()
		delete(e.errs, f.key)
		cf.ForgetRefusal(f.key)
		cf.ClearProbe(f.key)
		a.Sync()
	})
	in.OnSubmit(doCommit)
	in.OnFocus(func(focused bool) {
		was := e.focus[f.key]
		e.focus[f.key] = focused
		if was && !focused && f.kind != fieldTemplate {
			doCommit()
		}
	})
	in.Label(f.Label()).Disabled(off)
	return in
}

// A saved set can arrive in either order, as JSON or as a pending edit.
func (o option) matches(v any) bool {
	if set, ok := o.value.([]string); ok {
		actual := strs(v)
		return !slices.ContainsFunc(set, func(x string) bool { return !slices.Contains(actual, x) }) &&
			!slices.ContainsFunc(actual, func(x string) bool { return !slices.Contains(set, x) })
	}
	return valueText(o.value) == valueText(v)
}

// selectField chooses among the options; a custom one also takes any other
// value matching its pattern through a box under it.
func (a *App) selectField(f *configField, off func() bool, columnWidth float32) {
	customLabel := locales.FieldCustom()
	e := &a.set.edit
	computeCur := func() (cur string, showCustom bool) {
		v := a.configVal(f.key)
		for _, o := range f.options {
			if o.matches(v) {
				cur = o.Label()
			}
		}
		showCustom = f.custom && (e.custom[f.key] || (cur == "" && v != nil))
		if showCustom {
			cur = customLabel
		}
		return cur, showCustom
	}
	fill := columnWidth < 0
	width := columnWidth
	if width <= 0 {
		// Standalone controls fit their longest option; fill columns still use
		// this width as the popup minimum so options never truncate.
		width = 0
		for _, o := range f.options {
			width = max(width, ui.ShapeText(o.Label(), style.FontSize(12.5), 0).Width)
		}
		if f.custom {
			width = max(width, ui.ShapeText(customLabel, style.FontSize(12.5), 0).Width)
		}
		width = float32(math.Ceil(float64(width + 2*fieldPadX + 8 + 12 + 2)))
	}
	initCur := ui.Untrack(func() string {
		cur, _ := computeCur()
		return cur
	})
	curSig := ui.NewSignal(initCur)
	ui.Watch(func() string {
		_ = a.sig.revSettingsForm.Get()
		cur, _ := computeCur()
		return cur
	}, func(v, _ string) {
		curSig.Set(v)
	})
	colAttrs := []style.Attr{style.Gap(8), style.Align(style.End)}
	widthAttr := style.Width(width)
	if fill {
		colAttrs = []style.Attr{style.Gap(8), style.Width(style.Fill), style.Align(style.Stretch)}
		widthAttr = style.Width(style.Fill)
	}
	ui.Column().Style(colAttrs...).Children(func() {
		sel := ui.SelectBase(curSig)
		trigger := sel.Trigger.Key(f.key).Label(f.Label()).Disabled(off).Style(
			widthAttr, style.Height(32), style.Padding(0, 10, 0, 10), style.Gap(8),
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
			ui.Text(curSig).Style(style.FontSize(12.5), style.SingleLine(true))
			ui.Icon(icChevron).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
		})
		sel.Popup(func(panel ui.Element) {
			panel.Style(
				style.MinWidth(width), style.Padding(padControl), style.Gap(1),
				style.Radius(radiusMenu), style.Background(adaptiveInk.Raise2),
				style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
				style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
			)
			labels := make([]string, 0, len(f.options)+1)
			for _, o := range f.options {
				labels = append(labels, o.Label())
			}
			if f.custom {
				labels = append(labels, customLabel)
			}
			for _, lbl := range labels {
				l := lbl
				styleSelectItem(sel.Item(l), l, func() bool { return curSig.Get() == l })
			}
		})
		trigger.OnChange(func() {
			chosen := curSig.Peek()
			prevVal := valueText(a.Store.Config.Value(f.key))
			delete(e.custom, f.key)
			delete(e.errs, f.key)
			if chosen == customLabel {
				e.custom[f.key] = true
			}
			for _, o := range f.options {
				if o.Label() == chosen {
					a.Store.SetConfig(f.key, o.value)
					if f.key == "download.lossless_format" {
						a.set.flacPNGWarnDismissed = false
						nextVal := valueText(o.value)
						wasALAC := prevVal == "" || strings.EqualFold(prevVal, "alac")
						if wasALAC && strings.EqualFold(nextVal, "flac") {
							a.set.flacMigratePrompt = true
							if a.Store.Client() != nil && !a.Store.Upgrades.Loaded && !a.Store.Upgrades.Loading {
								a.Store.LoadUpgrades(nil)
							}
						} else if !strings.EqualFold(nextVal, "flac") {
							a.set.flacMigratePrompt = false
						}
					} else if f.key == "download.cover_format" || f.key == "download.embed_cover_format" {
						a.set.flacPNGWarnDismissed = false
					}
				}
			}
			a.Sync()
		})
		ui.Show(func() bool {
			_ = a.sig.revSettingsForm.Get()
			cur, showCustom := computeCur()
			return showCustom || cur == customLabel
		}, func() {
			hint := f.Hint()
			savedFn := func() string {
				_ = a.sig.revSettingsForm.Get()
				saved := valueText(a.configVal(f.key))
				if curSig.Peek() == customLabel && e.custom[f.key] && slices.ContainsFunc(f.options, func(o option) bool { return valueText(o.value) == saved }) {
					return ""
				}
				if f.formatCustom != nil {
					return f.formatCustom(saved)
				}
				return saved
			}
			customWidth := float32(220)
			if columnWidth > 0 {
				customWidth = columnWidth
			} else if fill {
				customWidth = 0
			}
			in := a.textField(f, savedFn, customWidth, off, func(s string) {
				val := s
				valid := true
				if f.normalize != nil {
					val, valid = f.normalize(s)
				} else if f.pattern != nil {
					valid = f.pattern.MatchString(s)
				}
				if !valid {
					if locales.IsCJK(locales.Current()) {
						e.errs[f.key] = hint + "。"
					} else {
						e.errs[f.key] = hint + "."
					}
					return
				}
				delete(e.custom, f.key)
				a.Store.SetConfig(f.key, val)
			})
			in.Placeholder(hint)
		})
	})
}

// pathField edits a folder or a file name template. A key that asks first
// shows Apply and Revert while it differs from the saved value; the others
// apply on Return or when the field loses the keyboard. A change the backend
// refused shows Revert, back to the saved value. In standalone mode the
// folders are this computer's, so a folder chooser helps.
func (a *App) pathField(f *configField, off func() bool) {
	e, cf := &a.set.edit, &a.Store.Config
	savedFn := func() string {
		return valueText(a.configVal(f.key))
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		in := a.textField(f, savedFn, 0, off, func(s string) {
			if f.confirm {
				a.confirmField(f, s)
				return
			}
			a.Store.SetConfig(f.key, s)
		})
		if f.kind == fieldTemplate {
			a.templateVariables(f, in, off)
		}
		type pathBtnsKey struct {
			isOff      bool
			testing    bool
			cdnOptOpen bool
			cdnOptRun  bool
			showApply  bool
			showRev    bool
			choose     bool
		}
		ui.DynamicOn(func() pathBtnsKey {
			_ = a.sig.revConfig.Get()
			_ = a.sig.revSettingsForm.Get()
			saved := valueText(a.configVal(f.key))
			draft, edited := e.text[f.key]
			_, refused := cf.Refused[f.key]
			return pathBtnsKey{
				isOff:      off(),
				testing:    f.probeTarget != "" && cf.Probes[f.key].Testing,
				cdnOptOpen: f.key == mediaCDNConfigKey && a.set.cdnOptOpen,
				cdnOptRun:  f.key == mediaCDNConfigKey && cf.MediaCDNOptimize.Running(),
				showApply:  f.confirm && edited && draft != saved,
				showRev:    refused && !edited,
				choose:     f.kind == fieldPath && a.sig.appRuntime.Get().Settings.Mode == mode.Standalone,
			}
		}, func(bk pathBtnsKey) {
			if f.key == mediaCDNConfigKey {
				verb := locales.CdnOptTrigger()
				if bk.cdnOptOpen {
					if bk.cdnOptRun {
						verb = locales.ActionCancel()
					} else {
						verb = locales.CdnOptClose()
					}
				}
				buttonRooms(buttonPlain, verb, nil, bk.isOff, locales.CdnOptTrigger(), locales.ActionCancel(), locales.CdnOptClose()).Style(style.Height(32)).OnClick(func() {
					if a.set.cdnOptOpen {
						a.Store.DismissMediaCDNCheck()
						if cf.MediaCDNOptimize.Running() {
							a.Store.CancelMediaCDNOptimize()
						}
						a.set.cdnOptOpen = false
						a.set.cdnOptAlternativesOpen = false
						a.Sync()
						return
					}
					a.set.cdnOptOpen = true
					a.set.cdnOptRetried = false
					a.Store.OpenMediaCDNOptimize(a.currentMediaCDNValue())
					a.Sync()
				})
			}
			if f.probeTarget != "" {
				verb := locales.ActionTest()
				if f.key == mediaCDNConfigKey {
					verb = locales.CdnOptTestLatency()
				}
				room := locales.ActionTesting()
				if bk.testing {
					verb, room = room, verb
				}
				buttonRoom(buttonPlain, verb, room, nil, bk.isOff || bk.testing).Style(style.Height(32)).OnClick(func() {
					if !cf.Probes[f.key].Testing {
						curVal := valueText(cf.Value(f.key))
						if draft, edited := e.text[f.key]; edited {
							curVal = draft
						}
						if f.probeTarget == "remote_wrapper" {
							tok := valueText(cf.Value("wrapper.token"))
							if draftTok, ok := e.text["wrapper.token"]; ok {
								tok = draftTok
							}
							a.Store.TestNetworkWithToken(f.key, f.probeTarget, curVal, tok)
						} else {
							a.Store.TestNetwork(f.key, f.probeTarget, curVal)
						}
						a.Sync()
					}
				})
			}
			if bk.choose {
				buttonOff(buttonPlain, locales.ActionChooseEllipsis(), nil, bk.isOff).Style(style.Height(32)).OnClick(func() {
					start := valueText(cf.Value(f.key))
					if draft, edited := e.text[f.key]; edited {
						start = draft
					}
					a.Act.ChooseFolder(start, func(dir string) {
						if dir == valueText(cf.Value(f.key)) {
							delete(e.text, f.key)
							a.Sync()
							return
						}
						if f.confirm {
							a.confirmField(f, dir)
							return
						}
						a.Store.SetConfig(f.key, dir)
						a.Sync()
					})
				})
			}
			switch {
			case bk.showApply:
				button(buttonPrimary, locales.ActionApplyEllipsis(), nil).Style(style.Height(32)).OnClick(func() {
					if draft, edited := e.text[f.key]; edited {
						a.confirmField(f, draft)
					}
				})
				button(buttonPlain, locales.ActionRevert(), nil).Style(style.Height(32)).OnClick(func() {
					delete(e.text, f.key)
					a.Sync()
				})
			case bk.showRev:
				// Applying it again would be refused again: edit it, or go back.
				button(buttonPlain, locales.ActionRevert(), nil).Style(style.Height(32)).OnClick(func() {
					cf.ForgetRefusal(f.key)
					a.Sync()
				})
			}
		})
	})
	if f.key == "download.temp_dir" {
		a.storageAdviceCard()
	}
	if f.key == mediaCDNConfigKey {
		a.mediaCDNOptimizerDrawer(off)
	}
}

// tokenField is an editable one-line input masked by default with an inline eye
// button to reveal or hide the value. Commits on Return or blur like textField.
func (a *App) tokenField(f *configField, off func() bool) {
	e, cf := &a.set.edit, &a.Store.Config
	savedFn := func() string {
		return valueText(a.configVal(f.key))
	}
	currentText := func() string {
		if txt, editing := e.text[f.key]; editing {
			return txt
		}
		if v, refused := cf.Refused[f.key]; refused {
			return valueText(v)
		}
		return savedFn()
	}
	sig := ui.NewSignal(ui.Untrack(currentText))
	shown := ui.NewSignal(false)
	ui.Watch(func() string {
		_ = a.sig.revConfig.Get()
		_ = a.sig.revSettingsForm.Get()
		return currentText()
	}, func(v, _ string) {
		sig.Set(v)
	})
	doCommit := func() {
		if off() {
			return
		}
		if txt, edited := e.text[f.key]; edited {
			delete(e.text, f.key)
			if txt != ui.Untrack(savedFn) {
				a.Store.SetConfig(f.key, txt)
			}
			a.Sync()
		}
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		_, in := fieldBoxSecret(f.key, sig, shown, locales.FieldPasteKey(), true)
		in.OnChange(func() {
			e.text[f.key] = sig.Peek()
			delete(e.errs, f.key)
			cf.ForgetRefusal(f.key)
			cf.ClearProbe("wrapper.address")
			a.Sync()
		})
		in.OnSubmit(doCommit)
		in.OnFocus(func(focused bool) {
			was := e.focus[f.key]
			e.focus[f.key] = focused
			if was && !focused {
				doCommit()
			}
		})
		in.Label(f.Label()).Disabled(off)
		ui.Show(func() bool {
			_ = a.sig.revConfig.Get()
			_ = a.sig.revSettingsForm.Get()
			_, refused := cf.Refused[f.key]
			_, edited := e.text[f.key]
			return refused && !edited
		}, func() {
			button(buttonPlain, locales.ActionRevert(), nil).Style(style.Height(32)).OnClick(func() {
				cf.ForgetRefusal(f.key)
				a.Sync()
			})
		})
	})
}

// withOption preserves the field's display order and sends an empty list
// instead of null when the last option is switched off.
func (f *configField) withOption(items []string, value string, enabled bool) []string {
	next := make([]string, 0, len(f.options))
	for _, opt := range f.options {
		id := valueText(opt.value)
		if (id == value && enabled) || (id != value && slices.Contains(items, id)) {
			next = append(next, id)
		}
	}
	return next
}

// tagField keeps every tag in a stable cell, including when unchecked.
// The on-disk list stores exclusions so new tags are enabled by default.
func (a *App) tagField(f *configField, off func() bool) {
	ui.DynamicOn(func() int {
		width := a.pageWidth() - settingsNavWidth - 2*(settingsPad+padCard)
		return max(1, min(5, int(width/148)))
	}, func(cols int) {
		ui.Box().Style(style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(4)).Children(func() {
			for _, opt := range f.options {
				key := valueText(opt.value)
				on := func() bool { return !slices.Contains(strs(a.configVal(f.key)), key) }
				b := ui.ButtonBase().Key(key).Label(key).Checked(on).Disabled(off).Style(style.Height(27), style.Justify(style.Start), style.Align(style.Center), style.Gap(7), style.Cursor(style.CursorPointer))
				b.OnClick(func() {
					items := strs(a.Store.Config.Value(f.key))
					a.Store.SetConfig(f.key, f.withOption(items, key, !slices.Contains(items, key)))
					a.Sync()
				})
				b.Children(func() {
					ui.Box().Style(style.Width(15), style.Height(15), style.Radius(4), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
						style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						ui.Icon(icCheck).Style(style.FontSize(12), style.TextColor(adaptiveInk.Accent), ui.LiveOpacity(func() float32 {
							if on() {
								return 1
							}
							return 0
						}))
					})
					mono(key, 11.5)
				})
			}
		})
	})
}

// setField is a row of options to switch on and off; each change applies at
// once, in the options' order.
func (a *App) setField(f *configField, off func() bool) {
	cf := &a.Store.Config
	ui.Row().Style(style.Gap(6)).Children(func() {
		for _, opt := range f.options {
			o := opt
			v := valueText(o.value)
			lbl := o.Label()
			isOn := func() bool {
				return slices.Contains(strs(a.configVal(f.key)), v)
			}
			b := ui.ButtonBase().Key(v).Label(lbl).Checked(isOn).Disabled(off).Style(
				style.Height(28), style.Padding(0, 10, 0, 10), style.Radius(radiusControl),
				style.Align(style.Center), style.Cursor(style.CursorPointer),
				style.BorderWidth(1),
				style.Background(adaptiveInk.Raise2), style.BorderColor(adaptiveInk.Line2),
				style.Checked(style.Background(adaptiveInk.AccentSoft), style.BorderColor(adaptiveInk.Accent)),
			)
			b.OnClick(func() {
				items := strs(cf.Value(f.key))
				on := slices.Contains(items, v)
				a.Store.SetConfig(f.key, f.withOption(items, v, !on))
				a.Sync()
			})
			// The fill, border and ink say it is on; the label keeps one
			// weight, so choosing an option moves nothing.
			b.Children(func() {
				ui.Text(lbl).Style(
					style.FontSize(12.5), style.FontWeight(600),
					style.TextColor(func() style.Color {
						if isOn() {
							return adaptiveInk.Accent
						}
						return adaptiveInk.Muted
					}),
				)
			})
		}
	})
}

// confirmDialog asks before a change that cannot be taken back, or that
// makes libraries download again, applies.
func (a *App) confirmDialog() {
	e := &a.set.edit
	e.init()
	ui.Watch(func() bool {
		_ = a.sig.revSettingsForm.Get()
		return e.confirm != nil && e.confirm.open
	}, func(open, _ bool) {
		e.confirmSig.Set(open)
	})
	ui.Watch(e.confirmSig.Get, func(open, prev bool) {
		if prev && !open && e.confirm != nil {
			e.confirm.open = false
			e.confirm = nil
			a.Sync()
		}
	})
	ui.DialogBase(e.confirmSig, func(back, panel ui.Element) {
		pc := e.confirm
		if pc == nil {
			return
		}
		back.Style(style.Background(style.RGBA(0, 0, 0, 0.45)))
		panel.Key("confirm").Style(
			style.Width(460), style.Padding(padCard), style.Gap(12),
			style.Radius(radiusCard), style.Background(adaptiveInk.Raise),
			style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.Text(pc.title).Style(style.FontSize(15), style.FontWeight(650))
		ui.Text(pc.body).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.5))
		if pc.detail != "" {
			mono(pc.detail, 12).Style(style.TextColor(adaptiveInk.Fg), style.MaxLines(3), style.Ellipsis("…"))
		}
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(6, 0, 0, 0)).Children(func() {
			button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
				pc.open = false
				if e.confirm == pc {
					e.confirm = nil
				}
				e.confirmSig.Set(false)
				a.Sync()
			})
			ok := button(buttonPrimary, pc.verb, nil)
			if pc.danger {
				ok.Style(style.Background(adaptiveInk.Bad))
			}
			ok.OnClick(func() {
				pc.apply()
				pc.open = false
				if e.confirm == pc {
					e.confirm = nil
				}
				e.confirmSig.Set(false)
				a.Sync()
			})
		})
	})
}
