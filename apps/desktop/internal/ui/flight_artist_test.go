package ui

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

const (
	longHeroTitle  = `Song from Tv Series "【Oshi No Ko】" Vol.5`
	longHeroArtist = "B KOMACHI RUBY(CV: YURIE IGOMA), ARIMA KANA(CV: MEGUMI HAN), MEMCHO (CV: RUMI OKUBO)"
)

func seedLongArtistJob(a *App, status domain.JobStatus, withArtistURL bool) {
	now := time.Now()
	started := now.Add(-7 * time.Second)
	items := make([]domain.JobItem, 8)
	for i := range items {
		items[i] = domain.JobItem{
			ID: fmt.Sprintf("it-%d", i+1), JobID: "j-oshi", Index: i + 1,
			Title: fmt.Sprintf("Track %d", i+1), AdamID: fmt.Sprintf("t-%d", i+1),
			Status: domain.ItemCompleted, DurationMS: 210_000,
			Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: 31_000_000,
		}
	}
	artistURL := ""
	if withArtistURL {
		artistURL = "https://music.apple.com/cn/artist/b-komachi/1700000001"
	}
	job := domain.Job{
		ID: "j-oshi", Type: "album", Status: status,
		Input:        "https://music.apple.com/cn/album/oshi-no-ko-vol-5/1888043999",
		ResourceKind: domain.ResourceAlbum, ResourceID: "1888043999",
		Title: longHeroTitle, ArtistName: longHeroArtist,
		ArtistURL: artistURL, Storefront: "cn",
		TotalItems: 8, CompletedItems: 8,
		StartedAt: &started,
	}
	if status == domain.JobCompleted {
		job.FinishedAt = &now
	}
	a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job}})
	a.Store.Job("j-oshi").Items = items
}

// TestLongArtistHeroTagsStayFullAndPageClampsArtist verifies that a long
// artist name neither squishes sibling quality/track tags on the queue hero
// (latest or running) nor overflows past the album page's right margin.
func TestLongArtistHeroTagsStayFullAndPageClampsArtist(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Measure the unshrunk widths of the two tags once.
	var wantQualityW, wantTracksW float32
	stillTester(func() {
		wantQualityW = ui.ShapeRichText([]ui.Span{tagSpan("ALAC 16/44.1")}, style.Attr{}, 0).Width
		wantTracksW = ui.ShapeRichText([]ui.Span{tagSpan("8 tracks")}, style.Attr{}, 0).Width
	}, 400, 100).Frame()

	for _, status := range []domain.JobStatus{domain.JobCompleted, domain.JobRunning} {
		t.Run(string(status), func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.PageMotion = false
			a.Screen = ScreenQueue
			seedLongArtistJob(a, status, true)

			tt := stillTester(a.View, 1280, 800)
			tt.Frame()
			tt.Frame()

			qRect, okQ := tt.Find("ALAC 16/44.1")
			tRect, okT := tt.Find("8 tracks")
			aRect, okA := tt.Find(longHeroArtist)
			if !okQ || !okT || !okA {
				t.Fatalf("missing hero elements: quality=%v tracks=%v artist=%v in %q", okQ, okT, okA, tt.Texts())
			}
			if qRect.W < wantQualityW-1 {
				t.Errorf("quality tag squished: got W=%.1f, want >= %.1f", qRect.W, wantQualityW)
			}
			if tRect.W < wantTracksW-1 {
				t.Errorf("tracks tag squished: got W=%.1f, want >= %.1f", tRect.W, wantTracksW)
			}
			if aRect.X+aRect.W > qRect.X {
				t.Errorf("artist overlaps quality tag: artistRight=%.1f > qualityLeft=%.1f", aRect.X+aRect.W, qRect.X)
			}
		})
	}

	// Album page clamps long artist within content right padding (1280 - heroPad)
	// whether the artist is a clickable ButtonBase (onArtist != nil) or plain Text.
	for _, clickable := range []bool{true, false} {
		name := "plain_artist"
		if clickable {
			name = "clickable_artist"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.PageMotion = false
			a.Screen = ScreenQueue
			seedLongArtistJob(a, domain.JobCompleted, clickable)

			a.OpenJob("j-oshi")
			a.Store.Search.Album.Status = store.SearchReady
			a.Store.Search.Album.Album = client.Album{
				ID: "1888043999", Title: longHeroTitle, ArtistName: longHeroArtist,
				Storefront: "cn", TrackCount: 8, DiscCount: 1,
			}
			if clickable {
				a.Store.Search.Album.Album.ArtistID = "1700000001"
			}

			tt := stillTester(a.View, 1280, 800)
			tt.Frame()
			tt.Frame()

			aRect, ok := tt.Find(longHeroArtist)
			if !ok {
				t.Fatalf("missing album page artist in %q", tt.Texts())
			}
			maxRight := float32(1280 - heroPad + 1)
			if aRect.X+aRect.W > maxRight {
				t.Errorf("album page artist overflows right margin: right=%.1f > %.1f (rect=%+v)", aRect.X+aRect.W, maxRight, aRect)
			}
			if aRect.H > heroArtist*1.8 {
				t.Errorf("album page artist wrapped unexpectedly: H=%.1f (rect=%+v)", aRect.H, aRect)
			}
		})
	}
}

