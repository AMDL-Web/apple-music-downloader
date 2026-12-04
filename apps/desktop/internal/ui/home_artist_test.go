package ui

import (
	"bytes"
	"encoding/json"
	"image"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// An artist's download button follows the active native Apple Music shelf pill
// and asks for confirmation before queuing a bulk artist download.
func TestArtistDownloadAllOffersThePartsOfTheDiscography(t *testing.T) {
	artist := client.SearchHit{Type: "artist", ID: "9", Name: "Ado", URL: "https://music.apple.com/cn/artist/ado/9"}
	var mu sync.Mutex
	var submitted map[string]any
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/artists/9/albums": func(w http.ResponseWriter, r *http.Request) {
			inc := r.URL.Query().Get("include")
			if inc == "" {
				inc = domain.ArtistIncludeAll
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "cn",
				Artist:       artist,
				Include:      inc,
				PrimaryTotal: 73,
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 6},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 60},
					{ID: domain.ArtistIncludeLive, Label: "Live", Count: 6},
					{ID: domain.ArtistIncludeCompilations, Label: "Compilations", Count: 1},
					{ID: domain.ArtistIncludeAppearsOn, Label: "Appears On", Count: 14},
				},
				Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "90", Name: "Zanmu", ArtistName: artist.Name, ReleaseKind: inc}}},
			})
		},
		"POST /api/v1/downloads": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			submitted = body
			mu.Unlock()
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: 1, Results: []domain.SubmitResult{{
				URL: artist.URL, Status: domain.SubmitPending,
			}}})
		},
	})
	s := a.Store
	s.SetOmniText("ado")
	s.WantSearch("ado")
	s.OpenArtistHit(artist)
	run(func() bool { return s.Search.Artist.Status == store.SearchReady })
	tt := ui.NewTester(a.View, 1280, 800)
	a.FocusField()
	tt.Frame()

	// Primary button reflects the active shelf ("All" -> "Download all (73)") and opens confirmation.
	if err := tt.Click("Download all (73)"); err != nil {
		t.Fatalf("no primary split button: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if !a.artistConfirmOpen {
		t.Fatal("clicking primary split button did not open confirmation dialog")
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel confirm: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if a.artistConfirmOpen {
		t.Fatal("Cancel did not close confirmation dialog")
	}

	// Switching to Singles & EPs pill updates the download button to that shelf.
	if err := tt.Click("Singles & EPs"); err != nil {
		t.Fatalf("click Singles & EPs pill: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		return s.Search.Artist.Include == domain.ArtistIncludeSingles && !s.Search.Artist.Switching
	})
	tt.Frame()
	if err := tt.Click("Download singles & EPs (60)"); err != nil {
		t.Fatalf("no singles download button: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if !a.artistConfirmOpen || a.artistConfirm.include != domain.ArtistIncludeSingles {
		t.Fatalf("confirm = open:%v include:%q, want singles", a.artistConfirmOpen, a.artistConfirm.include)
	}
	if err := tt.Click("Download singles & EPs"); err != nil {
		t.Fatalf("confirm singles: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return submitted != nil
	})
	mu.Lock()
	body := submitted
	mu.Unlock()
	if body["include"] != domain.ArtistIncludeSingles {
		t.Fatalf("submitted %v, want include %q", body, domain.ArtistIncludeSingles)
	}
	if urls, _ := body["urls"].([]any); len(urls) != 1 || urls[0] != artist.URL {
		t.Fatalf("submitted %v, want the artist's link", body)
	}
}

// Switching a shelf pill updates the split button's default label/include and
// hides shelves the artist does not have.
func TestArtistShelfPillsHideEmptyAndSyncSplitButton(t *testing.T) {
	artist := client.SearchHit{Type: "artist", ID: "9", Name: "Yorushika", URL: "https://music.apple.com/cn/artist/yorushika/9"}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/artists/9/albums": func(w http.ResponseWriter, r *http.Request) {
			inc := r.URL.Query().Get("include")
			if inc == "" {
				inc = domain.ArtistIncludeAll
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "cn",
				Artist:       artist,
				Include:      inc,
				PrimaryTotal: 41,
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 7},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 34},
				},
				Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "100", Name: "Elma", ArtistName: artist.Name, ReleaseKind: inc}}},
			})
		},
	})
	s := a.Store
	s.SetOmniText("yorushika")
	s.WantSearch("yorushika")
	s.OpenArtistHit(artist)
	run(func() bool { return s.Search.Artist.Status == store.SearchReady })

	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	// Assert exact shelf pills (avoid matching the sidebar's "Live" connection badge).
	opts := artistShelfOptions(&s.Search.Artist)
	if len(opts) != 3 || opts[0].id != domain.ArtistIncludeAll || opts[1].id != domain.ArtistIncludeAlbums || opts[2].id != domain.ArtistIncludeSingles {
		t.Fatalf("shelf options = %+v, want [all albums singles]", opts)
	}
	if _, ok := tt.Find("Compilations"); ok {
		t.Fatalf("empty Compilations shelf should be hidden in %q", tt.Texts())
	}
	if _, ok := tt.Find("Appears On"); ok {
		t.Fatalf("empty Appears On shelf should be hidden in %q", tt.Texts())
	}
	if err := tt.Click("Albums"); err != nil {
		t.Fatalf("click Albums pill: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		return s.Search.Artist.Include == domain.ArtistIncludeAlbums && !s.Search.Artist.Switching
	})
	tt.Frame()
	if _, ok := tt.Find("Download albums (7)"); !ok {
		t.Fatalf("expected download button to sync to Download albums (7), got %q", tt.Texts())
	}

	// Hovering a shelf pill does not show a count tooltip.
	singlesRect, ok := tt.Find("Singles & EPs")
	if !ok {
		t.Fatalf("Singles & EPs pill not found in %q", tt.Texts())
	}
	tt.Move(singlesRect.X+singlesRect.W/2, singlesRect.Y+singlesRect.H/2)
	tt.Advance(time.Second)
	if tt.HasText("34 singles & EPs") {
		t.Fatalf("unexpected hover tooltip on artist shelf pill: %q", tt.Texts())
	}

	// Shelf pills sit below the download button, right-aligned, with their
	// bottom edge aligned to the circular avatar's bottom edge.
	dlRect, ok := tt.Find("Download albums (7)")
	if !ok {
		t.Fatalf("download button not found in %q", tt.Texts())
	}
	if singlesRect.Y <= dlRect.Y+dlRect.H {
		t.Fatalf("expected shelf pills (y=%.1f) below download button (bottom=%.1f)", singlesRect.Y, dlRect.Y+dlRect.H)
	}
	if avatarBottom := a.artistFly.dst.Y + a.artistFly.dst.H; avatarBottom > 0 {
		// Segment text sits inside a 30px track (3px padding + ~4px vertical centering).
		pillsBottom := singlesRect.Y + singlesRect.H
		if pillsBottom > avatarBottom+1 || avatarBottom-pillsBottom > 8 {
			t.Fatalf("expected shelf pills bottom (%.1f) aligned near avatar bottom (%.1f)", pillsBottom, avatarBottom)
		}
	}
}

