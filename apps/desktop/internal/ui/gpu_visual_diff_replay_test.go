//go:build !js && !race

package ui

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func init() {
	gpuDiffRegisterExtraSuite(runGPUDiffReplay)
	gpuDiffExtraLibraryTab = func() [2]string { return [2]string{"replay", locales.NavReplay()} }
}

// Open a real dashboard and walk the reel under the same GPU, font and
// accessibility checks as the other desktop screens. Media stays in-process.
func runGPUDiffReplay(sess *gpuDiffSession, theme string) {
	tags := []string{"replay"}
	if !sess.wantSuite("desktop", tags, "replay") {
		return
	}
	a, _ := demoApp(sess.t)
	a.Store.SetClock(func() time.Time { return gpuDiffFixedNow })
	a.Store.Server.Read = gpuDiffFixedNow
	a.Store.Conn.Phase = client.Live
	a.Theme, a.PageMotion = theme, false
	art, imageURL := gpuDiffAttachDeterministicArt(a)
	previous := replayPreviewDeckFactory
	defer func() { replayPreviewDeckFactory = previous }()
	replayPreviewDeckFactory = func(opts listening.PreviewDeckOptions) *listening.PreviewDeck {
		opts.Transport = replayNoopHTTPTransport()
		return listening.NewPreviewDeck(opts)
	}

	p, abridged := makeFull2026ReplayFixture()
	p.TopArtists.Items[0].Item.SquareVideoURL = ""
	p.TopSongs.Items[0].Item.SquareVideoURL = ""
	p.TopAlbums.Items[0].Item.SquareVideoURL = ""
	p.TopArtists.Items[1].Item.Name = "羊文学"
	// Exercise the real overflowing shelf, not just two fully visible tiles.
	for i := 3; i <= 11; i++ {
		p.TopArtists.Items = append(p.TopArtists.Items, client.ReplayEntry{
			Rank: i, ListenTimeInMinutes: 6000 - i*270,
			Item: client.ReplayMediaRef{ID: fmt.Sprintf("artist-%d", i), Type: "artists", Name: fmt.Sprintf("Artist %02d", i), ArtworkURL: abridged.Months[i-1].TopArtists[0].ArtworkURL},
		})
	}
	a.Store.Server.Accounts = []client.Account{{ID: p.AccountID, Region: p.Storefront, Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive}}
	a.Store.SetReplayAccount(p.AccountID)
	state := &a.Store.Replay
	state.Index = store.ReplayIndexState{Loaded: true, Data: &client.ReplayIndex{
		AccountID: p.AccountID, DefaultPeriodID: p.ID, LatestYear: p.Year, Years: []int{p.Year},
	}}
	state.Periods[p.ID] = store.ReplayPeriodState{PeriodID: p.ID, Loaded: true, Data: p}
	state.Abridged[p.Year] = store.ReplayAbridgedState{Year: p.Year, Loaded: true, Data: abridged}
	year := &client.ReplayMonthIndex{Year: p.Year, AccountID: p.AccountID}
	for _, m := range abridged.Months {
		year.Months = append(year.Months, client.ReplayMonthSummary{ID: m.ID, Year: m.Year, Month: m.Month, ListenTimeInMinutes: m.ListenTimeInMinutes})
	}
	state.Months[p.Year] = store.ReplayMonthsState{Year: p.Year, Loaded: true, Data: year}
	m := year.Months[1]
	state.Periods[m.ID] = store.ReplayPeriodState{PeriodID: m.ID, Loaded: true, Data: &client.ReplayPeriod{
		ID: m.ID, Period: "month", Year: m.Year, Month: m.Month, ListenTimeInMinutes: m.ListenTimeInMinutes, TopSongs: p.TopSongs,
	}}
	a.openReplayScreen()
	const w, h = 1280, 800
	tt := ui.NewTester(a.View, w, h)
	defer tt.Close()
	gpuDiffConfigureTester(tt, theme, sess.scale, true)
	frame := func(name, description string, keys ...string) {
		gpuDiffSettleWithArt(art, tt, 5)
		sess.capture(tt, gpuDiffCaptureOpts{
			ID: "replay-" + name + "-1280", Group: "desktop", Kind: "screen", Tags: tags,
			Description: description, Width: w, Height: h, Theme: theme, KeyTexts: keys,
		})
	}
	gpuDiffSettleWithArt(art, tt, 5)
	if !tt.HasText(locales.ReplayWatchReel()) || !a.libraryReplayActive() {
		sess.t.Fatal("Replay dashboard did not load")
	}
	frame("year", "Year summary with mixed-script artist shelf", locales.ReplayWatchReel(), locales.ReplaySectionTopArtists())
	if err := tt.Click(replayShortMonth(m.Month)); err != nil {
		sess.t.Fatal(err)
	}
	if a.activeReplayPeriodID() != m.ID {
		sess.t.Fatal("month control did not change periods")
	}
	frame("month", "Monthly listening with a song shelf", locales.ReplaySectionTopSongs())
	a.selectReplayPeriod(p.ID, true)
	tt.Frame()
	if err := tt.Click(locales.ReplayWatchReel()); err != nil {
		sess.t.Fatal(err)
	}
	defer a.closeReplayHighlights(false)
	slides := buildReplayHighlightSlides(p, abridged)
	if len(slides) == 0 || !a.replay.highlightsOpen {
		sess.t.Fatal("Replay reel did not open")
	}
	for i, sl := range slides {
		if i != 0 {
			tt.Key(0, ui.KeyDown)
		}
		if a.replay.highlightsSlide != i {
			sess.t.Fatalf("Replay skipped the %s chapter", sl.Kind)
		}
		frame("story-"+string(sl.Kind), "Highlight reel · "+string(sl.Kind), locales.ReplayReelNextSlide(), locales.ActionClose())
	}

	// Render the actual modal over the finale. Exercise both the opaque
	// action bar and its live backdrop material at the same dimensions.
	a.replay.shareOpen, a.replay.shareURL = true, imageURL
	a.bumpReplayUI()
	defer a.closeReplayShare()
	// A quiet transport can mean the poster worker hasn't started yet.
	// Wait for the mounted dialog to replace its skeleton before comparing.
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleDialog, locales.ReplayExportCard()); !ok {
		sess.t.Fatal("Replay share dialog did not open")
	}
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	for {
		if _, loading := tt.AccessNamed(locales.ReplayExporting()); !loading {
			break
		}
		select {
		case apply := <-art.post:
			apply()
			tt.Frame()
		case <-deadline.C:
			sess.t.Fatal("Replay share poster did not finish loading")
		}
	}
	frame("poster-classic", "Share preview with classic controls", locales.ActionCopyLink())
	a.Store.Themes.Active.ThemeID = "album-glass"
	a.Store.Themes.Rev++
	a.SyncStore()
	frame("poster-glass", "Share preview with glass controls", locales.ActionCopyLink())
}
