package store

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestAcceptJobOutOfOrderQueuedAfterCompletedPreservesCounts(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Second)

	// SSE delivers the completed state first.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job: &domain.Job{
			ID: "j-ooo", Type: "album", Status: domain.JobCompleted,
			Title: "Fast Finish", CreatedAt: t0, UpdatedAt: t1, FinishedAt: &t1,
		},
		StatusCounts: domain.JobStatusCounts{Total: 1, Completed: 1},
	})
	if got := s.Job("j-ooo"); got == nil || got.Status != domain.JobCompleted {
		t.Fatalf("job after SSE = %+v, want completed", got)
	}
	if s.Count(TabActive) != 0 || s.Counts.Completed != 1 {
		t.Fatalf("counts after SSE = %+v, want active=0 completed=1", s.Counts)
	}

	// Delayed HTTP submit response returns an older queued snapshot.
	s.acceptJob(domain.Job{
		ID: "j-ooo", Type: "album", Status: domain.JobQueued,
		Title: "Fast Finish", CreatedAt: t0, UpdatedAt: t0,
	})
	if got := s.Job("j-ooo"); got == nil || got.Status != domain.JobCompleted {
		t.Fatalf("job after delayed queued response = %+v, want completed", got)
	}
	if s.Count(TabActive) != 0 || s.Counts.Completed != 1 || s.Counts.Queued != 0 {
		t.Fatalf("counts corrupted by stale queued response: %+v", s.Counts)
	}

	// Delayed queued response must also not regress a running job.
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job: &domain.Job{
			ID: "j-run", Type: "album", Status: domain.JobRunning,
			Title: "Running", CreatedAt: t0, StartedAt: &t1, UpdatedAt: t1,
		},
		StatusCounts: domain.JobStatusCounts{Total: 2, Running: 1, Completed: 1},
	})
	s.acceptJob(domain.Job{
		ID: "j-run", Type: "album", Status: domain.JobQueued,
		Title: "Running", CreatedAt: t0, UpdatedAt: t0,
	})
	if got := s.Job("j-run"); got == nil || got.Status != domain.JobRunning {
		t.Fatalf("running job regressed to %+v", got)
	}
	if s.Counts.Running != 1 || s.Counts.Queued != 0 {
		t.Fatalf("counts corrupted for running job: %+v", s.Counts)
	}
}

func TestRecoverySnapshotReconcilesQueueRecordsAndBlocksStaleInFlightRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	var phase atomic.Int32 // 0=initial, 1=stale pre-recovery read held, 2=post-recovery authoritative
	staleEntered := make(chan struct{}, 1)
	releaseStale := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseStale:
		default:
			close(releaseStale)
		}
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		if phase.Load() < 2 {
			testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
			return
		}
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{
			Albums: client.RecordCounts{Total: 1, States: map[domain.RecordState]int{domain.RecordComplete: 1}},
		})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		p := phase.Load()
		if p == 1 && r.URL.Query().Get("state") == FilterComplete {
			select {
			case staleEntered <- struct{}{}:
			default:
			}
			<-releaseStale
			// Return stale empty done list from before recovery.
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
			return
		}
		if p < 2 {
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
			return
		}
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{
			Total: 1,
			Items: []client.AlbumRecord{{
				ID: "alb-rec", Name: "Recovered Album", ArtistName: "Artist",
				WantedAll: true, ReleaseTrackCount: 10, ActivityAt: now,
				Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10},
			}},
		})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	// Seed a stale active mark from before the SSE drop.
	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-rec"}
	s.Records.marks[ref] = domain.ResourceMark{
		Kind: domain.ResourceAlbum, ID: "alb-rec",
		State: domain.RecordPartial, ActiveJobID: "j-done", TracksDone: 2, TracksWanted: 10, WantedAll: true,
	}

	// Start a slow pre-recovery TabDone read that will return stale empty rows.
	phase.Store(1)
	s.Queue.readTab(s, TabDone)
	select {
	case <-staleEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("stale TabDone read did not start")
	}

	// Now recovery snapshot arrives with j-done completed while backend moves to phase 2.
	phase.Store(2)
	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{{
			ID: "j-done", Type: "album", Status: domain.JobCompleted,
			ResourceKind: domain.ResourceAlbum, ResourceID: "alb-rec",
			Title: "Recovered Album", TotalItems: 10, CompletedItems: 10, UpdatedAt: now,
		}},
		StatusCounts: domain.JobStatusCounts{Total: 1, Completed: 1},
	})

	// Unblock stale read; its stale empty response must be rejected and followed
	// by the authoritative post-recovery read.
	close(releaseStale)
	settle(func() bool {
		m := s.RecordMark(domain.ResourceAlbum, "alb-rec")
		rows, _ := s.QueueRows(TabDone)
		return s.QueueCount(TabDone) == 1 && len(rows) == 1 && m != nil && m.State == domain.RecordComplete && m.ActiveJobID == "" && m.TracksDone == 10
	})
	rows, _ := s.QueueRows(TabDone)
	if len(rows) != 1 || rows[0].Record == nil || rows[0].Record.Ref.ID != "alb-rec" {
		t.Fatalf("TabDone rows after recovery = %+v, want alb-rec", rows)
	}
}

