package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestAlbumPageOpensFromItsHitAndCaches(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	p := &s.Search.Album
	s.OpenAlbum(hit("album", "1"))
	if p.Status != SearchLoading || p.Hit.Name != "album 1" {
		t.Fatalf("while loading: status %v hit %q", p.Status, p.Hit.Name)
	}
	s.applyAlbum(p.gen, "1", client.Album{ID: "1", Title: "One", Tracks: []client.AlbumTrack{{ID: "t1"}}}, nil)
	s.OpenAlbum(hit("album", "2"))
	// The first album's late answer never lands on the second.
	s.applyAlbum(p.gen-1, "1", client.Album{ID: "1", Title: "Late"}, nil)
	if p.Status != SearchLoading || p.ID != "2" {
		t.Fatalf("a late answer landed: status %v id %q", p.Status, p.ID)
	}
	s.applyAlbum(p.gen, "2", client.Album{}, errors.New("upstream_error"))
	if p.Status != SearchFailed {
		t.Errorf("failed album: status %v", p.Status)
	}
	s.OpenAlbum(hit("album", "1"))
	if p.Status != SearchReady || p.Album.Title != "One" {
		t.Errorf("cached album: status %v title %q", p.Status, p.Album.Title)
	}
	// A new term keeps the album the screen shows.
	s.WantSearch("x")
	s.WantSearch("")
	if p.ID != "1" || p.Status != SearchReady {
		t.Errorf("after clearing the search: id %q status %v", p.ID, p.Status)
	}
}

func TestTrackMarksFollowTheAlbumJobAndTheSongs(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	items := []domain.JobItem{
		{AdamID: "t1", Status: domain.ItemCompleted},
		{AdamID: "t2", Status: domain.ItemSkipped},
		{AdamID: "t3", Status: domain.ItemFailed},
		{AdamID: "t4", Status: domain.ItemDownloading},
	}
	track := func(id string) client.AlbumTrack {
		return client.AlbumTrack{ID: id, URL: "https://music.apple.com/cn/song/x/" + id}
	}
	cases := []struct {
		id    string
		album MarkState
		want  MarkState
	}{
		{"t1", MarkDone, MarkDone},
		{"t2", MarkDone, MarkDone},
		{"t3", MarkDone, MarkNone},
		{"t4", MarkActive, MarkActive},
		{"t5", MarkDone, MarkNone},
		// A track a run finished is done whatever became of the run.
		{"t1", MarkNone, MarkDone},
		{"t4", MarkNone, MarkNone},
	}
	for _, c := range cases {
		if got, _ := s.TrackMark(track(c.id), c.album, items); got != c.want {
			t.Errorf("%s with the album %v: mark %v, want %v", c.id, c.album, got, c.want)
		}
	}
	// The album's record says which tracks are done.
	done := track("t6")
	done.State = domain.AudioDone
	if got, _ := s.TrackMark(done, MarkNone, nil); got != MarkDone {
		t.Errorf("done in the record: mark %v", got)
	}
	// A song downloaded alone from the album screen marks its track.
	s.Search.sent[HitKey(TrackHit(track("t5")))] = "song-job"
	s.upsert(domain.Job{ID: "song-job", Status: domain.JobCompleted})
	if got, _ := s.TrackMark(track("t5"), MarkDone, items); got != MarkDone {
		t.Errorf("song job: mark %v", got)
	}
}

// An album's title shows without the kind Apple Music ends it with, which
// shows as its kind instead; another type keeps its title.
func TestAnAlbumJobSaysItsKindApart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ typ, title, name, kind string }{
		{"album", "月に向かって撃て - EP", "月に向かって撃て", "EP"},
		{"album", "Halo - Single", "Halo", "Single"},
		{"album", "Elma", "Elma", "Album"},
		{"song", "Halo - Single", "Halo - Single", "Song"},
		{"playlist", "Chill", "Chill", "Playlist"},
	} {
		j := &Job{Job: domain.Job{Type: c.typ, Title: c.title}}
		if j.Name() != c.name || j.Kind() != c.kind {
			t.Errorf("%s %q: name %q kind %q, want %q %q", c.typ, c.title, j.Name(), j.Kind(), c.name, c.kind)
		}
	}
}

