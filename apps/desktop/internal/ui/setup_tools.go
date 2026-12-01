package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/setup"
	"amdl/internal/format"
	"amdl/internal/wrapperhost"
)

// ffmpegToolRow is the setup checklist row for ffmpeg: prefers in-app download
// of the minimal LGPL build when missing on a supported platform, while keeping
// Choose… and package-manager installation available as secondary options and
// handling invalid explicit path overrides first.
func (a *App) ffmpegToolRow(c *ui.Context, k *Tokens) {
	s := a.Setup
	t := s.FFmpeg
	dl := s.FFmpegDL
	run := s.Run
	if run != nil && run.Tool != "ffmpeg" {
		run = nil
	}
	switch {
	case dl.State == setup.Working:
		a.ffmpegProgressRow(c, k, dl)
	case run != nil && run.State == setup.Working:
		a.toolRow(c, k, "ffmpeg", t, a.chooseFFmpeg)
	case t.State == setup.Ready:
		setupRow(c, k, "ffmpeg", setup.Ready, "ffmpeg", t.Path, true, nil, nil)
	case t.State == setup.Missing && t.InvalidOverride:
		status := t.Err
		if status == "" {
			status = "Configured path not found"
		}
		setupRow(c, k, "ffmpeg", setup.Failed, "ffmpeg", status, false, func() {
			if button(c, k, buttonGhost, "Choose…", nil).Clicked() {
				a.chooseFFmpeg()
			}
			if button(c, k, buttonPlain, "Clear path", nil).Clicked() {
				a.clearFFmpeg()
			}
		}, nil)
	case dl.State == setup.Failed && t.State != setup.Ready:
		setupRow(c, k, "ffmpeg", setup.Failed, "ffmpeg", dl.Err, false, func() {
			if button(c, k, buttonGhost, "Choose…", nil).Clicked() {
				a.chooseFFmpeg()
			}
			if dl.Available && button(c, k, buttonPlain, "Try again", nil).Clicked() {
				s.DownloadFFmpeg()
			}
		}, func() {
			a.installHow(c, k, "ffmpeg", t.Install)
		})
	case run != nil && run.State == setup.Failed && t.State != setup.Ready && dl.Available && !t.InvalidOverride:
		status := "Failed · " + run.Err
		if run.Canceled {
			status = "Canceled"
		}
		setupRow(c, k, "ffmpeg", setup.Failed, "ffmpeg", status, false, func() {
			if button(c, k, buttonGhost, "Choose…", nil).Clicked() {
				a.chooseFFmpeg()
			}
			if button(c, k, buttonGhost, "Try again", nil).Clicked() {
				s.Install("ffmpeg", a.Settings.FFmpeg)
			}
			if button(c, k, buttonPlain, "Download", nil).Clicked() {
				s.DismissRun()
				s.DownloadFFmpeg()
			}
		}, func() {
			a.commandBox(c, k, run.Command, nil)
			if len(run.Lines) > 0 {
				outputTail(c, k, run.Lines)
			}
		})
	case t.State == setup.Missing && dl.Available && (run == nil || run.State != setup.Failed):
		var body func()
		if a.su.ffmpegAlt {
			body = func() { a.installHow(c, k, "ffmpeg", t.Install) }
		}
		setupRow(c, k, "ffmpeg", setup.Missing, "ffmpeg", format.Bytes(dl.Size), true, func() {
			if button(c, k, buttonGhost, "Choose…", nil).Clicked() {
				a.chooseFFmpeg()
			}
			moreLabel := "Other…"
			if a.su.ffmpegAlt {
				moreLabel = "Hide"
			}
			if button(c, k, buttonGhost, moreLabel, nil).Clicked() {
				a.su.ffmpegAlt = !a.su.ffmpegAlt
			}
			if button(c, k, buttonPlain, "Download", nil).Clicked() {
				a.su.ffmpegAlt = false
				s.DownloadFFmpeg()
			}
		}, body)
	default:
		a.toolRow(c, k, "ffmpeg", t, a.chooseFFmpeg)
	}
}

