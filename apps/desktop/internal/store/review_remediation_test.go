package store

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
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

func TestStaleMoreQueueAfterRecoveryDoesNotPruneOrResurrectMarks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	items := make([]client.AlbumRecord, 101)
	for i := range items {
		items[i] = client.AlbumRecord{
			ID: fmt.Sprintf("alb-%03d", i+1), Name: fmt.Sprintf("Album %d", i+1),
			WantedAll: true, ReleaseTrackCount: 10, ActivityAt: now.Add(-time.Duration(i) * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10},
		}
	}

	var phase atomic.Int32 // 0=initial 101 items, 1=recovery with #101 deleted (100 items)
	page2Entered := make(chan struct{}, 1)
	releasePage2 := make(chan struct{})
	recoveryPage1Entered := make(chan struct{}, 1)
	releaseRecoveryPage1 := make(chan struct{})
	var closePage2, closeRecPage1 sync.Once
	t.Cleanup(func() {
		closePage2.Do(func() { close(releasePage2) })
		closeRecPage1.Do(func() { close(releaseRecoveryPage1) })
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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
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
		n := 101
		if phase.Load() > 0 {
			n = 100
		}
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{
			Albums: client.RecordCounts{Total: n, States: map[domain.RecordState]int{domain.RecordComplete: n}},
		})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if offset >= 100 {
			select {
			case page2Entered <- struct{}{}:
			default:
			}
			<-releasePage2
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 101, Items: items[100:]})
			return
		}
		if phase.Load() > 0 {
			select {
			case recoveryPage1Entered <- struct{}{}:
			default:
			}
			<-releaseRecoveryPage1
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 100, Items: items[:100]})
			return
		}
		testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 101, Items: items[:100]})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })

	// Seed SSE marks for #1 and #101.
	for _, id := range []string{"alb-001", "alb-101"} {
		s.ApplyMessage(domain.DownloadFeedMessage{
			Type: "resource_updated", ResourceKind: domain.ResourceAlbum, ResourceID: id,
			Resource: map[string]any{"state": "complete", "tracks_done": 10, "tracks_wanted": 10, "wanted_all": true},
		})
	}

	// Start page 2 pagination and hold its response (still carrying alb-101).
	s.MoreQueue(TabAll)
	testkit.Await(t, page2Entered)

	// Offline: alb-101 is deleted (total=100) and recovery snapshot triggers readTab.
	phase.Store(1)
	s.ApplyRecoverySnapshot(client.DownloadList{EventCursor: 11})
	testkit.Await(t, recoveryPage1Entered)

	// Release stale MoreQueue page 2 BEFORE the fresh post-recovery readTab completes!
	closePage2.Do(func() { close(releasePage2) })
	// Then release the authoritative post-recovery page 1 read.
	closeRecPage1.Do(func() { close(releaseRecoveryPage1) })
	settle(func() bool {
		return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy && !s.Queue.tabs[TabDone].busy && !s.Queue.tabs[TabFailed].busy
	})

	if got, _ := s.HitMark(client.SearchHit{Type: "album", ID: "alb-001", TrackCount: 10}); got != MarkDone {
		t.Fatalf("alb-001 mark = %v, want MarkDone (corrupted by stale MoreQueue prune)", got)
	}
	if got, _ := s.HitMark(client.SearchHit{Type: "album", ID: "alb-101", TrackCount: 10}); got != MarkNone {
		t.Fatalf("deleted alb-101 mark = %v, want MarkNone (resurrected by stale MoreQueue)", got)
	}
	if got := len(s.Queue.tabs[TabAll].streams[streamAlbums].items); got != 100 {
		t.Fatalf("TabAll album count = %d, want 100", got)
	}
}

func TestStaleRecoveryDetailVerifyDoesNotResurrectJobRemovedByFullSnapshot(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	jobs200 := make([]domain.Job, 200)
	for i := range jobs200 {
		jobs200[i] = domain.Job{
			ID: fmt.Sprintf("job-%03d", i+1), Type: "album", Status: domain.JobCompleted,
			CreatedAt: now.Add(-time.Duration(i) * time.Second), UpdatedAt: now,
		}
	}

	detailEntered := make(chan struct{}, 1)
	releaseDetail := make(chan struct{})
	var closeDetail sync.Once
	t.Cleanup(func() { closeDetail.Do(func() { close(releaseDetail) }) })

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
			Total:        201,
			StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
			Downloads:    jobs200,
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/job-201", func(w http.ResponseWriter, r *http.Request) {
		select {
		case detailEntered <- struct{}{}:
		default:
		}
		<-releaseDetail
		testkit.Reply(w, http.StatusOK, client.DownloadDetail{
			Job:         domain.Job{ID: "job-201", Type: "album", Status: domain.JobCompleted, UpdatedAt: now},
			EventCursor: 11,
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/job-201/events", func(w http.ResponseWriter, r *http.Request) {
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

	s, settle, posts := liveCounted(t, mux)
	settle(func() bool { return s.Loaded })

	// Open out-of-window job-201.
	s.applyDetail("job-201", client.DownloadDetail{
		Job:         domain.Job{ID: "job-201", Type: "album", Status: domain.JobCompleted, UpdatedAt: now},
		EventCursor: 10,
	})
	s.DetailID = "job-201"

	// Cursor 11 truncated recovery snapshot (200/201) triggers verifyOpenDetailAfterRecovery("job-201").
	s.ApplyRecoverySnapshot(client.DownloadList{
		EventCursor:  11,
		Total:        201,
		StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
		Downloads:    jobs200,
	})
	testkit.Await(t, detailEntered)

	// Cursor 12 COMPLETE non-truncated snapshot (200/200) arrives BEFORE detail GET returns,
	// confirming job-201 was deleted.
	s.ApplyRecoverySnapshot(client.DownloadList{
		EventCursor:  12,
		Total:        200,
		StatusCounts: domain.JobStatusCounts{Completed: 200, Total: 200},
		Downloads:    jobs200,
	})
	if s.Job("job-201") != nil || s.DetailID != "" {
		t.Fatalf("full snapshot@12 did not remove job-201: job=%+v detail=%q", s.Job("job-201"), s.DetailID)
	}

	// Release stale detail 200 OK from cursor 11: must NOT resurrect job-201!
	before := posts.Load()
	closeDetail.Do(func() { close(releaseDetail) })
	settle(func() bool {
		return posts.Load() >= before+1 && !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy
	})

	if s.Job("job-201") != nil || len(s.Jobs) != 200 || s.Counts.Total != 200 || s.DetailID != "" {
		t.Fatalf("stale recovery detail verify resurrected job-201: job=%+v len=%d total=%d detail=%q",
			s.Job("job-201"), len(s.Jobs), s.Counts.Total, s.DetailID)
	}
}

func TestCursorResetDbEpochDropsOldDBDelayedResetAndSubmit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	resetEntered := make(chan struct{}, 1)
	submitEntered := make(chan struct{}, 1)
	releaseOldDB := make(chan struct{})
	var closeOldDB sync.Once
	t.Cleanup(func() { closeOldDB.Do(func() { close(releaseOldDB) }) })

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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
	})
	mux.HandleFunc("POST /api/v1/library/albums/alb-old/reset", func(w http.ResponseWriter, r *http.Request) {
		select {
		case resetEntered <- struct{}{}:
		default:
		}
		<-releaseOldDB
		testkit.Reply(w, http.StatusOK, client.RunAnswer{
			Job: &domain.Job{ID: "job-old-reset", Type: "album", Status: domain.JobQueued, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-old", CreatedAt: now, UpdatedAt: now},
		})
	})
	mux.HandleFunc("POST /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		select {
		case submitEntered <- struct{}{}:
		default:
		}
		<-releaseOldDB
		j := domain.Job{ID: "job-old-submit", Type: "album", Status: domain.JobQueued, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-old-2", CreatedAt: now, UpdatedAt: now}
		testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
			Accepted: 1,
			Results: []domain.SubmitResult{{
				URL:      "https://music.apple.com/us/album/old/2",
				Status:   domain.SubmitAccepted,
				Job:      &j,
				Resource: &domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-old-2"},
			}},
		})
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

	s, settle, posts := liveCounted(t, mux)
	settle(func() bool { return s.Loaded })

	// Launch Reset and Submit against old DB (both blocked in HTTP).
	s.Reset(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-old"}, nil, nil, "Old Album")
	s.SubmitDirect([]string{"https://music.apple.com/us/album/old/2"}, nil)
	testkit.Await(t, resetEntered)
	testkit.Await(t, submitEntered)

	// In old DB, both jobs finish and are deleted.
	s.ApplyMessage(domain.DownloadFeedMessage{EventID: 11, Type: "download_deleted", JobID: "job-old-reset"})
	s.ApplyMessage(domain.DownloadFeedMessage{EventID: 12, Type: "download_deleted", JobID: "job-old-submit"})

	// Confirmed DB replacement (CursorReset) delivers empty snapshot at cursor 1, clearing tombstones.
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
	settle(func() bool { return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy })

	// Now release both old-DB HTTP responses: dbEpoch MUST drop them completely!
	before := posts.Load()
	closeOldDB.Do(func() { close(releaseOldDB) })
	settle(func() bool { return posts.Load() >= before+2 })

	if s.Job("job-old-reset") != nil || s.Job("job-old-submit") != nil || len(s.Jobs) != 0 {
		t.Fatalf("old-DB HTTP responses resurrected jobs across CursorReset: jobs=%+v", s.Jobs)
	}
	if s.Counts.Queued != 0 || s.Counts.Total != 0 {
		t.Fatalf("old-DB HTTP responses corrupted counts across CursorReset: %+v", s.Counts)
	}
}

