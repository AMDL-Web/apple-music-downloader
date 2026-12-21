package app

import (
	"context"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/listening"
	appui "amdl/apps/desktop/internal/ui"
)

const nowPlayingArtworkPx = 512

type mediaArtworkItem struct {
	Src   string
	Sizes string
	Type  string
}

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

func (a *App) cancelMediaArtwork() {
	if a.player.mediaArtCancel != nil {
		a.player.mediaArtCancel()
		a.player.mediaArtCancel = nil
	}
	a.player.mediaArtCover = ""
}

func (a *App) updateMedia(before, st listening.Status) {
	if a.view == nil || a.view.Player == nil {
		return
	}
	if st.Failure != "" {
		a.cancelMediaArtwork()
		mygo.NowPlaying.Clear()
		return
	}
	if !mediaStatusChanged(before, st) {
		return
	}
	p := a.view.Player
	t := p.Current()
	var artBytes []byte
	if runtime.GOOS != "js" {
		artBytes = a.resolveNativeMediaArtwork(t)
	}
	applyNowPlaying(p, t, st, artBytes)
}

func updateMedia(p *appui.Playback, before, st listening.Status) {
	if st.Failure != "" {
		mygo.NowPlaying.Clear()
		return
	}
	if !mediaStatusChanged(before, st) {
		return
	}
	applyNowPlaying(p, p.Current(), st, nil)
}

func mediaStatusChanged(before, st listening.Status) bool {
	return !(before.ID == st.ID && before.Index == st.Index && before.Playing == st.Playing &&
		before.Loading == st.Loading && before.Failure == "" && before.Ended == st.Ended &&
		before.Repeat == st.Repeat && st.Order == nil && before.Duration == st.Duration &&
		(before.Position-st.Position).Abs() < time.Second)
}

func applyNowPlaying(p *appui.Playback, t listening.Track, st listening.Status, artBytes []byte) {
	duration := st.Duration
	if duration == 0 {
		duration = t.Duration
	}
	info := mygo.NowPlayingInfo{
		Title: t.Title, Artist: t.Artist, Album: t.Album, Artwork: artBytes,
		Position: st.Position, Duration: duration,
		Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaStop | mygo.MediaPrevious | mygo.MediaSeek,
	}
	if p.HasNext() {
		info.Commands |= mygo.MediaNext
	}
	if !p.Playing() {
		info.State = mygo.PlaybackPaused
	}
	mygo.NowPlaying.Set(info)
	setBrowserMediaArtwork(info.Title, info.Artist, info.Album, t.Cover)
}

func (a *App) resolveNativeMediaArtwork(t listening.Track) []byte {
	if a.view == nil || a.view.Art == nil || t.Cover == "" {
		a.cancelMediaArtwork()
		return nil
	}
	if data, ok := a.view.Art.PeekBytes(t.Cover); ok {
		a.cancelMediaArtwork()
		return data
	}
	if a.player.mediaArtCover == t.Cover && a.player.mediaArtCancel != nil {
		return nil
	}
	a.cancelMediaArtwork()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	a.player.mediaArtCover = t.Cover
	a.player.mediaArtCancel = cancel
	art := a.view.Art
	trackID, cover := t.ID, t.Cover
	go func() {
		defer cancel()
		data, err := art.FetchBytes(ctx, cover, nowPlayingArtworkPx)
		if ctx.Err() != nil {
			return
		}
		a.postNoSync(func() {
			if a.quitting || a.player.mediaArtCover != cover {
				return
			}
			a.player.mediaArtCancel = nil
			if err != nil || len(data) == 0 {
				a.player.mediaArtCover = ""
				return
			}
			if a.player.off == nil || a.view == nil || a.view.Player == nil {
				return
			}
			p := a.view.Player
			cur := p.Current()
			st := p.State.Peek()
			if cur.ID != trackID || cur.Cover != cover || st.Failure != "" {
				return
			}
			applyNowPlaying(p, cur, st, data)
		})
	}()
	return nil
}

// browserMediaArtwork turns a remote cover template or URL into MediaMetadata
// artwork entries using direct HTTP(S) URLs. iOS Safari's Lock Screen / Control
// Center media daemon cannot reliably fetch page-scoped blob: URLs.
func browserMediaArtwork(cover string) []mediaArtworkItem {
	cover = strings.TrimSpace(cover)
	if !strings.HasPrefix(cover, "https://") && !strings.HasPrefix(cover, "http://") {
		return nil
	}
	if strings.Contains(cover, "{w}") || strings.Contains(cover, "{h}") {
		u256 := artwork.URL(cover, 256)
		u512 := artwork.URL(cover, nowPlayingArtworkPx)
		return []mediaArtworkItem{
			{Src: u256, Sizes: "256x256", Type: mediaArtworkMIME(u256)},
			{Src: u512, Sizes: "512x512", Type: mediaArtworkMIME(u512)},
		}
	}
	return []mediaArtworkItem{{Src: cover, Type: mediaArtworkMIME(cover)}}
}

func mediaArtworkMIME(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	switch strings.ToLower(path.Ext(raw)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}
