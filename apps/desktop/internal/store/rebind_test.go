package store

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/themes"
)

func TestRebindPreservesDisplayStateClearsInFlightAndDetectsDBReplacement(t *testing.T) {
	t.Parallel()
	var (
		detailFollows atomic.Int32
		lateOldReply  = make(chan struct{})
	)
	mux1 := http.NewServeMux()
	mux1.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{
			EventCursor: 100,
			Downloads: []domain.Job{
				{ID: "job-1", Title: "Old Job", Status: domain.JobCompleted},
			},
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		})
	})
	mux1.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux1.HandleFunc("GET /api/v1/downloads/job-1", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadDetail{
			Job: domain.Job{ID: "job-1", Title: "Old Job", Status: domain.JobCompleted},
		})
	})
	mux1.HandleFunc("GET /api/v1/downloads/job-1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux1.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-lateOldReply:
		case <-r.Context().Done():
			return
		}
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)

	c1 := testkit.Serve(t, mux1)
	s.Connect(c1)
	th.Until(func() bool { return s.snapshotIn && s.Job("job-1") != nil && s.feedCursor == 100 })

	// Seed rich displayed state + in-flight busy/write flags across domains.
	s.Server.Accounts = []client.Account{{ID: "a1", Region: "jp", Enabled: true, Default: true, AppleLibrary: true, State: client.AccountActive}}
	s.confirmAccounts(s.Server.Accounts)
	s.Config.Values = map[string]any{"download": map[string]any{"threads": float64(4)}}
	s.Config.Saving = map[string]bool{"download.threads": true}
	s.Config.inFlight = map[string]bool{"download.threads": true}
	s.Themes.Active = themes.Selection{ThemeID: "album-glass"}
	s.Themes.Loaded = true
	s.Themes.Saving = true
	s.DRM.Loaded = true
	s.DRM.Saving = true
	s.Upgrades.Loaded = true
	s.Upgrades.Busy = true
	s.Login.Busy = true
	s.accountOps = 2
	s.Queue.countBusy = true
	s.Queue.tabs[TabAll].busy = true
	s.Replay.Account = "a1"
	s.Replay.Index.Loaded = true
	s.Replay.Index.Loading = true
	s.Loaded = true
	s.OpenDetail("job-1")

	origResetGen := s.ResetGen()
	origConnGen := s.ConnGen()
	origEpoch := s.DBEpoch()

	// 1. Same-DB Rebind (new localhost port, cursor >= 100) preserves display
	// slices, keeps dbEpoch & ResetGen, clears all in-flight busy flags, and
	// re-follows the open terminal detail job.
	mux2 := http.NewServeMux()
	mux2.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{
			EventCursor: 105,
			Downloads: []domain.Job{
				{ID: "job-1", Title: "Old Job", Status: domain.JobCompleted},
			},
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		})
	})
	mux2.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux2.HandleFunc("GET /api/v1/downloads/job-1", func(w http.ResponseWriter, _ *http.Request) {
		detailFollows.Add(1)
		testkit.Reply(w, http.StatusOK, client.DownloadDetail{
			Job: domain.Job{ID: "job-1", Title: "Old Job", Status: domain.JobCompleted},
		})
	})
	mux2.HandleFunc("GET /api/v1/downloads/job-1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux2.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "album-glass"}})
	})

	c2 := testkit.Serve(t, mux2)
	s.Rebind(c2)
	close(lateOldReply)

	if s.ResetGen() != origResetGen {
		t.Fatalf("Rebind bumped ResetGen %d -> %d", origResetGen, s.ResetGen())
	}
	if s.ConnGen() <= origConnGen {
		t.Fatalf("Rebind did not bump ConnGen (%d)", s.ConnGen())
	}
	if s.DBEpoch() != origEpoch {
		t.Fatalf("same-DB Rebind prematurely bumped DBEpoch %d -> %d", origEpoch, s.DBEpoch())
	}
	if !s.Loaded || s.Job("job-1") == nil || !s.AppleLibraryOn() || s.Themes.Active.ThemeID != "album-glass" || s.Config.Values == nil {
		t.Fatal("Rebind wiped preserved display slices")
	}
	if s.AccountsConfirmed() {
		t.Fatal("Rebind must require fresh account reconfirmation")
	}
	if s.Login.Busy || s.accountOps != 0 || len(s.Config.Saving) != 0 || s.Themes.Saving || s.DRM.Saving || s.Upgrades.Busy || s.Queue.countBusy || s.Queue.tabs[TabAll].busy || s.Replay.Index.Loading {
		t.Fatal("Rebind left stale in-flight busy flags set")
	}
	if !s.Replay.Index.Loaded || s.Replay.Account != "a1" {
		t.Fatal("Rebind cleared loaded Replay state for active account")
	}

	th.Until(func() bool { return s.feedCursor == 105 && detailFollows.Load() > 0 })
	if s.DBEpoch() != origEpoch {
		t.Fatalf("same-DB post-rebind snapshot unexpectedly bumped DBEpoch")
	}

	// Browser out-of-band recovery probe with a stale lower cursor must still be ignored.
	if s.ApplyRecoverySnapshot(client.DownloadList{EventCursor: 12}) {
		t.Fatal("ApplyRecoverySnapshot accepted stale lower cursor")
	}
	if s.DBEpoch() != origEpoch {
		t.Fatal("stale ApplyRecoverySnapshot bumped DBEpoch")
	}

	// 2. Rebind to a replaced database (EventCursor drops from 105 -> 2):
	// InitialCursor triggers CursorReset on the very first snapshot and replaces jobs.
	mux3 := http.NewServeMux()
	mux3.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{
			EventCursor: 2,
			Downloads: []domain.Job{
				{ID: "new-db-job", Title: "Fresh DB", Status: domain.JobCompleted},
			},
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		})
	})
	mux3.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	mux3.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "album-glass"}})
	})

	c3 := testkit.Serve(t, mux3)
	t.Cleanup(s.Close)
	s.Rebind(c3)
	th.Until(func() bool { return s.Job("new-db-job") != nil && s.Job("job-1") == nil })
	if s.DBEpoch() <= origEpoch {
		t.Fatalf("replaced-DB Rebind did not advance DBEpoch: got %d, prev %d", s.DBEpoch(), origEpoch)
	}
	if s.feedCursor != 2 {
		t.Fatalf("replaced-DB feedCursor = %d, want 2", s.feedCursor)
	}
}

func TestDetachForRebindKeepsDisplayUntilNewBackendAttaches(t *testing.T) {
	t.Parallel()
	s := New(func(fn func()) { fn() }, nil)
	s.SetClock(func() time.Time { return time.Unix(2000, 0) })
	s.Loaded = true
	s.Server.Accounts = []client.Account{{ID: "a1", Enabled: true, AppleLibrary: true, State: client.AccountActive}}
	s.confirmAccounts(s.Server.Accounts)
	s.Themes.Active = themes.Selection{ThemeID: "album-glass"}

	s.DetachForRebind()
	if !s.Loaded || !s.AppleLibraryOn() || s.Themes.Active.ThemeID != "album-glass" {
		t.Fatal("DetachForRebind dropped displayed state")
	}
	if s.AccountsConfirmed() {
		t.Fatal("DetachForRebind must mark accounts pending reconfirm")
	}
}
