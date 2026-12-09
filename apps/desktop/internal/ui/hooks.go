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
)

// hookEvents and hookTypes are the events and job types a hook runs on, in
// the order the editor offers them.
var (
	hookEvents = []struct {
		id    string
		label func() string
	}{
		{"job_finished", locales.HookEventFinished}, {"job_failed", locales.HookEventFailed}, {"job_cancelled", locales.HookEventCancelled}, {"job_queued", locales.HookEventQueued},
	}
	hookTypes = []struct {
		id    string
		label func() string
	}{
		{"song", locales.HookTypeSongs}, {"album", locales.HookTypeAlbums}, {"playlist", locales.HookTypePlaylists}, {"artist", locales.HookTypeArtists}, {"station", locales.HookTypeStations},
	}
)

// hookTestShown is how long a row says how its test went.
const hookTestShown = 10 * time.Second

// hookSheet is the sheet that adds a webhook, or edits one.
type hookSheet struct {
	open bool
	// editing is the hook edited, "" when adding; kind is the service it
	// looks made for.
	editing, kind string
	// preset is the service whose fields show, "" for the list of them;
	// replace, when editing, points the hook at a service anew.
	preset  string
	replace bool
	name    string
	fields  map[string]*string
	choice  map[string]*int
	events  map[string]bool
	types   map[string]bool
	busy    bool
	since   time.Time
	err     string

	nameSig    *ui.Signal[string]
	fieldSigs  map[string]*ui.Signal[string]
	choiceSigs map[string]*ui.Signal[int]
}

func (d *hookSheet) ensureSignals() {
	if d.nameSig == nil {
		d.nameSig = ui.NewSignal(d.name)
	}
	if d.fieldSigs == nil {
		d.fieldSigs = map[string]*ui.Signal[string]{}
	}
	if d.choiceSigs == nil {
		d.choiceSigs = map[string]*ui.Signal[int]{}
	}
	for k, p := range d.fields {
		if d.fieldSigs[k] == nil {
			v := ""
			if p != nil {
				v = *p
			}
			d.fieldSigs[k] = ui.NewSignal(v)
		}
	}
	for k, p := range d.choice {
		if d.choiceSigs[k] == nil {
			v := 0
			if p != nil {
				v = *p
			}
			d.choiceSigs[k] = ui.NewSignal(v)
		}
	}
}

// hookLook is the icon and tile color of a hook: what kind of service it
// calls, or a command.
func hookLook(k *Ink, kind string, command bool) (*ui.SVG, style.Color) {
	switch {
	case command:
		return icTerminal, k.TileSettings
	case kind == "notify":
		return icBell, k.TileDisk
	case kind == "library":
		return icSync, k.TileSystem
	}
	return icLink, k.TileQueue
}

// hookList is the Hooks section: the master switch, then each hook of
// hooks.yaml. A webhook is switched, tested, edited and deleted here; a
// command shows where it is edited, the file.
func (a *App) hookList(k *Ink) {
	ui.Show(func() bool {
		_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
		return a.Store.Server.Hooks != nil
	}, func() {
		initOn := false
		if h := a.Store.Server.Hooks; h != nil {
			initOn = h.Enabled
		}
		onSig := ui.NewSignal(initOn)
		ui.Watch(func() bool {
			_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
			if h := a.Store.Server.Hooks; h != nil {
				return h.Enabled
			}
			return false
		}, func(v, _ bool) {
			onSig.Set(v)
		})
		// The master switch is the card's first row, as a section's own switch
		// is among its fields (fieldRow).
		ui.Column().Key("hook-list").Style(style.Padding(4, padCard), style.Radius(radiusCard), style.Background(k.Raise)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
			// Built from the right, so the switch, not its title, is what
			// "Run hooks" names first.
			ui.Row().Key("hooks-on-row").Style(style.Reverse(true), style.Gap(12), style.Padding(12, 0, 12, 0), style.Align(style.Center)).Children(func() {
				toggle(k, "hooks-on", onSig, locales.HookRunHooks()).OnChange(func() {
					a.Store.SetHooksEnabled(onSig.Peek())
					a.Sync()
				})
				ui.Show(func() bool {
					_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
					h := a.Store.Server.Hooks
					return h != nil && len(h.Entries) > 0 && len(a.Store.Server.HookPresets) > 0
				}, func() {
					button(k, buttonPlain, locales.HookAddHook(), icPlus).OnClick(func() {
						a.openHookSheet(nil, "")
					})
				})
				ui.Text(locales.HookRunHooks()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
			})
			ui.Show(func() bool {
				_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
				h := a.Store.Server.Hooks
				return h == nil || len(h.Entries) == 0
			}, func() {
				ui.Show(func() bool {
					_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
					return len(a.Store.Server.HookPresets) > 0
				}, func() {
					ui.Column().Key("presets").Style(style.Padding(14, 0, 14, 0)).Children(func() {
						a.presetGrid(k, func(id string) { a.openHookSheet(nil, id) })
					})
				})
			}, func() {
				// Pass only structural hook identity so toggling Enabled or
				// updating events/runs animates the row's switch smoothly
				// instead of dropping and remounting it.
				type hookRowKey struct {
					name   string
					typ    string
					preset string
				}
				ui.For(func() []hookRowKey {
					_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
					h := a.Store.Server.Hooks
					if h == nil {
						return nil
					}
					keys := make([]hookRowKey, len(h.Entries))
					for i := range h.Entries {
						keys[i] = hookRowKey{name: h.Entries[i].Name, typ: h.Entries[i].Type, preset: h.Entries[i].Preset}
					}
					return keys
				}, func(hk hookRowKey) string {
					return hk.name + "\x00" + hk.typ + "\x00" + hk.preset
				}, func(hk hookRowKey) {
					a.hookRow(k, hk.name)
				})
			})
		})
	})
}