func TestCompletedJobAlbumAndRecordMarkResolveWithoutFeed(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)

	// 1. Completed job opened before Queue loads leaves h.Resource nil so a later
	// Queue load (e.g. partial/paused record) takes effect instead of freezing a
	// stale or fabricated mark, while HitRef still resolves the album ref.
	doneJob := &Job{Job: domain.Job{
		ID: "j-done", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-1",
		Title: "Album One", Input: "https://music.apple.com/us/album/one/alb-1",
		TotalItems: 1, CompletedItems: 1,
	}}
	h, ok := s.JobAlbum(doneJob)
	if !ok {
		t.Fatal("JobAlbum returned false for completed album job")
	}
	if h.Resource != nil {
		t.Fatalf("JobAlbum(completed) froze Resource = %+v, want nil for dynamic lookup", h.Resource)
	}
	if ref, ok := s.HitRef(h); !ok || ref != (domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-1"}) {
		t.Fatalf("HitRef = (%+v, %v), want album alb-1", ref, ok)
	}
	// Once Queue loads the real partial record, HitMark reflects it immediately.
	s.SeedQueue([]Record{{
		Ref:       domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-1"},
		Rollup:    domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
		WantedAll: false,
	}})
	hFull := h
	hFull.TrackCount = 10
	if mark, _ := s.HitMark(hFull); mark != MarkPartial {
		t.Fatalf("HitMark after Queue load of single-track album = %v, want MarkPartial", mark)
	}

	// 2. applyAlbum populates p.Hit.Resource from the catalog response's Resource when unset.
	offlineClient(t, s)
	s.OpenAlbum(client.SearchHit{Type: "album", ID: "alb-cat", Name: "Catalog Album"})
	s.applyAlbum(s.Search.Album.gen, "alb-cat", client.Album{
		ID:       "alb-cat",
		Title:    "Catalog Album",
		Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "alb-cat", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, WantedAll: false},
		Tracks:   []client.AlbumTrack{{ID: "t1"}, {ID: "t2"}, {ID: "t3"}},
	}, nil)
	if s.Search.Album.Hit.Resource == nil || s.Search.Album.Hit.Resource.TracksDone != 1 || s.Search.Album.Hit.Resource.WantedAll {
		t.Fatalf("applyAlbum did not propagate album Resource: %+v", s.Search.Album.Hit.Resource)
	}

	// 3. RecordMark falls back to Queue records, prefers fresher feed marks, and respects forgetRecord.
	alb2 := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-2"}
	s.SeedQueue([]Record{{
		Ref:       alb2,
		Rollup:    domain.Rollup{State: domain.RecordComplete, TracksDone: 8, TracksWanted: 8},
		WantedAll: true,
	}})
	m := s.RecordMark(domain.ResourceAlbum, "alb-2")
	if m == nil || m.State != domain.RecordComplete || m.TracksDone != 8 {
		t.Fatalf("RecordMark from Queue = %+v, want complete 8/8", m)
	}
	s.putMark(domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "alb-2", State: domain.RecordPartial, TracksDone: 4, TracksWanted: 8, WantedAll: true})
	if m := s.RecordMark(domain.ResourceAlbum, "alb-2"); m == nil || m.State != domain.RecordPartial || m.TracksDone != 4 {
		t.Fatalf("RecordMark did not prefer feed mark: %+v", m)
	}
	s.forgetRecord(alb2)
	if m := s.RecordMark(domain.ResourceAlbum, "alb-2"); m != nil {
		t.Fatalf("RecordMark after forgetRecord = %+v, want nil", m)
	}
	if _, ok := s.HitRef(client.SearchHit{Type: "album", ID: "alb-2"}); ok {
		t.Fatal("HitRef returned ok for forgotten album")
	}

	// 4. A song hit with Resource == nil resolves its album record from its submitted run.
	song := client.SearchHit{Type: "song", ID: "song-9", Name: "Song 9", URL: "https://music.apple.com/us/album/x/alb-9?i=song-9"}
	s.Search.sent[HitKey(song)] = "j-song"
	s.upsert(domain.Job{
		ID: "j-song", Type: "song", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-9",
	})
	if mark, _ := s.HitMark(song); mark != MarkDone {
		t.Fatalf("HitMark(song) = %v, want MarkDone", mark)
	}
	if r := s.HitRecord(song); r == nil || r.Kind != domain.ResourceAlbum || r.ID != "alb-9" {
		t.Fatalf("HitRecord(song) = %+v, want album alb-9", r)
	}
	if ref, ok := s.HitRef(song); !ok || ref != (domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-9"}) {
		t.Fatalf("HitRef(song) = (%+v, %v), want album alb-9", ref, ok)
	}
}

