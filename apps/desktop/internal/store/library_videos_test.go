package store

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestVideoSearchRetriesOmittedFirstPage(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.WantSearch("clip")
	q := &s.Search
	s.applySearch(q.gen, "clip", client.SearchResult{Albums: group(0, hit("album", "1"))}, nil)
	s.FocusGroup("music-videos")
	s.applyMore(q.gen, "clip", "music-videos", nil, errors.New("offline"))
	s.MoreSearch("music-videos")
	if q.More["music-videos"] != PageLoading {
		t.Fatal("retry failed to start a scoped first page without a cursor")
	}
	s.applyMore(q.gen, "clip", "music-videos", group(0, hit("music-video", "2")), nil)
	if ids(q.ShownHits()) != "2" || ids(q.Result.Albums.Items) != "1" {
		t.Fatalf("retry corrupted groups: %+v", q.Result)
	}
}

func TestAppleLibraryMusicVideosUsesSyncedAccountKind(t *testing.T) {
	t.Parallel()
	var gotPath, gotAccount atomic.Value
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
				Accounts: []client.AppleLibraryAccountStatus{{
					AccountID: "jp", Name: "jp@test", Region: "jp", Enabled: true, Available: true, State: "idle",
				}},
			})
		case "/api/v1/apple-library/music-videos":
			gotPath.Store(r.URL.Path)
			gotAccount.Store(r.URL.Query().Get("account"))
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind:  "music-videos",
				Total: 2,
				Items: []domain.AppleLibraryItem{
					{Kind: "music-videos", ID: "v.1", CatalogID: "1358176127", URL: "https://music.apple.com/jp/music-video/delicate/1358176127", Name: "Delicate", ArtistName: "Taylor Swift", DurationMS: 235000},
					{Kind: "music-videos", ID: "v.2", CatalogID: "1460866705", URL: "https://music.apple.com/jp/music-video/me/1460866705", Name: "ME!", ArtistName: "Taylor Swift", DurationMS: 248000},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	l := &s.Library
	l.AppleAccount, l.AppleKind = "jp", "songs"
	s.SetAppleKind("music-videos")
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && len(l.Apple.Items) == 2 })
	if l.Kind() != "music-videos" || l.AppleKind != "music-videos" || l.Videos.Selected {
		t.Fatalf("expected Apple music-videos kind without local Videos mode: kind=%q appleKind=%q localSelected=%v", l.Kind(), l.AppleKind, l.Videos.Selected)
	}
	if gotPath.Load() != "/api/v1/apple-library/music-videos" || gotAccount.Load() != "jp" {
		t.Fatalf("unexpected query path=%v account=%v", gotPath.Load(), gotAccount.Load())
	}
	s.CloseLibrary()
}

func TestVideoLinkFollowsRecordWithoutLookupMark(t *testing.T) {
	t.Parallel()
	s := New(func(fn func()) { fn() }, nil)
	defer s.Close()
	l := &Link{State: LinkReady, Lookup: client.Lookup{Type: "music-video", ID: "123"}}
	s.Omni.Links = []*Link{l}
	m := domain.ResourceMark{Kind: domain.ResourceMusicVideo, ID: "123", ActiveJobID: "job"}
	s.putMark(m)
	if s.RunningID(l) != "job" || len(s.Startable()) != 0 {
		t.Fatal("active video offered for download")
	}
	m.ActiveJobID, m.State, m.TracksWanted, m.TracksDone = "", domain.RecordComplete, 1, 1
	s.putMark(m)
	if !s.Held(l) || s.RunningID(l) != "" || len(s.Startable()) != 0 {
		t.Fatal("completed video remained active or was offered for download")
	}
}
