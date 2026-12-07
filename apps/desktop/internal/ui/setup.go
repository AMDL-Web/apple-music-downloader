package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/apps/desktop/locales"
)

// The setup screen: where downloads run, then a checklist of what that mode
// needs, each missing part with the action that fixes it. It opens on the
// first launch, when Settings switches modes, and from Settings to check
// again. It changes the settings only through its own buttons: Start for
// this computer, Use this server for a remote one.

// setupWidth is the setup column's width.
const setupWidth = 600

// statusLine is the height of a row's one-line status, whichever face it is
// in.
const statusLine = 17

// setupForm is what the setup screen holds between frames.
type setupForm struct {
	// first is set on the first launch, which has nowhere to go back to;
	// back is the screen a later setup returns to.
	first bool
	back  Screen
	// mode is the mode the screen shows, which applies with its button;
	// elsewhere marks a wrapper on another machine in standalone mode.
	mode      mode.Kind
	elsewhere bool
	// serverAddr and wrapperAddr are the addresses typed here.
	serverAddr, wrapperAddr string
	// wrapperChecks are the last test of wrapperAddr, from wrapperFrom.
	wrapperChecks  []mode.Check
	wrapperTesting bool
	wrapperTested  string
	wrapperFrom    time.Time
	// wrapperAuto asks the address row to test on its next frame, set when
	// the wrapper is switched to another machine.
	wrapperAuto bool
	// serverFrom is when the test of serverAddr that is running began.
	serverFrom time.Time
	// consent names the tool whose install command shows with Run.
	consent string
	// bootSince is when the guest was first seen starting, for the time
	// it has taken; bootMode is the managed mode it was seen in.
	bootSince time.Time
	bootMode  string
	login     loginForm

	serverAddrSig  *ui.Signal[string]
	wrapperAddrSig *ui.Signal[string]
	placeSig       *ui.Signal[int]
}

func (f *setupForm) ensureSignals() {
	if f.serverAddrSig == nil {
		f.serverAddrSig = ui.NewSignal(f.serverAddr)
	}
	if f.wrapperAddrSig == nil {
		f.wrapperAddrSig = ui.NewSignal(f.wrapperAddr)
	}
	if f.placeSig == nil {
		place := 0
		if f.elsewhere {
			place = 1
		}
		f.placeSig = ui.NewSignal(place)
	}
	f.login.ensureSignals()
}

func (f *setupForm) syncSignals() {
	f.ensureSignals()
	f.serverAddrSig.Set(f.serverAddr)
	f.wrapperAddrSig.Set(f.wrapperAddr)
	place := 0
	if f.elsewhere {
		place = 1
	}
	f.placeSig.Set(place)
	f.login.syncSignals()
}

// OpenSetup shows the setup screen for m; an empty m starts from the choice
// of mode.
func (a *App) OpenSetup(m mode.Kind) {
	f := &a.su
	back := a.Screen
	if back == ScreenSetup || back == ScreenAlbum {
		back = ScreenSettings
	}
	*f = setupForm{first: a.Settings.Mode == "", back: back, mode: m,
		serverAddr: a.Settings.RemoteURL, wrapperAddr: a.Settings.WrapperAddress}
	if a.Setup != nil {
		a.Setup.ForgetServer()
		a.Setup.Recheck()
		a.Setup.Check()
		// A standalone mode without a guest here uses the wrapper it names.
		f.elsewhere = a.Settings.Mode == mode.Standalone && a.Settings.WrapperAddress != "" &&
			(a.Settings.WrapperElsewhere || a.Setup.Guest.State != setup.Ready)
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

	// A tool installed in a terminal shows without a click.
	hidden := c.WindowHidden()
	isStandalone := ui.NewMemo(func() bool {
		_ = a.sig.rev.Get()
		return a.Setup != nil && f.mode == mode.Standalone
	})
	checkTick := ui.NewSignal(uint64(0))
	var cancelCheck func()
	ui.OnCleanup(func() {
		if cancelCheck != nil {
			cancelCheck()
		}
	})
	ui.Effect(func() {
		standalone := isStandalone.Get()
		_ = checkTick.Get()
		if cancelCheck != nil {
			cancelCheck()
			cancelCheck = nil
		}
		if standalone && !hidden.Get() {
			prevQ, prevG := a.Setup.QEMU.State, a.Setup.Guest.State
			a.Setup.Check()
			if a.Setup.QEMU.State != prevQ || a.Setup.Guest.State != prevG {
				c.After(0, a.Sync)
			}
			cancelCheck = c.After(2*time.Second, func() {
				checkTick.Set(checkTick.Peek() + 1)
			})
		}
	})

	ui.Row().Style(
		style.Height(func() style.Length { return style.Px(max(52, bar.Get().Height)) }),
		style.PaddingStart(func() float32 { return bar.Get().Left + 12 }),
		style.PaddingEnd(18), style.Align(style.Center),
	).DragWindow()
	a.scrollArea("setup", 0, func() {
		ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(4, 24, 40, 24)).Children(func() {
			ui.Column().Style(style.Width(setupWidth), style.MaxWidth(setupWidth), style.Gap(24)).Children(func() {
				a.setupHead(k)
				a.setupModes(k)
				ui.DynamicOn(func() mode.Kind {
					_ = a.sig.rev.Get()
					return f.mode
				}, func(m mode.Kind) {
					switch m {
					case mode.Standalone:
						a.setupLocal(k)
					case mode.Remote:
						a.setupRemote(k)
					}
				})
			})
		})
	}).Style(style.Grow(1))
}

