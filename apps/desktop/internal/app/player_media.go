package app

import (
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	appui "amdl/apps/desktop/internal/ui"
)

func (a *App) mediaCommand(cmd mygo.MediaCommand, pos time.Duration) {
	if a.quitting || !a.hasActivePlayerSession() {
		return
	}
	p := a.view.Player
	var action string
	switch cmd {
	case mygo.MediaPlay:
		action = "resume"
	case mygo.MediaPause:
		action = "pause"
	case mygo.MediaStop:
		action = "stop"
	case mygo.MediaNext:
		action = "next"
	case mygo.MediaPrevious:
		action = "previous"
	case mygo.MediaSeek:
		action = "seek"
	default:
		return
	}
	a.log.Debug("player remote", "queue", a.player.sequence, "action", action)
	switch cmd {
	case mygo.MediaPlay:
		p.Resume()
	case mygo.MediaPause:
		p.Pause()
	case mygo.MediaSeek:
		a.sendPlayer(action, pos.Seconds())
	default:
		a.sendPlayer(action, 0)
	}
}

func updateMedia(p *appui.Playback, before, st listening.Status) {
	if st.Failure != "" {
		mygo.NowPlaying.Clear()
		return
	}
	if before.ID == st.ID && before.Index == st.Index && before.Playing == st.Playing &&
		before.Loading == st.Loading && before.Failure == "" && before.Ended == st.Ended &&
		before.Repeat == st.Repeat && st.Order == nil && before.Duration == st.Duration &&
		(before.Position-st.Position).Abs() < time.Second {
		return
	}
	t := p.Current()
	duration := st.Duration
	if duration == 0 {
		duration = t.Duration
	}
	info := mygo.NowPlayingInfo{
		Title: t.Title, Artist: t.Artist, Album: t.Album, Position: st.Position, Duration: duration,
		Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaStop | mygo.MediaPrevious | mygo.MediaSeek,
	}
	if p.HasNext() {
		info.Commands |= mygo.MediaNext
	}
	if !p.Playing() {
		info.State = mygo.PlaybackPaused
	}
	mygo.NowPlaying.Set(info)
}