func TestArtistFlightAndBackdropPalette(t *testing.T) {
	artist := client.SearchHit{
		Type:              "artist",
		ID:                "3",
		Name:              "Utada",
		Genre:             "J-Pop",
		URL:               "https://music.apple.com/cn/artist/utada/3",
		ArtworkBgColor:    "3a2614",
		ArtworkTextColor1: "ffffff",
	}
	album := client.SearchHit{
		Type:              "album",
		ID:                "10",
		Name:              "First Love",
		ArtistName:        "Utada",
		ArtworkBgColor:    "102030",
		ArtworkTextColor1: "eeeeee",
	}
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	s := a.Store
	s.SetOmniText("utada")
	s.WantSearch("utada")
	s.Search.Result = &client.SearchResult{
		Albums:  &client.HitGroup{Items: []client.SearchHit{album}},
		Artists: &client.HitGroup{Items: []client.SearchHit{artist}},
	}
	s.Search.Status = store.SearchReady
	s.Search.Focus = "artists"

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.Advance(time.Second)

	if err := tt.Click("Utada"); err != nil {
		t.Fatalf("click artist: %v", err)
	}
	tt.Frame()
	if !a.artistFly.moving {
		t.Fatal("expected artist flight to start after clicking artist tile")
	}
	// Pre-populated artist metadata renders immediately even while SearchLoading.
	if s.Search.Artist.Artist.Name != "Utada" {
		t.Fatalf("expected pre-populated artist hit, got %+v", s.Search.Artist.Artist)
	}
	// homePalette prefers the artist's own ArtworkColors over the first album's.
	s.Search.Artist.Status = store.SearchReady
	s.Search.Artist.Albums = client.HitGroup{Items: []client.SearchHit{album}}
	if pal := a.homePalette(); !pal.OK || pal.Bg != hitPalette(artist).Bg {
		t.Fatalf("homePalette() = %+v, want artist palette %+v", pal, hitPalette(artist))
	}

	sawActive := false
	var srcW, dstW float32
	for range 90 {
		tt.Advance(filmFrame)
		if a.artistFly.active() {
			sawActive = true
			srcW, dstW = a.artistFly.src.W, a.artistFly.dst.W
		}
		if !a.artistFly.moving {
			break
		}
	}
	if !sawActive {
		t.Fatal("expected artist flight to activate shared circular avatar flight")
	}
	if a.artistFly.moving || a.artistFly.q != 1 {
		t.Fatalf("artist flight did not settle: moving=%v q=%v", a.artistFly.moving, a.artistFly.q)
	}
	if srcW <= dstW || dstW <= 0 {
		t.Fatalf("expected tile avatar (%.1f) larger than header avatar (%.1f)", srcW, dstW)
	}

	// Returning via Results runs the reverse flight back to q=0.
	if err := tt.Click("Results"); err != nil {
		t.Fatalf("click Results: %v", err)
	}
	tt.Frame()
	if !a.artistFly.moving {
		t.Fatal("expected reverse artist flight after clicking Results")
	}
	sawReverse := false
	for range 90 {
		tt.Advance(filmFrame)
		if a.artistFly.out && a.artistFly.active() {
			sawReverse = true
		}
		if !a.artistFly.moving {
			break
		}
	}
	if !sawReverse {
		t.Fatal("expected reverse artist flight to fly avatar back to search tile")
	}
	if a.artistFly.moving || a.artistFly.q != 0 {
		t.Fatalf("reverse flight did not settle: moving=%v q=%v", a.artistFly.moving, a.artistFly.q)
	}

	// Fallback: when artist lacks ArtworkColors, homePalette falls back to first album.
	artistNoPal := artist
	artistNoPal.ArtworkBgColor, artistNoPal.ArtworkTextColor1 = "", ""
	s.Search.Artist = store.ArtistPages{
		ID:     artistNoPal.ID,
		Status: store.SearchReady,
		Artist: artistNoPal,
		Albums: client.HitGroup{Items: []client.SearchHit{album}},
	}
	if pal := a.homePalette(); !pal.OK || pal.Bg != hitPalette(album).Bg {
		t.Fatalf("homePalette fallback = %+v, want album palette %+v", pal, hitPalette(album))
	}
}

