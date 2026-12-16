//go:build !js

package ui

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

var icLyricDetail = icon(`<path d="M1.3 3.6h8M5.3 1.5v2M8 3.6c-.7 3.8-3.3 6-6.3 7.5M3.2 6c.7 1.6 2.2 3.2 3.8 4.1M8 14.4l3.2-8.1 3.3 8.1M9.1 11.9h4.3"/>`)

// Keep the language control next to the lyrics rather than changing the
// meaning of the lyrics / queue switch. Each choice reflows the current
// page around the playing line without sending a transport command.
func (a *App) lyricOptions(detail *ui.Signal[string], open *ui.Signal[bool]) ui.Element {
	p := a.Player
	hidden := func() bool { return p.pane.Get() != lyricsPane }
	ui.Watch(func() bool { return hidden() || !p.expanded.Get() }, func(hide, _ bool) {
		if hide {
			open.Set(false)
		}
	})
	// Availability belongs to this song, the preference to the listener.
	// Don't reset a saved choice when an instrumental or a plain LRC plays.
	type options struct{ pronunciation, translation bool }
	offered := ui.NewMemo(func() options {
		var o options
		for _, line := range p.Lines.Get() {
			o.pronunciation = o.pronunciation || lyricExtra(line, "pronunciation") != ""
			o.translation = o.translation || lyricExtra(line, "translation") != ""
			if o.pronunciation && o.translation {
				break
			}
		}
		return o
	})
	available := func(choice string) bool {
		switch choice {
		case "pronunciation":
			return offered.Get().pronunciation
		case "translation":
			return offered.Get().translation
		}
		return choice == ""
	}
	var trigger ui.Element
	visible := a.deckReveal(func() bool { return !hidden() }, 200*time.Millisecond, ui.EaseInOut)
	glassRow().Hidden(func() bool { return hidden() && visible() == 0 }).IgnoreInput(hidden).AccessHidden(hidden).
		Style(ui.LiveOpacity(visible), ui.LivePose(func() s.Transform { return s.Transform{X: (1 - visible()) * 8} })).Children(func() {
		sel := ui.SelectBaseOpen(detail, open)
		on := func() bool { return open.Get() || detail.Get() != "" && available(detail.Get()) }
		trigger = sel.Trigger.Key("player-lyric-detail").Label(locales.PlayerLyricDetail()).Style(
			s.Width(deckButton), s.Height(deckButton), s.Radius(deckButton/2), s.Justify(s.Center), s.Align(s.Center),
			s.Cursor(s.CursorPointer), s.When(func() bool { return !on() }, s.Hover(s.Background(deckWash))), s.Pressed(s.Scale(.87)),
			s.When(on, s.Background(deckWhite.Alpha(.93))), ui.Animate(deckTouch))
		trigger.Children(func() {
			ui.Icon(icLyricDetail).Style(s.FontSize(18), s.TextColor(deckWhite), s.When(on, s.TextColor(s.Hex("#222636"))))
		})
		trigger.OnChange(func() {
			next := a.Settings
			next.LyricDetail = detail.Peek()
			a.set.draft.LyricDetail = next.LyricDetail
			a.Act.ApplySettings(next)
		})
		sel.Popup(func(panel ui.Element) {
			bg := s.Hex("#292c3b")
			if tint, err := s.ParseHex(p.Current().Background); err == nil && tint.A == 255 {
				bg = bg.Mix(tint, .32)
			}
			panel.Style(s.MinWidth(148), s.Padding(5), s.Gap(2), s.Radius(15),
				s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.17)), s.Background(bg.Alpha(.97)),
				s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, .22)}))
			for _, choice := range []settingsChoice{{"", locales.PlayerOff()}, {"pronunciation", locales.PlayerPronunciation()}, {"translation", locales.PlayerTranslation()}} {
				item := sel.Item(choice.value).Label(choice.label).Disabled(func() bool { return !available(choice.value) })
				item.Style(s.Height(31), s.Padding(0, 10), s.Align(s.Center), s.Gap(10), s.Radius(10),
					s.Cursor(s.CursorPointer), s.Focused(s.Background(deckWash)), s.Hover(s.Background(deckWash)), s.Disabled(s.Opacity(.42)))
				item.Children(func() {
					ui.Text(choice.label).Style(s.TextColor(deckWhite), s.FontSize(13), s.FontWeight(550), s.Grow(1))
					ui.Icon(icCheck).Style(s.FontSize(13), s.TextColor(deckWhite), s.When(func() bool { return detail.Get() != choice.value }, s.Opacity(0)))
				})
			}
		}, ui.Placement{Side: ui.SideTop, Offset: 9, EdgeMargin: 20})
	})
	return trigger
}
