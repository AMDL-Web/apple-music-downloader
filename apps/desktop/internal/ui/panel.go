package ui

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// PanelWidth is the tray panel's width in DIPs.
const PanelWidth = 340

// panelMiniRows bounds the other jobs the panel lists under the album
// downloading now.
const panelMiniRows = 2

// Panel builds the tray icon's panel: how many downloads run, the album
// downloading now, today's count, the free space, the next jobs, and the
// way into the app.
func (a *App) Panel(c *ui.Context) {
	a.syncTextsLocale()
	k := a.tokens(c)
	applyTheme(c, k)
	if a.keys.panelPaste == nil {
		a.keys.panelPaste = a.pasteLinkFromPanel
	}
	c.OnShortcut(ui.Cmd, ui.KeyL, a.keys.panelPaste)
	c.OnShortcut(ui.Cmd, ui.KeyV, a.keys.panelPaste)
	s := a.Store
	s.WatchServer()
	c.After(store.ServerEvery)
	c.Root().Background(ui.Transparent)
	box := ui.Column(c).Padding(padCard).Gap(10)
	switch {
	case c.Vibrancy(): // the popover's material on macOS
	case runtime.GOOS == "windows": // which rounds and outlines the flyout
		c.Root().Background(k.Raise)
		box.Background(k.Raise)
	default:
		box.Background(k.Raise).Radius(radiusCard).Border(1, k.Line2)
	}
	closing := false
	sum := s.Summary()
	box.Children(func() {
		a.panelHead(c, k, sum)
		if sum.Now != nil {
			a.panelChips(c, k, sum)
			if a.panelNow(c, k, sum.Now) {
				closing = true
			}
		}
		ui.Grid(c).Columns(2).Gap(8).Children(func() {
			smallCard(c, k, "today", locales.PanelToday(), func() {
				bigValue(c, k, fmt.Sprint(sum.TracksToday), locales.PanelTracksUnit(), 22)
				metaText(c, locales.PanelDownloadsFinished(sum.CompletedToday), 10.5).TextColor(k.Muted)
			})
			title := locales.PanelDisk()
			if a.Settings.Mode == mode.Remote {
				title = locales.PanelServerDisk()
			}
			smallCard(c, k, "disk", title, func() {
				st := s.Server.DownloadsStorage()
				if st == nil || st.TotalBytes == 0 {
					bigValue(c, k, "—", "", 22)
					return
				}
				v, unit := format.Scale(float64(st.FreeBytes))
				bigValue(c, k, format.Number(v, 2), locales.PanelFreeUnit(unit), 22)
				meter(c, k, 1-float64(st.FreeBytes)/float64(st.TotalBytes), 5)
			})
		})
		shown := 0
		for _, j := range s.Jobs {
			if shown == panelMiniRows {
				break
			}
			if j == sum.Now || (j.Status != domain.JobRunning && j.Status != domain.JobQueued) {
				continue
			}
			a.panelMini(c, k, j)
			shown++
		}
		ui.Row(c).Gap(8).Margin(2, 0, 0, 0).Children(func() {
			if button(c, k, buttonPlain, locales.PanelPasteLink(shortcutLabel), nil).Grow(1).Clicked() {
				closing = true
				a.pasteLinkFromPanel()
			}
			b := ui.ButtonBase(c.Key("open")).Grow(1).Height(30).Radius(radiusControl).AlignItems(ui.Center).Justify(ui.Center).Background(k.Pill)
			if b.Clicked() {
				closing = true
				a.Act.ShowWindow()
			}
			b.Cursor(ui.CursorPointer).Children(func() {
				ui.Text(c, locales.ActionOpenAMDL()).FontSize(12.5).FontWeight(700).TextColor(k.PillInk)
			})
		})
	})
	if closing {
		return
	}
	// The flyout does not size itself to native content: fit it to what
	// the last frame laid out. Bounds are a frame late, so the frame that
	// lays out another height asks for the next one as it paints: the
	// store's change may be the last frame the panel gets for seconds.
	if h := box.Bounds().H; h > 0 && h != a.panelH {
		a.panelH = h
		a.Act.FitPanel(h)
	}
	box.Draw(func(_ *ui.Painter, r ui.Rect) {
		if r.H != a.panelH {
			c.Invalidate()
		}
	})
}

