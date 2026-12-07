package ui

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/egoist/mygo/style"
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
func (a *App) Panel() {
	a.ensureSignals()
	c := ui.Current()
	if a.sig.ctx == nil {
		a.attachCtx(c)
	}
	a.syncTextsLocale()
	if a.keys.panelPaste == nil {
		a.keys.panelPaste = a.pasteLinkFromPanel
	}
	ui.Shortcut(ui.Cmd, ui.KeyL, a.keys.panelPaste)
	ui.Shortcut(ui.Cmd, ui.KeyV, a.keys.panelPaste)

	s := a.Store
	var cancelPoll func()
	var poll func()
	poll = func() {
		s.WatchServer()
		cancelPoll = c.After(store.ServerEvery, poll)
	}
	poll()
	ui.OnCleanup(func() {
		if cancelPoll != nil {
			cancelPoll()
		}
	})

	a.syncTheme(c)
	ui.Watch(a.sig.theme.Get, func(string, string) {
		a.syncTheme(c)
	})

	ui.DynamicOn(func() bool {
		_ = a.sig.theme.Get()
		return a.tokensFor(c).Dark
	}, func(dark bool) {
		k := &LightTokens
		if dark {
			k = &DarkTokens
		}
		vib := c.Vibrancy()
		c.Root().Style(style.Background(func() style.Color {
			if !vib.Get() && runtime.GOOS == "windows" {
				return k.Raise
			}
			return style.Transparent
		}))
		box := ui.Column().Style(
			style.Padding(padCard), style.Gap(10),
			style.Dynamic(func() style.Attr {
				switch {
				case vib.Get():
					return style.Attr{}
				case runtime.GOOS == "windows":
					return style.Background(k.Raise)
				default:
					return style.Of(style.Background(k.Raise), style.Radius(radiusCard), style.BorderWidth(1), style.BorderColor(k.Line2))
				}
			}),
		)
		closing := false
		box.Children(func() {
			ui.Dynamic(func() {
				_ = a.sig.rev.Get()
				sum := s.Summary()
				a.panelHead(k, sum)
				if sum.Now != nil {
					a.panelChips(k, sum)
					a.panelNow(k, sum.Now, &closing)
				}
				ui.Box().Style(style.Columns(style.Repeat(2, style.Fr(1))), style.Gap(8)).Children(func() {
					smallCard(k, "today", locales.PanelToday(), func() {
						bigValue(k, fmt.Sprint(sum.TracksToday), locales.PanelTracksUnit(), 22)
						metaText(locales.PanelDownloadsFinished(sum.CompletedToday), 10.5).Style(style.TextColor(k.Muted))
					})
					title := locales.PanelDisk()
					if a.Settings.Mode == mode.Remote {
						title = locales.PanelServerDisk()
					}
					smallCard(k, "disk", title, func() {
						st := s.Server.DownloadsStorage()
						if st == nil || st.TotalBytes == 0 {
							bigValue(k, "—", "", 22)
							return
						}
						v, unit := format.Scale(float64(st.FreeBytes))
						bigValue(k, format.Number(v, 2), locales.PanelFreeUnit(unit), 22)
						meter(k, 1-float64(st.FreeBytes)/float64(st.TotalBytes), 5)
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
					a.panelMini(k, j)
					shown++
				}
			})
			ui.Row().Style(style.Gap(8), style.Margin(2, 0, 0, 0)).Children(func() {
				button(k, buttonPlain, locales.PanelPasteLink(shortcutLabel), nil).Style(style.Grow(1)).OnClick(func() {
					closing = true
					a.pasteLinkFromPanel()
				})
				b := ui.ButtonBase().Key("open").Style(
					style.Grow(1), style.Height(30), style.Radius(radiusControl),
					style.Align(style.Center), style.Justify(style.Center),
					style.Background(k.Pill), style.Cursor(style.CursorPointer),
				)
				b.OnClick(func() {
					closing = true
					a.Act.ShowWindow()
				})
				b.Children(func() {
					ui.Text(locales.ActionOpenAMDL()).Style(style.FontSize(12.5), style.FontWeight(700), style.TextColor(k.PillInk))
				})
			})
		})
		boxSize := box.Size()
		ui.Effect(func() {
			h := boxSize.Get().Height
			if closing || h <= 0 || h == a.panelH {
				return
			}
			a.panelH = h
			a.Act.FitPanel(h)
		})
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

func (a *App) panelHead(k *Tokens, sum store.Summary) {
	ui.Row().Style(style.Gap(8), style.Align(style.Baseline)).Children(func() {
		switch {
		case sum.Running > 0:
			bigValue(k, fmt.Sprint(sum.Running), "", 30)
			ui.Text(locales.PanelDownloading()).Style(style.FontWeight(600))
		case sum.Queued > 0:
			bigValue(k, fmt.Sprint(sum.Queued), "", 30)
			ui.Text(locales.PanelQueued()).Style(style.FontWeight(600))
		default:
			display(locales.PanelAllDone(), 24).Style(style.SingleLine(true))
		}
		ui.Spacer()
		local := a.Settings.Mode == mode.Standalone
		switch a.Store.Conn.Phase {
		case client.Live:
			if local {
				pill(k, pillOK, icCheck, locales.PanelLocalLive())
			} else {
				pill(k, pillOK, icCheck, locales.PanelServerLive())
			}
		case client.Offline:
			if local {
				pill(k, pillBad, icCross, locales.PanelLocalOffline())
			} else {
				pill(k, pillBad, icCross, locales.PanelServerOffline())
			}
		default:
			pill(k, pillWait, nil, locales.SidebarConnecting())
		}
	})
}

func (a *App) panelChips(k *Tokens, sum store.Summary) {
	c := ui.Current()
	j := sum.Now
	ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
		if sp := j.ShownSpeed(c.Now()); sp > 0 {
			chip(k, format.Rate(sp), style.Color{})
		}
		if r := locales.FormatRemaining(j.Remaining); r != "" {
			chip(k, locales.PanelTimeLeft(r), style.Color{})
		}
		if q := jobQuality(j); q != "" {
			chip(k, q, style.Color{})
		}
		if sum.FailedToday > 0 {
			chip(k, locales.PanelFailedToday(sum.FailedToday), k.Bad)
		}
	})
}

// panelNow is the album downloading now, on a wash of its own colors.
func (a *App) panelNow(k *Tokens, j *store.Job, closing *bool) {
	pal := jobPalette(j, false)
	accent := AccentFor(pal, k)
	t1, t2 := k.Fg, k.Muted
	attrs := []style.Attr{
		style.Padding(8), style.Gap(12), style.Radius(radiusControl),
		style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer),
	}
	if pal.OK {
		light, deep := backdropColors(k.Raise, pal.Bg, 0.55, style.Hex("#05104b"), 0.6, 0.55, k.Dark, false)
		attrs = append(attrs, ui.GradientFill(ui.LinearGradient{Angle: 135, Stops: []ui.GradientStop{{Color: light.Alpha(0.55), At: 0}, {Color: deep.Alpha(0.55), At: 1}}}))
		topBg, botBg := k.Raise.Mix(light, 0.55), k.Raise.Mix(deep, 0.55)
		t1 = ReadableOn(pal.Text1, k, k.Raise, topBg, botBg)
		t2 = ReadableOn(pal.Text2, k, k.Raise, topBg, botBg)
		accent = t1.Mix(accent, 0.3)
	} else {
		attrs = append(attrs, style.Background(k.Raise2))
	}
	card := ui.ButtonBase().Key("now").Style(attrs...).Label(locales.SidebarDownloadingNow())
	card.OnClick(func() {
		a.OpenJob(j.ID)
		*closing = true
		a.Act.ShowWindow()
	})
	card.Children(func() {
		widgets.Cover{Image: a.Art.Get(j.ArtworkURL, 112), Placeholder: pal.Bg, Size: 56, Radius: radiusInner, Color: 1}.Show()
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(5)).Children(func() {
			ui.Text(j.Name()).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(t1), style.SingleLine(true), style.Ellipsis("…"))
			mono(j.By(), 10.5).Style(style.TextColor(t2), style.Ellipsis("…"))
			albumProgress(k, j, "panel-now", 5, t1, t1.Alpha(0.18), accent, t2, 10.5, false)
		})
	})
}

// panelMini is one more running or queued job, small.
func (a *App) panelMini(k *Tokens, j *store.Job) {
	pal := jobPalette(j, false)
	queued := j.Status == domain.JobQueued
	ui.Row().Key(j.ID).Style(style.Gap(10), style.Align(style.Center)).Children(func() {
		color, dim := float32(0.65), float32(0)
		if queued {
			color, dim = 0, 0.2
		}
		widgets.Cover{Image: a.Art.Get(j.ArtworkURL, 64), Placeholder: pal.Bg, Size: 32, Radius: radiusInner, Color: color, Dim: dim}.Show()
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(j.Name()).Style(style.FontSize(12.5), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
			ui.Row().Children(func() {
				mono(j.By(), 10.5).Style(style.TextColor(k.Muted), style.Shrink(1), style.Ellipsis("…"))
				ui.Spacer()
				state := locales.PanelQueuedLower()
				if !queued {
					state = fmt.Sprintf("%d/%d · %d%%", j.Done(), j.TotalItems, j.Percent())
				}
				metaText(state, 10.5).Style(style.TextColor(k.Muted))
			})
			al, resolving := a.jobAlbum(j)
			widgets.AlbumBar{Album: al, Completed: k.OK, Skipped: k.Skip, Failed: k.Bad, Cancelled: k.Muted, Working: AccentFor(pal, k),
				Live: k.Fg.Alpha(0.32), Track: k.Track, Resolving: resolving && !queued, Height: 3}.Show("mini")
		})
	})
}

// smallCard is one of the panel's two small cards.
func smallCard(k *Tokens, key, title string, body func()) {
	ui.Column().Key(key).Style(style.Padding(10, 12), style.Gap(6), style.Radius(radiusControl), style.Background(k.Fg.Alpha(0.05)), style.MinWidth(0)).Children(func() {
		ui.Text(title).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(k.Muted))
		body()
	})
}
