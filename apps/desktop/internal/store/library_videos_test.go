package store

import (
	"errors"
	"net/http"
	"strconv"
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

func TestVideoLibraryPaginatesRetriesAndIgnoresAppleAccount(t *testing.T) {
	t.Parallel()
	var retry atomic.Bool
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/library/music-videos" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("state") != "complete" || q.Has("account") {
			t.Errorf("not a local completed-files query: %v", q)
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		if offset == 2 && !retry.Swap(true) {
			http.Error(w, "read failed", http.StatusBadGateway)
			return
		}
		ids := []string{"1", "2", "3"}
		if q.Get("sort") == "artist" && q.Get("q") == "artist" {
			ids = []string{"3"}
		}
		page := client.MusicVideoRecords{Total: len(ids)}
		for _, id := range ids[offset:min(offset+2, len(ids))] {
			page.Items = append(page.Items, client.MusicVideoRecord{MusicVideo: domain.MusicVideo{
				ID: id, DurationMS: 123000, File: &domain.VideoFileSpec{QualityLabel: "720p"},
				Rollup: domain.Rollup{State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1},
			}})
		}
		testkit.Reply(w, http.StatusOK, page)
	}))
	l := &s.Library
	l.AppleAccount, l.AppleKind = "jp", "songs"
	s.SetAppleKind("music-videos")
	s.OpenLibrary()
	v := &l.Videos
	settle(func() bool { return v.Status == SearchReady })
	if len(v.Items) != 2 || !v.HasMore() || l.AppleAccount != "jp" || l.AppleKind != "songs" {
		t.Fatalf("first page: %d/%d, account %q kind %q", len(v.Items), v.Total, l.AppleAccount, l.AppleKind)
	}
	s.MoreVideos()
	settle(func() bool { return v.Status == SearchFailed })
	if len(v.Items) != 2 || v.Err == "" {
		t.Fatalf("failed continuation dropped the page or error: %+v", v)
	}
	s.MoreVideos()
	settle(func() bool { return v.Status == SearchReady })
	if last := v.Find("3"); last == nil || last.DurationMS != 123000 || last.VideoFile == nil || last.VideoFile.QualityLabel != "720p" || len(v.Items) != 3 || v.HasMore() {
		t.Fatalf("retried page: %+v", v)
	}
	s.FilterVideos(" artist ", "artist")
	settle(func() bool { return v.Status == SearchReady })
	if len(v.Items) != 1 || v.Find("3") == nil || v.Find("1") != nil {
		t.Fatalf("filtered page retained stale records: %+v", v)
	}
	s.forgetRecord(domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: "3"})
	if !v.Stale || v.Find("3") != nil {
		t.Fatal("deleted file is still advertised to search")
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
