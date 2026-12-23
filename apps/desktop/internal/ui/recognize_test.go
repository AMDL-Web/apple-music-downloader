package ui

import (
	"net/http"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestRecognizeScreenFlowAndMatchResult(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/recognize/file": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.RecognizeResult{
				Matched:    true,
				Storefront: "jp",
				Match: client.RecognizeMatch{
					Matched:      true,
					ShazamKey:    "660972515",
					Title:        "Idol",
					Artist:       "YOASOBI",
					Album:        "THE BOOK 3",
					ISRC:         "JPP302300157",
					AppleMusicID: "1707581765",
					OffsetSec:    61.9,
				},
				Song: &client.SearchHit{
					ID:          "1707581765",
					Type:        "song",
					Name:        "アイドル",
					ArtistName:  "YOASOBI",
					AlbumName:   "THE BOOK 3",
					AlbumID:     "1707581658",
					DurationMS:  213000,
					AudioTraits: []string{"lossless", "hi-res-lossless"},
					URL:         "https://music.apple.com/jp/album/the-book-3/1707581658?i=1707581765",
				},
			})
		},
	})
	a.PickRecognizeFile = func(done func(name string, data []byte, err string)) {
		done("clip.m4a", []byte("fake-clip-bytes"), "")
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && tt.HasText(locales.NavRecognize())
	})

	if err := tt.Click(locales.NavRecognize()); err != nil {
		t.Fatalf("click sidebar Recognize: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenRecognize {
		t.Fatalf("screen = %v, want ScreenRecognize", a.Screen)
	}
	if !tt.HasText(locales.RecognizeDropTitle()) {
		t.Fatalf("expected drop title on empty Recognize screen; texts=%v", tt.Texts())
	}

	if err := tt.Click(locales.RecognizePickFile()); err != nil {
		t.Fatalf("click pick file: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Recognize.Result != nil && tt.HasText("アイドル")
	})

	if !tt.HasText(locales.RecognizeOpenAlbum()) || !tt.HasText(locales.RecognizeHistory()) {
		t.Fatalf("expected matched actions and history; texts=%v", tt.Texts())
	}
	assertNoTesterDiagnostics(t, tt)
}