func TestMarkOfZeroDoneAndUnpaginatedPartialAlbumNeverSolidDone(t *testing.T) {
	t.Parallel()
	// 1. TracksDone == 0 must NEVER return MarkDone, even with WantedAll == true.
	for _, m := range []domain.ResourceMark{
		{Kind: domain.ResourceAlbum, ID: "a0", State: domain.RecordComplete, TracksDone: 0, TracksWanted: 0, WantedAll: true},
		{Kind: domain.ResourceAlbum, ID: "a1", State: domain.RecordComplete, TracksDone: 0, TracksWanted: 10, WantedAll: true},
		{Kind: domain.ResourceAlbum, ID: "a2", State: domain.RecordComplete, TracksDone: 0, TracksWanted: 1, WantedAll: false},
	} {
		if got, _ := MarkOf(&m, false, 10); got == MarkDone {
			t.Fatalf("MarkOf(%+v) = MarkDone, want non-Done for zero completed tracks", m)
		}
	}

	// 2. Partial album (WantedAll: false, 1 track done) with unknown full track count
	// (e.g. unpaginated album in Apple Library) stays conservative MarkPartial and
	// upgrades once authoritative release track count arrives.
	s, _ := newTestStore(t)
	h := client.SearchHit{
		Type: "album", ID: "alb-part", Name: "Partial Album", TrackCount: 0,
		Resource: &domain.ResourceMark{
			Kind: domain.ResourceAlbum, ID: "alb-part",
			State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, WantedAll: false,
		},
	}
	if got, _ := s.HitMark(h); got != MarkPartial {
		t.Fatalf("unpaginated partial album without authoritative count = %v, want MarkPartial", got)
	}
	// Once authoritative release count = 26 arrives, remains MarkPartial.
	s.noteReleaseTrackCount(&Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-part"}, ReleaseTrackCount: 26})
	if got, _ := s.HitMark(h); got != MarkPartial {
		t.Fatalf("partial album with ReleaseTrackCount=26 = %v, want MarkPartial", got)
	}
	// For a true 1-track single, once authoritative ReleaseTrackCount=1 arrives, upgrades to MarkDone.
	hSingle := client.SearchHit{
		Type: "album", ID: "alb-single", Name: "Single", TrackCount: 0,
		Resource: &domain.ResourceMark{
			Kind: domain.ResourceAlbum, ID: "alb-single",
			State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, WantedAll: false,
		},
	}
	if got, _ := s.HitMark(hSingle); got != MarkPartial {
		t.Fatalf("unpaginated single before authoritative count = %v, want MarkPartial", got)
	}
	s.noteReleaseTrackCount(&Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-single"}, ReleaseTrackCount: 1})
	if got, _ := s.HitMark(hSingle); got != MarkDone {
		t.Fatalf("1-track single after authoritative ReleaseTrackCount=1 = %v, want MarkDone", got)
	}
}

func TestArtistRapidShelfSwitchLateResponseDoesNotPolluteNewAccountCache(t *testing.T) {
	t.Parallel()
	inLib := true
	notInLib := false
	reqStarted := make(chan string, 4)
	releaseAccA := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseAccA:
		default:
			close(releaseAccA)
		}
	})

	var activeAccount atomic.Value
	activeAccount.Store("acc-a")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})
	mux.HandleFunc("GET /api/v1/artists/9/albums", func(w http.ResponseWriter, r *http.Request) {
		inc := r.URL.Query().Get("include")
		if inc == "" {
			inc = domain.ArtistIncludeAll
		}
		acc := activeAccount.Load().(string)
		select {
		case reqStarted <- acc + ":" + inc:
		default:
		}
		if acc == "acc-a" && inc == domain.ArtistIncludeAlbums {
			<-releaseAccA
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront: "jp", Include: inc,
				Artist: client.SearchHit{Type: "artist", ID: "9", Name: "Artist", InAppleLibrary: &inLib},
				Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "a-only", Name: "Account A Album", InAppleLibrary: &inLib}}},
			})
			return
		}
		testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
			Storefront: "jp", Include: inc,
			Artist: client.SearchHit{Type: "artist", ID: "9", Name: "Artist", InAppleLibrary: &notInLib},
			Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "b-only", Name: "Account B Album", InAppleLibrary: &notInLib}}},
		})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })
	s.Server.Accounts = []client.Account{{ID: "acc-a", Name: "A", Region: "jp", Enabled: true, Default: true, AppleLibrary: true}}
	keyA := s.artistCacheKey("9", domain.ArtistIncludeAlbums, "jp")

	// Open artist on Account A, wait for its initial all-shelf load, then switch shelf to albums (blocked in flight).
	s.OpenArtistHit(client.SearchHit{Type: "artist", ID: "9", Name: "Artist"})
	settle(func() bool { return s.Search.Artist.Status == SearchReady })
	for len(reqStarted) > 0 {
		<-reqStarted
	}
	s.SelectArtistInclude(domain.ArtistIncludeAlbums)
	select {
	case got := <-reqStarted:
		if got != "acc-a:albums" {
			t.Fatalf("unexpected shelf req %q, want acc-a:albums", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for acc-a:albums request")
	}
	// Quickly switch back to all so the acc-a:albums request stays in flight (not cancelled).
	s.SelectArtistInclude(domain.ArtistIncludeAll)
	// Now switch active account to Account B in the SAME region (jp).
	activeAccount.Store("acc-b")
	s.Server.Accounts = []client.Account{{ID: "acc-b", Name: "B", Region: "jp", Enabled: true, Default: true, AppleLibrary: true}}
	s.accountListChanged()

	// Release Account A's late albums response.
	close(releaseAccA)
	settle(func() bool {
		_, ok := s.Search.Artist.cache.get(keyA)
		return ok
	})

	// Account B's albums cache MUST NOT be polluted by Account A's late response.
	keyB := s.artistCacheKey("9", domain.ArtistIncludeAlbums, "jp")
	if keyB == keyA || !strings.HasPrefix(keyB, "acc-b:") {
		t.Fatalf("unexpected keyB = %q (keyA=%q)", keyB, keyA)
	}
	if ent, ok := s.Search.Artist.cache.get(keyB); ok {
		t.Fatalf("Account B cache was polluted by Account A late response: %+v", ent)
	}
}

func TestRefreshServerNowDomainGenBlocksOutOfOrderABCAndInFlightReset(t *testing.T) {
	t.Parallel()
	var reqNum atomic.Int32
	aStarted := make(chan struct{}, 1)
	bStarted := make(chan struct{}, 1)
	cStarted := make(chan struct{}, 1)
	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	releaseC := make(chan struct{})
	t.Cleanup(func() {
		for _, ch := range []chan struct{}{releaseA, releaseB, releaseC} {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.Health{Status: "ok"})
	})
	mux.HandleFunc("GET /api/v1/system", func(w http.ResponseWriter, r *http.Request) {
		n := reqNum.Add(1)
		switch n {
		case 1:
			aStarted <- struct{}{}
			<-releaseA
			testkit.Reply(w, http.StatusOK, client.SystemInfo{Version: "v-stale-A"})
		case 2:
			bStarted <- struct{}{}
			<-releaseB
			testkit.Reply(w, http.StatusOK, client.SystemInfo{Version: "v-older-B"})
		default:
			cStarted <- struct{}{}
			<-releaseC
			testkit.Reply(w, http.StatusOK, client.SystemInfo{Version: "v-newest-C"})
		}
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	// 1. Start Request A for DomainSystem.
	doneBefore := s.Server.completedFetches
	s.fetchServerDomains(DomainSystem, false)
	<-aStarted

	// 2. Manual RefreshServerNow launches Request B (cancelling A).
	s.RefreshServerNow()
	<-bStarted

	// Release A while B is still in flight: A must NOT clear B's readingDomains
	// and must NOT publish v-stale-A.
	close(releaseA)
	settle(func() bool { return s.Server.completedFetches >= doneBefore+1 })
	if s.Server.readingDomains&DomainSystem == 0 {
		t.Fatalf("stale request A cleared request B's in-flight DomainSystem bit")
	}
	if s.Server.System != nil && s.Server.System.Version == "v-stale-A" {
		t.Fatalf("stale request A overwrote System: %+v", s.Server.System)
	}

	// 3. Second manual refresh launches Request C. C finishes BEFORE B!
	doneBeforeC := s.Server.completedFetches
	s.RefreshServerNow()
	<-cStarted
	close(releaseC)
	settle(func() bool { return s.Server.System != nil && s.Server.System.Version == "v-newest-C" })

	// Now late Request B completes: B must NOT overwrite C's v-newest-C!
	close(releaseB)
	settle(func() bool {
		return s.Server.completedFetches >= doneBeforeC+2 && s.Server.readingDomains&DomainSystem == 0
	})
	if s.Server.System == nil || s.Server.System.Version != "v-newest-C" {
		t.Fatalf("late request B overwrote C: got %+v, want v-newest-C", s.Server.System)
	}
}

func TestFindLinksPreservesCJKAlbumSlugsAndStopsAtSharePunctuation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "raw CJK slug with fullwidth comma commentary",
			in:   "推荐 https://music.apple.com/jp/album/初恋/1384136156?i=1384136681，推荐",
			want: []string{"https://music.apple.com/jp/album/初恋/1384136156?i=1384136681"},
		},
		{
			name: "raw CJK slug inside Japanese brackets",
			in:   "「https://music.apple.com/jp/album/初恋/1384136156」（おすすめ）",
			want: []string{"https://music.apple.com/jp/album/初恋/1384136156"},
		},
		{
			name: "percent-encoded CJK slug with trailing fullwidth punctuation",
			in:   "https://music.apple.com/jp/album/%E5%88%9D%E6%81%8B/1384136156?i=1384136681，太好听了！",
			want: []string{"https://music.apple.com/jp/album/%E5%88%9D%E6%81%8B/1384136156?i=1384136681"},
		},
		{
			name: "raw CJK slug with unpunctuated glued commentary after ID",
			in:   "https://music.apple.com/cn/album/周杰伦的床边故事/1127080054太好听了",
			want: []string{"https://music.apple.com/cn/album/周杰伦的床边故事/1127080054"},
		},
		{
			name: "Japanese katakana slug with prolonged mark and middle dot",
			in:   "https://music.apple.com/jp/album/ラブ・ストーリー/1234567890。聴いて",
			want: []string{"https://music.apple.com/jp/album/ラブ・ストーリー/1234567890"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := FindLinks(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("FindLinks(%q) = %#v, want %#v", tc.in, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("FindLinks(%q)[%d] = %q, want %q", tc.in, i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestResetDelayedQueuedResponseAfterCompletedSSEPreservesDoneMark(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	j := domain.Job{
		ID: "j-reset", Type: "album", Status: domain.JobQueued,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-reset", UpdatedAt: now,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{
			Albums: client.RecordCounts{Total: 1, States: map[domain.RecordState]int{domain.RecordComplete: 1}},
		})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{
			Total: 1,
			Items: []client.AlbumRecord{{
				ID: "alb-reset", Name: "Reset Album", ArtistName: "Artist",
				WantedAll: true, ReleaseTrackCount: 10, ActivityAt: now,
				Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10},
			}},
		})
	})
	mux.HandleFunc("POST /api/v1/library/albums/alb-reset/reset", func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		testkit.Reply(w, http.StatusOK, map[string]any{"job": j})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-reset"}
	s.Reset(ref, nil, nil, "Reset Album")
	<-started

	// Completed SSE arrives BEFORE the delayed queued HTTP reset response.
	done := j
	done.Status = domain.JobCompleted
	done.UpdatedAt = now.Add(time.Second)
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted", Job: &done,
		StatusCounts: domain.JobStatusCounts{Total: 1, Completed: 1},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "resource_updated", ResourceKind: ref.Kind, ResourceID: ref.ID,
		Resource: map[string]any{
			"state": "complete", "tracks_done": 10, "tracks_wanted": 10, "wanted_all": true,
		},
	})

	// Release delayed queued HTTP response: must not reattach ActiveJobID or downgrade to Partial.
	close(release)
	settle(func() bool { return s.Notice.Text != "" && !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy })

	mark := s.RecordMark(ref.Kind, ref.ID)
	if mark == nil || mark.State != domain.RecordComplete || mark.ActiveJobID != "" {
		t.Fatalf("delayed reset corrupted record mark: %+v", mark)
	}
	if got, _ := s.HitMark(client.SearchHit{Type: "album", ID: ref.ID}); got != MarkDone {
		t.Fatalf("HitMark after completed SSE + delayed reset = %v, want MarkDone", got)
	}
}

func TestRecoverySnapshotClearsDeletedCompletedMarkWithoutActiveJob(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	// Completed album with empty ActiveJobID was cached before disconnect,
	// then deleted on the backend while disconnected.
	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-deleted"}
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "resource_updated", ResourceKind: ref.Kind, ResourceID: ref.ID,
		Resource: map[string]any{
			"state": "complete", "tracks_done": 5, "tracks_wanted": 5, "wanted_all": true,
		},
	})
	if got, _ := s.HitMark(client.SearchHit{Type: "album", ID: ref.ID}); got != MarkDone {
		t.Fatalf("seeded mark = %v, want MarkDone", got)
	}

	// Recovery snapshot arrives; authoritative TabAll read returns empty backend.
	s.ApplySnapshot(client.DownloadList{})
	settle(func() bool {
		return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy && !s.Queue.tabs[TabDone].busy && !s.Queue.tabs[TabFailed].busy
	})

	if got, _ := s.HitMark(client.SearchHit{
		Type: "album", ID: ref.ID,
		Resource: &domain.ResourceMark{Kind: ref.Kind, ID: ref.ID, State: domain.RecordComplete, TracksDone: 5, TracksWanted: 5, WantedAll: true},
	}); got != MarkNone {
		t.Fatalf("deleted album still marked %v after recovery snapshot (mark=%+v)", got, s.RecordMark(ref.Kind, ref.ID))
	}
}