func TestOutOfOrderResourceUpdatedCannotRebindDeletedJob(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-ooo"}

	// Cursor 12: album completes.
	s.ApplyMessage(domain.DownloadFeedMessage{
		EventID:      12,
		Type:         "resource_updated",
		ResourceKind: ref.Kind,
		ResourceID:   ref.ID,
		Resource: map[string]any{
			"state": "complete", "tracks_done": 10, "tracks_wanted": 10, "wanted_all": true,
		},
	})
	// Cursor 13: job is deleted.
	s.ApplyMessage(domain.DownloadFeedMessage{
		EventID: 13,
		Type:    "download_deleted",
		JobID:   "job-del",
	})
	// Delayed cursor 11: stale partial resource_updated still pointing at job-del!
	s.ApplyMessage(domain.DownloadFeedMessage{
		EventID:      11,
		Type:         "resource_updated",
		ResourceKind: ref.Kind,
		ResourceID:   ref.ID,
		Resource: map[string]any{
			"state": "partial", "tracks_done": 3, "tracks_wanted": 10, "wanted_all": true, "active_job_id": "job-del",
		},
	})

	mark := s.RecordMark(ref.Kind, ref.ID)
	if mark == nil || mark.State != domain.RecordComplete || mark.ActiveJobID != "" {
		t.Fatalf("out-of-order resource_updated corrupted mark: %+v", mark)
	}
	if got, activeID := s.HitMark(client.SearchHit{Type: "album", ID: ref.ID, TrackCount: 10}); got != MarkDone || activeID != "" {
		t.Fatalf("HitMark = (%v, %q), want (MarkDone, \"\")", got, activeID)
	}

	// Even an unnumbered putMark referencing a deleted job must strip ActiveJobID defensively.
	s.putMark(domain.ResourceMark{
		Kind: ref.Kind, ID: ref.ID, State: domain.RecordComplete,
		TracksDone: 10, TracksWanted: 10, WantedAll: true, ActiveJobID: "job-del",
	})
	if m := s.RecordMark(ref.Kind, ref.ID); m == nil || m.ActiveJobID != "" {
		t.Fatalf("putMark failed to strip deleted ActiveJobID: %+v", m)
	}
}

func TestMoveJobReadQueueAndLoadVideoRunNeverResurrectDeletedJobs(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	q0, q1 := int64(1), int64(2)
	j1 := domain.Job{ID: "j1", Type: "album", Status: domain.JobQueued, QueueOrder: &q0, CreatedAt: now, UpdatedAt: now}
	j2 := domain.Job{ID: "j2", Type: "album", Status: domain.JobQueued, QueueOrder: &q1, CreatedAt: now.Add(time.Second), UpdatedAt: now}
	jMV := domain.Job{ID: "j-mv", Type: "music-video", Status: domain.JobCompleted, ResourceKind: domain.ResourceMusicVideo, ResourceID: "mv-1", CreatedAt: now, UpdatedAt: now}

	moveEntered := make(chan struct{}, 1)
	readQueueEntered := make(chan struct{}, 1)
	videoEntered := make(chan struct{}, 1)
	releaseAll := make(chan struct{})
	var closeAll sync.Once
	t.Cleanup(func() { closeAll.Do(func() { close(releaseAll) }) })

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
		q := r.URL.Query()
		switch {
		case q.Get("resource_id") == "mv-1":
			select {
			case videoEntered <- struct{}{}:
			default:
			}
			<-releaseAll
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{jMV}, Total: 1})
		case q.Get("status") == "queued" && q.Get("sort") == "queue_order":
			select {
			case readQueueEntered <- struct{}{}:
			default:
			}
			<-releaseAll
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{j1, j2}, Total: 2})
		default:
			testkit.Reply(w, http.StatusOK, client.DownloadList{
				EventCursor:  10,
				Total:        2,
				StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
				Downloads:    []domain.Job{j1, j2},
			})
		}
	})
	mux.HandleFunc("POST /api/v1/downloads/j2/move", func(w http.ResponseWriter, r *http.Request) {
		select {
		case moveEntered <- struct{}{}:
		default:
		}
		<-releaseAll
		testkit.Reply(w, http.StatusOK, j2)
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

	s, settle, posts := liveCounted(t, mux)
	settle(func() bool { return s.Loaded && len(s.Queued()) == 2 })

	mvRec := Record{
		Ref:    domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: "mv-1"},
		Name:   "Test Video",
		Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}
	var gotVideoJob *Job
	var videoDone atomic.Bool

	// Kick off all three blocked requests: MoveJob, readQueue, LoadVideoRun.
	s.MoveJob("j2", 0)
	s.readQueue()
	s.LoadVideoRun(&mvRec, func(j *Job) {
		gotVideoJob = j
		videoDone.Store(true)
	})
	testkit.Await(t, moveEntered)
	testkit.Await(t, readQueueEntered)
	testkit.Await(t, videoEntered)

	// Delete j2 and j-mv while all three responses are in flight.
	s.ApplyMessage(domain.DownloadFeedMessage{
		EventID:      11,
		Type:         "download_deleted",
		JobID:        "j2",
		StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
	})
	s.ApplyMessage(domain.DownloadFeedMessage{
		EventID:      12,
		Type:         "download_deleted",
		JobID:        "j-mv",
		StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
	})

	// Release all three blocked HTTP responses.
	before := posts.Load()
	closeAll.Do(func() { close(releaseAll) })
	settle(func() bool { return videoDone.Load() && s.move == nil && posts.Load() >= before+3 })

	if s.Job("j2") != nil || s.Job("j-mv") != nil {
		t.Fatalf("deleted jobs resurrected: j2=%+v j-mv=%+v", s.Job("j2"), s.Job("j-mv"))
	}
	if len(s.Queued()) != 1 || s.Counts.Queued != 1 {
		t.Fatalf("queued mismatch after blocked MoveJob/readQueue: len(Queued)=%d Counts.Queued=%d", len(s.Queued()), s.Counts.Queued)
	}
	if gotVideoJob == nil || !gotVideoJob.RecordOnly || gotVideoJob.ID == "j-mv" {
		t.Fatalf("LoadVideoRun returned deleted run instead of RecordOnly fallback: %+v", gotVideoJob)
	}
}