func TestArtistFlightCancelsOnSearchChange(t *testing.T) {
	artist := client.SearchHit{Type: "artist", ID: "3", Name: "Utada"}
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	s := a.Store
	s.SetOmniText("utada")
	s.WantSearch("utada")
	s.Search.Result = &client.SearchResult{Artists: &client.HitGroup{Items: []client.SearchHit{artist}}}
	s.Search.Status = store.SearchReady
	s.Search.Focus = "artists"

	tt := ui.NewTester(a.View, 1280, 800)
	tt.Advance(time.Second)
	if err := tt.Click("Utada"); err != nil {
		t.Fatalf("click artist: %v", err)
	}
	tt.Frame()
	tt.Advance(5 * filmFrame)
	if !a.artistFly.moving {
		t.Fatal("expected artist flight in progress")
	}
	s.SetOmniText("yorushika")
	s.WantSearch("yorushika")
	tt.Frame()
	if a.artistFly.moving || a.artistFly.q != 0 {
		t.Fatalf("expected flight to cancel on search change, got moving=%v q=%v", a.artistFly.moving, a.artistFly.q)
	}
}

func TestArtistFlightScrolledOffStageFallsBackAndPushSnaps(t *testing.T) {
	artist := client.SearchHit{Type: "artist", ID: "3", Name: "Utada", Genre: "J-Pop"}
	albums := make([]client.SearchHit, 20)
	for i := range albums {
		albums[i] = client.SearchHit{Type: "album", ID: string(rune('a' + i)), Name: "Album", ArtistName: "Utada"}
	}
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	s := a.Store
	s.SetOmniText("utada")
	s.WantSearch("utada")
	s.Search.Result = &client.SearchResult{Artists: &client.HitGroup{Items: []client.SearchHit{artist}}}
	s.Search.Status = store.SearchReady
	s.Search.Focus = "artists"

	tt := ui.NewTester(a.View, 1280, 800)
	tt.Advance(time.Second)

	if err := tt.Click("Utada"); err != nil {
		t.Fatalf("click artist: %v", err)
	}
	tt.Frame()
	// Fading layer controls must stay unfocusable during flight.
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if tt.Focused("Overview") || tt.Focused("Results") {
		t.Fatalf("fading flight layer took focus during transition")
	}
	for range 90 {
		tt.Advance(filmFrame)
		if !a.artistFly.moving {
			break
		}
	}
	s.Search.Artist.Status = store.SearchReady
	s.Search.Artist.Albums = client.HitGroup{Items: albums}
	tt.Frame()

	// Scroll the artist header avatar completely off the top of the stage.
	if st := a.scrolls["home-artist"]; st == nil {
		t.Fatal("missing home-artist scroll state")
	} else {
		st.Y = 400
	}
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !a.artistFly.moving {
		t.Fatal("expected reverse fade transition on Escape")
	}
	for range 90 {
		tt.Advance(filmFrame)
		if a.artistFly.out && a.artistFly.active() {
			t.Fatal("expected off-stage artist header avatar to crossfade rather than fly from offscreen")
		}
		if !a.artistFly.moving {
			break
		}
	}
	if a.artistFly.moving || a.artistFly.q != 0 {
		t.Fatalf("expected reverse transition to settle, got moving=%v q=%v", a.artistFly.moving, a.artistFly.q)
	}

	// Leaving ScreenHome via push snaps an in-progress flight immediately.
	if err := tt.Click("Utada"); err != nil {
		t.Fatalf("click artist again: %v", err)
	}
	tt.Frame()
	tt.Advance(4 * filmFrame)
	if !a.artistFly.moving {
		t.Fatal("expected flight in progress before push")
	}
	a.OpenJob("job-1")
	if a.artistFly.moving {
		t.Fatal("expected leaving ScreenHome via push to snap artist flight")
	}
}