func (a *App) hookRow(k *Ink, entryName string) {
	lookup := func() (h *client.Hooks, e client.HookEntry) {
		_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
		h = a.Store.Server.Hooks
		return h, a.hookEntry(entryName)
	}
	initE := ui.Untrack(func() client.HookEntry { _, e := lookup(); return e })
	command := initE.Type != "webhook"
	ui.Row().Key("hook-"+entryName).Style(style.Height(58), style.Gap(12), style.Align(style.Center)).Children(func() {
		p := a.hookPreset(initE.Preset)
		ic, tile := hookLook(k, p.Kind, command)
		ui.Box().Style(style.Width(30), style.Height(30), style.Radius(radiusInner), style.Background(tile.Alpha(0.16)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Icon(ic).Style(style.FontSize(15), style.TextColor(tile))
		})
		// The name keeps some room; the chips give way first.
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(120), style.Gap(3)).Children(func() {
			ui.Text(entryName).Style(
				style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"),
				style.TextColor(func() style.Color {
					h, e := lookup()
					if !e.Enabled || h == nil || !h.Enabled {
						return k.Faint
					}
					return k.Fg
				}),
			)
			type hookSubKey struct {
				sub string
				col style.Color
			}
			ui.DynamicOn(func() hookSubKey {
				_, e := lookup()
				pr := a.hookPreset(e.Preset)
				sub, col := a.hookSubtitle(k, &e, pr, e.Type != "webhook")
				return hookSubKey{sub: sub, col: col}
			}, func(sk hookSubKey) {
				metaText(sk.sub, 11).Style(style.TextColor(sk.col), style.SingleLine(true), style.Ellipsis("…"))
			})
		})
		type hookChipsKey struct {
			events string
			types  string
			runs   string
		}
		ui.DynamicOn(func() hookChipsKey {
			_, e := lookup()
			var events []string
			for _, ev := range hookEvents {
				if slices.Contains(e.Events, ev.id) {
					events = append(events, ev.label())
				}
			}
			return hookChipsKey{
				events: strings.Join(events, " · "),
				types:  typesLabel(e.JobTypes),
				runs:   a.hookRuns(entryName),
			}
		}, func(ck hookChipsKey) {
			ui.Row().Style(style.Gap(6), style.Shrink(4), style.MinWidth(0)).Children(func() {
				// One chip for the events, so a narrow row cuts one label.
				chip(k, ck.events, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
				if ck.types != "" {
					chip(k, ck.types, style.Color{}).Style(style.Shrink(1), style.MinWidth(0))
				}
			})
			if ck.runs != "" {
				mono(ck.runs, 11.5).Style(style.TextColor(k.Muted), style.SingleLine(true))
			}
		})
		// One width for either kind of row, so the chips end in a line.
		ui.Row().Style(style.Width(hookControls), style.Gap(10), style.Align(style.Center), style.Justify(style.End)).Children(func() {
			if command {
				ui.Row().Style(style.Gap(5), style.Align(style.Center)).Label(locales.HookEditedInYAML()).Children(func() {
					ui.Icon(icLock).Style(style.FontSize(12), style.TextColor(k.Faint))
					mono("hooks.yaml", 11).Style(style.TextColor(k.Faint))
				})
				return
			}
			a.webhookControls(k, entryName)
		})
	})
}

