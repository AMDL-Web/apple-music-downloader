package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

// The setup screen: where downloads run, then a checklist of what that mode
// needs, each missing part with the action that fixes it. It opens on the
// first launch, when Settings switches modes, and from Settings to check
// again. It changes the settings only through its own buttons: Start for
// this computer, Use this server for a remote one.

// setupWidth is the focused welcome card column's width.
const setupWidth = 456

// statusLine is the height of a row's one-line status, whichever face it is
// in.
const statusLine = 17

// setupForm is what the setup screen holds between frames.
type setupForm struct {
	// first is set on the first launch, which has nowhere to go back to;
	// back is the screen a later setup returns to.
	first bool
	back  Screen
	// mode is the mode the screen shows, which applies with its button.
	mode mode.Kind
	// serverAddr is the remote server address typed here.
	serverAddr string
	// serverFrom is when the test of serverAddr that is running began.
	serverFrom time.Time
	login      loginForm

	serverAddrSig *ui.Signal[string]
}

func (f *setupForm) ensureSignals() {
	if f.serverAddrSig == nil {
		f.serverAddrSig = ui.NewSignal(f.serverAddr)
	}
	f.login.ensureSignals()
}

func (f *setupForm) syncSignals() {
	f.ensureSignals()
	f.serverAddrSig.Set(f.serverAddr)
	f.login.syncSignals()
}

// OpenSetup shows the setup screen for m; an empty m opens directly in local
// Standalone mode (or Remote in demo builds) so local Apple ID sign-in is the
// primary flow.
func (a *App) OpenSetup(m mode.Kind) {
	f := &a.su
	back := a.Screen
	if back == ScreenSetup || back == ScreenAlbum {
		back = ScreenSettings
	}
	if m == "" {
		if a.Demo {
			m = mode.Remote
		} else {
			m = mode.Standalone
		}
	}
	*f = setupForm{first: a.Settings.Mode == "", back: back, mode: m,
		serverAddr: a.Settings.RemoteURL}
	if a.Setup != nil {
		a.Setup.ForgetServer()
	}
	f.ensureSignals()
	a.Store.CloseDetail()
	a.Screen = ScreenSetup
	a.Sync()
}

// closeSetup leaves the setup screen for where it was opened from, or home.
func (a *App) closeSetup() {
	back := a.su.back
	if a.su.first || a.Settings.Mode == "" {
		back = ScreenHome
	}
	a.Go(back)
}

func (a *App) setupScreen(k *Tokens) {
	c := ui.Current()
	a.ensureSignals()
	f := &a.su
	f.ensureSignals()

	bar := c.TitleBar()
	ui.Shortcut(0, ui.KeyEscape, func() {
		if !f.first {
			a.closeSetup()
		}
	})

	ui.WatchFunc(func() struct{} {
		_ = a.sig.rev.Get()
		return struct{}{}
	}, func(_, _ struct{}) {
		f.syncSignals()
	}, nil)

	ui.Box().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Overflow(style.Clip)).Children(func() {
		widgets.ShowPrismBackdrop(k.Ground, k.Dark, a.FlatBackdrop)

		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Row().Style(
				style.Height(func() style.Length { return style.Px(max(52, bar.Get().Height)) }),
				style.PaddingStart(func() float32 { return bar.Get().Left + 12 }),
				style.PaddingEnd(18), style.Align(style.Center), style.Justify(style.End),
			).DragWindow().Children(func() {
				ui.Show(func() bool {
					_ = a.sig.rev.Get()
					return !a.su.first
				}, func() {
					button(k, buttonGhost, locales.ActionClose(), nil).Style(style.Height(30)).OnClick(func() {
						a.closeSetup()
					})
				})
			})
			ui.Column().Style(
				style.Grow(1), style.Width(style.Fill),
				style.Align(style.Center), style.Justify(style.Center),
				style.Padding(0, 24, 48, 24),
			).Children(func() {
				ui.Column().Style(style.Width(setupWidth), style.MaxWidth(setupWidth), style.Gap(20), style.Align(style.Stretch)).Children(func() {
					ui.DynamicOn(func() mode.Kind {
						_ = a.sig.rev.Get()
						return f.mode
					}, func(m mode.Kind) {
						switch m {
						case mode.Remote:
							a.setupHero(k, true, locales.SetupRemoteTitle(), locales.SetupRemoteSubtitle())
							a.setupRemote(k)
						default:
							a.setupLocal(k)
						}
						a.setupModeFootnote(k, m)
					})
				})
			})
		})
	})
}

