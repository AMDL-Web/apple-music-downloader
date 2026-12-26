package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/demo"
	"amdl/internal/domain"
)

func makeSearchAlbums(prefix string, from, to int) []client.SearchHit {
	out := make([]client.SearchHit, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, client.SearchHit{
			Type: "album", ID: fmt.Sprintf("%s-%02d", prefix, i), Name: fmt.Sprintf("%s %02d", prefix, i),
			ArtistName: "Artist", URL: fmt.Sprintf("https://music.apple.com/us/album/%s/%d", prefix, i),
		})
	}
	return out
}

func mustClick(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %q: %v in %q", label, err, tt.Texts())
	}
}

// Song cards (/album?i=, AlbumID-only, downloaded) and downloaded song
// link cards open their album with canonical URL, storefront, and album title.
func TestSongCardAndLinkOpenAlbumStorefront(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var mu sync.Mutex
	var reqs []string
	titles := map[string]string{
		"1680744348": "Idol Album", "1680744349": "Done Album",
		"1680744350": "Catalog Album", "1680744351": "Link Album",
	}
	doneMark := func(id string) *domain.ResourceMark {
		return &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: id, State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, SongState: domain.AudioDone}
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, map[string]any{"accounts": regionAccounts("us", "jp")})
		},
		"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.SearchResult{
				Term: r.URL.Query().Get("term"), Storefront: "jp",
				Songs: &client.HitGroup{Items: []client.SearchHit{
					{Type: "song", ID: "200", Name: "Idol Song", ArtistName: "YOASOBI", AlbumName: "Idol Album", URL: "https://music.apple.com/jp/album/idol/1680744348?i=200"},
					{Type: "song", ID: "202", Name: "Catalog Song", ArtistName: "YOASOBI", AlbumName: "Catalog Album", AlbumID: "1680744350", URL: "https://music.apple.com/jp/song/idol/202"},
					{Type: "song", ID: "201", Name: "Done Song", ArtistName: "YOASOBI", AlbumName: "Done Album", URL: "https://music.apple.com/jp/album/done/1680744349?i=201", Resource: doneMark("1680744349")},
				}},
			})
		},
		"POST /api/v1/lookup": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Lookup{
				Type: "song", ID: "203", Title: "Link Song", AlbumName: "Link Album",
				ArtistName: "YOASOBI", Storefront: "jp", TrackCount: 1, Resource: doneMark("1680744351"),
			})
		},
		"GET /api/v1/albums/": func(w http.ResponseWriter, r *http.Request) {
			id, sf := strings.TrimPrefix(r.URL.Path, "/api/v1/albums/"), r.URL.Query().Get("storefront")
			mu.Lock()
			reqs = append(reqs, id+":"+sf)
			mu.Unlock()
			if sf != "jp" {
				testkit.Fail(w, http.StatusNotFound, "catalog_not_found", "wrong storefront "+sf)
				return
			}
			testkit.Reply(w, http.StatusOK, client.Album{
				ID: id, Storefront: "jp", Title: titles[id], ArtistName: "YOASOBI",
				URL: "https://music.apple.com/jp/album/slug/" + id, Tracks: []client.AlbumTrack{{ID: "200", TrackNumber: 1, Name: "T1"}},
			})
		},
	})
	a.Screen = ScreenHome
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	run(func() bool { return a.Store.Loaded && len(a.Store.Server.Accounts) == 2 })
	a.Store.SetSearchRegion("jp")
	a.Store.SetOmniText("yoasobi")
	a.Sync()
	run(func() bool {
		tt.Frame()
		return a.Store.Search.Status == store.SearchReady && a.Store.Search.Result != nil
	})
	tt.Frame()

	check := func(label, id string) {
		t.Helper()
		mu.Lock()
		reqs = nil
		mu.Unlock()
		mustClick(t, tt, label)
		tt.Frame()
		sf, hitURL, hitName := a.Store.Search.Album.Storefront, a.Store.Search.Album.Hit.URL, a.Store.Search.Album.Hit.Name
		run(func() bool {
			return a.Store.Search.Album.Status == store.SearchReady || a.Store.Search.Album.Status == store.SearchFailed
		})
		tt.Frame()
		mu.Lock()
		got := slices.Clone(reqs)
		mu.Unlock()
		if sf != "jp" || hitURL != "https://music.apple.com/jp/album/"+id || hitName != titles[id] || a.Store.Search.Album.Status != store.SearchReady || !slices.Equal(got, []string{id + ":jp"}) {
			t.Fatalf("%s: sf=%q url=%q name=%q status=%v reqs=%v", label, sf, hitURL, hitName, a.Store.Search.Album.Status, got)
		}
		a.Back()
		tt.Advance(time.Second)
		a.Store.CloseAlbum()
		tt.Frame()
	}
	for _, tc := range []struct{ label, id string }{
		{"Open Idol Song", "1680744348"}, {"Open Catalog Song", "1680744350"}, {"Open Done Song", "1680744349"},
	} {
		check(tc.label, tc.id)
	}
	a.Store.SetOmniText("https://music.apple.com/jp/song/link-song/203")
	a.Sync()
	run(func() bool {
		tt.Frame()
		return len(a.Store.Omni.Links) == 1 && a.Store.Omni.Links[0].State == store.LinkReady
	})
	tt.Frame()
	check("Open Link Song in library", "1680744351")
}