// pasteLinkFromPanel pastes any Apple Music link or ISRC on the clipboard into
// home's field, focuses the field, and brings the main window forward.
// Unrelated clipboard text is ignored so passwords or random text are never
// sent to catalog search.
func (a *App) pasteLinkFromPanel() {
	a.pasteClipboardLink()
	a.FocusField()
	a.Act.ShowWindow()
}

func (a *App) pasteClipboardLink() {
	if a.Act == nil {
		return
	}
	clip := a.Act.ClipboardText()
	if strings.TrimSpace(clip) == "" {
		return
	}
	if parsed, ok := store.StandaloneISRC(clip); ok {
		a.clearSearchSelection()
		a.Store.SetOmniText(parsed.Canonical())
		return
	}
	links := store.FindLinks(clip)
	if len(links) == 0 {
		return
	}
	a.clearSearchSelection()
	if len(a.Store.Omni.Links) == 0 {
		a.Store.SetOmniText(strings.Join(links, "\n"))
		return
	}
	merged := make([]string, 0, len(a.Store.Omni.Links)+len(links))
	seen := make(map[string]bool, len(a.Store.Omni.Links)+len(links))
	for _, l := range a.Store.Omni.Links {
		if !seen[l.URL] {
			seen[l.URL] = true
			merged = append(merged, l.URL)
		}
	}
	for _, u := range links {
		if !seen[u] {
			seen[u] = true
			merged = append(merged, u)
		}
	}
	a.Store.SetOmniText(strings.Join(merged, "\n"))
}

func (a *App) clearSearchSelection() {
	if a.Store.Search.Artist.ID != "" {
		a.Store.OpenArtist("")
		a.artistFly.reset()
	}
	a.searchSel = ""
	a.searchKeyed = false
}

func (a *App) panelHead(c *ui.Context, k *Tokens, sum store.Summary) {
	ui.Row(c).Gap(8).AlignItems(ui.Baseline).Children(func() {
		switch {
		case sum.Running > 0:
			bigValue(c, k, fmt.Sprint(sum.Running), "", 30)
			ui.Text(c, locales.PanelDownloading()).FontWeight(600)
		case sum.Queued > 0:
			bigValue(c, k, fmt.Sprint(sum.Queued), "", 30)
			ui.Text(c, locales.PanelQueued()).FontWeight(600)
		default:
			display(c, locales.PanelAllDone(), 24).SingleLine()
		}
		ui.Spacer(c)
		local := a.Settings.Mode == mode.Standalone
		switch a.Store.Conn.Phase {
		case client.Live:
			if local {
				pill(c, k, pillOK, icCheck, locales.PanelLocalLive())
			} else {
				pill(c, k, pillOK, icCheck, locales.PanelServerLive())
			}
		case client.Offline:
			if local {
				pill(c, k, pillBad, icCross, locales.PanelLocalOffline())
			} else {
				pill(c, k, pillBad, icCross, locales.PanelServerOffline())
			}
		default:
			pill(c, k, pillWait, nil, locales.SidebarConnecting())
		}
	})
}

func (a *App) panelChips(c *ui.Context, k *Tokens, sum store.Summary) {
	j := sum.Now
	ui.Row(c).Gap(6).Wrap().Children(func() {
		if sp := j.ShownSpeed(c.Now()); sp > 0 {
			chip(c, k, format.Rate(sp), ui.Color{})
		}
		if r := locales.FormatRemaining(j.Remaining); r != "" {
			chip(c, k, locales.PanelTimeLeft(r), ui.Color{})
		}
		if q := jobQuality(j); q != "" {
			chip(c, k, q, ui.Color{})
		}
		if sum.FailedToday > 0 {
			chip(c, k, locales.PanelFailedToday(sum.FailedToday), k.Bad)
		}
	})
}