func (a *App) setupHero(k *Tokens, remote bool, title, subtitle string) {
	ui.Column().Style(style.Align(style.Center), style.Gap(10), style.Padding(0, 8, 4, 8)).Children(func() {
		if remote {
			ui.Box().Style(
				style.Width(60), style.Height(60), style.Radius(16),
				style.Align(style.Center), style.Justify(style.Center),
				style.BorderWidth(1), style.BorderColor(style.RGB(255, 255, 255).Alpha(0.16)),
				ui.GradientFill(ui.LinearGradient{
					Angle: 145,
					Stops: []ui.GradientStop{
						{Color: widgets.IconIndigo, At: 0},
						{Color: style.Hex("#425ad4"), At: 1},
					},
				}),
			).Children(func() {
				ui.Icon(icServer).Style(style.FontSize(26), style.TextColor(style.RGB(255, 255, 255)))
			})
		} else {
			// Native vector rendition of AMDL's signature four-bar spectrum app icon.
			rim := style.RGB(255, 255, 255).Alpha(0.14)
			if !k.Dark {
				rim = style.RGB(0, 0, 0).Alpha(0.10)
			}
			ui.Box().Style(
				style.Width(60), style.Height(60), style.Radius(16),
				style.Background(style.Hex("#0a0a0a")),
				style.BorderWidth(1), style.BorderColor(rim),
				style.Align(style.Center), style.Justify(style.Center),
			).Children(func() {
				ui.Row().Style(style.Height(34), style.Gap(4), style.Align(style.End)).Children(func() {
					bar := func(h float32, col style.Color) {
						ui.Box().Style(style.Width(7), style.Height(h), style.Radius(radiusFull), style.Background(col))
					}
					bar(20, widgets.IconRose)
					bar(34, widgets.IconAmber)
					bar(15, widgets.IconMint)
					bar(27, widgets.IconIndigo)
				})
			})
		}
		display(title, 24).Style(style.TextAlign(style.Center), style.Padding(4, 0, 0, 0))
		if subtitle != "" {
			ui.Text(subtitle).Style(style.FontSize(13), style.TextColor(k.Muted), style.TextAlign(style.Center), style.LineHeight(1.5))
		}
	})
}

// setupInfoRow renders a clean macOS-style welcome list item with a soft-tinted
// icon well, title + subtitle, and optional right-side action or status badge.
func setupInfoRow(k *Tokens, key string, ic *ui.SVG, wellBg, icColor style.Color, title, sub string, monoSub bool, right func()) {
	ui.Row().Key(key).Style(style.MinHeight(64), style.Padding(12, 16, 12, 16), style.Gap(14), style.Align(style.Center)).Children(func() {
		ui.Box().Style(
			style.Width(36), style.Height(36), style.Radius(10), style.NoShrink(true),
			style.Background(wellBg), style.Align(style.Center), style.Justify(style.Center),
		).Children(func() {
			ui.Icon(ic).Style(style.FontSize(16), style.TextColor(icColor))
		})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
			ui.Text(title).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(true))
			if sub != "" {
				attrs := []style.Attr{style.FontSize(12), style.TextColor(k.Muted), style.SingleLine(true), style.Ellipsis("…")}
				if monoSub {
					attrs = append(attrs, style.Font(MonoFont), style.FontSize(11.5))
				}
				ui.Text(sub).Style(attrs...)
			}
		})
		if right != nil {
			right()
		}
	})
}

// setupModeFootnote keeps local standalone setup as the primary flow and
// offers remote server connection (or returning to local mode) as a quiet
// small-text link underneath.
func (a *App) setupModeFootnote(k *Tokens, current mode.Kind) {
	f := &a.su
	if current == mode.Remote && a.Demo {
		return
	}
	target := mode.Remote
	text := locales.SetupUseRemoteLink()
	if current == mode.Remote {
		target = mode.Standalone
		text = locales.SetupUseLocalLink()
	}
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(4, 0, 0, 0)).Children(func() {
		ui.ButtonBase().Key("setup-switch-"+string(target)).Label(text).Style(
			style.Padding(4, 8), style.Radius(radiusControl), style.Cursor(style.CursorPointer),
			style.Hover(style.Background(k.Raise)),
		).OnClick(func() {
			if f.mode != target {
				f.mode = target
				a.Sync()
			}
		}).Children(func() {
			ui.Text(text).Style(style.FontSize(12), style.TextColor(k.Faint))
		})
	})
}

// setupSection is a checklist card's heading, with what sits at its right.
func setupSection(k *Tokens, title string, right func()) {
	ui.Row().Style(style.Height(48), style.Padding(0, 16, 0, 16), style.Gap(12), style.Align(style.Center)).Children(func() {
		label(k, title).Style(style.Grow(1))
		if right != nil {
			right()
		}
	})
}

// setupRow is one requirement: its state, title and status, the action at
// its right, and below it, when body is set, what it needs now.
func setupRow(k *Tokens, key string, st setup.State, title, status string, mono bool, action, body func()) {
	var statusFn func() string
	if status != "" {
		statusFn = func() string { return status }
	}
	setupRowFn(k, key, st, title, statusFn, mono, action, body)
}