func liveCounted(t *testing.T, h http.Handler) (*Store, func(func() bool), *atomic.Int32) {
	t.Helper()
	var posts atomic.Int32
	th := testkit.NewThread(t)
	s := New(func(fn func()) {
		th.Post(func() {
			fn()
			posts.Add(1)
		})
	}, nil)
	s.SetAfter(testkit.Soon)
	s.Connect(testkit.Serve(t, h))
	t.Cleanup(s.Close)
	return s, th.Until, &posts
}

func TestSnapshotOmissionDoesNotTombstoneSubmittedJobFollowedBySSE(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	s, _ := newTestStore(t)

	// Establish baseline snapshot at cursor 9 (Live phase: submittedBeforeSnap == nil).
	s.ApplyRecoverySnapshot(client.DownloadList{EventCursor: 9})

	// Submit creates j-fresh before cursor 10 recovery snapshot arrives.
	freshJob := domain.Job{ID: "j-fresh", Type: "album", Status: domain.JobQueued, CreatedAt: now, UpdatedAt: now}
	if _, ok := s.acceptJob(freshJob); !ok {
		t.Fatal("initial acceptJob failed")
	}

	// Cursor 10 empty recovery snapshot omits j-fresh (submitted concurrently after cursor 10 was built).
	// Absence from snapshot MUST NOT tombstone j-fresh!
	s.ApplyRecoverySnapshot(client.DownloadList{EventCursor: 10})

	// Live SSE download_upserted(j-fresh)@11 arrives: must be accepted cleanly (not swallowed!).
	s.ApplyMessage(domain.DownloadFeedMessage{
		EventID:      11,
		Type:         "download_upserted",
		Job:          &freshJob,
		StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
	})

	if got := s.Job("j-fresh"); got == nil || got.Status != domain.JobQueued {
		t.Fatalf("download_upserted@11 swallowed by false snapshot tombstone: job=%+v counts=%+v", got, s.Counts)
	}
	if s.Counts.Queued != 1 || len(s.Jobs) != 1 {
		t.Fatalf("unexpected queue state: len(Jobs)=%d Counts=%+v", len(s.Jobs), s.Counts)
	}
}

func TestConcurrentMoreQueueDuringRecoveryNeverSticksInPageLoading(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	items := make([]client.AlbumRecord, 201)
	for i := range items {
		items[i] = client.AlbumRecord{
			ID: fmt.Sprintf("alb-%03d", i+1), Name: fmt.Sprintf("Album %d", i+1),
			WantedAll: true, ReleaseTrackCount: 10, ActivityAt: now.Add(-time.Duration(i) * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10},
		}
	}

	var phase atomic.Int32 // 0=initial, 1=block MoreQueue #1, 2=recovery readTab + MoreQueue #2 blocked, 3=post-recovery
	more1Entered := make(chan struct{}, 1)
	releaseMore1 := make(chan struct{})
	more2Entered := make(chan struct{}, 1)
	releaseMore2 := make(chan struct{})
	recoveryReadEntered := make(chan struct{}, 1)
	releaseRecoveryRead := make(chan struct{})
	var closeMore1, closeMore2, closeRec sync.Once
	t.Cleanup(func() {
		closeMore1.Do(func() { close(releaseMore1) })
		closeMore2.Do(func() { close(releaseMore2) })
		closeRec.Do(func() { close(releaseRecoveryRead) })
	})
	var more2Seen atomic.Bool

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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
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
			Albums: client.RecordCounts{Total: 201, States: map[domain.RecordState]int{domain.RecordComplete: 201}},
		})
	})
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) {
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit == 1 {
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 0})
			return
		}
		switch offset {
		case 0:
			if phase.Load() == 2 {
				select {
				case recoveryReadEntered <- struct{}{}:
				default:
				}
				<-releaseRecoveryRead
			}
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 201, Items: items[:100]})
		case 100:
			p := phase.Load()
			if p == 1 {
				select {
				case more1Entered <- struct{}{}:
				default:
				}
				<-releaseMore1
			} else if p == 2 && more2Seen.CompareAndSwap(false, true) {
				select {
				case more2Entered <- struct{}{}:
				default:
				}
				<-releaseMore2
			}
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 201, Items: items[100:200]})
		case 200:
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 201, Items: items[200:]})
		default:
			testkit.Reply(w, http.StatusOK, client.AlbumRecords{Total: 201})
		}
	})

	s, settle, posts := liveCounted(t, mux)
	settle(func() bool { return s.Loaded })

	// 1. Block first page-2 MoreQueue.
	phase.Store(1)
	s.MoreQueue(TabAll)
	testkit.Await(t, more1Entered)

	// 2. Recovery snapshot starts readTab (blocked on offset 0) and resets More=PageIdle.
	phase.Store(2)
	s.ApplyRecoverySnapshot(client.DownloadList{EventCursor: 11})
	testkit.Await(t, recoveryReadEntered)

	// 3. While readTab is still in flight, start a second concurrent page-2 MoreQueue (blocked).
	s.MoreQueue(TabAll)
	testkit.Await(t, more2Entered)

	// 4. Let recovery readTab complete FIRST (writes 200 items and increments views).
	phase.Store(3)
	closeRec.Do(func() { close(releaseRecoveryRead) })
	settle(func() bool {
		return !s.Queue.tabs[TabAll].busy && len(s.Queue.tabs[TabAll].streams[streamAlbums].items) == 200
	})

	// 5. Now release BOTH stale MoreQueue callbacks (#1 and #2).
	before := posts.Load()
	closeMore1.Do(func() { close(releaseMore1) })
	closeMore2.Do(func() { close(releaseMore2) })
	settle(func() bool { return posts.Load() >= before+2 })

	if got := s.Queue.List(TabAll).More; got != PageIdle {
		t.Fatalf("MoreQueue stuck in %v after recovery + dual pagination, want PageIdle", got)
	}

	// 6. Loading page 3 (item #201) must now succeed cleanly!
	s.MoreQueue(TabAll)
	settle(func() bool {
		return s.Queue.List(TabAll).More == PageIdle && len(s.Queue.tabs[TabAll].streams[streamAlbums].items) == 201
	})
	if got := len(s.Queue.tabs[TabAll].streams[streamAlbums].items); got != 201 {
		t.Fatalf("final album count = %d, want 201", got)
	}
}

