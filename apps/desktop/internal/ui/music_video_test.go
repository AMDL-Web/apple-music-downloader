package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestMusicVideosPlayableAcrossAlbumJobAndSearch(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, albums := searchApp(t)
	p := NewPlayback()
	p.Available.Set(true)
	a.Player = p

	// 1. Embedded music-video track inside an album is playable as a video track in mixed queues.
	a.OpenAlbum(albums[0])
	page := &a.Store.Search.Album
	page.Status = store.SearchReady
	page.Album = client.Album{
		ID: albums[0].ID, Title: albums[0].Name, TrackCount: 2, DiscCount: 1,
		Tracks: []client.AlbumTrack{
			{ID: "159000111", Kind: "music-video", TrackNumber: 1, DiscNumber: 1, Name: "Bonus Video"},
			{ID: "159000112", TrackNumber: 2, DiscNumber: 1, Name: "Audio Track"},
		},
	}
	idx, item := a.firstPlayable()
	if idx != 0 || item != "" {
		t.Fatalf("firstPlayable(album with leading MV) = (%d, %q), want (0, \"\")", idx, item)
	}
	q, start := a.albumQueue(1)
	if len(q) != 2 || !q[0].IsVideo || q[0].ID != "159000111" || q[1].IsVideo || q[1].ID != "159000112" || start != 1 {
		t.Fatalf("albumQueue(1) = (%+v, %d), want mixed [MV, Audio] with start 1", q, start)
	}

	// 2. Standalone music-video job exposes a playable video item.
	a.Store.CloseAlbum()
	mvJob := domain.Job{
		ID:           "job_mv1",
		Type:         "music-video",
		Status:       domain.JobCompleted,
		Title:        "Hero",
		ResourceKind: domain.ResourceMusicVideo,
		ResourceID:   "159000111",
	}
	a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{mvJob}})
	a.Store.Job("job_mv1").Items = []domain.JobItem{{
		ID:     "item_1",
		Index:  1,
		AdamID: "159000111",
		Kind:   "music-video",
		Title:  "Hero",
		Status: domain.ItemCompleted,
	}}
	a.Store.OpenDetail("job_mv1")
	if idx, item := a.firstPlayable(); idx != -1 || item != "item_1" {
		t.Fatalf("firstPlayable(music-video job) = (%d, %q), want (-1, \"item_1\")", idx, item)
	}
	if jq, jstart := a.jobQueue("item_1"); len(jq) != 1 || !jq[0].IsVideo || jq[0].ID != "159000111" || jstart != 0 {
		t.Fatalf("jobQueue(music-video) = (%+v, %d), want single MV at start 0", jq, jstart)
	}

	// 3. Music-video search card mounts a video Play button and preserves completion state.
	a.Store.CloseDetail()
	a.Store.SetOmniText("hero")
	a.Store.WantSearch("hero")
	a.Store.Search.Term = "hero"
	a.Store.Search.Status = store.SearchReady
	a.Store.Search.Result = &client.SearchResult{
		Term:       "hero",
		Storefront: "jp",
		MusicVideos: &client.HitGroup{Items: []client.SearchHit{{
			ID:         "159000111",
			Type:       "music-video",
			Name:       "Hero",
			ArtistName: "YOASOBI",
			URL:        "https://music.apple.com/jp/music-video/hero/159000111",
			Resource: &domain.ResourceMark{
				Kind:         domain.ResourceMusicVideo,
				ID:           "159000111",
				State:        domain.RecordComplete,
				TracksWanted: 1,
				TracksDone:   1,
			},
		}}},
	}
	a.Go(ScreenHome)
	a.Sync()
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	if _, ok := tt.Find(locales.PlayerPlay()); !ok {
		t.Fatalf("music-video search card did not mount Play button")
	}
	if mark, _ := a.Store.HitMark(a.Store.Search.Result.MusicVideos.Items[0]); mark != store.MarkDone {
		t.Fatalf("HitMark(completed MV) = %v, want MarkDone", mark)
	}
}

func TestHistoricalMusicVideoRecordOpensDetailsViaFallbackFetch(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	const (
		mvID  = "159000999"
		jobID = "job_mv_aged_out"
	)
	var queried bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/downloads" &&
			r.URL.Query().Get("resource_kind") == string(domain.ResourceMusicVideo) &&
			r.URL.Query().Get("resource_id") == mvID {
			queried = true
			_ = json.NewEncoder(w).Encode(client.DownloadList{
				Downloads: []domain.Job{{
					ID:           jobID,
					Type:         "music-video",
					Status:       domain.JobCompleted,
					Title:        "Aged Out MV",
					ArtistName:   "YOASOBI",
					ResourceKind: domain.ResourceMusicVideo,
					ResourceID:   mvID,
				}},
			})
			return
		}
		if r.URL.Path == "/api/v1/downloads/"+jobID {
			_ = json.NewEncoder(w).Encode(client.DownloadDetail{
				Job: domain.Job{
					ID:           jobID,
					Type:         "music-video",
					Status:       domain.JobCompleted,
					Title:        "Aged Out MV",
					ArtistName:   "YOASOBI",
					ResourceKind: domain.ResourceMusicVideo,
					ResourceID:   mvID,
				},
			})
			return
		}
		if r.URL.Path == "/api/v1/downloads/"+jobID+"/events" {
			<-r.Context().Done()
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	posted := make(chan func(), 32)
	a, _ := newTestApp(remoteSettings())
	a.Store = store.New(func(fn func()) { posted <- fn }, nil)
	cli, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	a.Store.Connect(cli)
	defer a.Store.Connect(nil)
	a.Screen = ScreenQueue

	rec := store.Record{
		Ref:    domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: mvID},
		Name:   "Aged Out MV",
		By:     "YOASOBI",
		Rollup: domain.Rollup{State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1},
	}
	if a.Store.LastRun(rec.Ref) != nil {
		t.Fatalf("expected no cached run before showDetails")
	}

	a.showDetails(&rec, nil, "")

	deadline := time.After(3 * time.Second)
	for a.Store.DetailID != jobID {
		select {
		case fn := <-posted:
			fn()
		case <-deadline:
			t.Fatalf("timed out waiting for historical MV detail open (queried=%v, screen=%v, detail=%q)", queried, a.Screen, a.Store.DetailID)
		}
	}
	if !queried {
		t.Fatalf("expected fallback query to /api/v1/downloads for aged-out MV record")
	}
	if a.Screen != ScreenAlbum {
		t.Fatalf("screen = %v, want ScreenAlbum", a.Screen)
	}
}
