package ui

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
)

func TestSearchUXHeldSuggestionsSuppressAndGracefulDegrade(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var linkSugCalls atomic.Int32
	var isrcSugCalls atomic.Int32
	var failMode atomic.Bool

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/search/suggestions": func(w http.ResponseWriter, r *http.Request) {
			term := r.URL.Query().Get("term")
			if strings.Contains(term, "music.apple.com") {
				linkSugCalls.Add(1)
			}
			if strings.HasPrefix(strings.ToLower(term), "isrc:") {
				isrcSugCalls.Add(1)
			}
			if failMode.Load() {
				http.Error(w, "upstream_timeout", http.StatusBadGateway)
				return
			}
			if strings.EqualFold(term, "exactmatch") {
				testkit.Reply(w, http.StatusOK, map[string]any{
					"term":        term,
					"storefront":  "us",
					"suggestions": []string{"ExactMatch"},
				})
				return
			}
			testkit.Reply(w, http.StatusOK, map[string]any{
				"term":        term,
				"storefront":  "us",
				"suggestions": []string{},
			})
		},
		"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
			term := r.URL.Query().Get("term")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"term": "` + term + `",
				"storefront": "us",
				"songs": {
					"items": [{
						"id": "s1",
						"type": "song",
						"name": "Track One",
						"url": "https://music.apple.com/us/song/track-one/s1",
						"artist_name": "Artist One",
						"album_name": "Album One",
						"duration_ms": 200000
					}]
				}
			}`))
		},
	})
	a.Screen = ScreenHome
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	run(func() bool { return a.Store.Loaded })

	// 1. Pasting a URL or standalone ISRC never queries /api/v1/search/suggestions.
	if err := tt.Click(fieldLabel); err != nil {
		t.Fatal(err)
	}
	a.Store.SetOmniText("https://music.apple.com/us/album/sample/123456")
	a.Sync()
	tt.Advance(400 * time.Millisecond)
	a.Store.SetOmniText("isrc:USUM71703861")
	a.Sync()
	run(func() bool { tt.Frame(); return a.Store.Search.Status == store.SearchReady })
	tt.Advance(400 * time.Millisecond)
	if linkSugCalls.Load() != 0 || isrcSugCalls.Load() != 0 {
		t.Fatalf("unexpected suggestions calls: link=%d isrc=%d", linkSugCalls.Load(), isrcSugCalls.Load())
	}

	// 2. Suggestions endpoint failure degrades silently while search still works and Down enters results.
	failMode.Store(true)
	a.Store.SetOmniText("fallback")
	a.Sync()
	run(func() bool {
		tt.Frame()
		return a.Store.Search.Term == "fallback" && a.Store.Search.Status == store.SearchReady
	})
	tt.Advance(300 * time.Millisecond)
	if !tt.HasText("Track One") || tt.HasText("upstream_timeout") {
		t.Fatalf("suggestions 502 disrupted search UI: %q", tt.Texts())
	}

	// 3. Exact-duplicate-only suggestion must not pop a redundant dropdown blocking Down->results.
	failMode.Store(false)
	a.Store.SetOmniText("exactmatch")
	a.Sync()
	run(func() bool {
		tt.Frame()
		return a.Store.Search.Term == "exactmatch" && a.Store.Search.Status == store.SearchReady
	})
	tt.Advance(300 * time.Millisecond)
	if tt.HasText("ExactMatch") {
		t.Fatalf("redundant exact-match suggestion popped up: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyDown)
	tt.Advance(200 * time.Millisecond)
	if !a.resultsGridFocused() || a.searchSel == "" {
		t.Fatalf("Down did not enter results grid when no distinct suggestions exist: grid=%v sel=%q", a.resultsGridFocused(), a.searchSel)
	}
}
