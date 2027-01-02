package ui

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/demo"
)

// TestSuggestionsSuppressedOnAlbumReturnPreservesFocusAndActiveFlow verifies
// that returning from an album opened from search results keeps desktop
// auto-focus on the search field without reopening the autocomplete popup for
// an unchanged query (covering the category tabs), while preserving keyboard
// navigation, editing, IME composition, intentional re-focus, and suggestion
// selection.
func TestSuggestionsSuppressedOnAlbumReturnPreservesFocusAndActiveFlow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, motion := range []bool{false, true} {
		t.Run(fmt.Sprintf("motion=%t", motion), func(t *testing.T) {
			var suggestCalls atomic.Int32
			var searchedChosen atomic.Int32

			rt := testkit.Override(demo.New(time.Now).Transport(), map[string]http.HandlerFunc{
				"GET /api/v1/search/suggestions": func(w http.ResponseWriter, r *http.Request) {
					suggestCalls.Add(1)
					term := r.URL.Query().Get("term")
					switch {
					case strings.Contains(term, "zhoujielun"):
						testkit.Reply(w, http.StatusOK, map[string]any{
							"term":        term,
							"storefront":  "us",
							"suggestions": []string{"周杰伦演唱会", "周杰伦 晴天"},
						})
					case strings.HasPrefix(strings.ToLower(term), "yorushika"):
						testkit.Reply(w, http.StatusOK, map[string]any{
							"term":        term,
							"storefront":  "us",
							"suggestions": []string{"yorushika 嘘月", "unravel yorushika"},
						})
					default:
						testkit.Reply(w, http.StatusOK, map[string]any{
							"term":        term,
							"storefront":  "us",
							"suggestions": []string{},
						})
					}
				},
				"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
					term := r.URL.Query().Get("term")
					if term == "yorushika 嘘月" {
						searchedChosen.Add(1)
					}
					testkit.Reply(w, http.StatusOK, client.SearchResult{
						Term:       term,
						Storefront: "us",
						Albums: &client.HitGroup{Items: []client.SearchHit{
							{
								Type:       "album",
								ID:         "alb-1",
								Name:       "Dakara Boku wa Ongaku wo Yameta",
								ArtistName: "Yorushika",
								URL:        "https://music.apple.com/us/album/dakara/alb-1",
							},
							{
								Type:       "album",
								ID:         "alb-2",
								Name:       "Elma",
								ArtistName: "Yorushika",
								URL:        "https://music.apple.com/us/album/elma/alb-2",
							},
						}},
						Songs: &client.HitGroup{Items: []client.SearchHit{
							{
								Type:       "song",
								ID:         "song-1",
								Name:       "Spring Thief",
								ArtistName: "Yorushika",
								AlbumName:  "Creation",
								URL:        "https://music.apple.com/us/song/spring-thief/song-1",
								DurationMS: 290000,
							},
						}},
					})
				},
				"GET /api/v1/albums/": func(w http.ResponseWriter, r *http.Request) {
					id := strings.TrimPrefix(r.URL.Path, "/api/v1/albums/")
					testkit.Reply(w, http.StatusOK, client.Album{
						ID:         id,
						Storefront: "us",
						Title:      "Dakara Boku wa Ongaku wo Yameta",
						ArtistName: "Yorushika",
						URL:        "https://music.apple.com/us/album/dakara/" + id,
						Tracks: []client.AlbumTrack{
							{ID: "t1", TrackNumber: 1, Name: "8/31", DurationMS: 114000},
						},
					})
				},
			})

			a, th := threadAppOn(t, remoteSettings(), testkit.Client(t, demo.Address, rt), rt)
			a.Screen = ScreenHome
			a.PageMotion = motion
			a.FlatBackdrop = true
			a.EdgeFades = false
			tt := ui.NewTester(a.View, 1280, 800)
			tt.SetScale(1)
			t.Cleanup(tt.Close)
			tt.Frame()
			th.Until(func() bool {
				tt.Frame()
				return a.Store.Loaded
			})

			// 1. Search "Yorushika", wait for results & suggestions, dismiss
			// suggestions via Escape, then switch to Albums tab.
			mustClick(t, tt, fieldLabel)
			tt.Type("Yorushika")
			th.Until(func() bool {
				tt.Advance(20 * time.Millisecond)
				return a.Store.Search.Status == store.SearchReady && tt.HasText("yorushika 嘘月")
			})
			tt.Key(0, ui.KeyEscape)
			tt.Advance(300 * time.Millisecond)
			if a.suggestionsShown() || tt.HasText("yorushika 嘘月") {
				t.Fatalf("Escape did not dismiss suggestions: texts=%q", tt.Texts())
			}

			mustClick(t, tt, locales.SearchGroupAlbums())
			tt.Advance(300 * time.Millisecond)
			if a.Store.Search.Focus != "albums" {
				t.Fatalf("Albums tab not active: focus=%q", a.Store.Search.Focus)
			}
			if tt.Focused(fieldLabel) || a.suggestionsShown() {
				t.Fatalf("expected field unfocused and suggestions closed on Albums tab: focused=%v shown=%v", tt.Focused(fieldLabel), a.suggestionsShown())
			}

			openAndReturnViaBack := func() {
				t.Helper()
				mustClick(t, tt, "Dakara Boku wa Ongaku wo Yameta")
				th.Until(func() bool {
					tt.Advance(20 * time.Millisecond)
					return a.Screen == ScreenAlbum && a.Store.Search.Album.Status == store.SearchReady && (!motion || a.fly.ready)
				})
				tt.Advance(time.Second)

				callsBeforeBack := suggestCalls.Load()
				mustClick(t, tt, locales.NavResults())
				// Advance long enough for flight and debounced suggestions to settle.
				for range 20 {
					tt.Advance(50 * time.Millisecond)
					th.Drain()
				}
				if a.Screen != ScreenHome || a.Store.Search.Focus != "albums" {
					t.Fatalf("Back did not return to Albums tab: screen=%v focus=%q", a.Screen, a.Store.Search.Focus)
				}
				if !tt.Focused(fieldLabel) {
					t.Fatal("desktop auto-focus was lost after returning from album")
				}
				if a.suggestionsShown() || tt.HasText("yorushika 嘘月") || tt.HasText("unravel yorushika") {
					t.Fatalf("suggestions unexpectedly reopened on Back return and covered tabs: texts=%q", tt.Texts())
				}
				if got := suggestCalls.Load(); got != callsBeforeBack {
					t.Fatalf("Back return triggered %d unexpected suggestion request(s)", got-callsBeforeBack)
				}
			}

			// 2. Click into album and return via top-left Back button: desktop
			// auto-focus stays on the search field, suggestions stay closed.
			openAndReturnViaBack()

			// 3. Key semantics stay intact: Down immediately enters the Albums
			// grid (not a suggestion menu), and Escape returns to the field
			// without clearing the query.
			tt.Key(0, ui.KeyDown)
			tt.Frame()
			if !a.resultsGridFocused() || a.searchSel != "album:alb-1" {
				t.Fatalf("Down after return did not enter Albums grid: grid=%v sel=%q", a.resultsGridFocused(), a.searchSel)
			}

			// 4. Intentional focus (clicking the search field after blurring,
			// or pressing Cmd+L) still opens active suggestions floating above
			// the tabs without shifting tabs vertically.
			albumsBeforeIntent, ok := tt.Find(locales.SearchGroupAlbums())
			if !ok {
				t.Fatal("Albums tab missing before intentional focus")
			}
			mustClick(t, tt, fieldLabel)
			th.Until(func() bool {
				tt.Advance(20 * time.Millisecond)
				return tt.HasText("yorushika 嘘月")
			})
			albumsWhileOpen, ok := tt.Find(locales.SearchGroupAlbums())
			if !ok {
				t.Fatal("Albums tab missing while suggestions open")
			}
			if math.Abs(float64(albumsBeforeIntent.Y-albumsWhileOpen.Y)) > 1.0 {
				t.Fatalf("active suggestions shifted tabs vertically: before=%.1f open=%.1f", albumsBeforeIntent.Y, albumsWhileOpen.Y)
			}

			// Active suggestions float over the category tabs; Escape dismisses
			// them cleanly before clicking Songs tab, then intentional Cmd+L
			// reopens suggestions.
			tt.Key(0, ui.KeyEscape)
			tt.Advance(300 * time.Millisecond)
			if a.suggestionsShown() {
				t.Fatal("Escape did not dismiss intentionally opened suggestions")
			}
			mustClick(t, tt, locales.SearchGroupSongs())
			tt.Advance(300 * time.Millisecond)
			if a.Store.Search.Focus != "songs" || tt.Focused(fieldLabel) || a.suggestionsShown() {
				t.Fatalf("clicking Songs tab failed: focus=%q focused=%v shown=%v", a.Store.Search.Focus, tt.Focused(fieldLabel), a.suggestionsShown())
			}
			tt.Key(ui.Cmd, ui.KeyL)
			th.Until(func() bool {
				tt.Advance(20 * time.Millisecond)
				return tt.HasText("yorushika 嘘月")
			})

			// Dismiss suggestions, return to Albums tab, re-enter album and
			// return via Back again, then verify IME composition restores
			// normal suggestions.
			tt.Key(0, ui.KeyEscape)
			tt.Advance(300 * time.Millisecond)
			mustClick(t, tt, locales.SearchGroupAlbums())
			tt.Advance(300 * time.Millisecond)
			openAndReturnViaBack()

			tt.Compose("zhou'jie'lun", 12)
			th.Until(func() bool {
				tt.Advance(20 * time.Millisecond)
				return tt.HasText("周杰伦演唱会")
			})
			// Cancel IME composition and return to clean "Yorushika".
			tt.Compose("", 0)
			tt.Advance(300 * time.Millisecond)
			if a.suggestionsShown() {
				tt.Key(0, ui.KeyEscape)
				tt.Advance(300 * time.Millisecond)
			}
			mustClick(t, tt, locales.SearchGroupAlbums())
			tt.Advance(300 * time.Millisecond)

			// 5. Return via Back again, then type to edit the query: normal
			// suggestions open and selecting a suggestion commits & searches it.
			openAndReturnViaBack()
			tt.Type(" ")
			tt.Type("u")
			th.Until(func() bool {
				tt.Advance(20 * time.Millisecond)
				return tt.HasText("yorushika 嘘月")
			})
			mustClick(t, tt, "yorushika 嘘月")
			th.Until(func() bool {
				tt.Advance(20 * time.Millisecond)
				return a.Store.Omni.Text == "yorushika 嘘月" &&
					searchedChosen.Load() > 0 &&
					a.Store.Search.Term == "yorushika 嘘月" &&
					a.Store.Search.Status == store.SearchReady &&
					!a.Store.Search.Stale &&
					a.sig.suggestions.Peek() == nil
			})
			tt.Advance(300 * time.Millisecond)
			if a.Store.Omni.Text != "yorushika 嘘月" || a.suggestionsShown() {
				t.Fatalf("chosen suggestion state: text=%q shown=%v", a.Store.Omni.Text, a.suggestionsShown())
			}

			// 6. Keyboard open + Escape return preserves card return-focus and
			// keeps suggestions closed.
			tt.Key(0, ui.KeyDown)
			tt.Frame()
			tt.Key(0, ui.KeyEnter)
			th.Until(func() bool {
				tt.Advance(20 * time.Millisecond)
				return a.Screen == ScreenAlbum && a.Store.Search.Album.Status == store.SearchReady && (!motion || a.fly.ready)
			})
			tt.Advance(time.Second)
			tt.Key(0, ui.KeyEscape)
			for range 20 {
				tt.Advance(50 * time.Millisecond)
				th.Drain()
			}
			if a.Screen != ScreenHome || tt.Focused(fieldLabel) || !a.resultsGridFocused() || a.suggestionsShown() {
				t.Fatalf("keyboard Escape return: screen=%v fieldFocused=%v grid=%v suggestions=%v",
					a.Screen, tt.Focused(fieldLabel), a.resultsGridFocused(), a.suggestionsShown())
			}
		})
	}
}

// A quick Return can arrive before the first completion. The in-flight
// response must not drop a menu on top of the result categories.
func TestEnterCancelsPendingSuggestions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	request := make(chan *http.Request, 1)
	release := make(chan struct{})
	defer close(release)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/search/suggestions": func(w http.ResponseWriter, r *http.Request) {
			select {
			case request <- r:
			case <-r.Context().Done():
				return
			}
			select {
			case <-r.Context().Done():
			case <-release:
				testkit.Reply(w, http.StatusOK, map[string]any{"suggestions": []string{"late suggestion"}})
			}
		},
	})
	a.Screen = ScreenHome
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	run(func() bool { return a.Store.Loaded })
	mustClick(t, tt, fieldLabel)
	tt.Type("yoas")
	run(func() bool { tt.Frame(); return len(request) > 0 })
	pending := <-request
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if pending.Context().Err() == nil {
		t.Fatal("Return left a pending suggestion response able to cover the results")
	}
}
