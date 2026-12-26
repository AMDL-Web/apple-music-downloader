package store

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestStoreAcceptJobResetCountsAndLiveRunFallback(t *testing.T) {
	t.Parallel()
	now := time.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/library/albums/alb-1/reset", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, map[string]any{
			"job": domain.Job{
				ID: "j-reset", Type: "album", Status: domain.JobQueued,
				ResourceKind: domain.ResourceAlbum, ResourceID: "alb-1",
				Title: "Yoru", TotalItems: 1, CreatedAt: now, UpdatedAt: now,
			},
		})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.LibrarySummary{})
	})
	mux.HandleFunc("GET /api/v1/library/pending-adds", func(w http.ResponseWriter, r *http.Request) {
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
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})

	s, settle := live(t, mux)
	settle(func() bool { return s.Loaded })
	rec := Record{
		Ref:  domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-1"},
		Name: "Yoru", ResolvedAt: true, ActivityAt: now,
		Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}
	s.SeedQueue([]Record{rec})
	if s.QueueCount(TabActive) != 0 || s.QueueCount(TabDone) != 1 {
		t.Fatalf("initial counts active=%d done=%d, want 0/1", s.QueueCount(TabActive), s.QueueCount(TabDone))
	}

	s.Reset(rec.Ref, nil, nil, "Yoru")
	settle(func() bool { return s.Job("j-reset") != nil })
	if got := s.QueueCount(TabActive); got != 1 {
		t.Fatalf("QueueCount(TabActive) after Reset = %d, want 1", got)
	}
	if got := s.QueueCount(TabDone); got != 0 {
		t.Fatalf("QueueCount(TabDone) after Reset = %d, want 0", got)
	}

	// Even if Records.marks carries a stale empty ActiveJobID, LiveRun must still
	// detect the live job by ResourceRef so the row is not duplicated in Earlier.
	stale := rec
	stale.ActiveJobID = ""
	s.Records.marks[rec.Ref] = domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "alb-1", ActiveJobID: ""}
	if liveJob := s.LiveRun(&stale); liveJob == nil || liveJob.ID != "j-reset" {
		t.Fatalf("LiveRun with stale mark = %v, want j-reset", liveJob)
	}
}

func TestMarkOfRejectsZeroDoneAndUsesReleaseTrackCount(t *testing.T) {
	t.Parallel()
	// tracks_done == 0 with wanted tracks or partial intent must never be marked MarkDone.
	for _, tc := range []domain.ResourceMark{
		{Kind: domain.ResourceAlbum, ID: "zero-wanted", State: domain.RecordComplete, TracksDone: 0, TracksWanted: 1, WantedAll: true},
		{Kind: domain.ResourceAlbum, ID: "zero-partial", State: domain.RecordComplete, TracksDone: 0, TracksWanted: 0, WantedAll: false},
	} {
		m := tc
		if got, _ := MarkOf(&m, false, 10); got != MarkNone {
			t.Fatalf("MarkOf(%+v) = %v, want MarkNone", tc, got)
		}
	}

	// A 1-of-14 partial album in Apple Library (where apple_library_items.track_count=1)
	// must read MarkPartial once the album's ReleaseTrackCount=14 is known.
	s, _ := newTestStore(t)
	s.SeedQueue([]Record{{
		Ref:               domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "1474061924"},
		Name:              "Elma",
		ResolvedAt:        true,
		WantedAll:         false,
		ReleaseTrackCount: 14,
		Rollup:            domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}})
	appleHit := client.SearchHit{
		Type:       "album",
		ID:         "1474061924",
		Name:       "Elma",
		TrackCount: 1, // user's Apple Library only holds 1 track of the 14-track release
		Resource: &domain.ResourceMark{
			Kind: domain.ResourceAlbum, ID: "1474061924", State: domain.RecordComplete,
			TracksDone: 1, TracksWanted: 1, WantedAll: false,
		},
	}
	if got, _ := s.HitMark(appleHit); got != MarkPartial {
		t.Fatalf("HitMark(partial album with ReleaseTrackCount=14) = %v, want MarkPartial", got)
	}
}