// TestHeroArtistFlightNeverRunsWordMorph verifies that opening and closing the
// album page from the queue hero with a long artist name never triggers
// title-only wordMorph on partArtist and smoothly settles both ways.
func TestHeroArtistFlightNeverRunsWordMorph(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Theme = "light"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Screen = ScreenQueue
	seedLongArtistJob(a, domain.JobCompleted, true)

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(false)
	tt.Frame()
	tt.Frame()

	a.openingFrom(heroFrom(a.Store.Job("j-oshi")))
	a.OpenJob("j-oshi")
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = client.Album{
		ID: "1888043999", Title: longHeroTitle, ArtistName: longHeroArtist,
		ArtistID: "1700000001", Storefront: "cn", TrackCount: 8, DiscCount: 1,
	}

	tt.Frame()
	tt.Frame()
	sawOpenFlight := false
	for range 12 {
		tt.Advance(25 * time.Millisecond)
		if a.fly.moving && a.fly.paired[partArtist] == morphs {
			sawOpenFlight = true
			if a.fly.words[partArtist] != nil {
				t.Fatalf("open flight activated wordMorph on partArtist at q=%.3f", a.fly.q)
			}
			if a.fly.own[partArtist] {
				t.Fatalf("open flight unexpectedly switched partArtist to own at q=%.3f", a.fly.q)
			}
		}
	}
	if !sawOpenFlight {
		t.Fatalf("expected opening flight to morph partArtist")
	}

	// Settle at Album Page, then fly Back to Queue.
	for range 20 {
		tt.Advance(50 * time.Millisecond)
		if !a.fly.moving {
			break
		}
	}
	a.Back()
	tt.Frame()
	sawCloseFlight := false
	for range 20 {
		tt.Advance(25 * time.Millisecond)
		if a.fly.moving && a.fly.paired[partArtist] == morphs {
			sawCloseFlight = true
			if a.fly.words[partArtist] != nil {
				t.Fatalf("close flight activated wordMorph on partArtist at q=%.3f", a.fly.q)
			}
			if a.fly.own[partArtist] {
				t.Fatalf("close flight unexpectedly switched partArtist to own at q=%.3f", a.fly.q)
			}
		}
		if a.Screen == ScreenQueue && !a.fly.moving {
			break
		}
	}
	if !sawCloseFlight {
		t.Fatalf("expected closing flight to morph partArtist")
	}
	if a.Screen != ScreenQueue || a.fly.moving {
		t.Fatalf("Back did not settle on Queue: screen=%v moving=%v", a.Screen, a.fly.moving)
	}
}