// hookControls is the width of a row's controls: a webhook's Test, switch
// and menu.
const hookControls = 150

func (a *App) webhookControls(k *Ink, name string) {
	button(k, buttonGhost, locales.ActionTest(), nil).Label(locales.HookTestLabel(name)).OnClick(func() {
		a.Store.TestHook(name)
		a.Sync()
	})
	initEntry := a.hookEntry(name)
	onSig := ui.NewSignal(initEntry.Enabled)
	ui.Watch(func() bool {
		_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
		return a.hookEntry(name).Enabled
	}, func(v, _ bool) {
		onSig.Set(v)
	})
	toggle(k, "on-"+name, onSig, locales.HookToggleOn(name)).OnChange(func() {
		a.Store.SwitchHook(name, onSig.Peek())
		a.Sync()
	})
	moreIconButton("more-"+name, func(m *ui.Menu) {
		m.Item(locales.HookEditEllipsis()).OnClick(func() {
			entry := a.hookEntry(name)
			a.openHookSheet(&entry, "")
		})
		m.Separator()
		m.Item(locales.HookDeleteEllipsis()).OnClick(func() {
			a.openConfirm(&pendingChange{open: true, danger: true, verb: locales.ActionDelete(),
				title: locales.HookDeleteTitle(name),
				body:  locales.HookDeleteBody(),
				apply: func() { a.Store.DeleteHook(name) },
			})
		})
	}).Label(locales.AccountMoreActionsFor(name))
}

// hookSubtitle is the line under a hook's name: how its last test went for
// a while after it, else what it calls.
func (a *App) hookSubtitle(k *Ink, e *client.HookEntry, p client.HookPreset, command bool) (string, style.Color) {
	c := a.uiCtx()
	if t, ok := a.Store.HookTests[e.Name]; ok {
		switch {
		case t.Running && a.waited(true, t.At):
			return locales.HookSendingTest(), k.Muted
		case !t.Running && c.Now().Sub(t.At) < hookTestShown:
			_ = waitedTick.Get()
			cancel := c.After(hookTestShown-c.Now().Sub(t.At), func() {
				waitedTick.Set(waitedTick.Peek() + 1)
			})
			ui.OnCleanup(cancel)
			if t.Succeeded {
				return locales.HookTestSent(), k.OK
			}
			return locales.HookTestFailed(t.Error), k.Bad
		}
	}
	if command {
		return locales.HookCommand(), k.Muted
	}
	host := strings.TrimPrefix(strings.TrimPrefix(e.Origin, "https://"), "http://")
	if strings.EqualFold(e.Name, p.Name) || p.Kind == "custom" {
		return host, k.Muted
	}
	return p.Name + " · " + host, k.Muted
}

// hookRuns is a hook's runs in the stats window, "" when it ran none.
func (a *App) hookRuns(name string) string {
	st := a.Store.Server.Stats
	if st == nil {
		return ""
	}
	for _, o := range st.Hooks {
		if o.Name == name && o.Succeeded+o.Failed > 0 {
			return fmt.Sprintf("%d ✓ · %d ✕", o.Succeeded, o.Failed)
		}
	}
	return ""
}

// findPreset is the backend's preset with id.
func (a *App) findPreset(id string) (client.HookPreset, bool) {
	ps := a.Store.Server.HookPresets
	if i := slices.IndexFunc(ps, func(p client.HookPreset) bool { return p.ID == id }); i >= 0 {
		return ps[i], true
	}
	return client.HookPreset{}, false
}

// hookPreset is the preset a webhook was built from, or Custom for one
// written by hand.
func (a *App) hookPreset(id string) client.HookPreset {
	if p, ok := a.findPreset(id); ok {
		return p
	}
	return client.HookPreset{ID: "custom", Name: locales.HookCustom(), Kind: "custom"}
}

// typesLabel names the job types a hook is limited to, "" for all of them.
func typesLabel(types []string) string {
	if len(types) == 0 || len(types) == len(hookTypes) {
		return ""
	}
	var names []string
	for _, t := range hookTypes {
		if slices.Contains(types, t.id) {
			names = append(names, t.label())
		}
	}
	return strings.Join(names, ", ")
}

