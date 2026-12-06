package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/player"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

const playerBarHeight = 64

// playAlbumFrom starts playing the album's tracks from startIdx through the
// desktop player, populating local file paths (Tier 1) and remote server audio
// fallback URLs (Tier 3) when known, with Tier 2 streaming via the active
// node's root / wrapper endpoints.
func (a *App) playAlbumFrom(p *store.AlbumPage, j *store.Job, items []domain.JobItem, startIdx int) {
	if a.Act == nil || p == nil || p.Status != store.SearchReady || len(p.Album.Tracks) == 0 {
		return
	}
	itemBySong := make(map[string]domain.JobItem, len(items))
	for _, it := range items {
		if it.AdamID != "" {
			itemBySong[it.AdamID] = it
		}
	}
	c := a.Store.Client()
	kind := p.Kind()
	ref := domain.ResourceRef{Kind: kind, ID: p.ID}
	isLocal := a.Settings.Mode == mode.Standalone
	var albumMark store.MarkState
	if j != nil {
		albumMark = jobMark(j)
	}

	tracks := make([]player.Track, 0, len(p.Album.Tracks))
	for _, t := range p.Album.Tracks {
		tr := player.Track{
			SongID:     t.ID,
			Name:       t.Name,
			Artist:     firstNonEmptyStr(t.ArtistName, p.Album.ArtistName),
			Album:      p.Album.Title,
			ArtworkURL: p.Album.ArtworkURL,
			Duration:   time.Duration(t.DurationMS) * time.Millisecond,
		}
		if it, ok := itemBySong[t.ID]; ok && (it.Status == domain.ItemCompleted || it.Status == domain.ItemSkipped) {
			if isLocal && it.OutputPath != "" {
				tr.LocalPath = it.OutputPath
				tr.LocalCodec = it.Codec
			}
			if c != nil && p.ID != "" {
				tr.FallbackAudioURL = c.TrackAudioURL(ref, t.ID, domain.SlotMain)
			}
		} else if c != nil && p.ID != "" {
			if tm, _ := a.Store.TrackMark(t, albumMark, items); tm == store.MarkDone {
				tr.FallbackAudioURL = c.TrackAudioURL(ref, t.ID, domain.SlotMain)
			}
		}
		tracks = append(tracks, tr)
	}
	a.Act.PlayTracks(tracks, startIdx)
}