func TestAlbumReopenScopesTracksToStorefrontAndKind(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	p := &s.Search.Album
	jp, us := hit("album", "42"), hit("album", "42")
	jp.URL = "https://music.apple.com/jp/album/x/42"
	us.URL = "https://music.apple.com/us/album/x/42"
	s.OpenAlbum(jp)
	s.applyAlbum(p.gen, jp.ID, client.Album{Title: "JP", Tracks: []client.AlbumTrack{{ID: "1"}}}, nil)
	s.OpenAlbum(us)
	if p.Status != SearchLoading || p.Album.Title != "" || p.Storefront != "us" {
		t.Fatalf("reused the JP page in %q: %q", p.Storefront, p.Album.Title)
	}
	usGen := p.gen
	s.OpenAlbum(jp)
	s.applyAlbum(usGen, us.ID, client.Album{Title: "US"}, nil)
	if p.Status != SearchReady || p.Album.Title != "JP" {
		t.Fatalf("lost JP cache on return: %q", p.Album.Title)
	}
	jp.Type = "playlist"
	s.OpenAlbum(jp)
	if p.Status != SearchLoading || p.Album.Title != "" {
		t.Fatalf("reused album for playlist: %q", p.Album.Title)
	}
}

func TestAlbumReopenRevalidatesOnceAndBoundsOldTracks(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/albums/42", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":"42","title":"v%d","tracks":[{"id":"7"}]}`, n.Add(1))
	})
	s, settle := live(t, mux)
	now := time.Unix(1_800_000_000, 0)
	s.SetClock(func() time.Time { return now })
	h := hit("album", "42")
	p := &s.Search.Album
	s.OpenAlbum(h)
	settle(func() bool { return p.Status == SearchReady })
	s.CloseAlbum()
	now = now.Add(2 * time.Minute)
	for range 8 {
		s.OpenAlbum(h)
		if p.Status != SearchReady || p.Album.Title != "v1" {
			t.Fatalf("lost tracks during revalidation: %v %q", p.Status, p.Album.Title)
		}
	}
	settle(func() bool { return p.Album.Title == "v2" })
	now = now.Add(4 * time.Minute)
	s.OpenAlbum(h)
	if p.Status != SearchLoading || len(p.Album.Tracks) > 0 {
		t.Fatalf("showed expired tracks: %q", p.Album.Title)
	}
	settle(func() bool { return p.Status == SearchReady })
	if p.Album.Title != "v3" || n.Load() != 3 {
		t.Fatalf("title=%q calls=%d", p.Album.Title, n.Load())
	}
}

func TestAlbumRefreshDoesNotReviveInvalidatedOrFailedReads(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	p := &s.Search.Album
	now := time.Unix(1_800_000_000, 0)
	s.SetClock(func() time.Time { return now })
	h := hit("album", "42")
	s.OpenAlbum(h)
	s.applyAlbum(p.gen, h.ID, client.Album{Title: "Shown", Tracks: []client.AlbumTrack{{ID: "1"}}}, nil)
	now = now.Add(2 * time.Minute)
	s.OpenAlbum(h)
	late := p.gen
	s.albumMoved(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: h.ID})
	s.applyAlbum(late, h.ID, client.Album{Title: "Old"}, nil)
	s.applyAlbum(p.gen, h.ID, client.Album{}, errors.New("offline"))
	if p.Status != SearchReady || p.Album.Title != "Shown" {
		t.Fatalf("lost visible tracks: %v %q", p.Status, p.Album.Title)
	}
	s.CloseAlbum()
	s.OpenAlbum(h)
	if p.Status != SearchLoading {
		t.Fatal("a late refresh revived an invalidated cache entry")
	}
}

func TestLibraryPlaylistPreservesTrackArt(t *testing.T) {
	t.Parallel()
	a := libraryAlbum(client.SearchHit{ID: "library", ArtworkURL: "mix"}, client.AppleLibraryTracks{Items: []domain.AppleLibraryTrack{
		{SongID: "i.one", CatalogID: "32", AlbumName: "Record", ArtworkURL: "jacket"},
		{SongID: "i.two"},
	}})
	if a.ArtworkURL != "mix" || a.Tracks[0].ID != "32" || a.Tracks[0].AlbumName != "Record" ||
		a.Tracks[0].ArtworkURL != "jacket" || a.Tracks[1].ArtworkURL != "" {
		t.Fatalf("playlist flattened track artwork: %+v", a)
	}
}

func TestOpenAlbumFromInfersStorefrontFromAccount(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.Server.Accounts = []client.Account{
		{ID: "cn-default", Region: "cn", Default: true, Enabled: true},
		{ID: "jp-library", Region: "jp", Enabled: true},
	}
	s.OpenAlbumFrom(client.SearchHit{Type: "playlist", ID: "p.fav", Name: "Favourites"}, PageSource{Playlist: "p.fav", Account: "jp-library"})
	if s.Search.Album.Storefront != "jp" {
		t.Fatalf("playlist Storefront = %q, want jp", s.Search.Album.Storefront)
	}
	s.OpenAlbumFrom(client.SearchHit{Type: "album", ID: "1802004324", Name: "JP Album"}, PageSource{Account: "jp-library"})
	if s.Search.Album.Storefront != "jp" {
		t.Fatalf("url-less album Storefront = %q, want jp", s.Search.Album.Storefront)
	}
}

func TestLibraryPlaylistCacheSeparatesAccountVersionAndCatalog(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	p := &s.Search.Album
	h := client.SearchHit{
		Type: "playlist",
		ID:   "pl.u-cat-100",
		Name: "My Mix",
		URL:  "https://music.apple.com/jp/playlist/my-mix/pl.u-cat-100",
	}

	// Open jp2 library copy v1 and populate cache.
	v1 := PageSource{Playlist: "p.lib-100", Account: "jp2", Version: "v1"}
	s.OpenAlbumFrom(h, v1)
	s.applyAlbum(p.gen, h.ID, client.Album{ID: h.ID, Title: "v1", Tracks: []client.AlbumTrack{{ID: "t-v1", Name: "V1 Track"}}}, nil)

	// Opening v2 of the same library playlist must NOT reuse v1's cached tracks.
	v2 := PageSource{Playlist: "p.lib-100", Account: "jp2", Version: "v2"}
	s.OpenAlbumFrom(h, v2)
	if p.Status != SearchLoading || len(p.Album.Tracks) != 0 {
		t.Fatalf("v2 reused v1 cached library tracks: status=%v tracks=%+v", p.Status, p.Album.Tracks)
	}
	s.applyAlbum(p.gen, h.ID, client.Album{ID: h.ID, Title: "v2", Tracks: []client.AlbumTrack{{ID: "t-v2", Name: "V2 Track"}}}, nil)

	// Opening jp1's copy with same playlist ID/version must NOT reuse jp2's cached tracks.
	jp1 := PageSource{Playlist: "p.lib-100", Account: "jp1", Version: "v2"}
	s.OpenAlbumFrom(h, jp1)
	if p.Status != SearchLoading || len(p.Album.Tracks) != 0 {
		t.Fatalf("jp1 reused jp2 cached library tracks: status=%v tracks=%+v", p.Status, p.Album.Tracks)
	}

	// Returning to jp2 v1 still restores jp2 v1 tracks from cache.
	s.OpenAlbumFrom(h, v1)
	if p.Status != SearchReady || p.From != v1 || len(p.Album.Tracks) != 1 || p.Album.Tracks[0].ID != "t-v1" {
		t.Fatalf("reopening jp2 v1 lost cached state: status=%v from=%+v tracks=%+v", p.Status, p.From, p.Album.Tracks)
	}

	// Opening catalog version (empty PageSource) must NOT reuse library copy.
	s.OpenAlbumFrom(h, PageSource{})
	if p.Status != SearchLoading || p.From != (PageSource{}) || len(p.Album.Tracks) != 0 {
		t.Fatalf("catalog playlist reused library cache: status=%v from=%+v tracks=%+v", p.Status, p.From, p.Album.Tracks)
	}
}

func TestRepairRecordALACRefreshesAlbumRunAndOpenDetailInPlace(t *testing.T) {
	t.Parallel()
	var repaired atomic.Bool
	job1 := domain.Job{
		ID: "job-1", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-1",
		Title: "Album One", TotalItems: 1, CompletedItems: 1,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/library/albums/alb-1/repair-alac", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		repaired.Store(true)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"repaired": 1, "skipped": 0, "failed": 0,
			"items": []map[string]any{{"song_id": "song-1", "status": "matched", "repaired_frames": 2}},
		})
	})
	mux.HandleFunc("/api/v1/library/albums/alb-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		dmg := map[string]any{"damaged_escape_frames": 2, "frame_indices": []int{10, 20}}
		if repaired.Load() {
			dmg["remote_repaired"] = true
			dmg["repaired_at"] = "2026-12-26T00:00:00Z"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "alb-1", "name": "Album One", "artist_name": "Artist", "storefront": "jp",
			"tracks": []map[string]any{{
				"song_id": "song-1", "name": "Track One", "audio_state": "done",
				"files": []map[string]any{{
					"slot": "main", "audio_state": "done", "file_size": 12345,
					"sample_rate": 44100, "alac_damage": dmg,
				}},
			}},
		})
	})
	mux.HandleFunc("/api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.DownloadList{Downloads: []domain.Job{job1}, EventCursor: 1})
	})
	mux.HandleFunc("/api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("/api/v1/downloads/job-1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if repaired.Load() {
			ev := domain.Event{
				ID:     2,
				JobID:  "job-1",
				ItemID: "it-1",
				Type:   domain.EventALACRepaired,
				Payload: json.RawMessage(
					`{"index":1,"title":"Track One","sample_rate":44100,"remote_repaired":true,"damaged_escape_frames":2,"frame_indices":[10,20],"samples_per_frame":4096,"duration_ms":2100}`,
				),
			}
			raw, _ := json.Marshal(ev)
			_, _ = w.Write([]byte("id: 2\nevent: alac_repaired\ndata: " + string(raw) + "\n\n"))
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})
	mux.HandleFunc("/api/v1/downloads/job-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		dmg := &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{10, 20}}
		if repaired.Load() {
			dmg.RemoteRepaired = true
			dmg.RepairedAt = "2026-12-26T00:00:00Z"
		}
		_ = json.NewEncoder(w).Encode(client.DownloadDetail{
			Job: job1,
			Items: []domain.JobItem{{
				ID: "it-1", JobID: "job-1", Index: 1, AdamID: "song-1",
				Status: domain.ItemCompleted, SampleRate: 44100, ALACDamage: dmg,
			}},
		})
	})

	s, settle := live(t, mux)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job1}})
	s.applyDetail("job-1", client.DownloadDetail{
		Job: job1,
		Items: []domain.JobItem{{
			ID: "it-1", JobID: "job-1", Index: 1, AdamID: "song-1",
			Status: domain.ItemCompleted, SampleRate: 44100,
			ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{10, 20}},
		}},
	})
	s.DetailID = "job-1"
	s.Search.Album = AlbumPage{
		ID: "alb-1", Hit: hit("album", "alb-1"), Status: SearchReady,
		Run: PageRun{
			Key: "album:alb-1:job-1:completed", OK: true,
			ALACDamage: map[string]client.RecordFileDamage{
				"song-1": {SampleRate: 44100, Damage: &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{10, 20}}},
			},
		},
	}

	var doneCalled atomic.Bool
	s.RepairRecordALAC(domain.ResourceAlbum, "alb-1", "", func(res client.RecordALACRepairResult, err error) {
		if err != nil || res.Repaired != 1 {
			t.Errorf("RepairRecordALAC callback = (%+v, %v), want Repaired=1", res, err)
		}
		doneCalled.Store(true)
	})
	if j := s.Detail(); j == nil || len(j.Activity) == 0 || j.Activity[0].Kind != ActivityInfo || j.Activity[0].id != optimisticALACRepairActivityID {
		t.Fatalf("expected immediate optimistic activity entry on RepairRecordALAC start, got %+v", j)
	}
	settle(func() bool {
		rf, ok := s.Search.Album.Run.ALACDamage["song-1"]
		j := s.Detail()
		hasRepairActivity := false
		hasOptimistic := false
		if j != nil {
			for _, a := range j.Activity {
				if a.id == optimisticALACRepairActivityID {
					hasOptimistic = true
				}
				if a.Kind == ActivityDone && a.id == 2 {
					hasRepairActivity = true
				}
			}
		}
		return doneCalled.Load() && !hasOptimistic &&
			s.Search.Album.Run.OK && ok && rf.Damage.IsRemoteRepaired() && !rf.Damage.HasDamage() &&
			j != nil && len(j.Items) == 1 && j.Items[0].ALACDamage.IsRemoteRepaired() && !j.Items[0].ALACDamage.HasDamage() &&
			hasRepairActivity
	})
}
