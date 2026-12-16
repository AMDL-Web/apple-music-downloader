package ui

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/playeripc"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

func (a *App) playerInstallation() {
	p := a.Player
	ui.Row().Style(s.Height(38), s.Gap(12), s.Align(s.Center)).Children(func() {
		ui.Text(func() string {
			switch {
			case p.Outdated.Get() && p.Busy.Get():
				return locales.PlayerUpdating()
			case p.Outdated.Get():
				return locales.PlayerRetryUpdate()
			case p.InstallError.Get():
				return locales.PlayerInstallError()
			case !p.Available.Get():
				return locales.PlayerLocalOnly()
			case p.Installed.Get():
				return locales.PlayerFollowsApp()
			default:
				return locales.PlayerHelp()
			}
		}).Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"), s.FontSize(13),
			s.TextColor(adaptiveInk.Muted), s.When(p.InstallError.Get, s.TextColor(adaptiveInk.Bad)))
		ui.Show(p.Outdated.Get, func() {
			button(buttonPlain, locales.PlayerRemove(), nil).Disabled(p.Busy.Get).OnClick(func() { p.Manage(true) })
		})
		type action struct{ busy, remove, update, available bool }
		ui.DynamicOn(func() action {
			return action{p.Busy.Get(), p.Installed.Get(), p.Outdated.Get(), p.Available.Get()}
		}, func(act action) {
			label := locales.PlayerInstall()
			switch {
			case act.busy:
				label = locales.PlayerBusy()
			case act.remove:
				label = locales.PlayerRemove()
			case act.update:
				label = locales.PlayerUpdate()
			}
			buttonRooms(buttonPlain, label, nil, act.busy || !act.remove && !act.update && !act.available,
				locales.PlayerInstall(), locales.PlayerRemove(), locales.PlayerBusy(), locales.PlayerUpdate()).
				Key("player-install").OnClick(func() { p.Manage(act.remove) })
		})
	})
}

const audioChoiceWidth = 191

func (a *App) playerSettings() {
	p := a.Player
	ui.Show(p.Installed.Get, func() {
		ui.Effect(func() {
			if a.set.pageSig.Get() == "playback" && p.Inspect != nil {
				p.Inspect("inspect")
			}
		})
		ui.Column().Style(s.Gap(14), a.revealMotion()).Children(func() {
			a.streamSettings()
			a.playerOutputSettings()
			if !p.HideCache {
				a.playbackCache()
			}
		})
	})
	if !p.HideInstall {
		a.playerInstallation()
	}
}

// Keep unrelated connection edits in the draft. Playback settings take
// effect immediately and are independent of the backend's download profile.
func (a *App) changePlayback(edit func(*mode.Settings)) {
	next := a.Settings
	edit(&next)
	previous := a.Settings.AudioPreferences
	a.set.draft.AudioPreferences = next.AudioPreferences
	a.Act.ApplySettings(next)
	p := a.Player
	if next.AudioPreferences != previous && p.Configure != nil {
		p.Configure(next.AudioPreferences)
	}
	if next.CacheMiB != previous.CacheMiB && p.Inspect != nil {
		p.Inspect("limit")
	}
}

func playbackGroup(build func()) {
	ui.Column().Style(s.Padding(0, 16), s.Radius(radiusControl), s.BorderWidth(1), s.BorderColor(adaptiveInk.Line)).Children(build)
}

func playbackRow(title string, help func() string, control func()) {
	height := float32(46)
	if help != nil {
		height = 57
	}
	ui.Row().Style(s.Height(height), s.Gap(12), s.Align(s.Center)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Shrink(1), s.Gap(2)).Children(func() {
			ui.Text(title).Style(s.FontSize(13), s.FontWeight(600), s.SingleLine(true), s.Ellipsis("…"))
			if help != nil {
				ui.Text(help).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted), s.SingleLine(true), s.Ellipsis("…"))
			}
		})
		control()
	})
}

func playbackRule() {
	ui.Box().Style(s.Height(1), s.Background(adaptiveInk.Line))
}

func (a *App) playbackChoice(key, title, current string, choices []settingsChoice, edit func(*mode.Settings, string)) {
	value := ui.NewSignal(current)
	settingsSelect("player-"+key, title, audioChoiceWidth, value, choices).OnChange(func() {
		a.changePlayback(func(next *mode.Settings) { edit(next, value.Peek()) })
	})
}

func (a *App) playbackSwitch(key, title string, help func() string, initial bool, edit func(*mode.Settings, bool)) {
	playbackRow(title, help, func() {
		on := ui.NewSignal(initial)
		toggle("player-"+key, on, title).OnChange(func() {
			a.changePlayback(func(next *mode.Settings) { edit(next, on.Peek()) })
		})
	})
}

