package jobview

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestWaitPendingLookupFallbackAndAlreadyDownloaded(t *testing.T) {
	t.Parallel()
	const songURL = "https://music.apple.com/us/song/idol/1680872726"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending":
			fmt.Fprint(w, `{"items":[]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/albums":
			fmt.Fprint(w, `{"items":[],"total":0}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/lookup":
			fmt.Fprint(w, `{"input":"x","type":"song","storefront":"us","id":"1680872726","title":"Idol","resource":{"kind":"album","id":"1680872700","state":"complete","tracks_done":1,"tracks_wanted":1,"wanted_all":false,"song_state":"done"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads":
			fmt.Fprint(w, `{"downloads":[],"status_counts":{},"total":0,"limit":5,"offset":0,"event_cursor":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	out, err := WaitPending(context.Background(), c, PendingTrack{
		URL:       songURL,
		PendingID: 12,
		Since:     time.Now().UTC(),
	}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !out.AlreadyDownloaded || out.Resource == nil || out.Resource.Kind != domain.ResourceAlbum || out.Resource.ID != "1680872700" {
		t.Fatalf("outcome = %+v, want already_downloaded for album 1680872700", out)
	}
}
