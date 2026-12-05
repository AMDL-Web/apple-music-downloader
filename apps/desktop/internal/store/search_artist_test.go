package store

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// artistDownloadBackend records the body of POST /downloads, the artist's
// add, and answers it pending, as the API does for an artist the resolver
// has yet to read.
type artistDownloadBackend struct {
	mu   sync.Mutex
	body map[string]any
}

func (f *artistDownloadBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method+" "+r.URL.Path != "POST /api/v1/downloads" {
		http.NotFound(w, r)
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.body = body
	f.mu.Unlock()
	testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: 1, Results: []domain.SubmitResult{{
		URL: "https://music.apple.com/us/artist/x/9", Status: domain.SubmitPending,
	}}})
}

// An artist's Download all sends the include it was chosen with, so the
// backend queues that part of the discography.
func TestAnArtistDownloadSendsItsInclude(t *testing.T) {
	t.Parallel()
	f := &artistDownloadBackend{}
	s, settle := live(t, f)
	h := client.SearchHit{Type: "artist", ID: "9", Name: "An Artist", URL: "https://music.apple.com/us/artist/x/9"}
	s.SubmitHitWith(h, nil, domain.ArtistIncludeSingles)
	settle(func() bool { _, on := s.Search.Starting[HitKey(h)]; return !on })
	f.mu.Lock()
	body := f.body
	f.mu.Unlock()
	if body == nil || body["include"] != domain.ArtistIncludeSingles {
		t.Fatalf("submitted %v, want include %q", body, domain.ArtistIncludeSingles)
	}
	if body["urls"] == nil {
		t.Fatalf("submitted %v, want the artist's link", body)
	}
}