func TestCursorResetDbEpochDropsInFlightOldDBSearchResponse(t *testing.T) {
	t.Parallel()
	searchEntered := make(chan struct{}, 1)
	releaseSearch := make(chan struct{})
	var closeSearch sync.Once
	t.Cleanup(func() { closeSearch.Do(func() { close(releaseSearch) }) })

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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
	})
	mux.HandleFunc("GET /api/v1/search", func(w http.ResponseWriter, r *http.Request) {
		select {
		case searchEntered <- struct{}{}:
		default:
		}
		select {
		case <-releaseSearch:
		case <-r.Context().Done():
			return
		}
		testkit.Reply(w, http.StatusOK, client.SearchResult{
			Term: "old-db-album",
			Albums: &client.HitGroup{Items: []client.SearchHit{{
				Type: "album", ID: "alb-s", Name: "Old DB Album", TrackCount: 8,
				Resource: &domain.ResourceMark{
					Kind: domain.ResourceAlbum, ID: "alb-s",
					State: domain.RecordPartial, TracksDone: 2, TracksWanted: 8, WantedAll: true,
					ActiveJobID: "j-search",
				},
			}}},
		})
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

	s, settle, posts := liveCounted(t, mux)
	settle(func() bool { return s.Loaded })

	// Start search against old DB and hold response carrying active_job_id=j-search.
	oldEpoch := s.DBEpoch()
	s.SearchNow("old-db-album")
	testkit.Await(t, searchEntered)

	// Job finishes & deletes on old DB, then CursorReset switches to an empty new DB.
	s.ApplyMessage(domain.DownloadFeedMessage{EventID: 11, Type: "download_deleted", JobID: "j-search"})
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
	settle(func() bool { return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy })

	// Release blocked old-DB search handler and also verify an already-queued
	// old-epoch applySearch callback is dropped by postEpoch even if it beat ctx cancel.
	before := posts.Load()
	closeSearch.Do(func() { close(releaseSearch) })
	s.postEpoch(s.ctx, oldEpoch, func() {
		s.applySearch(s.Search.gen, "old-db-album", client.SearchResult{
			Term: "old-db-album",
			Albums: &client.HitGroup{Items: []client.SearchHit{{
				Type: "album", ID: "alb-s", Name: "Old DB Album", TrackCount: 8,
				Resource: &domain.ResourceMark{
					Kind: domain.ResourceAlbum, ID: "alb-s",
					State: domain.RecordPartial, TracksDone: 2, TracksWanted: 8, WantedAll: true,
					ActiveJobID: "j-search",
				},
			}}},
		}, nil)
	})
	settle(func() bool { return posts.Load() >= before+1 })

	if s.Search.Result != nil {
		t.Fatalf("old-DB search response leaked across CursorReset: %+v", s.Search.Result)
	}
	if s.Search.Status == SearchLoading {
		t.Fatal("Search remained stuck in SearchLoading after CursorReset")
	}
	if got, activeID := s.HitMark(client.SearchHit{Type: "album", ID: "alb-s", TrackCount: 8}); got != MarkNone || activeID != "" {
		t.Fatalf("HitMark = (%v, %q), want (MarkNone, \"\")", got, activeID)
	}
}

func TestStationDownloadDeletedDuringTabAllReadDoesNotResurrectRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	stJob := domain.Job{
		ID: "st-1", Type: "station", Status: domain.JobCompleted,
		Title: "Night Station", CreatedAt: now, UpdatedAt: now, FinishedAt: &now,
	}

	var phase atomic.Int32 // 0=initial with st-1, 1=block recovery station read returning st-1, 2=deleted (empty)
	stationReadEntered := make(chan struct{}, 1)
	releaseStationRead := make(chan struct{})
	var closeStation sync.Once
	t.Cleanup(func() { closeStation.Do(func() { close(releaseStationRead) }) })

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
		q := r.URL.Query()
		if q.Get("resource_kind") == "none" {
			if phase.Load() == 2 {
				testkit.Reply(w, http.StatusOK, client.DownloadList{Total: 0})
				return
			}
			if phase.Load() == 1 && q.Get("limit") != "1" {
				select {
				case stationReadEntered <- struct{}{}:
				default:
				}
				<-releaseStationRead
			}
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{stJob}, Total: 1})
			return
		}
		if phase.Load() == 2 {
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 12})
			return
		}
		testkit.Reply(w, http.StatusOK, client.DownloadList{
			EventCursor:  10,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
			Downloads:    []domain.Job{stJob},
		})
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
	if rows, _ := s.QueueRows(TabAll); len(rows) != 1 || rows[0].Key() != "run:st-1" {
		t.Fatalf("initial TabAll rows = %+v, want [run:st-1]", rows)
	}

	// Start recovery snapshot so TabAll readTab blocks on no_record=true returning st-1.
	phase.Store(1)
	s.ApplyRecoverySnapshot(client.DownloadList{
		EventCursor:  11,
		Total:        1,
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		Downloads:    []domain.Job{stJob},
	})
	testkit.Await(t, stationReadEntered)

	// While TabAll read is blocked, st-1 is deleted on backend and download_deleted@12 arrives.
	phase.Store(2)
	s.ApplyMessage(domain.DownloadFeedMessage{
		EventID:      12,
		Type:         "download_deleted",
		JobID:        "st-1",
		StatusCounts: domain.JobStatusCounts{},
	})

	// Release stale TabAll station read; must be discarded/filtered and re-read cleanly.
	closeStation.Do(func() { close(releaseStationRead) })
	settle(func() bool {
		return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy && !s.Queue.tabs[TabDone].busy && !s.Queue.tabs[TabFailed].busy
	})

	if s.Job("st-1") != nil || s.Counts.Total != 0 {
		t.Fatalf("station job state corrupted: job=%+v counts=%+v", s.Job("st-1"), s.Counts)
	}
	if rows, _ := s.QueueRows(TabAll); len(rows) != 0 {
		t.Fatalf("stale TabAll read resurrected deleted station row: %+v", rows)
	}
}