// Stale search keys wait for SearchReady; direct artist
// field/shelf keys & scroll reset work; hidden link docks never submit.
func TestHomeSearchKeysArtistFlowAndLinkSubmit(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const (
		albumURL  = "https://music.apple.com/us/album/other/2001"
		artistURL = "https://music.apple.com/us/artist/lisa/573943518"
	)
	artist := client.SearchHit{Type: "artist", ID: "573943518", Name: "LiSA", URL: artistURL}
	betaStarted, betaGate := make(chan struct{}, 1), make(chan struct{})
	var (
		submits, singlesP2 atomic.Int32
		closeBetaOnce      sync.Once
	)
	releaseBeta := func() { closeBetaOnce.Do(func() { close(betaGate) }) }
	t.Cleanup(releaseBeta)

	rt := testkit.Override(demo.New(time.Now).Transport(), map[string]http.HandlerFunc{
		"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
			term := r.URL.Query().Get("term")
			if term == "beta" {
				select {
				case betaStarted <- struct{}{}:
				default:
				}
				<-betaGate
			}
			testkit.Reply(w, http.StatusOK, client.SearchResult{
				Term: term, Albums: &client.HitGroup{Items: []client.SearchHit{{
					Type: "album", ID: term + "-1", Name: term + " Album", ArtistName: term,
					URL: "https://music.apple.com/us/album/" + term + "/" + term + "-1",
				}}},
			})
		},
		"GET /api/v1/artists/573943518/albums": func(w http.ResponseWriter, r *http.Request) {
			inc := cmpOrDefault(r.URL.Query().Get("include"), domain.ArtistIncludeAll)
			if inc == domain.ArtistIncludeSingles && r.URL.Query().Get("offset") == "30" {
				singlesP2.Add(1)
				testkit.Reply(w, http.StatusOK, client.ArtistAlbums{Storefront: "us", Artist: artist, Include: inc})
				return
			}
			prefix, next := "Rel", 0
			if inc == domain.ArtistIncludeSingles {
				prefix, next = "Single", 30
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront: "us", Artist: artist, Include: inc, PrimaryTotal: 60,
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 30},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 35},
				},
				Albums: client.HitGroup{Items: makeSearchAlbums(prefix, 0, 29), NextOffset: next},
			})
		},
		"GET /api/v1/albums/": func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/albums/")
			testkit.Reply(w, http.StatusOK, client.Album{
				ID: id, Storefront: "us", Title: id, ArtistName: "LiSA",
				Tracks: []client.AlbumTrack{{ID: "t1", TrackNumber: 1, Name: "T1"}},
			})
		},
		"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
			var req struct{ URL string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.URL == artistURL {
				testkit.Reply(w, http.StatusOK, client.Lookup{Type: "artist", ID: "573943518", Title: "LiSA", ArtistName: "LiSA", ArtistURL: artistURL, Storefront: "us"})
				return
			}
			testkit.Reply(w, http.StatusOK, client.Lookup{Type: "album", ID: "2001", Title: "Other", TrackCount: 8, Storefront: "us"})
		},
		"POST /api/v1/downloads": func(w http.ResponseWriter, r *http.Request) {
			var req domain.DownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			n := submits.Add(1)
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
				Accepted: len(req.URLs),
				Results:  []domain.SubmitResult{{URL: req.URLs[0], Status: domain.SubmitAccepted, Job: &domain.Job{ID: fmt.Sprintf("j%d", n), Type: "album", Status: domain.JobQueued}}},
			})
		},
	})
	a, th := threadAppOn(t, remoteSettings(), testkit.Client(t, demo.Address, rt), rt)
	a.Screen = ScreenHome
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	th.Until(func() bool { return a.Store.Loaded && len(a.Store.Server.Accounts) > 0 })

	t.Run("stale-search", func(t *testing.T) {
		defer releaseBeta()
		mustClick(t, tt, fieldLabel)
		tt.Type("alpha")
		th.Until(func() bool {
			tt.Frame()
			return a.Store.Search.Term == "alpha" && a.Store.Search.Status == store.SearchReady
		})
		a.Store.SetOmniText("beta")
		a.Sync()
		tt.Frame()
		th.Drain()
		select {
		case <-betaStarted:
		case <-time.After(testkit.Stall):

			t.Fatal("second search request never arrived")
		}
		for _, k := range []ui.Key{ui.KeyEnter, ui.KeyEnter, ui.KeyDown} {
			tt.Key(0, k)
			tt.Frame()
			if a.searchSel != "" || a.Screen != ScreenHome || !tt.Focused(fieldLabel) || a.Store.Omni.Text != "beta" {
				t.Fatalf("stale key %v: sel=%q screen=%v field=%v text=%q", k, a.searchSel, a.Screen, tt.Focused(fieldLabel), a.Store.Omni.Text)
			}
		}
		releaseBeta()
		th.Until(func() bool {
			tt.Frame()
			return a.Store.Search.Term == "beta" && a.Store.Search.Status == store.SearchReady && !a.Store.Search.Stale
		})
		tt.Frame()
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if a.Screen != ScreenAlbum || a.Store.Search.Album.ID != "beta-1" {
			t.Fatalf("Enter on fresh beta: screen=%v album=%q", a.Screen, a.Store.Search.Album.ID)
		}
	})

	t.Run("direct-artist", func(t *testing.T) {
		a.Store.SetOmniText("")
		a.Store.WantSearch("")
		a.Store.CloseAlbum()
		a.openArtistDirect(artist, "us")
		th.Until(func() bool { return a.Store.Search.Artist.Status == store.SearchReady })
		tt.Advance(time.Second)
		tt.Key(ui.Cmd, ui.KeyL)
		tt.Frame()
		tt.Key(0, ui.KeyDown)
		tt.Frame()
		if a.searchSel != "album:Rel-00" || tt.Focused(fieldLabel) || !a.gridFocus.Focused() {
			t.Fatalf("Down in direct artist: sel=%q field=%v grid=%v", a.searchSel, tt.Focused(fieldLabel), a.gridFocus.Focused())
		}
		tt.Key(ui.Cmd, ui.KeyL)
		a.searchSel = ""
		tt.Frame()
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if strings.Contains(a.Store.Omni.Text, "\n") || a.searchSel != "album:Rel-00" {
			t.Fatalf("Enter in direct artist: text=%q sel=%q", a.Store.Omni.Text, a.searchSel)
		}
		st := a.scrollState("home-artist")
		st.ScrollTo(0, 420)
		tt.Frame()
		mustClick(t, tt, "Rel 15")
		th.Until(func() bool {
			return a.Store.Search.Album.ID == "Rel-15" && a.Store.Search.Album.Status == store.SearchReady
		})
		tt.Advance(time.Second)
		tt.Key(0, ui.KeyEscape)
		tt.Advance(time.Second)
		if a.Screen != ScreenHome || st.Y() != 420 {
			t.Fatalf("Back from album lost artist scroll: screen=%v y=%v", a.Screen, st.Y())
		}
		st.ScrollTo(0, 90)
		tt.Frame()
		mustClick(t, tt, "Singles & EPs")
		th.Until(func() bool {
			return a.Store.Search.Artist.Include == domain.ArtistIncludeSingles && !a.Store.Search.Artist.Switching
		})
		tt.Advance(time.Second)
		if st.Y() != 0 || singlesP2.Load() != 0 {
			t.Fatalf("shelf switch: y=%v singlesP2=%d", st.Y(), singlesP2.Load())
		}
		tt.Key(0, ui.KeyDown)
		tt.Frame()
		if a.searchSel != "album:Single-00" || !a.gridFocus.Focused() {
			t.Fatalf("Down from shelf pill: sel=%q grid=%v", a.searchSel, a.gridFocus.Focused())
		}
		mustClick(t, tt, "Singles & EPs")
		tt.Frame()
		tt.Key(0, ui.KeyUp)
		tt.Frame()
		if !tt.Focused(fieldLabel) {
			t.Fatalf("Up from shelf pill did not focus field")
		}
	})

	t.Run("link-submit", func(t *testing.T) {
		a.Store.OpenArtist("")
		a.Sync()
		tt.Advance(time.Second)
		pasteLinks := func(urls ...string) {
			a.Store.SetOmniText(strings.Join(urls, "\n"))
			a.Sync()
			th.Until(func() bool {
				tt.Frame()
				return len(a.Store.Omni.Links) == len(urls) && !slices.ContainsFunc(a.Store.Omni.Links, func(l *store.Link) bool { return l.State != store.LinkReady })
			})
			tt.Frame()
		}
		for _, tc := range []struct {
			name string
			fire func()
		}{
			{"dock-click", func() { mustClick(t, tt, "Download 1 album") }},
			{"window-cmd-enter", func() {
				tt.Press(ui.Point{X: 1240, Y: 760}, 0)
				tt.Release(ui.Point{X: 1240, Y: 760})
				tt.Frame()
				tt.Key(ui.Cmd, ui.KeyEnter)
			}},
			{"field-cmd-enter", func() { tt.Key(ui.Cmd, ui.KeyL); tt.Frame(); tt.Key(ui.Cmd, ui.KeyEnter) }},
			{"field-single-enter", func() { tt.Key(ui.Cmd, ui.KeyL); tt.Frame(); tt.Key(0, ui.KeyEnter) }},
		} {
			before := submits.Load()
			pasteLinks(albumURL)
			tc.fire()
			tt.Frame()
			th.Until(func() bool { return !a.Store.Omni.Submitting && submits.Load() == before+1 })
			tt.Frame()
			if a.Store.Omni.Text != "" || len(a.Store.Omni.Links) != 0 {
				t.Fatalf("%s did not clear field: text=%q links=%d", tc.name, a.Store.Omni.Text, len(a.Store.Omni.Links))
			}
		}

		pasteLinks(albumURL, artistURL)
		mustClick(t, tt, "Open LiSA")
		th.Until(func() bool { return a.Store.Search.Artist.Status == store.SearchReady })
		tt.Advance(time.Second)
		beforeHidden := submits.Load()
		tt.Key(ui.Cmd, ui.KeyEnter)
		tt.Key(ui.Cmd, ui.KeyL)
		tt.Frame()
		tt.Key(ui.Cmd, ui.KeyEnter)
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if submits.Load() != beforeHidden || len(a.Store.Omni.Links) != 2 || a.Screen != ScreenAlbum {
			t.Fatalf("Artist view submitted hidden links or failed to browse: posts=%d links=%d screen=%v", submits.Load()-beforeHidden, len(a.Store.Omni.Links), a.Screen)
		}
		a.Go(ScreenHome)
		a.Store.OpenArtist("")
		a.Sync()
		tt.Advance(time.Second)
		pasteLinks(albumURL)
		mustClick(t, tt, "Open Other")
		tt.Advance(time.Second)
		tt.Key(ui.Cmd, ui.KeyEnter)
		a.Go(ScreenQueue)
		tt.Advance(time.Second)
		tt.Key(ui.Cmd, ui.KeyEnter)
		a.Go(ScreenHome)
		tabletTT := stillTester(a.View, 720, 800)
		defer tabletTT.Close()
		tabletTT.Frame()
		a.sidebarToggleAction()
		tabletTT.Advance(time.Second)
		tabletTT.Key(ui.Cmd, ui.KeyEnter)
		tabletTT.Frame()
		if submits.Load() != beforeHidden || len(a.Store.Omni.Links) != 1 {
			t.Fatalf("away screen/drawer submitted hidden links: posts=%d links=%d", submits.Load()-beforeHidden, len(a.Store.Omni.Links))
		}
	})
}

func cmpOrDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// Focused search tabs wait for post-layout frame settlement before
// paginating, recover via inline Retry, and still auto-load short first pages.
func TestFocusedGroupPaginationLayoutGate(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var p2, p3 atomic.Int32
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
			term, off := r.URL.Query().Get("term"), r.URL.Query().Get("offset")
			if term == "short" {
				if off == "3" {
					testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, Albums: &client.HitGroup{Items: makeSearchAlbums("S", 4, 5)}})
					return
				}
				testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, Albums: &client.HitGroup{Items: makeSearchAlbums("S", 1, 3), NextOffset: 3}})
				return
			}
			switch off {
			case "", "0":
				testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, Albums: &client.HitGroup{Items: makeSearchAlbums("G", 1, 36), NextOffset: 36}})
			case "36":
				if p2.Add(1) == 1 {
					http.Error(w, "temporary failure", http.StatusBadGateway)
					return
				}
				testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, Albums: &client.HitGroup{Items: makeSearchAlbums("G", 37, 71), NextOffset: 71}})
			case "71":
				p3.Add(1)
				testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, Albums: &client.HitGroup{Items: makeSearchAlbums("G", 72, 75)}})
			}
		},
	})
	a.Screen = ScreenHome
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	run(func() bool { return a.Store.Loaded && len(a.Store.Server.Accounts) > 0 })
	a.Store.SetOmniText("tall")
	a.Sync()
	run(func() bool {
		tt.Frame()
		return a.Store.Search.Status == store.SearchReady && a.Store.Search.Result != nil
	})
	tt.Frame()

	mustClick(t, tt, "Albums")
	tt.Frame()
	tt.Frame()
	if p2.Load() != 0 || len(a.Store.Search.ShownHits()) != 35 {
		t.Fatalf("at y=0: p2=%d shown=%d, want 0 and 35", p2.Load(), len(a.Store.Search.ShownHits()))
	}
	st := a.scrollState("home-body")
	st.ScrollTo(0, st.MaxY())
	tt.Frame()
	run(func() bool { return a.Store.Search.More["albums"] == store.PageFailed })
	tt.Frame()
	if p2.Load() != 1 || !tt.HasText("Could not load more.") || !tt.HasText("G 36") {
		t.Fatalf("failed page 2: p2=%d retry=%v g36=%v", p2.Load(), tt.HasText("Could not load more."), tt.HasText("G 36"))
	}
	mustClick(t, tt, "Try again")
	run(func() bool {
		return a.Store.Search.More["albums"] == store.PageIdle && len(a.Store.Search.Result.Albums.Items) == 71
	})
	tt.Frame()
	tt.Frame()
	if p3.Load() != 0 || len(a.Store.Search.ShownHits()) != 70 {
		t.Fatalf("after page 2: p3=%d shown=%d, want 0 and 70", p3.Load(), len(a.Store.Search.ShownHits()))
	}
	st.ScrollTo(0, st.MaxY())
	tt.Frame()
	run(func() bool {
		return a.Store.Search.More["albums"] == store.PageIdle && len(a.Store.Search.Result.Albums.Items) == 75
	})
	tt.Frame()
	if p3.Load() != 1 || len(a.Store.Search.ShownHits()) != 75 {
		t.Fatalf("after page 3: p3=%d shown=%d", p3.Load(), len(a.Store.Search.ShownHits()))
	}

	a.Store.SetOmniText("short")
	a.Sync()
	run(func() bool {
		tt.Frame()
		return a.Store.Search.Term == "short" && len(a.Store.Search.Result.Albums.Items) == 5
	})
	tt.Frame()
	if !tt.HasText("S 05") {
		t.Fatalf("short first page did not auto-load: %q", tt.Texts())
	}
}