// presetGrid is the services a new hook can call, by kind.
func (a *App) presetGrid(k *Ink, pick func(id string)) {
	ui.DynamicOn(func() string {
		_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
		var sb strings.Builder
		for _, p := range a.Store.Server.HookPresets {
			sb.WriteString(p.ID)
			sb.WriteByte(':')
			sb.WriteString(p.Kind)
			sb.WriteByte(':')
			sb.WriteString(p.Name)
			sb.WriteByte(';')
		}
		return sb.String()
	}, func(_ string) {
		groups := []struct {
			label string
			kind  string
		}{{locales.HookGroupNotify(), "notify"}, {locales.HookGroupRefresh(), "library"}, {locales.HookGroupOther(), "custom"}}
		ui.Column().Style(style.Gap(14)).Children(func() {
			for _, g := range groups {
				ui.Column().Style(style.Gap(8)).Children(func() {
					label(k, g.label)
					// Up to three a row, one width; 1 takes the full row and 2 or 4
					// split into two columns so a group does not leave a lone
					// trailing button (e.g. 2+2 instead of 3+1).
					cols := presetGridCols(countPresets(a.Store.Server.HookPresets, g.kind))
					ui.Box().Style(style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(8)).Children(func() {
						for _, p := range a.Store.Server.HookPresets {
							if p.Kind != g.kind {
								continue
							}
							ic, tile := hookLook(k, p.Kind, false)
							id := p.ID
							b := ui.ButtonBase().Key("preset-"+p.ID).Label(p.Name).Style(
								style.Height(36), style.Padding(0, 12, 0, 12), style.Gap(8),
								style.Radius(radiusControl), style.Align(style.Center),
								style.Background(k.Raise2), style.BorderWidth(1), style.BorderColor(k.Line2),
								style.Cursor(style.CursorPointer),
								style.Hover(style.Background(k.Track)),
							)
							b.OnClick(func() {
								pick(id)
							})
							b.Children(func() {
								ui.Icon(ic).Style(style.FontSize(14), style.TextColor(tile))
								ui.Text(p.Name).Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true))
							})
						}
					})
				})
			}
		})
	})
}

// countPresets is how many of presets are of kind.
func countPresets(presets []client.HookPreset, kind string) int {
	n := 0
	for _, p := range presets {
		if p.Kind == kind {
			n++
		}
	}
	return n
}

// presetGridCols picks a balanced column count (up to 3) for a preset group:
// 1 spans the full row, 2 or 4 use two columns (avoiding a 3+1 orphan row),
// and all other counts use three columns.
func presetGridCols(n int) int {
	switch {
	case n <= 1:
		return 1
	case n == 2 || n == 4:
		return 2
	default:
		return 3
	}
}

// openHookSheet opens the sheet editing e, or adding a hook of preset
// ("" to pick one) when e is nil.
func (a *App) openHookSheet(e *client.HookEntry, preset string) {
	d := &hookSheet{
		open:       true,
		fields:     map[string]*string{},
		choice:     map[string]*int{},
		events:     map[string]bool{},
		types:      map[string]bool{},
		fieldSigs:  map[string]*ui.Signal[string]{},
		choiceSigs: map[string]*ui.Signal[int]{},
	}
	if e != nil {
		d.editing, d.kind = e.Name, e.Preset
		for _, ev := range e.Events {
			d.events[ev] = true
		}
		for _, t := range e.JobTypes {
			d.types[t] = true
		}
	} else if preset != "" {
		a.choosePreset(d, preset)
	}
	d.ensureSignals()
	a.hookAsk = d
	a.Sync()
}

// choosePreset shows preset's fields in d; a new hook takes its name and
// events.
func (a *App) choosePreset(d *hookSheet, id string) {
	p, _ := a.findPreset(id)
	d.preset, d.err = id, ""
	d.fields, d.choice = map[string]*string{}, map[string]*int{}
	d.fieldSigs, d.choiceSigs = map[string]*ui.Signal[string]{}, map[string]*ui.Signal[int]{}
	for _, f := range p.Fields {
		d.fields[f.Key] = new(string)
		d.fieldSigs[f.Key] = ui.NewSignal("")
		i := max(0, slices.Index(f.Choices, f.Default))
		d.choice[f.Key] = &i
		d.choiceSigs[f.Key] = ui.NewSignal(i)
	}
	if d.editing != "" {
		a.Sync()
		return
	}
	d.name = a.freeHookName(id)
	if d.nameSig != nil {
		d.nameSig.Set(d.name)
	} else {
		d.nameSig = ui.NewSignal(d.name)
	}
	d.events = map[string]bool{}
	for _, ev := range p.Events {
		d.events[ev] = true
	}
	a.Sync()
}