// TestArtistFlightWidthGuardsUntruncatedAndInterpolatesTruncated verifies that
// artistFlightWidth never triggers a spurious ellipsis on short artists and
// smoothly spans src.box.W..dst.box.W when truncated.
func TestArtistFlightWidthGuardsUntruncatedAndInterpolatesTruncated(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	stillTester(func() {
		shortText := "ReoNa"
		fullShortSrc := ui.ShapeRichText([]ui.Span{{Text: shortText, Style: style.FontSize(heroBy)}}, style.Attr{}, 0).Width
		fullShortDst := ui.ShapeRichText([]ui.Span{{Text: shortText, Style: style.FontSize(heroArtist)}}, style.Attr{}, 0).Width
		shortSrc := flightSrc{text: shortText, size: heroBy, box: ui.Rect{W: fullShortSrc}}
		shortDst := flightText{size: heroArtist, box: ui.Rect{W: fullShortDst}}
		for _, k := range []float32{0, 0.5, 1} {
			s := lerp(1, heroArtist/heroBy, k)
			if w := artistFlightWidth(shortSrc, shortDst, k, s); w < fullShortSrc {
				t.Errorf("short artist at t=%.1f: width %.2f < fullSrc %.2f", k, w, fullShortSrc)
			}
		}

		longSrc := flightSrc{text: longHeroArtist, size: heroBy, box: ui.Rect{W: 410}}
		longDst := flightText{size: heroArtist, box: ui.Rect{W: 704}}
		if w0 := artistFlightWidth(longSrc, longDst, 0, 1); w0 != 410 {
			t.Errorf("long artist at t=0: width %.2f, want 410", w0)
		}
		s1 := float32(heroArtist) / float32(heroBy)
		if vis1 := artistFlightWidth(longSrc, longDst, 1, s1) * s1; vis1 < 703.5 || vis1 > 704.5 {
			t.Errorf("long artist visual width at t=1: %.2f, want 704", vis1)
		}
	}, 400, 100).Frame()
}

// TestWordMorphRespectsMaxLinesAndSingleLineHeight verifies that wordMorph
// never splits a single-line source (such as a compact hero title) into two
// overlapping lines, while still morphing a genuine two-line title whose break
// shifts between hero and album page.
func TestWordMorphRespectsMaxLinesAndSingleLineHeight(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	stillTester(func() {
		const title = "The Dark Side of the Moon (50th Anniversary)"
		w24 := titleWidth(title, heroTitleCompact)
		compactSrc := flightSrc{
			text:     title,
			size:     heroTitleCompact,
			maxLines: 1,
			box:      ui.Rect{W: w24 * 0.65, H: heroTitleCompact * 1.15},
		}
		dst := ui.Rect{W: titleWidth(title, 26) * 0.8, H: 26 * 2.2}
		if _, ok := wordMorph(compactSrc, displaySpan(title, 26), dst); ok {
			t.Errorf("wordMorph activated on single-line compact source (maxLines=1)")
		}

		// Even without maxLines set, a 1-line box height must not be split across 2 lines.
		singleHeightSrc := flightSrc{
			text: title,
			size: heroTitle,
			box:  ui.Rect{W: titleWidth(title, heroTitle) * 0.65, H: heroTitle * 1.15},
		}
		dst2 := ui.Rect{W: titleWidth(title, 36) + 10, H: 36 * 1.15}
		if _, ok := wordMorph(singleHeightSrc, displaySpan(title, 36), dst2); ok {
			t.Errorf("wordMorph split a single-line box height across multiple lines")
		}

		// A genuine 2-line hero title morphing to a 1-line album title still uses wordMorph.
		twoLineSrc := flightSrc{
			text:     title,
			size:     heroTitle,
			maxLines: 2,
			box:      ui.Rect{W: titleWidth(title, heroTitle) * 0.65, H: heroTitle * 2.2},
		}
		if _, ok := wordMorph(twoLineSrc, displaySpan(title, 36), dst2); !ok {
			t.Errorf("expected genuine 2-line to 1-line title to still use wordMorph")
		}
	}, 400, 100).Frame()
}