func TestDeletedJobBlocksLateResetSubmitAndDetailResurrection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	resetStarted := make(chan struct{})
	releaseReset := make(chan struct{})
	submitStarted := make(chan struct{})
	releaseSubmit := make(chan struct{})
	t.Cleanup(func() {
		for _, ch := range []chan struct{}{releaseReset, releaseSubmit} {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	})

	jReset := domain.Job{
		ID: "j-del-reset", Type: "album", Status: domain.JobQueued,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-del", UpdatedAt: now,
	}
	jSubmit := domain.Job{
		ID: "j-del-submit", Type: "album", Status: domain.JobQueued,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-sub", UpdatedAt: now,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})
	mux.HandleFunc("POST /api/v1/library/albums/alb-del/reset", func(w http.ResponseWriter, r *http.Request) {
		close(resetStarted)
		<-releaseReset
		testkit.Reply(w, http.StatusOK, map[string]any{"job": jReset})
	})
	mux.HandleFunc("POST /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		close(submitStarted)
		<-releaseSubmit
		testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
			Accepted: 1,
			Results: []domain.SubmitResult{{
				URL:      "https://music.apple.com/jp/album/x/alb-sub",
				Status:   domain.SubmitAccepted,
				Job:      &jSubmit,
				Resource: &domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-sub"},
			}},
		})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	refReset := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-del"}
	refSubmit := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-sub"}
	s.Reset(refReset, nil, nil, "Reset Album")
	<-resetStarted
	s.SubmitHit(client.SearchHit{Type: "album", ID: "alb-sub", Name: "Sub Album", URL: "https://music.apple.com/jp/album/x/alb-sub"}, nil)
	<-submitStarted

	// Both jobs complete and are then deleted via SSE BEFORE either HTTP write returns.
	for _, pair := range []struct {
		job domain.Job
		ref domain.ResourceRef
	}{{jReset, refReset}, {jSubmit, refSubmit}} {
		done := pair.job
		done.Status = domain.JobCompleted
		done.UpdatedAt = now.Add(time.Second)
		s.ApplyMessage(domain.DownloadFeedMessage{Type: "download_upserted", Job: &done, StatusCounts: domain.JobStatusCounts{Total: 1, Completed: 1}})
		s.ApplyMessage(domain.DownloadFeedMessage{
			Type: "resource_updated", ResourceKind: pair.ref.Kind, ResourceID: pair.ref.ID,
			Resource: map[string]any{"state": "complete", "tracks_done": 10, "tracks_wanted": 10, "wanted_all": true},
		})
		s.ApplyMessage(domain.DownloadFeedMessage{Type: "download_deleted", JobID: pair.job.ID, StatusCounts: domain.JobStatusCounts{}})
	}

	// Release delayed queued HTTP responses and also apply a late detail snapshot.
	close(releaseReset)
	close(releaseSubmit)
	settle(func() bool { return s.Notice.Text != "" && len(s.Search.Starting) == 0 && !s.Queue.countBusy })
	s.applyDetail(jReset.ID, client.DownloadDetail{Job: jReset, EventCursor: 1})

	if s.Job(jReset.ID) != nil || s.Job(jSubmit.ID) != nil {
		t.Fatalf("deleted jobs resurrected: reset=%+v submit=%+v", s.Job(jReset.ID), s.Job(jSubmit.ID))
	}
	if s.Counts.Total != 0 || s.Counts.Queued != 0 {
		t.Fatalf("deleted jobs corrupted counts: %+v", s.Counts)
	}
	for _, ref := range []domain.ResourceRef{refReset, refSubmit} {
		m := s.RecordMark(ref.Kind, ref.ID)
		if m == nil || m.State != domain.RecordComplete || m.ActiveJobID != "" {
			t.Fatalf("record %v corrupted by delayed deleted job response: %+v", ref, m)
		}
	}
}