func TestSuggestionKeysCommitBeforeCatalogDebounce(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/search/suggestions": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, map[string]any{"term": r.URL.Query().Get("term"), "suggestions": []string{"YOAS", "first", "second", "third", "fourth", "fifth", "sixth", "seventh"}})
		},
	})
	a.Screen = ScreenHome
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	run(func() bool { return a.Store.Loaded })
	a.Store.SetAfter(func(d time.Duration, f func()) {
		// Never release the full search debounce. Committing a completion
		// must start its own read immediately.
		if d < 300*time.Millisecond {
			f()
		}
	})
	if err := tt.Click(fieldLabel); err != nil {
		t.Fatal(err)
	}
	tt.Type("yoas")
	run(func() bool {
		tt.Frame()
		return tt.HasText("sixth")
	})
	if tt.HasText("YOAS") || tt.HasText("seventh") {
		t.Fatalf("redundant or excess suggestions: %q", tt.Texts())
	}
	edge, ok := tt.Find("Field height")
	first, found := tt.Find("first")
	if !ok || !found || first.Y < edge.Y+edge.H || first.X-edge.X != edge.X+edge.W-first.X-first.W || first.W < edge.W-12 {
		t.Fatalf("unanchored menu: edge=%+v first=%+v", edge, first)
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.Store.Omni.Text != "second" || !tt.Focused(fieldLabel) || a.Store.Search.Sent.IsZero() {
		t.Fatalf("selection = %q focused=%t sent=%v", a.Store.Omni.Text, tt.Focused(fieldLabel), a.Store.Search.Sent)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Search.Status == store.SearchReady
	})
	if tt.HasText("first") {
		t.Fatal("committed term reopened the menu")
	}
}
