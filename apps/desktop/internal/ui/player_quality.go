package ui

import (
	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

var qualityWave = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 32" fill="none" stroke="currentColor" stroke-width="3.2" stroke-linecap="round">
<path d="M2 18C5-1 14-1 19 16C22 26 25 31 30 28M14 18C14.6 14 15.4 11 16 10M21 3C26 1 29 9 31 16C34 26 37 31 42 28M33 3C38 1 41 9 43 16C48 34 57 33 62 14M49 20Q50 17 50.5 14"/>
</svg>`))

// The queue gilds all 24-bit files. The detail describes the actual stream,
// so 24/48 is still Lossless even when Hi-Res is the preferred quality.
func qualityTitle(q qualityKey, level string) string {
	switch {
	case playeripc.IsLosslessCodec(q.codec) && q.rate > 48000:
		return locales.PlayerHiRes()
	case playeripc.IsLosslessCodec(q.codec):
		return locales.PlayerLossless()
	case playeripc.IsAtmos(level):
		return "Dolby Atmos"
	case level == "high":
		return locales.PlayerHigh()
	case level == "efficient":
		return locales.PlayerEfficient()
	default:
		return locales.PlayerAudioQuality()
	}
}

func (a *App) qualityBadge() {
	p := a.Player
	type badge struct {
		qualityKey
		level string
		local bool
	}
	ui.DynamicOn(func() badge {
		st := p.State.Get()
		return badge{qualityKey{st.Codec, st.Signal.BitDepth, st.Signal.SampleRate, st.Signal.Bitrate}, st.Signal.Quality, st.Local}
	}, func(b badge) {
		if b.codec == "" {
			return
		}
		text, gold := qualitySpec(b.codec, b.depth, b.rate)
		if b.codec == "aac" && b.bitrate > 0 {
			text += " " + format.Number(float64(b.bitrate)/1000, 0) + " kbps"
		}
		open := ui.NewSignal(false)
		trigger := ui.ButtonBase().Key("player-quality").Label(text).OnClick(func() { open.Set(!open.Peek()) }).
			Style(s.Height(18), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer), s.Pressed(s.Scale(.97)), ui.Animate(deckTouch))
		trigger.Children(func() { tag(text, gold, deckWhite) })
		ui.Watch(p.expanded.Get, func(expanded, _ bool) {
			if !expanded {
				open.Set(false)
			}
		})
		ui.PopoverBase(trigger, open, func(panel ui.Element) {
			// Only the popover root enters on first layout. On dismissal MyGo
			// keeps just the children with an exit, so fade the whole card there.
			panel.Style(a.fadeMotion(fadeEnter))
			ui.Column().Style(s.MinWidth(200), s.Padding(22, 16, 18, 16), s.Align(s.Center), s.Radius(21),
				s.Shadow(s.BoxShadow{Y: 6, Blur: 20, Color: s.RGBA(0, 0, 0, .23)}), a.fadeMotion(fadeExit)).
				Material(glass.Glass{Tint: s.Hex("#28304a").Alpha(.60)}).Children(func() {
				if playeripc.IsLosslessCodec(b.codec) {
					ui.Icon(qualityWave).Style(s.Width(60), s.Height(30), s.TextColor(deckWhite))
				} else {
					ui.Icon(icVolume).Style(s.FontSize(30), s.TextColor(deckWhite))
				}
				ui.Text(qualityTitle(b.qualityKey, b.level)).Style(s.MarginTop(11), s.FontSize(17), s.FontWeight(700), s.TextColor(deckWhite), s.SingleLine(true))
				ui.Row().Style(s.MarginTop(5), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text(text).Style(s.FontSize(13), s.FontWeight(500), s.TextColor(deckWhite.Alpha(.88)), s.SingleLine(true))
					if b.local {
						ui.Icon(icDownloaded).Label(locales.PlayerLocal()).Style(s.FontSize(15), s.TextColor(deckWhite))
					}
				})
				label := locales.PlayerQualitySettings()
				ui.ButtonBase().Key("player-quality-settings").Label(label).OnClick(func() {
					open.Set(false)
					p.expanded.Set(false)
					a.GoSettings("playback")
				}).Style(s.MarginTop(16), s.Height(31), s.Padding(0, 15), s.Radius(16), s.Align(s.Center), s.Justify(s.Center),
					s.Background(s.Hex("#0878ed")), s.Cursor(s.CursorPointer), s.Pressed(s.Scale(.96)), ui.Animate(deckTouch)).
					Children(func() {
						ui.Text(label).Style(s.FontSize(13), s.FontWeight(600), s.TextColor(deckWhite), s.SingleLine(true))
					})
			})
		}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 20, EdgeMargin: 12})
	})
}