func TestDownloadRecordToastDistinguishesQueuedFromRunningAndRetryNow(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var gotNow []bool
	status := domain.JobQueued
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/library/albums/alb-q/download", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Now bool `json:"now"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotNow = append(gotNow, body.Now)
		st := status
		mu.Unlock()
		testkit.Reply(w, http.StatusAccepted, client.RunAnswer{
			Status: "queued",
			Job:    &domain.Job{ID: "j-q", Type: "album", Status: st, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-q"},
		})
	})
	mux.HandleFunc("GET /api/v1/library/summary", func(w http.ResponseWriter, r *http.Request) { testkit.Reply(w, 200, client.LibrarySummary{}) })
	mux.HandleFunc("GET /api/v1/library/pending-adds", func(w http.ResponseWriter, r *http.Request) { testkit.Reply(w, 200, map[string]any{"items": []any{}}) })
	mux.HandleFunc("GET /api/v1/library/albums", func(w http.ResponseWriter, r *http.Request) { testkit.Reply(w, 200, client.AlbumRecords{}) })
	mux.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) { testkit.Reply(w, 200, client.PlaylistRecords{}) })
	mux.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) { testkit.Reply(w, 200, client.MusicVideoRecords{}) })
	mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) { testkit.Reply(w, 200, client.DownloadList{}) })

	s, settle := live(t, mux)
	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-q"}

	s.DownloadRecordNow(ref, "Album Q")
	settle(func() bool { return s.Notice.Text != "" })
	if s.Notice.Text != locales.StoreQueuedItem("Album Q") {
		t.Fatalf("queued retry toast = %q, want %q", s.Notice.Text, locales.StoreQueuedItem("Album Q"))
	}
	mu.Lock()
	firstNow := len(gotNow) == 1 && gotNow[0]
	status = domain.JobRunning
	mu.Unlock()
	if !firstNow {
		t.Fatalf("DownloadRecordNow sent now=%v, want [true]", gotNow)
	}

	s.Notice = Notice{}
	s.DownloadRecord(ref, "Album Q")
	settle(func() bool { return s.Notice.Text != "" })
	if s.Notice.Text != locales.StoreDownloadingItem("Album Q") {
		t.Fatalf("running download toast = %q, want %q", s.Notice.Text, locales.StoreDownloadingItem("Album Q"))
	}
}

func TestActivityFormatReRendersInCurrentLocale(t *testing.T) {
	// Not t.Parallel(): mutates i18n.SetLocaleFunc.
	defer i18n.SetLocaleFunc(nil)
	cur := "zh-Hant"
	i18n.SetLocaleFunc(func() string { return cur })

	s, _ := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{{ID: "j1", Type: "album", Status: domain.JobCompleted}},
	})
	s.ApplyEvent("j1", domain.Event{ID: 1, Type: domain.EventJobFinished, CreatedAt: time.Now()})
	j := s.Job("j1")
	if len(j.Activity) != 1 || !strings.Contains(j.Activity[0].Text, "完成") {
		t.Fatalf("initial zh-Hant activity = %+v", j.Activity)
	}
	cur = "en"
	if got := j.Activity[0].Format(j); got != locales.In("en").ActivityFinished() {
		t.Fatalf("Format after switch to en = %q, want %q", got, locales.In("en").ActivityFinished())
	}
	s.RefreshActivityLocale()
	if j.Activity[0].Text != locales.In("en").ActivityFinished() {
		t.Fatalf("RefreshActivityLocale text = %q, want %q", j.Activity[0].Text, locales.In("en").ActivityFinished())
	}
}

func TestResetNeverRetriesWithoutConfirmedFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code, message string
		status        int
		notice        func() string
	}{
		{"invalid_request", `json: unknown field "replace_slots"`, http.StatusBadRequest, locales.DownloadOverwriteNeedsUpgrade},
		{"overwrite_changed", "stale confirmation", http.StatusConflict, locales.DownloadOverwriteChanged},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, r *http.Request) {
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			})
			mux.HandleFunc("POST /api/v1/library/albums/album/reset", func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req client.RecordReset
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ReplaceSlots == nil || len(*req.ReplaceSlots) != 1 || (*req.ReplaceSlots)[0] != "1:main" {
					t.Errorf("reset without the confirmed set: %+v, %v", req, err)
				}
				testkit.Fail(w, tc.status, tc.code, tc.message)
			})
			s, settle := live(t, mux)
			settle(func() bool { return s.Loaded })
			keys := []string{"1:main"}
			s.ResetWithReplaceSlots(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "album"}, nil, nil, &keys, "Album")
			settle(func() bool { return s.Notice.Error })
			if calls.Load() != 1 || s.Notice.Text != tc.notice() {
				t.Fatalf("reset calls=%d, notice=%q", calls.Load(), s.Notice.Text)
			}
		})
	}
}