func TestOpenDetailFollowJobDoesNotResurrectJobAbsentFromCompleteSnapshot(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 30, 0, 0, time.UTC)
	jDet := domain.Job{ID: "j-det", Type: "album", Status: domain.JobCompleted, CreatedAt: now, UpdatedAt: now}

	detailEntered := make(chan struct{}, 1)
	releaseDetail := make(chan struct{})
	var closeDetail sync.Once
	t.Cleanup(func() { closeDetail.Do(func() { close(releaseDetail) }) })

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
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
			Downloads:    []domain.Job{jDet},
		})
	})
	mux.HandleFunc("GET /api/v1/downloads/j-det", func(w http.ResponseWriter, r *http.Request) {
		select {
		case detailEntered <- struct{}{}:
		default:
		}
		select {
		case <-releaseDetail:
		case <-r.Context().Done():
			return
		}
		testkit.Reply(w, http.StatusOK, client.DownloadDetail{Job: jDet, EventCursor: 10})
	})
	mux.HandleFunc("GET /api/v1/downloads/j-det/events", func(w http.ResponseWriter, r *http.Request) {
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
	settle(func() bool { return s.Loaded && s.Job("j-det") != nil })

	// OpenDetail launches FollowJob whose GET /downloads/j-det blocks at startedSnapSeq.
	startedSnapSeq := s.snapshotSeq
	s.OpenDetail("j-det")
	testkit.Await(t, detailEntered)
	if !s.Following("j-det") {
		t.Fatal("expected FollowJob to be active before complete snapshot")
	}

	// Non-truncated complete snapshot@11 omits j-det (deleted without SSE event):
	// must clear DetailID AND cancel FollowJob follower.
	s.ApplyRecoverySnapshot(client.DownloadList{EventCursor: 11})
	if s.Job("j-det") != nil || s.DetailID != "" || s.Following("j-det") {
		t.Fatalf("complete snapshot@11 left stale detail/follower: job=%+v detail=%q following=%v",
			s.Job("j-det"), s.DetailID, s.Following("j-det"))
	}

	// Release blocked GET /downloads/j-det and also exercise a queued FollowJob Detail
	// callback that beat cancel(): neither may resurrect j-det.
	closeDetail.Do(func() { close(releaseDetail) })
	s.applyDetailFrom("j-det", client.DownloadDetail{Job: jDet, EventCursor: 10}, startedSnapSeq)
	s.applyDetailFrom("j-det", client.DownloadDetail{Job: jDet}, startedSnapSeq)
	settle(func() bool { return !s.Queue.countBusy && !s.Queue.tabs[TabAll].busy })

	if s.Job("j-det") != nil || len(s.Jobs) != 0 || s.DetailID != "" {
		t.Fatalf("FollowJob detail resurrected job removed by complete snapshot: job=%+v len=%d detail=%q",
			s.Job("j-det"), len(s.Jobs), s.DetailID)
	}
}

func TestMoveJobReadQueueAndLoadVideoRunDoNotResurrectAbsentFromCompleteSnapshot(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 30, 0, 0, time.UTC)
	q0, q1 := int64(1), int64(2)
	j1 := domain.Job{ID: "j1", Type: "album", Status: domain.JobQueued, QueueOrder: &q0, CreatedAt: now, UpdatedAt: now}
	j2 := domain.Job{ID: "j2", Type: "album", Status: domain.JobQueued, QueueOrder: &q1, CreatedAt: now.Add(time.Second), UpdatedAt: now}
	jMV := domain.Job{ID: "j-mv", Type: "music-video", Status: domain.JobCompleted, ResourceKind: domain.ResourceMusicVideo, ResourceID: "mv-1", CreatedAt: now, UpdatedAt: now}

	moveEntered := make(chan struct{}, 1)
	readQueueEntered := make(chan struct{}, 1)
	videoEntered := make(chan struct{}, 1)
	releaseAll := make(chan struct{})
	var closeAll sync.Once
	t.Cleanup(func() { closeAll.Do(func() { close(releaseAll) }) })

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
		q := r.URL.Query()
		switch {
		case q.Get("resource_id") == "mv-1":
			select {
			case videoEntered <- struct{}{}:
			default:
			}
			<-releaseAll
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{jMV}, Total: 1})
		case q.Get("status") == "queued" && q.Get("sort") == "queue_order":
			select {
			case readQueueEntered <- struct{}{}:
			default:
			}
			<-releaseAll
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{j1, j2}, Total: 2})
		default:
			testkit.Reply(w, http.StatusOK, client.DownloadList{
				EventCursor:  10,
				Total:        2,
				StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
				Downloads:    []domain.Job{j1, j2},
			})
		}
	})
	mux.HandleFunc("POST /api/v1/downloads/j2/move", func(w http.ResponseWriter, r *http.Request) {
		select {
		case moveEntered <- struct{}{}:
		default:
		}
		<-releaseAll
		testkit.Reply(w, http.StatusOK, j2)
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

	s, settle, posts := liveCounted(t, mux)
	settle(func() bool { return s.Loaded && len(s.Queued()) == 2 })

	mvRec := Record{
		Ref:    domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: "mv-1"},
		Name:   "Test Video",
		Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}
	var gotVideoJob *Job
	var videoDone atomic.Bool

	s.MoveJob("j2", 0)
	s.readQueue()
	s.LoadVideoRun(&mvRec, func(j *Job) {
		gotVideoJob = j
		videoDone.Store(true)
	})
	testkit.Await(t, moveEntered)
	testkit.Await(t, readQueueEntered)
	testkit.Await(t, videoEntered)

	// NO download_deleted SSE arrives; instead a complete non-truncated snapshot@12
	// arrives with only j1, proving j2 and j-mv are gone.
	s.ApplyRecoverySnapshot(client.DownloadList{
		EventCursor:  12,
		Total:        1,
		StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
		Downloads:    []domain.Job{j1},
	})

	before := posts.Load()
	closeAll.Do(func() { close(releaseAll) })
	settle(func() bool { return videoDone.Load() && s.move == nil && posts.Load() >= before+3 })

	if s.Job("j2") != nil || s.Job("j-mv") != nil {
		t.Fatalf("complete snapshot absent jobs resurrected: j2=%+v j-mv=%+v", s.Job("j2"), s.Job("j-mv"))
	}
	if len(s.Queued()) != 1 || s.Counts.Queued != 1 {
		t.Fatalf("queued mismatch: len=%d counts=%+v", len(s.Queued()), s.Counts)
	}
	if gotVideoJob == nil || !gotVideoJob.RecordOnly || gotVideoJob.ID == "j-mv" {
		t.Fatalf("LoadVideoRun did not fall back to RecordOnly after complete snapshot: %+v", gotVideoJob)
	}
}

func TestCursorResetDuringLoadingSearchAllowsReSearchingSameTerm(t *testing.T) {
	t.Parallel()
	var searchCalls atomic.Int32
	firstEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var closeFirst sync.Once
	t.Cleanup(func() { closeFirst.Do(func() { close(releaseFirst) }) })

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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
	})
	mux.HandleFunc("GET /api/v1/search", func(w http.ResponseWriter, r *http.Request) {
		if searchCalls.Add(1) == 1 {
			select {
			case firstEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseFirst:
			case <-r.Context().Done():
				return
			}
		}
		testkit.Reply(w, http.StatusOK, client.SearchResult{
			Term:   r.URL.Query().Get("term"),
			Albums: &client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "alb-new", Name: "Fresh Album"}}},
		})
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

	// Start searching "abc" on old DB (blocked in SearchLoading).
	s.SearchNow("abc")
	testkit.Await(t, firstEntered)

	// CursorReset interrupts the in-flight search.
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
	closeFirst.Do(func() { close(releaseFirst) })
	if s.Search.Status != SearchIdle || s.Search.want != "" || s.Search.Term != "" || s.Search.key != "" {
		t.Fatalf("CursorReset did not clear interrupted search state: status=%v want=%q term=%q key=%q",
			s.Search.Status, s.Search.want, s.Search.Term, s.Search.key)
	}

	// Re-searching the exact same term "abc" MUST issue a new search and load results.
	s.SearchNow("abc")
	settle(func() bool { return s.Search.Status == SearchReady && s.Search.Result != nil })
	if searchCalls.Load() < 2 || s.Search.Result.Term != "abc" {
		t.Fatalf("re-searching same term after CursorReset failed: calls=%d res=%+v", searchCalls.Load(), s.Search.Result)
	}
}

func TestCursorResetDuringArtistShelfSwitchRollsBackIncludeAndAllowsReselect(t *testing.T) {
	t.Parallel()
	var albumsCalls atomic.Int32
	albumsEntered := make(chan struct{}, 1)
	releaseAlbums := make(chan struct{})
	var closeAlbums sync.Once
	t.Cleanup(func() { closeAlbums.Do(func() { close(releaseAlbums) }) })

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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
	})
	mux.HandleFunc("GET /api/v1/artists/art-1/albums", func(w http.ResponseWriter, r *http.Request) {
		inc := r.URL.Query().Get("include")
		if inc == domain.ArtistIncludeAlbums && albumsCalls.Add(1) == 1 {
			select {
			case albumsEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseAlbums:
			case <-r.Context().Done():
				return
			}
		}
		testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
			Artist:  client.SearchHit{Type: "artist", ID: "art-1", Name: "Artist One"},
			Include: inc,
			Albums:  client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "alb-" + inc, Name: "Shelf " + inc}}},
		})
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

	// Load initial "all" shelf cleanly.
	s.OpenArtist("art-1")
	settle(func() bool {
		return s.Search.Artist.Status == SearchReady && s.Search.Artist.LoadedInclude == domain.ArtistIncludeAll
	})

	// Switch to "albums" shelf (blocked in flight with Switching=true).
	s.SelectArtistInclude(domain.ArtistIncludeAlbums)
	testkit.Await(t, albumsEntered)

	// CursorReset interrupts shelf switch: must roll back Include to LoadedInclude ("all")
	// so pill selection and displayed shelf never diverge!
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
	closeAlbums.Do(func() { close(releaseAlbums) })

	a := &s.Search.Artist
	if a.Include != domain.ArtistIncludeAll || a.DisplayInclude() != domain.ArtistIncludeAll || a.LoadedInclude != domain.ArtistIncludeAll || a.Switching {
		t.Fatalf("CursorReset left diverged artist shelf state: include=%q display=%q loaded=%q switching=%v",
			a.Include, a.DisplayInclude(), a.LoadedInclude, a.Switching)
	}

	// Selecting "albums" again MUST issue a fresh request and complete cleanly.
	s.SelectArtistInclude(domain.ArtistIncludeAlbums)
	settle(func() bool {
		return s.Search.Artist.LoadedInclude == domain.ArtistIncludeAlbums && !s.Search.Artist.Switching
	})
	if albumsCalls.Load() < 2 {
		t.Fatalf("expected second albums shelf request after CursorReset, got %d", albumsCalls.Load())
	}
}