// freeHookName is base, or base-2, base-3… when a hook has it.
func (a *App) freeHookName(base string) string {
	taken := func(n string) bool {
		h := a.Store.Server.Hooks
		return h != nil && slices.ContainsFunc(h.Entries, func(e client.HookEntry) bool { return e.Name == n })
	}
	name := base
	for i := 2; taken(name); i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

type hookBodyKey struct {
	picking bool
	editing string
	preset  string
	replace bool
}

// hookDialog is the sheet, while one is open.
func (a *App) hookDialog(k *Ink) {
	a.ensureSignals()
	ui.Watch(a.sig.hookOpen.Get, func(open, prev bool) {
		if prev && !open && a.hookAsk != nil {
			a.hookAsk.open = false
		}
	})
	ui.Dialog(a.sig.hookOpen, func(panel ui.Element) {
		c := ui.Current()
		d := a.hookAsk
		if d == nil {
			return
		}
		ui.OnCleanup(func() {
			c.Post(func() {
				if a.hookAsk == d && !d.open {
					a.hookAsk = nil
				}
			})
		})
		d.ensureSignals()
		panel.Key("hook-sheet").Style(
			style.Width(480), style.Padding(padCard+4), style.Gap(18),
			style.Radius(radiusCard), style.Background(k.Raise),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		isPicking := func() bool {
			_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
			return d.preset == "" && (d.editing == "" || d.replace)
		}
		ui.Row().Style(style.Height(28), style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Show(func() bool {
				picking := isPicking()
				return d.preset != "" && (d.editing == "" || d.replace) || picking && d.replace
			}, func() {
				b := ui.ButtonBase().Key("hook-back").Label(locales.ActionBack()).Style(
					style.Width(28), style.Height(28), style.Radius(radiusControl),
					style.Align(style.Center), style.Justify(style.Center),
					style.Cursor(style.CursorPointer),
					style.Hover(style.Background(k.Track)),
				)
				b.OnClick(func() {
					if d.preset == "" && (d.editing == "" || d.replace) {
						d.replace = false
					}
					d.preset, d.err = "", ""
					a.Sync()
				})
				b.Children(func() {
					ui.Icon(icBack).Style(style.FontSize(14), style.TextColor(k.Muted))
				})
			})
			ui.Text(func() string {
				_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
				return a.hookSheetTitle(d)
			}).Style(style.FontSize(15), style.FontWeight(650), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
		})
		ui.DynamicOn(func() hookBodyKey {
			picking := isPicking()
			return hookBodyKey{picking: picking, editing: d.editing, preset: d.preset, replace: d.replace}
		}, func(bk hookBodyKey) {
			if bk.picking {
				a.presetGrid(k, func(id string) { a.choosePreset(d, id) })
			} else {
				a.hookForm(k, d)
			}
		})
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
			// The reason a save failed sits beside the buttons, so it
			// grows nothing.
			ui.Text(func() string {
				_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
				return d.err
			}).Style(style.FontSize(12), style.TextColor(k.Bad), style.MaxLines(2), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			button(k, buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
				d.open = false
				a.hookAsk = nil
				a.sig.hookOpen.Set(false)
				a.Sync()
			})
			ui.Show(func() bool { return !isPicking() }, func() {
				slowFn := func() bool {
					_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
					return a.waited(d.busy, d.since)
				}
				ui.DynamicOn(slowFn, func(slow bool) {
					verb := pick(d.editing == "", locales.ActionAdd(), locales.ActionSave())
					adding := pick(d.editing == "", locales.LibraryAddingEllipsis(), locales.FieldSaving())
					if slow {
						verb = adding
					}
					buttonRoom(k, buttonPrimary, verb, adding, nil, slow).OnClick(func() {
						a.saveHook(d)
					})
				})
			})
		})
	})
}

func (a *App) hookSheetTitle(d *hookSheet) string {
	if d.editing != "" {
		return d.editing
	}
	if p, ok := a.findPreset(d.preset); ok {
		return p.Name
	}
	return locales.HookAddHook()
}

