//go:build !js

package ui

import (
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func init() {
	gpuDiffRegisterExtraSuite(runGPUDiffMVSuites)
}

// runGPUDiffMVSuites covers Music Video detail pages (video_detail.go) and the
// MV Video Player Deck (player_video_deck.go). Kept in a separate file so
// gpu-visual-diff.mjs can cleanly omit it when comparing against pre-MV commits.
func runGPUDiffMVSuites(sess *gpuDiffSession, theme string) {
	t := sess.t
	scale := sess.scale

	// 1. Music Video job detail page (running + activity log)
	if sess.wantSuite("desktop", []string{"core", "mv", "actions", "tabs"}, "mv-detail-running-1280") {
		a, _ := newTestApp(remoteSettings())
		a.Theme = theme
		art, coverURL := gpuDiffAttachDeterministicArt(a)
		a.Store.Conn.Phase = client.Live
		a.Store.Server.Read = gpuDiffFixedNow
		job := domain.Job{
			ID: "j-mv-1", Type: "music-video",
			ResourceKind: domain.ResourceMusicVideo, ResourceID: "mv-1001",
			Title: "Haruhikage (Official Music Video)", ArtistName: "MyGO!!!!!",
			ArtworkURL: coverURL, Status: domain.JobRunning,
			TotalItems: 1, CompletedItems: 0,
			CreatedAt: gpuDiffFixedNow.Add(-2 * time.Minute),
		}
		a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job}})
		held := a.Store.Job(job.ID)
		held.Items = []domain.JobItem{{
			ID: "mv-item-1", Kind: "music-video", Index: 1,
			Title: "Haruhikage (Official Music Video)", Artist: "MyGO!!!!!",
			Status: domain.ItemDownloading, DurationMS: 245000,
			Codec: "h265", QualityLabel: "2160p HDR",
			Progress: domain.ItemProgress{Download: 0.62},
		}}
		held.Activity = []store.Activity{
			{At: gpuDiffFixedNow.Add(-20 * time.Second), Text: "Resolved 2160p HEVC HDR + Atmos stream", Kind: store.ActivityInfo},
			{At: gpuDiffFixedNow.Add(-4 * time.Second), Text: "Downloading video segments (62%)", Kind: store.ActivityInfo},
		}
		a.OpenJob(job.ID)
		tt := ui.NewTester(a.View, 1280, 800)
		gpuDiffConfigureTester(tt, theme, scale, true)
		gpuDiffSettleWithArt(art, tt, 6)
		sess.capture(tt, gpuDiffCaptureOpts{
			ID: "mv-detail-running-1280", Group: "desktop", Kind: "screen", Tags: []string{"core", "mv"},
			Description: "Desktop 1280x800 Music Video detail page (running download + activity)",
			Width:       1280, Height: 800, Theme: theme,
		})
		gpuDiffCrawlTabsAndSegments(sess, tt, "mv-detail-running-1280", "desktop", theme, 1280, 800, []string{"core", "mv"}, art)
		tt.Close()
	}

	// 2. Music Video Fullscreen Player Deck (player_video_deck.go)
	if sess.wantSuite("desktop", []string{"player", "mv"}, "player-mv-deck-1280") {
		a, art, coverURL := gpuDiffNewPlayerApp(t, theme, true, false)
		mvTrack := listening.Track{
			ID: "mv-1001", Title: "Haruhikage (Official Music Video)",
			Artist: "MyGO!!!!!", Album: "Meisekiha",
			Cover: coverURL, Duration: 245 * time.Second, IsVideo: true,
		}
		a.Player.Begin([]listening.Track{mvTrack}, listening.Start{})
		a.Player.Update(listening.Status{
			ID: "mv-1001", Playing: true, Codec: "h265",
			Position: 78 * time.Second, Duration: 245 * time.Second, Volume: 0.8,
			Signal: playerstate.Signal{Quality: "2160p", SampleRate: 48000},
		})
		a.Player.expanded.Set(true)
		tt := ui.NewTester(a.View, 1280, 800)
		gpuDiffConfigureTester(tt, theme, scale, true)
		gpuDiffSettleWithArt(art, tt, 6)
		tt.MoveTo(ui.Point{X: 640, Y: 400})
		gpuDiffSettle(tt, 5)
		sess.capture(tt, gpuDiffCaptureOpts{
			ID: "player-mv-deck-1280", Group: "desktop", Kind: "screen", Tags: []string{"player", "mv"},
			Description: "Desktop 1280x800 Music Video fullscreen player deck",
			Width:       1280, Height: 800, Theme: theme,
		})
		tt.Close()
	}
}