func (a *App) streamSettings() {
	prefs := a.Settings.Stream.Normalized()
	playbackGroup(func() {
		level := ui.NewSignal(prefs.Level)
		playbackRow(locales.PlayerStreamQuality(), func() string {
			desc := "ALAC ≤ 24-bit/48 kHz"
			switch level.Get() {
			case "efficient":
				desc = "HE-AAC · 64 kbps"
			case "high":
				desc = "AAC · 256 kbps"
			case "hires":
				desc = "ALAC ≤ 24-bit/192 kHz"
			}
			help := locales.PlayerStreamHelp()
			if a.Player != nil && a.Player.RemoteSource != nil && a.Player.RemoteSource.Get() {
				help = locales.PlayerStreamAppliesNext()
			}
			return desc + " · " + help
		}, func() {
			a.playbackChoice("quality", locales.PlayerStreamQuality(), prefs.Level, []settingsChoice{
				{"efficient", locales.PlayerEfficient()}, {"high", locales.PlayerHigh()},
				{"lossless", locales.PlayerLossless()}, {"hires", locales.PlayerHiRes()},
			}, func(s *mode.Settings, v string) { s.Stream.Level = v; level.Set(v) })
		})
		ui.Show(func() bool { return a.Player != nil && a.Player.RemoteSource != nil && a.Player.RemoteSource.Get() }, func() {
			playbackRule()
			source := "local"
			if a.Settings.PreferRemoteSource {
				source = "direct"
			}
			sourceSig := ui.NewSignal(source)
			playbackRow(locales.PlayerSource(), func() string {
				if sourceSig.Get() == "direct" {
					return locales.PlayerSourceDirectHelp()
				}
				return locales.PlayerSourceLocalHelp()
			}, func() {
				a.playbackChoice("source", locales.PlayerSource(), source, []settingsChoice{
					{"local", locales.PlayerSourceLocal()},
					{"direct", locales.PlayerSourceDirect()},
				}, func(s *mode.Settings, v string) {
					s.PreferRemoteSource = v == "direct"
					sourceSig.Set(v)
				})
			})
		})
		playbackRule()
		policy := ui.NewSignal(prefs.Policy)
		playbackRow(locales.PlayerPolicy(), func() string {
			switch policy.Get() {
			case "stable":
				return locales.PlayerStableHelp()
			case "strict":
				return locales.PlayerStrictHelp()
			default:
				return locales.PlayerQualityHelp()
			}
		}, func() {
			a.playbackChoice("policy", locales.PlayerPolicy(), prefs.Policy, []settingsChoice{
				{"", locales.PlayerPreferQuality()}, {"stable", locales.PlayerPreferStable()}, {"strict", locales.PlayerStrict()},
			}, func(s *mode.Settings, v string) { s.Stream.Policy = v; policy.Set(v) })
		})
		playbackRule()
		playbackRow("Dolby Atmos", locales.PlayerAtmosHelp, func() {
			a.playbackChoice("atmos", "Dolby Atmos", prefs.Atmos, []settingsChoice{
				{"", locales.PlayerOff()}, {"headphones", locales.PlayerHeadphones()}, {"speakers", locales.PlayerSpeakers()},
			}, func(s *mode.Settings, v string) { s.Stream.Atmos = v })
		})
		playbackRule()
		a.playbackSwitch("history", locales.PlayerHistory(), locales.PlayerHistoryHelp, a.Settings.ListeningHistory,
			func(s *mode.Settings, v bool) { s.ListeningHistory = v })
	})
}

func (a *App) playerOutputSettings() {
	prefs := a.Settings.AudioPreferences.Normalized()
	playbackGroup(func() {
		if !a.Player.HideOutputDevice {
			a.outputDevice()
			playbackRule()
		}
		playbackRow(locales.PlayerTransition(), locales.PlayerTransitionHelp, func() {
			options := []settingsChoice{{"0", locales.PlayerGapless()}}
			for _, n := range []string{"3", "6", "9"} {
				options = append(options, settingsChoice{n, locales.PlayerCrossfade() + " · " + n + " s"})
			}
			a.playbackChoice("transition", locales.PlayerTransition(), strconv.Itoa(prefs.CrossfadeSeconds), options,
				func(s *mode.Settings, v string) { s.CrossfadeSeconds, _ = strconv.Atoi(v) })
		})
		playbackRule()
		a.playbackSwitch("soundcheck", locales.PlayerSoundCheck(), locales.PlayerSoundHelp, prefs.SoundCheck,
			func(s *mode.Settings, v bool) { s.SoundCheck = v })
		if runtime.GOOS == "darwin" {
			playbackRule()
			a.playbackSwitch("rate", locales.PlayerRateTitle(), locales.PlayerRateHelp, prefs.MatchRate,
				func(s *mode.Settings, v bool) { s.MatchRate = v })
		}
	})
}