// hookForm is the sheet's fields: the name of a new hook, the service's
// values, when the hook runs and for which downloads.
func (a *App) hookForm(k *Ink, d *hookSheet) {
	d.ensureSignals()
	formLabel := func(s string) {
		ui.Text(s).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(k.Muted))
	}
	ui.Column().Style(style.Gap(14)).Children(func() {
		if d.editing == "" {
			ui.Column().Style(style.Gap(6)).Children(func() {
				formLabel(locales.HookName())
				in := field(k, "hook-name", d.nameSig, "", true)
				in.OnChange(func() {
					d.name = d.nameSig.Peek()
					a.Sync()
				})
			})
		}
		if d.editing != "" && !d.replace {
			p := a.hookPreset(d.kind)
			e := a.hookEntry(d.editing)
			ui.Row().Style(style.Gap(10), style.Padding(8, 8, 8, 12), style.Radius(radiusControl), style.Background(k.Raise2), style.BorderWidth(1), style.BorderColor(k.Line), style.Align(style.Center)).Children(func() {
				ic, tile := hookLook(k, p.Kind, false)
				ui.Icon(ic).Style(style.FontSize(14), style.TextColor(tile))
				metaText(p.Name+" · "+strings.TrimPrefix(strings.TrimPrefix(e.Origin, "https://"), "http://"), 12).Style(style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				button(k, buttonGhost, locales.ActionReplaceEllipsis(), nil).OnClick(func() {
					d.replace, d.preset = true, ""
					a.Sync()
				})
			})
		} else if p, ok := a.findPreset(d.preset); ok {
			for _, pf := range p.Fields {
				f := pf
				ui.Column().Style(style.Gap(6)).Children(func() {
					formLabel(f.Label)
					key := "hook-" + p.ID + "-" + f.Key
					placeholder := f.Placeholder
					if placeholder == "" {
						placeholder = f.Default
					}
					switch {
					case len(f.Choices) > 0:
						chSig := d.choiceSigs[f.Key]
						ui.Row().Children(func() {
							track, _ := segmented(k, key, chSig, f.Choices, nil)
							track.OnChange(func() {
								*d.choice[f.Key] = chSig.Peek()
								a.Sync()
							})
						})
					case f.Multiline:
						fSig := d.fieldSigs[f.Key]
						box := ui.Column().Style(style.Height(92), style.Padding(8, 10), style.Radius(radiusControl), style.Background(k.Raise2), style.BorderWidth(1), style.BorderColor(k.Line2))
						focused := false
						box.Children(func() {
							in := ui.TextAreaBase(fSig).Placeholder(placeholder).OnChange(func() {
								*d.fields[f.Key] = fSig.Peek()
								a.Sync()
							})
							in.Key(key).Label(f.Label).FocusRing(false).Style(style.Grow(1), style.Font(MonoFont), style.FontSize(12))
							in.OnFocus(func(foc bool) {
								if focused != foc {
									focused = foc
									box.Repaint()
								}
							})
						})
						box.DrawOver(func(pt *ui.Painter, r ui.Rect) {
							if focused {
								pt.FocusRing(r, radiusControl)
							}
						})
					default:
						fSig := d.fieldSigs[f.Key]
						in := field(k, key, fSig, placeholder, true)
						if f.Secret {
							in.Password(true)
						}
						in.OnChange(func() {
							*d.fields[f.Key] = fSig.Peek()
							a.Sync()
						})
					}
				})
			}
		}
		ui.Column().Style(style.Gap(8)).Children(func() {
			formLabel(locales.HookRunsWhen())
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, evItem := range hookEvents {
					ev := evItem
					choiceChip(k, "ev-"+ev.id, ev.label(), func() bool {
						_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
						return d.events[ev.id]
					}, func() {
						on := !d.events[ev.id]
						// A queued download is a hook of its own: the
						// backend runs one entry once per download.
						if on && ev.id == "job_queued" || d.events["job_queued"] {
							d.events = map[string]bool{}
						}
						d.events[ev.id] = on
						a.Sync()
					})
				}
			})
		})
		ui.Column().Style(style.Gap(8)).Children(func() {
			formLabel(locales.HookFor())
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				choiceChip(k, "type-all", locales.HookAll(), func() bool {
					_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
					return len(d.types) == 0
				}, func() {
					d.types = map[string]bool{}
					a.Sync()
				})
				for _, tItem := range hookTypes {
					t := tItem
					choiceChip(k, "type-"+t.id, t.label(), func() bool {
						_ = a.sig.revHooks.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revLocal.Get()
						return d.types[t.id]
					}, func() {
						if d.types[t.id] {
							delete(d.types, t.id)
						} else {
							d.types[t.id] = true
						}
						if len(d.types) == len(hookTypes) {
							d.types = map[string]bool{}
						}
						a.Sync()
					})
				}
			})
		})
	})
}