func TestRecoverySnapshotPreservesPage2MarkWhenStreamIncomplete(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	items := make([]client.AlbumRecord, 101)
	for i := range items {
		items[i] = client.AlbumRecord{
			ID:   "alb-" + string(rune('a'+i%26)) + "-" + time.Duration(i).String(),
			Name: "Album", WantedAll: true, ReleaseTrackCount: 10,
			ActivityAt: now.Add(-time.Duration(i) * time.Minute),
			Rollup:     domain.Rollup{State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10},
		}
	}
	items[100].ID = "alb-page2"

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{
			Albums: client.RecordCounts{Total: 101, States: map[domain.RecordState]int{domain.RecordComplete: 101}},
		})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		// Return page 1 (100 of 101 items); alb-page2 is on page 2.
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 101, Items: items[:100]})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-page2"}
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "resource_updated", ResourceKind: ref.Kind, ResourceID: ref.ID,
		Resource: map[string]any{"state": "complete", "tracks_done": 10, "tracks_wanted": 10, "wanted_all": true},
	})

	// Recovery reads only page 1 (100/101): page 2 album mark MUST be preserved!
	s.ApplySnapshot(client.DownloadList{})
	settle(func() bool {
		return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy && !s.Queue.tabs[TabDone].busy && !s.Queue.tabs[TabFailed].busy
	})

	if got, _ := s.HitMark(client.SearchHit{Type: "album", ID: "alb-page2"}); got != MarkDone {
		t.Fatalf("page 2 album mark dropped to %v after partial recovery read (100/101)", got)
	}
}