func (a *App) outputDevice() {
	p := a.Player
	playbackRow(locales.PlayerOutput(), func() string {
		st := p.State.Get()
		if st.DeviceUnavailable {
			return locales.PlayerOutputError()
		}
		if d := p.Details.Get(); d != nil && d.DeviceError {
			return locales.PlayerOutputMissing()
		}
		return signalLabel(st)
	}, func() {
		// Keep the trigger and popup mounted while the asynchronous
		// device list changes, including keyboard and VoiceOver opens.
		chosen := ui.NewSignal(a.Settings.DeviceID)
		sel := ui.SelectBase(chosen)
		ui.Watch(sel.Open, func(open, _ bool) {
			if open && p.Inspect != nil {
				p.Inspect("inspect")
			}
		})
		choices := func() []settingsChoice {
			options := []settingsChoice{{"", locales.PlayerSystemOutput()}}
			id := chosen.Get()
			found := id == ""
			if d := p.Details.Get(); d != nil {
				for _, device := range d.Devices {
					options = append(options, settingsChoice{device.ID, device.Name})
					found = found || device.ID == id
				}
			}
			if !found {
				options = append(options, settingsChoice{id, locales.PlayerOutputMissing()})
			}
			return options
		}
		settingsSelectOptions("player-output", locales.PlayerOutput(), audioChoiceWidth, chosen, sel, choices).OnChange(func() {
			a.changePlayback(func(next *mode.Settings) { next.DeviceID = chosen.Peek() })
		})
	})
}

// Do not call the mixer rate the hardware rate on platforms where the
// physical clock isn't available. Never present a requested tier as measured.
func signalLabel(st listening.Status) string {
	if st.Codec == "" {
		return locales.PlayerOutputHelp()
	}
	path := st.Signal
	label := locales.PlayerOnline()
	if st.Local {
		label = locales.PlayerLocal()
	} else if path.Fallback != "" {
		label = locales.PlayerFallback()
	}
	if playeripc.IsAtmos(path.Quality) {
		if playeripc.AtmosMix(path.Quality) == "headphones" {
			label += " · Atmos (" + locales.PlayerHeadphones() + ")"
		} else {
			label += " · Atmos (" + locales.PlayerSpeakers() + ")"
		}
	}
	label += " · " + strings.ToUpper(st.Codec)
	if path.BitDepth > 0 {
		label += fmt.Sprintf(" %d-bit", path.BitDepth)
	}
	rate := func(hz int) string { return " " + format.Number(float64(hz)/1000, 2) + " kHz" }
	if path.SampleRate > 0 {
		label += rate(path.SampleRate)
	}
	if path.MixerRate > 0 && path.MixerRate != path.HardwareRate {
		label += " → " + locales.PlayerOutputMix() + rate(path.MixerRate)
	}
	if path.HardwareRate > 0 {
		label += " → " + locales.PlayerOutputDevice() + rate(path.HardwareRate)
	}
	return label
}

func (a *App) playbackCache() {
	p := a.Player
	playbackGroup(func() {
		playbackRow(locales.PlayerCache(), func() string {
			d := p.Details.Get()
			switch {
			case d == nil:
				return locales.PlayerCacheHelp()
			case d.CacheError:
				return locales.PlayerCacheError()
			}
			return format.Bytes(d.CacheBytes) + " · " + locales.PlayerCacheHelp()
		}, func() {
			button(buttonPlain, locales.ActionClear(), nil).Key("player-clear").Disabled(func() bool {
				d := p.Details.Get()
				return p.Inspecting.Get() || d == nil || d.CacheBytes == 0 && !d.CacheError
			}).OnClick(func() { p.Inspect("clear") })
			limit := a.Settings.AudioPreferences.Normalized().CacheMiB
			a.playbackChoice("cache", locales.PlayerCache(), strconv.Itoa(limit), []settingsChoice{
				{"-1", locales.PlayerOff()}, {"512", "512 MiB"}, {"1024", "1 GiB"}, {"2048", "2 GiB"}, {"5120", "5 GiB"}, {"10240", "10 GiB"},
			}, func(s *mode.Settings, v string) { s.CacheMiB, _ = strconv.Atoi(v) })
		})
	})
}