func (a *App) hookEntry(name string) client.HookEntry {
	if h := a.Store.Server.Hooks; h != nil {
		if i := slices.IndexFunc(h.Entries, func(e client.HookEntry) bool { return e.Name == name }); i >= 0 {
			return h.Entries[i]
		}
	}
	return client.HookEntry{Name: name}
}

// choiceChip is one choice of several that can be on together.
func choiceChip(k *Ink, key, text string, on func() bool, onClick func()) {
	b := ui.ButtonBase().Key(key).Label(text).Style(
		style.Height(28), style.Padding(0, 12, 0, 12), style.Radius(radiusFull),
		style.Align(style.Center), style.Cursor(style.CursorPointer),
		style.BorderWidth(1),
		style.Dynamic(func() style.Attr {
			if on() {
				// The border stays, in the fill's color: a chip's box is the same
				// chosen or not, so the chips beside it do not move.
				return style.Of(style.Background(k.Pill), style.BorderColor(k.Pill))
			}
			return style.Of(style.Background(k.Raise2), style.BorderColor(k.Line2), style.Hover(style.Background(k.Track)))
		}),
	)
	b.OnClick(onClick)
	b.Children(func() {
		// The bold label keeps the chip's width either way.
		ui.Box().Children(func() {
			ui.Text(text).Style(style.FontSize(12.5), style.FontWeight(600), style.SingleLine(true), style.Invisible(true))
			ui.Text(text).Style(
				style.FontSize(12.5),
				style.FontWeight(func() style.Weight {
					if on() {
						return 600
					}
					return 500
				}),
				style.TextColor(func() style.Color {
					if on() {
						return k.PillInk
					}
					return k.Fg
				}),
				style.SingleLine(true), style.TextAlign(style.Center),
				style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0),
			)
		})
	})
}

// saveHook sends the sheet: events and job types, and the service's
// request when the hook is new or pointed anew.
func (a *App) saveHook(d *hookSheet) {
	if d.busy {
		return
	}
	name := d.editing
	if name == "" {
		if d.nameSig != nil {
			d.name = d.nameSig.Peek()
		}
		name = strings.TrimSpace(d.name)
		switch {
		case name == "":
			d.err = locales.HookErrNameNeeded()
			a.Sync()
			return
		case a.freeHookName(name) != name:
			d.err = locales.HookErrDuplicateName(name)
			a.Sync()
			return
		}
	}
	var w client.HookWrite
	for _, ev := range hookEvents {
		if d.events[ev.id] {
			w.Events = append(w.Events, ev.id)
		}
	}
	if len(w.Events) == 0 {
		d.err = locales.HookErrPickEvent()
		a.Sync()
		return
	}
	types := []string{}
	for _, t := range hookTypes {
		if d.types[t.id] {
			types = append(types, t.id)
		}
	}
	w.JobTypes = &types
	if d.editing == "" || d.replace {
		p, ok := a.findPreset(d.preset)
		if !ok {
			d.err = locales.HookErrPickService()
			a.Sync()
			return
		}
		// The backend builds the request from the values and says what is
		// missing.
		w.Preset, w.Values = p.ID, map[string]string{}
		for _, f := range p.Fields {
			if sig := d.fieldSigs[f.Key]; sig != nil {
				*d.fields[f.Key] = sig.Peek()
			}
			w.Values[f.Key] = *d.fields[f.Key]
			if len(f.Choices) > 0 {
				if sig := d.choiceSigs[f.Key]; sig != nil {
					*d.choice[f.Key] = sig.Peek()
				}
				w.Values[f.Key] = f.Choices[*d.choice[f.Key]]
			}
		}
	}
	d.busy, d.since, d.err = true, a.uiCtx().Now(), ""
	a.Sync()
	a.Store.PutHook(name, w, func(reason string) {
		d.busy = false
		if reason != "" {
			d.err = reason
			a.Sync()
			return
		}
		d.open = false
		a.Sync()
	})
}
