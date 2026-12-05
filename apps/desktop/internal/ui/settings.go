package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
)

// settingsForm is the Settings screen's state between frames.
type settingsForm struct {
	// page is the section the navigation marks: "" for the status board, a
	// section id of the web console's, or one of the app's own. The
	// sections run as one page; page follows its scroll.
	page string
	// tops are the sections' tops in the window, and areaTop the scroll
	// area's, as the last frame laid them out at scroll laidY.
	tops    map[string]float32
	areaTop float32
	laidY   float32
	// pin is a section held at the top until the user scrolls (while pinSet
	// is true, allowing "" to pin Status), while the sections above it may
	// still grow as their state arrives; pinY is where it put the scroll last.
	// gliding is a navigation click's smooth scroll to it, which glideTo is
	// the end of.
	pin    string
	pinSet bool
	pinY   float32
	// pinOff is how far below the pinned section's top the page stays: 0
	// for the navigation's pin, where the user had scrolled for a pin that
	// holds their place across a reconnect.
	pinOff float32
	// pinMax is the scroll's end when the pin last placed it: a scroll that
	// moved because the page's length changed is not the user's.
	pinMax  float32
	gliding bool
	// full is whether the backend's sections were all laid out with what it
	// read, the last frame; a change (a reconnect drops them and brings them
	// back) pins the section the user is in, so the page keeps its place.
	full, laid bool
	glideTo    float32
	// draft holds the app's connection settings until Apply, since
	// applying them connects again.
	loaded bool
	draft  mode.Settings
	// wrapperBase is the wrapper address the draft last took from wrapperNow.
	wrapperBase string
	theme       int
	testing     bool
	// testFrom is when the running test started.
	testFrom time.Time
	checks   []mode.Check
	tested   string
	edit     fieldEdit
	login    loginForm
	order    orderDrag
	// uninstall is the open confirmation of removing this computer's
	// wrapper, and whether it deletes the account's disk too.
	uninstall, purge bool
	// switchNative is the open confirmation of switching this computer's
	// wrapper from QEMU / legacy native to native-lite.
	switchNative bool
}

// statusDelay is how long a request runs before the screen says it is under
// way: one that answers sooner shows its answer alone, with no flash of the
// waiting state.
const statusDelay = 250 * time.Millisecond

// waited reports whether the request that is on its way (active) left at
// since at least statusDelay ago: only then does the screen show its waiting
// state, grey a control or dim the last results. Until then it asks for the
// frame that shows them, so a quick answer shows its result alone.
func waited(c *ui.Context, active bool, since time.Time) bool {
	if !active {
		return false
	}
	d := c.Now().Sub(since)
	if d >= statusDelay {
		return true
	}
	c.After(statusDelay - d)
	return false
}

// settingsPage is a page of Settings' navigation.
type settingsPage struct {
	id    string
	label func() string
	icon  *ui.SVG
}

// settingsNav lists the pages in groups: the status board, the backend's
// nine sections in the web console's order and ids
// (apps/console/static/js/lib/settings-sections.js), then the app's own.
var settingsNav = [][]settingsPage{
	{{"", locales.SettingsNavStatus, icSystem}},
	{
		{"account", locales.SettingsNavAccount, icPerson}, {"quality", locales.SettingsNavQuality, icNote}, {"files", locales.SettingsNavFiles, icDisk},
		{"lyrics_artwork", locales.SettingsNavLyricsArtwork, icLibrary}, {"jobs", locales.SettingsNavJobs, icQueue},
	},
	{
		{"library_sync", locales.SettingsNavLibrarySync, icSync}, {"hooks", locales.SettingsNavHooks, icLink}, {"logging", locales.SettingsNavLogging, icClock},
		{"server", locales.SettingsNavServer, icServer},
	},
	{{"connection", locales.SettingsNavConnection, icLaptop}, {"playback", locales.SettingsNavPlayback, icVolume}, {"appearance", locales.SettingsNavAppearance, icSettings}, {"updates", locales.SettingsNavUpdates, icDown}, {"about", locales.SettingsNavAbout, icInfo}},
}

var themeNames = []string{"system", "light", "dark"}

// GoSettings opens Settings at page.
func (a *App) GoSettings(page string) {
	a.showSection(page)
	a.Go(ScreenSettings)
}

// showSection brings section id to the top of Settings' page and holds it
// there until the user scrolls.
func (a *App) showSection(id string) {
	f := &a.set
	f.page, f.pin, f.pinSet, f.pinY, f.pinOff, f.gliding = id, id, true, -1, 0, false
}

