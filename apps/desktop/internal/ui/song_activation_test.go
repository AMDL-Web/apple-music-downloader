package ui

import (
	"net/http"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestSearchSongOpenButtonActivation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, action := range []string{"click", "tab-enter", "tab-space"} {
		t.Run(action, func(t *testing.T) {
			hit := client.SearchHit{Type: "song", ID: "202", Name: "Catalog Song", ArtistName: "Artist", AlbumName: "Catalog Album", AlbumID: "1680744350", URL: "https://music.apple.com/jp/song/idol/202"}
			posts := make(chan struct{}, 1)
			a, run := demoOver(t, map[string]http.HandlerFunc{
				"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
					testkit.Reply(w, http.StatusOK, client.SearchResult{Term: r.URL.Query().Get("term"), Storefront: "jp", Songs: &client.HitGroup{Items: []client.SearchHit{hit}}})
				},
				"POST /api/v1/downloads": func(w http.ResponseWriter, r *http.Request) {
					posts <- struct{}{}
					testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{})
				},
			})
			s := a.Store
			run(func() bool { return s.Loaded })
			s.SetOmniText("catalog")
			s.SearchNow("catalog")
			run(func() bool { return s.Search.Status == store.SearchReady && s.Search.Result != nil })
			s.FocusGroup("songs")
			a.Sync()
			tt := stillTester(a.View, 1280, 800)
			defer tt.Close()
			settleTester(tt)
			label := a.tileActionLabel(tileLabelOpen, hit.Name)
			for range 50 {
				n, _ := focusedAccess(tt)
				if n.Name == label {
					break
				}
				tt.Key(0, ui.KeyTab)
				tt.Frame()
			}
			n, _ := focusedAccess(tt)
			if n.Name != label {
				t.Fatalf("did not tab to open button: %s", label)
			}
			switch action {
			case "click":
				mustClick(t, tt, label)
			case "tab-enter":
				tt.Key(0, ui.KeyEnter)
			case "tab-space":
				tt.Key(0, ui.KeySpace)
			}
			tt.Frame()
			run(func() bool { return len(s.Search.Starting) == 0 })
			if s.Search.Album.ID != hit.AlbumID || a.asking != nil {
				t.Errorf("open song: album=%q, dialog=%v, want album %s without a dialog", s.Search.Album.ID, a.asking != nil, hit.AlbumID)
			}
			select {
			case <-posts:
				t.Error("activating the open button submitted a download")
			default:
			}
			if action != "tab-enter" {
				return
			}
			tt.Key(0, ui.KeyEscape)
			settleTester(tt)
			if n, ok := focusedAccess(tt); !ok || n.Name != label {
				t.Fatalf("return focus = %v, want %q", n, label)
			}
			mustClick(t, tt, a.tileActionLabel(tileLabelDownload, hit.Name))
			tt.Frame()
			run(func() bool { return len(s.Search.Starting) == 0 })
			select {
			case <-posts:
			default:
				t.Fatal("explicit download button did not submit a download")
			}
			assertZeroDiagnostics(t, tt, "search-song-activation")
		})
	}
}