func TestCursorResetDuringAlbumLoadEntersRetryableFailedStateNotStuckLoading(t *testing.T) {
	t.Parallel()
	var albumCalls atomic.Int32
	firstEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var closeFirst sync.Once
	t.Cleanup(func() { closeFirst.Do(func() { close(releaseFirst) }) })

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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
	})
	mux.HandleFunc("GET /api/v1/albums/alb-1", func(w http.ResponseWriter, r *http.Request) {
		if albumCalls.Add(1) == 1 {
			select {
			case firstEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseFirst:
			case <-r.Context().Done():
				return
			}
		}
		testkit.Reply(w, http.StatusOK, client.Album{
			ID: "alb-1", Title: "Loaded After Retry", TrackCount: 1,
			Tracks: []client.AlbumTrack{{ID: "t1", Name: "Track 1", TrackNumber: 1, DiscNumber: 1}},
		})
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

	s.OpenAlbum(client.SearchHit{Type: "album", ID: "alb-1", Name: "Alb 1"})
	testkit.Await(t, firstEntered)

	// CursorReset interrupts album load: must transition to SearchFailed (retryable), never stuck SearchLoading/SearchIdle!
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
	closeFirst.Do(func() { close(releaseFirst) })

	if s.Search.Album.Status != SearchFailed || s.Search.Album.Err == "" {
		t.Fatalf("CursorReset left album page stuck: status=%v err=%q", s.Search.Album.Status, s.Search.Album.Err)
	}

	// RetryAlbum recovers cleanly to SearchReady.
	s.RetryAlbum()
	settle(func() bool {
		return s.Search.Album.Status == SearchReady && s.Search.Album.Album.Title == "Loaded After Retry"
	})
	if albumCalls.Load() < 2 {
		t.Fatalf("RetryAlbum did not issue second GET /albums/alb-1 (calls=%d)", albumCalls.Load())
	}
}

func TestReadPlaybackPageLookupOneAndRepairALACDeliverCallbacksAcrossCursorReset(t *testing.T) {
	t.Parallel()
	playEntered := make(chan struct{}, 1)
	lookupEntered := make(chan struct{}, 1)
	repairEntered := make(chan struct{}, 1)
	releaseAll := make(chan struct{})
	var closeAll sync.Once
	t.Cleanup(func() { closeAll.Do(func() { close(releaseAll) }) })

	oldMark := &domain.ResourceMark{
		Kind: domain.ResourceAlbum, ID: "alb-play",
		State: domain.RecordPartial, TracksDone: 1, TracksWanted: 5, ActiveJobID: "old-job",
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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
	})
	mux.HandleFunc("GET /api/v1/albums/alb-play", func(w http.ResponseWriter, r *http.Request) {
		select {
		case playEntered <- struct{}{}:
		default:
		}
		<-releaseAll
		testkit.Reply(w, http.StatusOK, client.Album{
			ID: "alb-play", Title: "Playable Album", TrackCount: 1, Resource: oldMark,
			Tracks: []client.AlbumTrack{{ID: "song-1", Name: "Song 1", TrackNumber: 1, DiscNumber: 1}},
		})
	})
	mux.HandleFunc("POST /api/v1/lookup", func(w http.ResponseWriter, r *http.Request) {
		select {
		case lookupEntered <- struct{}{}:
		default:
		}
		<-releaseAll
		testkit.Reply(w, http.StatusOK, client.Lookup{
			Type: "album", ID: "alb-play", Title: "Playable Album", Resource: oldMark,
		})
	})
	mux.HandleFunc("POST /api/v1/library/albums/alb-rep/repair-alac", func(w http.ResponseWriter, r *http.Request) {
		select {
		case repairEntered <- struct{}{}:
		default:
		}
		<-releaseAll
		testkit.Reply(w, http.StatusOK, client.RecordALACRepairResult{Repaired: 1})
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

	var (
		playDone, lookupDone, repairDone atomic.Bool
		gotPlayPage                      *AlbumPage
		gotPlayErr                       error
		gotLookup                        client.Lookup
		gotLookupErr                     error
		gotRepairErr                     error
	)

	cancelPlay := s.ReadPlaybackPage(
		client.SearchHit{Type: "album", ID: "alb-play", Name: "Playable Album", Resource: oldMark},
		PageSource{},
		func(p *AlbumPage, err error) {
			gotPlayPage, gotPlayErr = p, err
			playDone.Store(true)
		},
	)
	if cancelPlay == nil {
		t.Fatal("ReadPlaybackPage returned nil cancel")
	}
	defer cancelPlay()

	if !s.LookupOne("https://music.apple.com/us/album/playable/alb-play", func(l client.Lookup, err error) {
		gotLookup, gotLookupErr = l, err
		lookupDone.Store(true)
	}) {
		t.Fatal("LookupOne returned false")
	}

	s.RepairRecordALAC(domain.ResourceAlbum, "alb-rep", "", func(_ client.RecordALACRepairResult, err error) {
		gotRepairErr = err
		repairDone.Store(true)
	})

	testkit.Await(t, playEntered)
	testkit.Await(t, lookupEntered)
	testkit.Await(t, repairEntered)

	// CursorReset switches DB while all three callbacks are in flight.
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)

	// Release all three HTTP responses: NONE may hang their UI callback, and old-DB Resource marks must be stripped!
	closeAll.Do(func() { close(releaseAll) })
	settle(func() bool { return playDone.Load() && lookupDone.Load() && repairDone.Load() })

	if gotPlayErr != nil || gotPlayPage == nil || gotPlayPage.Status != SearchReady || len(gotPlayPage.Album.Tracks) != 1 {
		t.Fatalf("ReadPlaybackPage failed across CursorReset: page=%+v err=%v", gotPlayPage, gotPlayErr)
	}
	if gotPlayPage.Album.Resource != nil || gotPlayPage.Hit.Resource != nil {
		t.Fatalf("ReadPlaybackPage leaked old-DB Resource across CursorReset: album=%+v hit=%+v",
			gotPlayPage.Album.Resource, gotPlayPage.Hit.Resource)
	}
	if gotLookupErr != nil || gotLookup.Resource != nil {
		t.Fatalf("LookupOne leaked old-DB Resource or failed: lookup=%+v err=%v", gotLookup, gotLookupErr)
	}
	if gotRepairErr == nil {
		t.Fatal("RepairRecordALAC across CursorReset must invoke callback with disconnect error instead of succeeding on old DB")
	}
}

func TestCursorResetAlbumRetryLoadsOnSecondGETForCatalogAndLibraryAlbum(t *testing.T) {
	t.Parallel()
	var catalogCalls, libraryCalls atomic.Int32
	catFirstEntered := make(chan struct{}, 1)
	releaseCatFirst := make(chan struct{})
	libFirstEntered := make(chan struct{}, 1)
	releaseLibFirst := make(chan struct{})
	var closeCat, closeLib sync.Once
	t.Cleanup(func() {
		closeCat.Do(func() { close(releaseCatFirst) })
		closeLib.Do(func() { close(releaseLibFirst) })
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
		testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
	})
	mux.HandleFunc("GET /api/v1/albums/alb-cat", func(w http.ResponseWriter, r *http.Request) {
		if catalogCalls.Add(1) == 1 {
			select {
			case catFirstEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseCatFirst:
			case <-r.Context().Done():
				return
			}
		}
		testkit.Reply(w, http.StatusOK, client.Album{
			ID: "alb-cat", Title: "Catalog Album", TrackCount: 1,
			Tracks: []client.AlbumTrack{{ID: "t1", Name: "Song 1", TrackNumber: 1, DiscNumber: 1}},
		})
	})
	mux.HandleFunc("GET /api/v1/apple-library/albums/l.123", func(w http.ResponseWriter, r *http.Request) {
		if libraryCalls.Add(1) == 1 {
			select {
			case libFirstEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseLibFirst:
			case <-r.Context().Done():
				return
			}
		}
		testkit.Reply(w, http.StatusOK, client.Album{
			ID: "l.123", Title: "Library Album", TrackCount: 1,
			Tracks: []client.AlbumTrack{{ID: "lt1", Name: "Upload 1", TrackNumber: 1, DiscNumber: 1}},
		})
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

	// 1. Catalog album: RetryAlbum after CursorReset must succeed on GET #2 (not GET #3!).
	s.OpenAlbum(client.SearchHit{Type: "album", ID: "alb-cat", Name: "Catalog Album"})
	testkit.Await(t, catFirstEntered)
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
	closeCat.Do(func() { close(releaseCatFirst) })
	if s.Search.Album.Status != SearchFailed {
		t.Fatalf("catalog album status after CursorReset = %v, want SearchFailed", s.Search.Album.Status)
	}
	s.RetryAlbum()
	settle(func() bool {
		return s.Search.Album.Status == SearchReady && s.Search.Album.Album.Title == "Catalog Album"
	})
	if catalogCalls.Load() != 2 {
		t.Fatalf("catalog album GET count = %d, want exactly 2 (must not discard GET #2)", catalogCalls.Load())
	}

	// 2. Personal library album l.123: RetryAlbum after CursorReset must succeed on GET #2 (not CloseAlbum!).
	s.OpenAlbum(client.SearchHit{Type: "album", ID: "l.123", Name: "Library Album"})
	testkit.Await(t, libFirstEntered)
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
	closeLib.Do(func() { close(releaseLibFirst) })
	if s.Search.Album.Status != SearchFailed || s.Search.Album.ID != "l.123" {
		t.Fatalf("library album state after CursorReset = (%v, %q), want (SearchFailed, l.123)", s.Search.Album.Status, s.Search.Album.ID)
	}
	s.RetryAlbum()
	settle(func() bool {
		return s.Search.Album.Status == SearchReady && s.Search.Album.Album.Title == "Library Album"
	})
	if s.Search.Album.ID != "l.123" || libraryCalls.Load() != 2 {
		t.Fatalf("library album retry failed: id=%q status=%v calls=%d, want (l.123, SearchReady, 2)",
			s.Search.Album.ID, s.Search.Album.Status, libraryCalls.Load())
	}
}

func TestStaleMoveJobAndReadQueueDoNotOverwriteNewerSnapshotOrder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC)
	q0, q1, q2 := int64(0), int64(1), int64(2)
	j1 := domain.Job{ID: "j1", Type: "album", Status: domain.JobQueued, QueueOrder: &q1, CreatedAt: now, UpdatedAt: now}
	j2 := domain.Job{ID: "j2", Type: "album", Status: domain.JobQueued, QueueOrder: &q2, CreatedAt: now.Add(time.Second), UpdatedAt: now}
	j2MovedOld := j2
	j2MovedOld.QueueOrder = &q0

	moveEntered := make(chan struct{}, 1)
	readQueueEntered := make(chan struct{}, 1)
	releaseAll := make(chan struct{})
	var closeAll sync.Once
	t.Cleanup(func() { closeAll.Do(func() { close(releaseAll) }) })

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
		q := r.URL.Query()
		if q.Get("status") == "queued" && q.Get("sort") == "queue_order" {
			select {
			case readQueueEntered <- struct{}{}:
			default:
			}
			<-releaseAll
			testkit.Reply(w, http.StatusOK, client.DownloadList{
				EventCursor: 10,
				Downloads:   []domain.Job{j2MovedOld, j1},
				Total:       2,
			})
			return
		}
		testkit.Reply(w, http.StatusOK, client.DownloadList{
			EventCursor:  10,
			Total:        2,
			StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
			Downloads:    []domain.Job{j1, j2},
		})
	})
	mux.HandleFunc("POST /api/v1/downloads/j2/move", func(w http.ResponseWriter, r *http.Request) {
		select {
		case moveEntered <- struct{}{}:
		default:
		}
		<-releaseAll
		testkit.Reply(w, http.StatusOK, j2MovedOld)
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

	s, settle, posts := liveCounted(t, mux)
	settle(func() bool { return s.Loaded && len(s.Queued()) == 2 })

	// Start MoveJob("j2", 0) and readQueue() at snapshot@10 (both blocked).
	s.MoveJob("j2", 0)
	s.readQueue()
	testkit.Await(t, moveEntered)
	testkit.Await(t, readQueueEntered)

	// Authoritative newer snapshot@15 arrives keeping [j1(1), j2(2)] order.
	s.ApplyRecoverySnapshot(client.DownloadList{
		EventCursor:  15,
		Total:        2,
		StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
		Downloads:    []domain.Job{j1, j2},
	})

	// Release stale MoveJob and readQueue carrying j2(0): neither may overwrite snapshot@15 order!
	before := posts.Load()
	closeAll.Do(func() { close(releaseAll) })
	settle(func() bool { return s.move == nil && posts.Load() >= before+2 })

	queued := s.Queued()
	if len(queued) != 2 || queued[0].ID != "j1" || queued[1].ID != "j2" {
		t.Fatalf("stale MoveJob/readQueue overwrote snapshot@15 queue order: got [%s, %s], want [j1, j2]", queued[0].ID, queued[1].ID)
	}
	if got := s.Job("j2"); got == nil || got.QueueOrder == nil || *got.QueueOrder != 2 {
		t.Fatalf("j2.QueueOrder overwritten by stale response: %+v", got)
	}
}

func TestStaleMoveJobAndReadQueueRespectPerJobStateCursor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 13, 30, 0, 0, time.UTC)
	q0, q1, q2, q3 := int64(0), int64(1), int64(2), int64(3)
	j1 := domain.Job{ID: "j1", Type: "album", Status: domain.JobQueued, QueueOrder: &q1, CreatedAt: now, UpdatedAt: now}
	j2 := domain.Job{ID: "j2", Type: "album", Status: domain.JobQueued, QueueOrder: &q2, CreatedAt: now.Add(time.Second), UpdatedAt: now}
	j2First := j2
	j2First.QueueOrder = &q0
	j2BackLast := j2
	j2BackLast.QueueOrder = &q3
	j2BackLast.UpdatedAt = now.Add(2 * time.Second)

	t.Run("MoveJob_does_not_roll_back_newer_SSE_11_and_12", func(t *testing.T) {
		t.Parallel()
		moveEntered := make(chan struct{}, 1)
		releaseMove := make(chan struct{})
		var closeMove sync.Once
		t.Cleanup(func() { closeMove.Do(func() { close(releaseMove) }) })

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
				Total:        2,
				StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
				Downloads:    []domain.Job{j1, j2},
			})
		})
		mux.HandleFunc("POST /api/v1/downloads/j2/move", func(w http.ResponseWriter, r *http.Request) {
			select {
			case moveEntered <- struct{}{}:
			default:
			}
			<-releaseMove
			testkit.Reply(w, http.StatusOK, j2First)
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

		s, settle, posts := liveCounted(t, mux)
		settle(func() bool { return s.Loaded && len(s.Queued()) == 2 })

		// Block MoveJob("j2", 0) launched at cursor 10.
		s.MoveJob("j2", 0)
		testkit.Await(t, moveEntered)

		// SSE @11 moves j2 first, then SSE @12 moves j2 back to last (queue_order=3).
		s.ApplyMessage(domain.DownloadFeedMessage{
			EventID:      11,
			Type:         "download_upserted",
			Job:          &j2First,
			StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
		})
		s.ApplyMessage(domain.DownloadFeedMessage{
			EventID:      12,
			Type:         "download_upserted",
			Job:          &j2BackLast,
			StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
		})

		// Release delayed MoveJob response (queue_order=0): must NOT roll back @12!
		before := posts.Load()
		closeMove.Do(func() { close(releaseMove) })
		settle(func() bool { return s.move == nil && posts.Load() >= before+1 })

		queued := s.Queued()
		if len(queued) != 2 || queued[0].ID != "j1" || queued[1].ID != "j2" {
			t.Fatalf("delayed MoveJob rolled back SSE @12 order: got [%s, %s], want [j1, j2]", queued[0].ID, queued[1].ID)
		}
		if got := s.Job("j2"); got == nil || got.QueueOrder == nil || *got.QueueOrder != 3 {
			t.Fatalf("j2.QueueOrder rolled back by delayed MoveJob: %+v", got)
		}
	})

	t.Run("readQueue_at_11_does_not_roll_back_detail_cursor_12", func(t *testing.T) {
		t.Parallel()
		readQueueEntered := make(chan struct{}, 1)
		releaseReadQueue := make(chan struct{})
		var closeRQ sync.Once
		t.Cleanup(func() { closeRQ.Do(func() { close(releaseReadQueue) }) })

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
			q := r.URL.Query()
			if q.Get("status") == "queued" && q.Get("sort") == "queue_order" {
				select {
				case readQueueEntered <- struct{}{}:
				default:
				}
				<-releaseReadQueue
				// Overview cursor is still 10, readQueue answers at cursor 11 with j2 first!
				testkit.Reply(w, http.StatusOK, client.DownloadList{
					EventCursor: 11,
					Downloads:   []domain.Job{j2First, j1},
					Total:       2,
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.DownloadList{
				EventCursor:  10,
				Total:        2,
				StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
				Downloads:    []domain.Job{j1, j2},
			})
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

		s, settle, posts := liveCounted(t, mux)
		settle(func() bool { return s.Loaded && len(s.Queued()) == 2 })

		// Block readQueue() returning EventCursor=11 (j2 first) while feedCursor stays 10.
		s.readQueue()
		testkit.Await(t, readQueueEntered)

		// Per-job detail update advances j2's stateCursor to 12 (j2 moved back to last, queue_order=3)
		// while global s.feedCursor remains 10.
		s.applyDetail("j2", client.DownloadDetail{Job: j2BackLast, EventCursor: 12})

		// Release readQueue @11: must NOT overwrite j2's per-job stateCursor @12!
		before := posts.Load()
		closeRQ.Do(func() { close(releaseReadQueue) })
		settle(func() bool { return posts.Load() >= before+1 })

		queued := s.Queued()
		if len(queued) != 2 || queued[0].ID != "j1" || queued[1].ID != "j2" {
			t.Fatalf("readQueue@11 rolled back per-job detail@12 order: got [%s, %s], want [j1, j2]", queued[0].ID, queued[1].ID)
		}
		if got := s.Job("j2"); got == nil || got.QueueOrder == nil || *got.QueueOrder != 3 || got.stateCursor != 12 {
			t.Fatalf("j2 regressed after readQueue@11: %+v (stateCursor=%d)", got, got.stateCursor)
		}
	})

	t.Run("per_job_SSE_job_moved_11_and_12_beats_delayed_readQueue_11", func(t *testing.T) {
		t.Parallel()
		readQueueEntered := make(chan struct{}, 1)
		releaseReadQueue := make(chan struct{})
		sendMovedEvents := make(chan struct{})
		var closeRQ, closeMoved sync.Once
		t.Cleanup(func() {
			closeRQ.Do(func() { close(releaseReadQueue) })
			closeMoved.Do(func() { close(sendMovedEvents) })
		})

		marshalEvent := func(id int64, job domain.Job) string {
			ev := domain.Event{
				ID:      id,
				JobID:   job.ID,
				Type:    domain.EventJobMoved,
				Message: "job moved in the queue",
				Payload: domain.MarshalEventPayload(job, map[string]any{"message": "job moved in the queue"}),
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				t.Fatalf("marshal event %d: %v", id, err)
			}
			return string(raw)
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
			q := r.URL.Query()
			if q.Get("status") == "queued" && q.Get("sort") == "queue_order" {
				select {
				case readQueueEntered <- struct{}{}:
				default:
				}
				<-releaseReadQueue
				testkit.Reply(w, http.StatusOK, client.DownloadList{
					EventCursor: 11,
					Downloads:   []domain.Job{j2First, j1},
					Total:       2,
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.DownloadList{
				EventCursor:  10,
				Total:        2,
				StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
				Downloads:    []domain.Job{j1, j2},
			})
		})
		mux.HandleFunc("GET /api/v1/downloads/j2", func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{Job: j2, EventCursor: 10})
		})
		mux.HandleFunc("GET /api/v1/downloads/j2/events", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-sendMovedEvents:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprintf(w, "id: 11\nevent: job_moved\ndata: %s\n\n", marshalEvent(11, j2First))
			_, _ = fmt.Fprintf(w, "id: 12\nevent: job_moved\ndata: %s\n\n", marshalEvent(12, j2BackLast))
			if fl != nil {
				fl.Flush()
			}
			<-r.Context().Done()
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

		s, settle, posts := liveCounted(t, mux)
		settle(func() bool { return s.Loaded && len(s.Queued()) == 2 })

		// Open per-job detail stream for j2 at cursor 10.
		s.OpenDetail("j2")
		settle(func() bool {
			got := s.Job("j2")
			return got != nil && got.snapshotCursor == 10
		})

		// Block readQueue() returning stale @11 (j2 first).
		s.readQueue()
		testkit.Await(t, readQueueEntered)

		// Deliver real per-job SSE job_moved@11 (first) then job_moved@12 (back to last).
		closeMoved.Do(func() { close(sendMovedEvents) })
		settle(func() bool {
			got := s.Job("j2")
			return got != nil && got.stateCursor == 12 && got.QueueOrder != nil && *got.QueueOrder == 3
		})

		// Release delayed readQueue@11: must NOT roll back job_moved@12!
		before := posts.Load()
		closeRQ.Do(func() { close(releaseReadQueue) })
		settle(func() bool { return posts.Load() >= before+1 })

		queued := s.Queued()
		if len(queued) != 2 || queued[0].ID != "j1" || queued[1].ID != "j2" {
			t.Fatalf("readQueue@11 rolled back per-job SSE job_moved@12: got [%s, %s], want [j1, j2]", queued[0].ID, queued[1].ID)
		}
		if got := s.Job("j2"); got == nil || got.QueueOrder == nil || *got.QueueOrder != 3 || got.stateCursor != 12 {
			t.Fatalf("j2 regressed after readQueue@11: %+v (stateCursor=%d)", got, got.stateCursor)
		}
	})
}