func (a *App) settings(c *ui.Context, k *Tokens) {
	f := &a.set
	f.edit.init()
	if !f.loaded {
		f.loaded, f.draft = true, a.Settings
		f.theme = 0
		for i, n := range themeNames {
			if n == a.Settings.Theme {
				f.theme = i
			}
		}
	}
	ui.Row(c).Padding(0, 18).Height(44).AlignItems(ui.Center).Children(func() {
		ui.Text(c, locales.NavSettings()).FontSize(15).FontWeight(600)
	})
	ui.Row(c).Grow(1).MinHeight(0).AlignItems(ui.Stretch).Children(func() {
		ui.Scroll(c.Key("settings-nav")).Width(196).BorderWidth(0, 1, 0, 0).BorderColor(k.Line).TrackScroll(a.scrollState(c, "settings-nav")).Children(func() {
			ui.Column(c).Padding(10, 10, 16, 10).Gap(2).Children(func() {
				for g, group := range settingsNav {
					if g > 0 {
						ui.Box(c.Key(g)).Height(1).Background(k.Line).Margin(8, 6)
					}
					if g == len(settingsNav)-1 {
						ui.Text(c, locales.SettingsNavThisApp()).FontSize(11).FontWeight(600).TextColor(k.Faint).Padding(0, 10, 4, 10)
					}
					for _, p := range group {
						a.settingsNavItem(c, k, p)
					}
				}
			})
		})
		width := min(max(a.pageWidth(c)-settingsNavWidth-2*settingsPad, 320), settingsMaxWidth)
		area := a.scrollArea(c, "settings", 0, func() {
			ui.Column(c).FillWidth().AlignItems(ui.Center).Padding(settingsPinRoom, settingsPad, 64, settingsPad).Children(func() {
				ui.Column(c).Width(width).Gap(40).Children(func() { a.settingsSections(c, k, width) })
			})
		}).Grow(1)
		f.areaTop = area.Bounds().Y
		a.restartBar(c, k, width)
	})
	a.followSections(c)
	a.confirmDialog(c, k)
}

// Settings' page, in DIPs: the navigation's width, the room either side of
// the sections, and the widest they grow.
const settingsNavWidth, settingsPad, settingsMaxWidth = 196, 28, 1160

// settingsPinRoom is how far below the page's top a section the navigation
// brings up stops, and where the first one sits: clear of the band the top
// edge fades in (scrollFade), so its title shows whole.
const settingsPinRoom = scrollFade

// restartBarWidth is the widest the restart bar grows; restartBarBottom
// keeps it inside the 64 DIPs the sections leave below themselves.
const restartBarWidth, restartBarHeight, restartBarBottom = 520, 44, 12

// restartBar offers the restart that applies the saved keys waiting for one
// (Config.PendingRestart), floating over the bottom of the sections, so its
// coming and going moves nothing. A backend this app runs restarts by itself
// (Store.AutoRestart) and offers none. The button keeps "Restarting…" until
// the configuration read afterwards empties the list and the bar leaves.
func (a *App) restartBar(c *ui.Context, k *Tokens, width float32) {
	s := a.Store
	cf := &s.Config
	if len(cf.PendingRestart) == 0 || s.AutoRestart || s.Server.Read.IsZero() {
		return
	}
	if cf.Restarting {
		c.After(time.Second)
	}
	names := strings.Join(pendingLabels(cf.PendingRestart), ", ")
	ui.Row(c.Key("restart-lane")).Absolute().Left(settingsNavWidth).Right(0).Bottom(restartBarBottom).Justify(ui.Center).PassThrough().Children(func() {
		bar := ui.Row(c.Key("restart-bar")).Width(min(width, restartBarWidth)).Height(restartBarHeight).Padding(7).PaddingStart(16).Gap(12).
			Radius(radiusFull).AlignItems(ui.Center).Material(glass.Glass{}).Border(1, k.Line)
		bar.Shadow(0, 18, 40, -14, ui.RGBA(0, 0, 0, 0.4))
		bar.Children(func() {
			ui.Text(c, locales.SettingsRestartToApply(names)).FontSize(13).FontWeight(600).SingleLine().Ellipsis("…").Grow(1).Shrink(1).MinWidth(0)
			text := locales.ActionRestart()
			if cf.Restarting {
				text = locales.ActionRestarting()
			}
			if buttonRoom(c, k, buttonPrimary, text, locales.ActionRestarting(), nil, cf.Restarting).Clicked() && !cf.Restarting {
				s.RestartServer()
			}
		})
	})
}