// Leaving an artist view with Escape after opening it keeps the artist as the
// keyboard starting point without lighting a focus ring, matching Back from an
// album; arrow keys still ring the chosen tile once pressed, and no ring paints
// while the avatar flight is moving.
func TestArtistEscapeAfterClickLeavesNoFocusRing(t *testing.T) {
	artist := client.SearchHit{
		Type:              "artist",
		ID:                "3",
		Name:              "Utada",
		Genre:             "J-Pop",
		ArtworkBgColor:    "3a2614",
		ArtworkTextColor1: "ffffff",
	}
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	s := a.Store
	s.SetOmniText("utada")
	s.WantSearch("utada")
	s.Search.Result = &client.SearchResult{
		Artists: &client.HitGroup{Items: []client.SearchHit{artist}},
	}
	s.Search.Status = store.SearchReady
	s.Search.Focus = "artists"

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.Advance(time.Second)

	tileRect, ok := tt.Find("Utada")
	if !ok {
		t.Fatalf("artist tile not found in %q", tt.Texts())
	}
	// Sample a box slightly wider than the circular avatar so any focus ring
	// (2 DIP wide, 1 DIP offset) sits cleanly inside.
	pad := 10
	ringBox := image.Rect(
		max(0, int(tileRect.X)-pad),
		max(0, int(tileRect.Y)-pad),
		min(1280, int(tileRect.X+tileRect.W)+pad),
		min(800, int(tileRect.Y+tileRect.H)+pad),
	)
	shot := func() []byte {
		tt.Frame()
		img := tt.Image()
		return bytes.Clone(img.SubImage(ringBox).(*image.RGBA).Pix)
	}
	unringed := shot()

	// Click the artist tile with the pointer and wait for forward flight to settle.
	if err := tt.Click("Utada"); err != nil {
		t.Fatalf("click artist: %v", err)
	}
	for range 90 {
		tt.Advance(filmFrame)
		if !a.artistFly.moving {
			break
		}
	}
	if a.artistFly.moving || a.artistFly.q != 1 {
		t.Fatalf("forward flight did not settle: moving=%v q=%v", a.artistFly.moving, a.artistFly.q)
	}

	// Return with Escape and wait for reverse flight to settle.
	tt.Key(0, ui.KeyEscape)
	for range 90 {
		tt.Advance(filmFrame)
		if !a.artistFly.moving {
			break
		}
	}
	if a.artistFly.moving || a.artistFly.q != 0 {
		t.Fatalf("reverse flight did not settle: moving=%v q=%v", a.artistFly.moving, a.artistFly.q)
	}
	if a.searchSel != store.HitKey(artist) {
		t.Fatalf("searchSel = %q, want %q", a.searchSel, store.HitKey(artist))
	}
	if a.searchKeyed {
		t.Fatal("Escape from artist view set searchKeyed=true; expected no focus ring")
	}
	if !bytes.Equal(shot(), unringed) {
		t.Fatal("Escape from artist view left a focus ring on the artist avatar")
	}

	// Arrow navigation still rings the chosen artist tile once used.
	tt.Key(0, ui.KeyDown)
	tt.Advance(100 * time.Millisecond)
	if !a.searchKeyed {
		t.Fatal("KeyDown did not set searchKeyed=true")
	}
	if bytes.Equal(shot(), unringed) {
		t.Fatal("KeyDown did not draw the keyboard focus ring on the artist avatar")
	}
}