func (a *App) setupHead(k *Tokens) {
	ui.Row().Style(style.Gap(14), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(44), style.Height(44), style.Radius(radiusControl+padControl), style.Background(k.TileHome), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Icon(icNote).Style(style.FontSize(22), style.TextColor(style.RGB(255, 255, 255)))
		})
		display(locales.SetupTitle(), 28).Style(style.Grow(1))
		ui.Show(func() bool {
			_ = a.sig.rev.Get()
			return !a.su.first
		}, func() {
			button(k, buttonPlain, locales.ActionClose(), nil).OnClick(func() {
				a.closeSetup()
			})
		})
	})
}

// setupModes are the two places downloads can run, as cards.
func (a *App) setupModes(k *Tokens) {
	f := &a.su
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Show(func() bool {
			_ = a.sig.rev.Get()
			return f.mode == ""
		}, func() {
			label(k, locales.SetupWhereRun())
		})
		ui.Row().Style(style.Gap(14)).Children(func() {
			modeCard := func(m mode.Kind, ic *ui.SVG, title string) {
				off := a.Demo && m == mode.Standalone
				isOn := func() bool {
					_ = a.sig.rev.Get()
					return f.mode == m
				}
				attrs := []style.Attr{
					style.Grow(1), style.Basis(0), style.Height(64), style.Padding(0, 18, 0, 18),
					style.Gap(12), style.Radius(radiusCard), style.BorderWidth(1),
					style.Background(k.Raise), style.Align(style.Center),
					style.Dynamic(func() style.Attr {
						if isOn() {
							return style.BorderColor(k.Accent)
						}
						if off {
							return style.BorderColor(k.Line2)
						}
						return style.Of(style.BorderColor(k.Line2), style.Hover(style.Background(k.Raise2)))
					}),
				}
				if off {
					attrs = append(attrs, style.Opacity(0.5))
				} else {
					attrs = append(attrs, style.Cursor(style.CursorPointer))
				}
				b := ui.ButtonBase().Key("mode-" + string(m)).Disabled(off).Label(title).Style(attrs...)
				b.OnClick(func() {
					if f.mode != m {
						f.mode, f.consent = m, ""
						if a.Setup != nil {
							a.Setup.Recheck()
						}
						a.Sync()
					}
				})
				b.Children(func() {
					ui.Icon(ic).Style(style.FontSize(20), style.TextColor(func() style.Color {
						if isOn() {
							return k.Accent
						}
						return k.Muted
					}))
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(2)).Children(func() {
						ui.Text(title).Style(style.FontSize(14), style.FontWeight(650), style.SingleLine(true))
						if off {
							ui.Text(locales.SetupDemoNoLocal()).Style(style.FontSize(12), style.TextColor(k.Muted), style.SingleLine(true))
						}
					})
					ui.Show(isOn, func() {
						ui.Box().Style(style.Width(20), style.Height(20), style.Radius(radiusFull), style.Background(k.Accent), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							ui.Icon(icCheck).Style(style.FontSize(12), style.TextColor(k.AccentInk))
						})
					})
				})
			}
			modeCard(mode.Remote, icServer, locales.SettingsModeRemote())
			modeCard(mode.Standalone, icLaptop, locales.SidebarThisComputer())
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