func setupRowFn(k *Tokens, key string, st setup.State, title string, statusFn func() string, mono bool, action, body func()) {
	ui.Column().Key(key).Children(func() {
		attrs := []style.Attr{style.MinHeight(60), style.Padding(12, 16, 12, 16), style.Gap(12), style.Align(style.Center)}
		if st == setup.Unchecked {
			attrs = append(attrs, style.Opacity(0.45))
		}
		ui.Row().Style(attrs...).Children(func() {
			setupGlyph(k, st)
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(title).Style(style.FontSize(13.5), style.FontWeight(600), style.SingleLine(true))
				if statusFn != nil {
					tAttrs := []style.Attr{style.FontSize(12), style.TextColor(k.Faint), style.LineHeight(1.4)}
					if mono {
						tAttrs = append(tAttrs, style.Font(MonoFont), style.FontSize(11.5))
					}
					// A failure's reason is read whole; the other states
					// keep to one line of one height, in either face, so a
					// row that changes state does not move the rows below.
					if st != setup.Failed {
						tAttrs = append(tAttrs, style.SingleLine(true), style.Ellipsis("…"), style.Height(statusLine))
					}
					ui.Text(statusFn).Style(tAttrs...)
				}
			})
			if action != nil {
				action()
			}
		})
		if body != nil {
			ui.Column().Style(style.Padding(0, 16, 16, 48), style.Gap(10)).Children(body)
		}
	})
}

// setupGlyph is a requirement's state as a mark: met, needs an action,
// failed, under way, or waiting on one before it.
func setupGlyph(k *Tokens, st setup.State) {
	box := ui.Box().Style(style.Width(20), style.Height(20), style.Radius(radiusFull), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true))
	switch st {
	case setup.Ready:
		box.Style(style.Background(k.OK)).Children(func() {
			ui.Icon(icCheck).Style(style.FontSize(12), style.TextColor(k.Raise))
		})
	case setup.Missing:
		box.Style(style.BorderWidth(2), style.BorderColor(k.Warn)).Children(func() {
			ui.Icon(icWarn).Style(style.FontSize(13), style.TextColor(k.Warn))
		})
	case setup.Failed:
		box.Style(style.Background(k.Bad)).Children(func() {
			ui.Icon(icCross).Style(style.FontSize(11), style.TextColor(k.Raise))
		})
	case setup.Working, setup.Checking:
		box.Children(func() {
			ui.Spinner().Style(style.FontSize(18), style.TextColor(k.Accent))
		})
	default:
		box.Style(style.BorderWidth(2), style.BorderColor(k.Line2))
	}
}

// setupFoot is the line under the checklist: how many requirements are met,
// and the screen's button.
func setupFoot(k *Tokens, ready, total int, buttons func()) {
	ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
		text := locales.SetupReady()
		if ready < total {
			text = locales.SetupOfReady(ready, total)
		}
		ui.Text(text).Style(style.FontSize(12), style.TextColor(k.Faint), style.Grow(1))
		buttons()
	})
}

// commandBox shows a command as it will run, whole, wrapping when long:
// it is what the user agrees to. Copy and, when the app may run it, Run sit
// at its right.
func (a *App) commandBox(k *Tokens, cmd string, run func()) {
	ui.Row().Style(style.MinHeight(40), style.Padding(padControl, 0, padControl, 0), style.PaddingStart(12), style.PaddingEnd(padControl), style.Gap(8), style.Radius(radiusControl), style.Background(k.Ink), style.BorderWidth(1), style.BorderColor(k.Line), style.Align(style.Start)).Children(func() {
		ui.Text("$").Style(style.Font(MonoFont), style.FontSize(12), style.LineHeight(1.5), style.Padding(6, 0, 6, 0), style.TextColor(k.Faint))
		ui.Text(cmd).Style(style.Font(MonoFont), style.FontSize(12), style.LineHeight(1.5), style.Padding(6, 0, 6, 0), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		// The buttons sit padControl inside the box, so they take the next
		// radius in.
		button(k, buttonGhost, locales.ActionCopy(), nil).Style(style.Height(32), style.Radius(radiusInner), style.AlignSelf(style.Center)).OnClick(func() {
			a.Act.CopyText(cmd)
		})
		if run != nil {
			button(k, buttonPrimary, locales.ActionRun(), nil).Style(style.Height(32), style.Radius(radiusInner), style.AlignSelf(style.Center)).OnClick(run)
		}
	})
}

const outputTailShown = 6

// outputTailKey returns a comparable key covering the visible tail lines so
// updates past the 200-line ring cap in setup.Run still re-render outputTail.
func outputTailKey(lines []string) string {
	from := max(0, len(lines)-outputTailShown)
	return strings.Join(lines[from:], "\n")
}

// outputTail is the last lines a command printed, the oldest fading out.
func outputTail(k *Tokens, lines []string) {
	from := max(0, len(lines)-outputTailShown)
	box := ui.Box().Style(style.Height(112), style.Radius(radiusControl), style.Background(k.Ink), style.BorderWidth(1), style.BorderColor(k.Line), style.Overflow(style.Clip))
	box.Children(func() {
		ui.Column().Style(style.Position(style.Absolute), style.Left(12), style.Right(12), style.Bottom(8)).Children(func() {
			for i, l := range lines[from:] {
				ui.Text(l).Key(i).Style(style.Font(MonoFont), style.FontSize(11), style.LineHeight(1.6), style.TextColor(k.Faint), style.SingleLine(true))
			}
		})
		ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Height(28), ui.GradientFill(ui.LinearGradient{From: k.Ink, To: k.Ink.Alpha(0), Angle: 180})).PassThrough(true)
	})
}