func TestForgetRecordDuringInFlightRecoveryReadPreventsResurrection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	var phase atomic.Int32 // 0=initial, 1=block recovery read returning alb-x, 2=post-delete empty
	recoveryReadStarted := make(chan struct{}, 1)
	releaseRecoveryRead := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-releaseRecoveryRead:
		default:
			close(releaseRecoveryRead)
		}
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		if phase.Load() == 2 {
			testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
			return
		}
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{
			Albums: client.RecordCounts{Total: 1, States: map[domain.RecordState]int{domain.RecordComplete: 1}},
		})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		p := phase.Load()
		if p == 1 && r.URL.Query().Get("state") == "" {
			select {
			case recoveryReadStarted <- struct{}{}:
			default:
			}
			<-releaseRecoveryRead
			// Stale response captured before delete still contains alb-x!
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{
				Total: 1,
				Items: []client.AlbumRecord{{
					ID: "alb-x", Name: "Deleted Mid-Read", WantedAll: true, ReleaseTrackCount: 8, ActivityAt: now,
					Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 8, TracksWanted: 8},
				}},
			})
			return
		}
		if p == 2 {
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
			return
		}
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{
			Total: 1,
			Items: []client.AlbumRecord{{
				ID: "alb-x", Name: "Deleted Mid-Read", WantedAll: true, ReleaseTrackCount: 8, ActivityAt: now,
				Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 8, TracksWanted: 8},
			}},
		})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-x"}
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "resource_updated", ResourceKind: ref.Kind, ResourceID: ref.ID,
		Resource: map[string]any{"state": "complete", "tracks_done": 8, "tracks_wanted": 8, "wanted_all": true},
	})

	// Trigger recovery snapshot with TabAll blocked returning pre-delete alb-x.
	phase.Store(1)
	s.ApplySnapshot(client.DownloadList{})
	<-recoveryReadStarted

	// Before TabAll returns, resource_deleted arrives and backend switches to phase 2 (empty).
	phase.Store(2)
	s.ApplyMessage(domain.DownloadFeedMessage{
		EventID: 11, Type: "resource_deleted", ResourceKind: ref.Kind, ResourceID: ref.ID,
	})

	// Release stale TabAll response; must be discarded and followed by empty re-read.
	close(releaseRecoveryRead)
	settle(func() bool {
		return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy && !s.Queue.tabs[TabDone].busy && !s.Queue.tabs[TabFailed].busy
	})

	if got, _ := s.HitMark(client.SearchHit{Type: "album", ID: "alb-x"}); got != MarkNone {
		t.Fatalf("stale in-flight recovery read resurrected deleted album as %v (mark=%+v)", got, s.RecordMark(ref.Kind, ref.ID))
	}
}