// settingsSections are Settings' sections, one after another in the
// navigation's order: the status board, the backend's, then the app's. A
// backend that cannot be read says so once, in place of its sections.
func (a *App) settingsSections(c *ui.Context, k *Tokens, width float32) {
	s := a.Store
	if !c.WindowHidden() {
		s.WatchServer()
		s.WatchConfig()
		c.After(store.ServerEvery)
	}
	down := s.Server.Read.IsZero() && a.unreachable(c, k)
	f := &a.set
	full := !down && !s.Server.Read.IsZero()
	if f.laid && full != f.full && f.page != "" && !f.pinSet {
		// Where the user is, as the last frame laid the page out.
		var off float32
		if st, top := a.scrolls["settings"], f.tops[f.page]; st != nil {
			off = st.Y - (f.laidY + top - f.areaTop - settingsPinRoom)
		}
		f.pin, f.pinSet, f.pinY, f.pinOff, f.gliding = f.page, true, -1, off, false
	}
	f.laid, f.full = true, full
	for g, group := range settingsNav {
		if g == len(settingsNav)-1 {
			label(c, k, locales.SettingsNavThisApp()).Margin(8, 0, -24, 0)
		}
		for _, p := range group {
			switch p.id {
			case "connection":
				a.settingsSection(c, k, p, func() { a.connectionSettings(c, k) })
			case "playback":
				a.settingsSection(c, k, p, func() { a.playbackSettings(c, k) })
			case "appearance":
				a.settingsSection(c, k, p, func() { a.appearanceSettings(c, k) })
			case "updates":
				a.settingsSection(c, k, p, func() { a.updatesSettings(c, k) })
			case "about":
				a.settingsSection(c, k, p, func() { a.aboutSettings(c, k) })
			case "":
				if !down {
					a.settingsSection(c, k, p, func() { a.statusBoard(c, k, width) })
				}
			default:
				if !down {
					a.settingsSection(c, k, p, func() { a.backendSection(c, k, p.id) })
				}
			}
		}
	}
}

// settingsSection is one section of Settings' page: its name over its
// content. Its top is kept for the navigation.
func (a *App) settingsSection(c *ui.Context, k *Tokens, p settingsPage, body func()) {
	f := &a.set
	if f.tops == nil {
		f.tops = map[string]float32{}
	}
	sec := ui.Column(c.Key("section-" + p.id)).Gap(14)
	if b := sec.Bounds(); b.H > 0 {
		f.tops[p.id] = b.Y
	}
	sec.Children(func() {
		ui.Row(c).Height(28).Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, p.icon).FontSize(16).TextColor(k.Muted)
			display(c, p.label(), 20).SingleLine()
		})
		body()
	})
}

// followSections keeps a pinned section at the top until the user scrolls,
// and else marks in the navigation the section at the top of the page.
func (a *App) followSections(c *ui.Context) {
	f := &a.set
	st := a.scrolls["settings"]
	if st == nil {
		return
	}
	// A glide has already moved st.Y this frame; the tops are where the
	// last one laid the sections, at laidY.
	laid := f.laidY
	defer func() { f.laidY = st.Y }()
	if f.pinSet {
		top, ok := f.tops[f.pin]
		switch {
		case f.pinY >= 0 && st.Y != f.pinY && st.MaxY == f.pinMax:
			// The user scrolled: the pin lets go.
			f.pin, f.pinSet = "", false
		case !ok:
			// Not laid out yet: the next frame places it.
			c.Invalidate()
			return
		default:
			y := max(0, min(laid+top-f.areaTop-settingsPinRoom+f.pinOff, st.MaxY))
			f.page = f.pin
			if f.gliding && st.Scrolling() {
				// The sections above may grow while it glides: it glides
				// to where the section is now.
				if y-f.glideTo > 1 || f.glideTo-y > 1 {
					st.ScrollTo(0, y, ui.Smooth)
					f.glideTo = y
				}
				return
			}
			f.gliding = false
			if y != st.Y {
				st.Y = y
				c.Invalidate()
			}
			f.pinY, f.pinMax = st.Y, st.MaxY
			return
		}
	}
	if st.Scrolling() {
		return
	}
	cur := ""
	for _, group := range settingsNav {
		for _, p := range group {
			if top, ok := f.tops[p.id]; ok && top-f.areaTop <= 96 {
				cur = p.id
			}
		}
	}
	if st.MaxY > 0 && st.Y >= st.MaxY-1 && f.page != "" {
		// At the end the last sections cannot reach the top: the one asked
		// for keeps its mark.
		return
	}
	f.page = cur
}