// playerBar draws a compact now-playing bar at the foot of the main column
// whenever a track is loaded. When idle (no track loaded), it renders nothing.
func (a *App) playerBar(c *ui.Context, k *Tokens) {
	if a.Player == nil {
		return
	}
	snap := a.Player.Snapshot()
	if !snap.HasTrack() {
		return
	}
	if snap.Playing || snap.Loading || snap.Buffering {
		c.After(250 * time.Millisecond)
	}
	tr := snap.Track
	ui.Row(c.Key("player-bar")).Height(playerBarHeight).Padding(0, 18).Gap(14).
		Background(k.Raise).BorderWidth(1, 0, 0, 0).BorderColor(k.Line).AlignItems(ui.Center).Children(func() {
		widgets.Cover{
			Image:       a.Art.Get(tr.ArtworkURL, 80),
			Placeholder: k.Track,
			Size:        40,
			Radius:      radiusInner,
			Color:       1,
		}.Show(c)

		ui.Column(c).Width(200).Shrink(1).MinWidth(100).Gap(2).Children(func() {
			ui.Text(c, tr.Name).FontSize(12.5).FontWeight(650).SingleLine().Ellipsis("…")
			sub := tr.Artist
			if snap.Error != "" {
				sub = snap.Error
			} else if snap.Loading {
				sub = locales.PlayerLoading()
			} else if snap.Buffering {
				sub = locales.PlayerBuffering()
			}
			col := k.Muted
			if snap.Error != "" {
				col = k.Bad
			}
			metaText(c, sub, 11).TextColor(col).SingleLine().Ellipsis("…")
		})

		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
			prev := ui.ButtonBase(c.Key("player-prev")).Size(28, 28).Radius(radiusFull).Center().
				Disabled(snap.QueueIndex <= 0 && snap.Position <= 3*time.Second).Label(locales.PlayerPrev())
			if prev.Hovered() {
				prev.Background(k.Track)
			}
			if prev.Clicked() {
				a.Player.Prev()
			}
			prev.Cursor(ui.CursorPointer).Children(func() { ui.Icon(c, icPrev).FontSize(13).TextColor(k.Fg) })

			playIcon, playLabel := icPlay, locales.PlayerPlay()
			if snap.Playing {
				playIcon, playLabel = icPause, locales.PlayerPause()
			}
			play := ui.ButtonBase(c.Key("player-toggle")).Size(32, 32).Radius(radiusFull).Center().
				Background(k.Accent).Label(playLabel)
			if play.Clicked() {
				a.Player.TogglePause()
			}
			play.Cursor(ui.CursorPointer).Children(func() { ui.Icon(c, playIcon).FontSize(14).TextColor(k.AccentInk) })

			next := ui.ButtonBase(c.Key("player-next")).Size(28, 28).Radius(radiusFull).Center().
				Disabled(snap.QueueIndex+1 >= snap.QueueLen).Label(locales.PlayerNext())
			if next.Hovered() {
				next.Background(k.Track)
			}
			if next.Clicked() {
				a.Player.Next()
			}
			next.Cursor(ui.CursorPointer).Children(func() { ui.Icon(c, icNext).FontSize(13).TextColor(k.Fg) })
		})

		// Progress readout + scrubbable bar.
		ui.Row(c).Grow(1).MinWidth(120).Gap(8).AlignItems(ui.Center).Children(func() {
			mono(c, formatClock(snap.Position), 11).TextColor(k.Muted).Width(38).TextAlign(ui.End)
			frac := float32(0)
			if snap.Duration > 0 {
				frac = float32(snap.Position) / float32(snap.Duration)
				frac = min(max(frac, 0), 1)
			}
			val := float64(frac)
			sl := ui.Slider(c.Key("player-seek"), &val, 0, 1).Grow(1)
			if sl.Changed() && snap.Duration > 0 {
				a.Player.Seek(time.Duration(val * float64(snap.Duration)))
			}
			mono(c, formatClock(snap.Duration), 11).TextColor(k.Muted).Width(38)
		})

		if badge := playerBadge(snap); badge != "" {
			pill(c, k, pillWait, nil, badge)
		}

		closeBtn := ui.ButtonBase(c.Key("player-close")).Size(26, 26).Radius(radiusFull).Center().Label(locales.PlayerClose())
		if closeBtn.Hovered() {
			closeBtn.Background(k.Track)
		}
		if closeBtn.Clicked() {
			a.Player.Stop()
		}
		closeBtn.Cursor(ui.CursorPointer).Children(func() { ui.Icon(c, icCross).FontSize(12).TextColor(k.Muted) })
	})
}

func playerBadge(snap player.Snapshot) string {
	var parts []string
	switch snap.Source {
	case player.SourceLocalFile:
		parts = append(parts, locales.PlayerSourceLocal())
	case player.SourceStream:
		parts = append(parts, locales.PlayerSourceStream())
	case player.SourceRemoteFile:
		parts = append(parts, locales.PlayerSourceRemote())
	}
	if snap.Codec != "" {
		codec := strings.ToUpper(snap.Codec)
		if snap.BitDepth > 0 && snap.SampleRate > 0 {
			parts = append(parts, fmt.Sprintf("%s %d-bit/%.1fkHz", codec, snap.BitDepth, float64(snap.SampleRate)/1000))
		} else {
			parts = append(parts, codec)
		}
	}
	return strings.Join(parts, " · ")
}

func formatClock(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Seconds())
	return fmt.Sprintf("%d:%02d", total/60, total%60)
}