func TestRecoverySnapshotClearsColdStartCachedSearchMarkWhenDeleted(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	var deleted atomic.Bool

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		if deleted.Load() {
			testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
			return
		}
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{
			Albums: client.RecordCounts{Total: 1, States: map[domain.RecordState]int{domain.RecordComplete: 1}},
		})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		if deleted.Load() {
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
			return
		}
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{
			Total: 1,
			Items: []client.AlbumRecord{{
				ID: "alb-cold", Name: "Cold Album", WantedAll: true, ReleaseTrackCount: 6, ActivityAt: now,
				Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6},
			}},
		})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	// Cached search hit carries Resource directly (never touched by SSE s.Records.marks).
	cachedHit := client.SearchHit{
		Type: "album", ID: "alb-cold", Name: "Cold Album", TrackCount: 6,
		Resource: &domain.ResourceMark{
			Kind: domain.ResourceAlbum, ID: "alb-cold",
			State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6, WantedAll: true,
		},
	}
	s.Search.Result = &client.SearchResult{
		Term:   "cold",
		Albums: &client.HitGroup{Items: []client.SearchHit{cachedHit}},
	}
	if got, _ := s.HitMark(cachedHit); got != MarkDone {
		t.Fatalf("initial cold-start cached hit mark = %v, want MarkDone", got)
	}

	// Album is deleted on backend while disconnected; recovery snapshot arrives.
	deleted.Store(true)
	s.ApplySnapshot(client.DownloadList{})
	settle(func() bool {
		return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy && !s.Queue.tabs[TabDone].busy && !s.Queue.tabs[TabFailed].busy
	})

	if got, _ := s.HitMark(cachedHit); got != MarkNone {
		t.Fatalf("cold-start cached search hit still marked %v after offline deletion + recovery", got)
	}
}