func (a *App) ffmpegProgressRow(c *ui.Context, k *Tokens, dl setup.FFmpegDownload) {
	status, frac := "Downloading", -1.0
	switch dl.Progress.Phase {
	case wrapperhost.Downloading:
		if dl.Size > 0 && dl.Progress.Done > 0 {
			frac = float64(dl.Progress.Done) / float64(dl.Size)
		}
	case wrapperhost.Verifying:
		status = "Checking sha256"
	case wrapperhost.Unpacking:
		status = "Unpacking"
	}
	setupRow(c, k, "ffmpeg", setup.Working, "ffmpeg", status, false, func() {
		if dl.Progress.Phase == wrapperhost.Downloading && button(c, k, buttonGhost, "Cancel", nil).Clicked() {
			a.Setup.CancelFFmpegDownload()
		}
	}, func() {
		ui.Progress(c, frac).Height(6)
		if dl.Progress.Phase == wrapperhost.Downloading && dl.Size > 0 {
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				mono(c, sizeOf(dl.Progress.Done, dl.Size), 12).TextColor(k.Muted).Grow(1)
				if dl.Rate > 0 {
					mono(c, format.Rate(dl.Rate), 12).TextColor(k.Muted)
				}
			})
		}
	})
}

// toolRow is ffmpeg or QEMU: found, or missing with its install command,
// which runs only after Run, or under way with its output.
func (a *App) toolRow(c *ui.Context, k *Tokens, name string, t setup.Tool, choose func()) {
	s := a.Setup
	f := &a.su
	run := s.Run
	if run != nil && run.Tool != name {
		run = nil
	}
	switch {
	case run != nil && run.State == setup.Working:
		elapsed := c.Now().Sub(run.Started)
		c.After(time.Second - elapsed%time.Second)
		setupRow(c, k, name, setup.Working, name, "Installing · "+clock(elapsed), false, func() {
			if button(c, k, buttonGhost, "Cancel", nil).Clicked() {
				s.CancelRun()
			}
		}, func() {
			a.commandBox(c, k, run.Command, nil)
			outputTail(c, k, run.Lines)
		})
	case run != nil && run.State == setup.Failed && t.State != setup.Ready:
		status := "Failed · " + run.Err
		if run.Canceled {
			status = "Canceled"
		}
		setupRow(c, k, name, setup.Failed, name, status, false, func() {
			if choose != nil && button(c, k, buttonGhost, "Choose…", nil).Clicked() {
				choose()
			}
			if button(c, k, buttonPlain, "Try again", nil).Clicked() {
				s.Install(name, a.Settings.FFmpeg)
			}
		}, func() {
			a.commandBox(c, k, run.Command, nil)
			if len(run.Lines) > 0 {
				outputTail(c, k, run.Lines)
			}
		})
	case t.State == setup.Ready:
		setupRow(c, k, name, setup.Ready, name, t.Path, true, nil, nil)
	case t.State == setup.Missing:
		status := "Not installed"
		if t.Err != "" {
			status = t.Err
		}
		asked := f.consent == name
		var body func()
		// A command the app may run shows once asked for; one only the user
		// can run shows at once.
		if asked || len(t.Install.Args) == 0 {
			body = func() { a.installHow(c, k, name, t.Install) }
		}
		setupRow(c, k, name, setup.Missing, name, status, false, func() {
			if choose != nil && button(c, k, buttonGhost, "Choose…", nil).Clicked() {
				choose()
			}
			if !asked && len(t.Install.Args) > 0 && button(c, k, buttonPlain, "Install…", nil).Clicked() {
				f.consent = name
			}
		}, body)
	default:
		setupRow(c, k, name, setup.Checking, name, "", false, nil, nil)
	}
}

// installHow is a missing tool's install command, with Run when the app may
// run it, else with the page to get it from.
func (a *App) installHow(c *ui.Context, k *Tokens, name string, in setup.Install) {
	var run func()
	if len(in.Args) > 0 {
		run = func() {
			a.su.consent = ""
			a.Setup.Install(name, a.Settings.FFmpeg)
		}
	}
	if len(in.Args) == 0 && in.URL != "" {
		// A sentence, not a command: nothing to copy into a terminal.
		ui.Text(c, strings.ToUpper(in.Command[:1])+in.Command[1:]).FontSize(12.5).TextColor(k.Muted).LineHeight(1.5)
	} else {
		a.commandBox(c, k, in.Command, run)
	}
	if in.URL != "" {
		ui.Row(c).Children(func() {
			if button(c, k, buttonPlain, "Open "+siteOf(in.URL), nil).Clicked() {
				a.Act.OpenURL(in.URL)
			}
		})
	}
}