// panelNow is the album downloading now, on a wash of its own colors.
// It reports whether clicking the card requested closing the panel.
func (a *App) panelNow(c *ui.Context, k *Tokens, j *store.Job) bool {
	pal := jobPalette(j, false)
	accent := AccentFor(pal, k)
	t1, t2 := k.Fg, k.Muted
	card := ui.ButtonBase(c.Key("now")).Padding(8).Gap(12).Radius(radiusControl).AlignItems(ui.Center).Justify(ui.Start).Label(locales.SidebarDownloadingNow())
	if pal.OK {
		light, deep := backdropColors(k.Raise, pal.Bg, 0.55, ui.Hex("#05104b"), 0.6, 0.55, k.Dark, false)
		card.LinearGradient(ui.LinearGradient{Angle: 135, Stops: []ui.GradientStop{{Color: light.Alpha(0.55), At: 0}, {Color: deep.Alpha(0.55), At: 1}}})
		topBg, botBg := k.Raise.Mix(light, 0.55), k.Raise.Mix(deep, 0.55)
		t1 = ReadableOn(pal.Text1, k, k.Raise, topBg, botBg)
		t2 = ReadableOn(pal.Text2, k, k.Raise, topBg, botBg)
		accent = t1.Mix(accent, 0.3)
	} else {
		card.Background(k.Raise2)
	}
	clicked := false
	if card.Clicked() {
		a.OpenJob(j.ID)
		clicked = true
		a.Act.ShowWindow()
	}
	card.Cursor(ui.CursorPointer).Children(func() {
		widgets.Cover{Image: a.Art.Get(j.ArtworkURL, 112), Placeholder: pal.Bg, Size: 56, Radius: radiusInner, Color: 1}.Show(c)
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(5).Children(func() {
			ui.Text(c, j.Name()).FontSize(14).FontWeight(700).TextColor(t1).SingleLine().Ellipsis("…")
			mono(c, j.By(), 10.5).TextColor(t2).Ellipsis("…")
			albumProgress(c, k, j, "panel-now", 5, t1, t1.Alpha(0.18), accent, t2, 10.5, false)
		})
	})
	return clicked
}

// panelMini is one more running or queued job, small.
func (a *App) panelMini(c *ui.Context, k *Tokens, j *store.Job) {
	pal := jobPalette(j, false)
	queued := j.Status == domain.JobQueued
	ui.Row(c.Key(j.ID)).Gap(10).AlignItems(ui.Center).Children(func() {
		color, dim := float32(0.65), float32(0)
		if queued {
			color, dim = 0, 0.2
		}
		widgets.Cover{Image: a.Art.Get(j.ArtworkURL, 64), Placeholder: pal.Bg, Size: 32, Radius: radiusInner, Color: color, Dim: dim}.Show(c)
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, j.Name()).FontSize(12.5).FontWeight(600).SingleLine().Ellipsis("…")
			ui.Row(c).Children(func() {
				mono(c, j.By(), 10.5).TextColor(k.Muted).Shrink(1).Ellipsis("…")
				ui.Spacer(c)
				state := locales.PanelQueuedLower()
				if !queued {
					state = fmt.Sprintf("%d/%d · %d%%", j.Done(), j.TotalItems, j.Percent())
				}
				metaText(c, state, 10.5).TextColor(k.Muted)
			})
			al, resolving := a.jobAlbum(j)
			widgets.AlbumBar{Album: al, Completed: k.OK, Skipped: k.Skip, Failed: k.Bad, Cancelled: k.Muted, Working: AccentFor(pal, k),
				Live: k.Fg.Alpha(0.32), Track: k.Track, Resolving: resolving && !queued, Height: 3}.Show(c, "mini")
		})
	})
}

// smallCard is one of the panel's two small cards.
func smallCard(c *ui.Context, k *Tokens, key, title string, body func()) {
	ui.Column(c.Key(key)).Padding(10, 12).Gap(6).Radius(radiusControl).Background(k.Fg.Alpha(0.05)).MinWidth(0).Children(func() {
		ui.Text(c, title).FontSize(11).FontWeight(600).TextColor(k.Muted)
		body()
	})
}