func TestRecoveryTruncatedSnapshotReconcilesDeletedOutOfWindowDetail(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	var detailChecks atomic.Int32
	var deleted atomic.Bool

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{
			EventCursor:  10,
			Total:        202,
			StatusCounts: domain.JobStatusCounts{Completed: 202, Total: 202},
			Downloads:    []domain.Job{{ID: "job-1", Type: "album", Status: domain.JobCompleted, UpdatedAt: now}},
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/job-202", func(w http.ResponseWriter, r *http.Request) {
		detailChecks.Add(1)
		if deleted.Load() {
			testkit.Reply(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "job_not_found", "message": "not found"}})
			return
		}
		testkit.Reply(w, http.StatusOK, client.DownloadDetail{
			Job: domain.Job{ID: "job-202", Type: "album", Status: domain.JobCompleted, UpdatedAt: now},
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/job-202/events", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.PlaylistRecords{})
	})
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.MusicVideoRecords{})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	// Open job-202 (out-of-window) and verify it is active detail.
	s.applyDetail("job-202", client.DownloadDetail{
		Job:         domain.Job{ID: "job-202", Type: "album", Status: domain.JobCompleted, UpdatedAt: now},
		EventCursor: 10,
	})
	s.DetailID = "job-202"

	// job-202 is deleted during outage; truncated recovery snapshot at cursor 11 omits it.
	deleted.Store(true)
	s.ApplyRecoverySnapshot(client.DownloadList{
		EventCursor:  11,
		Total:        201,
		StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
		Downloads:    []domain.Job{{ID: "job-1", Type: "album", Status: domain.JobCompleted, UpdatedAt: now}},
	})
	settle(func() bool { return s.DetailID == "" && s.Job("job-202") == nil })
	if detailChecks.Load() == 0 {
		t.Fatal("expected out-of-window detail reconciliation GET /api/v1/downloads/job-202")
	}
}