// guestRow is the wrapper runtime or guest: installed, or its download with
// progress, which a cancel keeps for the next try.
func (a *App) guestRow(c *ui.Context, k *Tokens) {
	s := a.Setup
	g := s.Guest
	title := "Wrapper guest"
	if g.Installed.NativeLite() || s.Native {
		title = "Wrapper runtime"
	}
	switch g.State {
	case setup.Ready:
		if g.NeedsUpdate() {
			setupRow(c, k, "guest", setup.Missing, title, g.Installed.ID+" · needs an update", true, func() {
				if button(c, k, buttonPlain, "Update", nil).Clicked() {
					s.UpdateGuest()
				}
			}, nil)
			return
		}
		var act func()
		if g.NativeAvailable(s.NativeHost()) {
			act = func() {
				if button(c, k, buttonPlain, "Switch to native…", nil).Clicked() {
					s.SwitchToNative()
				}
			}
		}
		setupRow(c, k, "guest", setup.Ready, title, g.Installed.ID, true, act, nil)
	case setup.Working:
		status, frac := "Downloading", -1.0
		if g.Migrating {
			status = "Migrating accounts"
		} else {
			switch g.Progress.Phase {
			case wrapperhost.Downloading:
				if g.Size > 0 && g.Progress.Done > 0 {
					frac = float64(g.Progress.Done) / float64(g.Size)
				}
			case wrapperhost.Verifying:
				status = "Checking sha256"
			case wrapperhost.Unpacking:
				status = "Unpacking"
			}
		}
		setupRow(c, k, "guest", setup.Working, title, status, false, func() {
			if !g.Migrating && g.Progress.Phase == wrapperhost.Downloading && button(c, k, buttonGhost, "Cancel", nil).Clicked() {
				s.CancelGuest()
			}
		}, func() {
			ui.Progress(c, frac).Height(6)
			if !g.Migrating && g.Progress.Phase == wrapperhost.Downloading {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					mono(c, sizeOf(g.Progress.Done, g.Size), 12).TextColor(k.Muted).Grow(1)
					if g.Rate > 0 {
						mono(c, format.Rate(g.Rate), 12).TextColor(k.Muted)
					}
				})
			}
		})
	case setup.Failed:
		setupRow(c, k, "guest", setup.Failed, title, g.Err, false, func() {
			if button(c, k, buttonGhost, "Import…", nil).Clicked() {
				a.Act.ChooseFile(title, func(p string) { s.ImportGuest(p) })
			}
			if button(c, k, buttonPlain, "Try again", nil).Clicked() {
				s.InstallGuest()
			}
		}, nil)
	case setup.Missing:
		setupRow(c, k, "guest", setup.Missing, title, format.Bytes(g.Size), true, func() {
			if button(c, k, buttonPlain, "Download", nil).Clicked() {
				s.InstallGuest()
			}
		}, nil)
	default:
		setupRow(c, k, "guest", setup.Checking, title, "", false, nil, nil)
	}
}

// sizeOf is how much of a download is in, both in the larger unit.
func sizeOf(done, total int64) string {
	v, unit := format.Scale(float64(total))
	d := float64(done) / float64(total) * v
	return fmt.Sprintf("%.1f / %.1f %s", d, v, unit)
}

// clock is a duration as minutes and seconds.
func clock(d time.Duration) string {
	s := int(d.Seconds())
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// siteOf is a URL's host, for a button that opens it.
func siteOf(u string) string {
	h, _, _ := strings.Cut(hostOf(u), "/")
	return h
}

// chooseFFmpeg sets the ffmpeg the app runs to a file the user picks.
func (a *App) chooseFFmpeg() {
	a.Act.ChooseFile("ffmpeg", func(p string) {
		next := a.Settings
		next.FFmpeg = p
		a.Act.ApplySettings(next)
		a.Setup.Recheck()
	})
}

// clearFFmpeg removes an explicit ffmpeg path override so auto-discovery or
// in-app download can take effect.
func (a *App) clearFFmpeg() {
	next := a.Settings
	next.FFmpeg = ""
	a.Act.ApplySettings(next)
	a.Setup.Recheck()
	a.Setup.Check("")
}

// startLocal applies standalone mode, with the wrapper the screen chose,
// which starts this computer's backend.
func (a *App) startLocal() {
	f := &a.su
	next := a.Settings
	next.Mode = mode.Standalone
	next.WrapperElsewhere = f.elsewhere
	if f.elsewhere {
		next.WrapperAddress = f.wrapperAddr
	}
	f.bootSince, f.bootMode = time.Time{}, ""
	a.Act.ApplySettings(next)
}