func (a *App) settingsNavItem(c *ui.Context, k *Tokens, p settingsPage) {
	f := &a.set
	title := p.label()
	it := ui.ButtonBase(c.Key("nav-" + p.id)).Height(30).PaddingX(10).Gap(9).Radius(radiusControl).AlignItems(ui.Center).Label(title)
	col, w := k.Muted, 500
	if p.id == f.page {
		it.Background(k.Raise2)
		col, w = k.Fg, 600
	} else {
		paintHoverBg(it, ui.Transparent, k.Raise, ui.Transparent, radiusControl)
	}
	if it.Clicked() {
		f.page, f.pin, f.pinSet, f.pinY, f.pinOff = p.id, p.id, true, -1, 0
		if st, top := a.scrolls["settings"], f.tops[p.id]; st != nil {
			f.gliding, f.glideTo = true, max(0, min(f.laidY+top-f.areaTop-settingsPinRoom, st.MaxY))
			st.ScrollTo(0, f.glideTo, ui.Smooth)
		}
	}
	it.Cursor(ui.CursorPointer).Children(func() {
		ui.Icon(c, p.icon).FontSize(14).TextColor(col)
		ui.Text(c, title).FontSize(13).FontWeight(w).TextColor(col).Grow(1).SingleLine()
		if ic, mark := a.navMark(k, p.id); ic != nil {
			ui.Icon(c, ic).FontSize(13).TextColor(mark)
		}
	})
}

// navMark is a page's mark in the navigation: the board and the section
// heads carry the values, so the navigation shows only what needs a look.
func (a *App) navMark(k *Tokens, page string) (*ui.SVG, ui.Color) {
	if page == "updates" && a.Updater != nil && a.Updater.HasPrompt() {
		return icDown, k.Accent
	}
	for key := range a.Store.Config.Failed {
		for i := range configFields {
			if configFields[i].key == key && configFields[i].section == page {
				return icCross, k.Bad
			}
		}
	}
	sv := &a.Store.Server
	if sv.Read.IsZero() {
		return nil, ui.Color{}
	}
	switch page {
	case "account":
		if st := accountState(sv.Wrapper, sv.WrapperErr); st.kind == pillBad {
			return icCross, k.Bad
		} else if st.problem != "" {
			return icWarn, k.Warn
		}
	case "server":
		if sv.Health == nil || sv.Health.Status != "ok" {
			return icWarn, k.Warn
		}
	}
	return nil, ui.Color{}
}

func (a *App) consoleURL() string {
	if a.Store.Client() == nil {
		return "/console/"
	}
	return a.Store.Client().Base() + "/console/"
}

// fieldBox is a one-line text input in the design's look: the box and the
// input inside it.
func fieldBox(c *ui.Context, k *Tokens, key string, value *string, placeholder string, monoFace bool) (box, in ui.Element) {
	return fieldBoxUnit(c, k, key, value, placeholder, monoFace, "")
}

// A field's room either side of its text, and between its text and its unit,
// in DIPs.
const fieldPadX, fieldUnitGap = 10, 6

// fieldBoxUnit is fieldBox with unit, when there is one, at its right.
func fieldBoxUnit(c *ui.Context, k *Tokens, key string, value *string, placeholder string, monoFace bool, unit string) (box, in ui.Element) {
	box = ui.Row(c).Grow(1).Height(32).PaddingX(fieldPadX).Gap(fieldUnitGap).Radius(radiusControl).AlignItems(ui.Center).Background(k.Raise2).Border(1, k.Line2)
	box.Children(func() {
		in = ui.TextInputBase(c.Key(key), value).Grow(1).MinWidth(0).Placeholder(placeholder).Label(placeholder).FocusRing(false)
		if monoFace {
			in.Font(MonoFont).FontSize(12)
		} else {
			in.FontSize(13)
		}
		if unit != "" {
			ui.Text(c, unit).FontSize(12).TextColor(k.Muted).SingleLine().Shrink(0)
		}
	})
	if in.Focused() {
		focusRing(box, radiusControl)
	}
	return box, in
}

// field is fieldBox's input.
func field(c *ui.Context, k *Tokens, key string, value *string, placeholder string, monoFace bool) ui.Element {
	_, in := fieldBox(c, k, key, value, placeholder, monoFace)
	return in
}

// settingRow is a switch with its title and, where it has one, a fact the
// title does not say.
func settingRow(c *ui.Context, k *Tokens, key string, on *bool, title, help string) ui.Element {
	return settingRowDisabled(c, k, key, on, title, help, false)
}

func settingRowDisabled(c *ui.Context, k *Tokens, key string, on *bool, title, help string, disabled bool) ui.Element {
	var sw ui.Element
	row := ui.Row(c).Gap(12).Padding(12, 16).Radius(radiusControl).Border(1, k.Line).AlignItems(ui.Center)
	if disabled {
		row.Opacity(0.5)
	}
	row.Children(func() {
		sw = toggle(c, k, key, on, title)
		if disabled {
			sw.Disabled(true).Cursor(ui.CursorDefault)
		}
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(13).FontWeight(600)
			if help != "" {
				ui.Text(c, help).FontSize(11.5).TextColor(k.Faint)
			}
		})
	})
	return sw
}
