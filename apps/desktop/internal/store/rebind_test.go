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

func TestRebindDuringBlockedRestartServerRecoversControlPlane(t *testing.T) {
	t.Parallel()
	restartStarted := make(chan struct{}, 1)
	mux1 := http.NewServeMux()
	mux1.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux1.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux1.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})
	mux1.HandleFunc("POST /api/v1/system/restart", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case restartStarted <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	})

	var configReads atomic.Int32
	mux2 := http.NewServeMux()
	mux2.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux2.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux2.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})
	mux2.HandleFunc("GET /api/v1/config", func(w http.ResponseWriter, _ *http.Request) {
		configReads.Add(1)
		testkit.Reply(w, http.StatusOK, map[string]any{
			"config": map[string]any{"download": map[string]any{"threads": 8}},
		})
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	c1 := testkit.Serve(t, mux1)
	c2 := testkit.Serve(t, mux2)
	t.Cleanup(s.Close)

	s.Connect(c1)
	th.Until(func() bool { return s.snapshotIn })

	// Issue RestartServer while POST /system/restart blocks (so stale stays false).
	s.RestartServer()
	select {
	case <-restartStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for POST /system/restart")
	}
	if !s.Config.Restarting || s.Config.stale {
		t.Fatalf("unexpected pre-rebind restart state: restarting=%v stale=%v", s.Config.Restarting, s.Config.stale)
	}

	// Rebind cancels old restart POST, transitions into polling recovery, and
	// fetches GET /config from the new backend until Restarting clears.
	s.Rebind(c2)
	th.Until(func() bool {
		return configReads.Load() > 0 && !s.Config.Restarting && !s.Config.stale && s.Config.Values != nil
	})
}

func TestRebindPreservesRegionStaleArtistSwitchAndClearsStuckFlags(t *testing.T) {
	t.Parallel()
	var (
		jpSearchStarted = make(chan struct{}, 1)
		shelfStarted    = make(chan struct{}, 1)
		singlesCalls    atomic.Int32
		singlesBadOff   atomic.Int32
		cloudPostCalls  atomic.Int32
	)
	mux1 := http.NewServeMux()
	mux1.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux1.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux1.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})
	mux1.HandleFunc("GET /api/v1/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("storefront") == "jp" {
			select {
			case jpSearchStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		testkit.Reply(w, http.StatusOK, client.SearchResult{
			Term:       "yorushika",
			Storefront: "us",
			Albums:     &client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "alb-same", Name: "US Title"}}, NextOffset: 25},
		})
	})
	mux1.HandleFunc("GET /api/v1/artists/art-1/albums", func(w http.ResponseWriter, r *http.Request) {
		inc := r.URL.Query().Get("include")
		if inc == domain.ArtistIncludeSingles {
			select {
			case shelfStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
			Artist: client.SearchHit{Type: "artist", ID: "art-1", Name: "Yorushika"},
			Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "a-1", Name: "Full Album"}}, NextOffset: 25},
		})
	})

	mux2 := http.NewServeMux()
	mux2.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux2.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux2.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})
	mux2.HandleFunc("GET /api/v1/search", func(w http.ResponseWriter, r *http.Request) {
		testkit.Reply(w, http.StatusOK, client.SearchResult{
			Term:       "yorushika",
			Storefront: r.URL.Query().Get("storefront"),
			Albums:     &client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "alb-same", Name: "JP タイトル"}}},
		})
	})
	mux2.HandleFunc("GET /api/v1/artists/art-1/albums", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("include") == domain.ArtistIncludeSingles {
			singlesCalls.Add(1)
			if r.URL.Query().Get("offset") != "0" && r.URL.Query().Get("offset") != "" {
				singlesBadOff.Add(1)
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Artist: client.SearchHit{Type: "artist", ID: "art-1", Name: "Yorushika"},
				Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "s-1", Name: "Single One"}}},
			})
			return
		}
		testkit.Reply(w, http.StatusOK, client.ArtistAlbums{})
	})
	mux2.HandleFunc("POST /api/v1/cloud-library/uploads", func(w http.ResponseWriter, _ *http.Request) {
		cloudPostCalls.Add(1)
		http.Error(w, "unconfirmed cloud action must not fire", http.StatusBadRequest)
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	c1 := testkit.Serve(t, mux1)
	c2 := testkit.Serve(t, mux2)
	t.Cleanup(s.Close)

	s.Connect(c1)
	th.Until(func() bool { return s.snapshotIn })
	s.Server.Accounts = []client.Account{
		{ID: "a-us", Region: "us", Default: true, Enabled: true, State: client.AccountActive},
		{ID: "a-jp", Region: "jp", Enabled: true, State: client.AccountActive},
	}
	s.confirmAccounts(s.Server.Accounts)

	// Load US search, then start slow switch to JP.
	s.SearchNow("yorushika")
	th.Until(func() bool { return s.Search.Status == SearchReady && s.Search.Result != nil })
	s.SetSearchRegion("jp")
	select {
	case <-jpSearchStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for JP search")
	}

	// Open artist shelf "albums", then start slow shelf switch to "singles".
	s.openShelf("art-1", "us", domain.ArtistIncludeAlbums, client.SearchHit{Type: "artist", ID: "art-1", Name: "Yorushika"}, false)
	th.Until(func() bool {
		return s.Search.Artist.Status == SearchReady && s.Search.Artist.LoadedInclude == domain.ArtistIncludeAlbums
	})
	s.openShelf("art-1", "us", domain.ArtistIncludeSingles, s.Search.Artist.Artist, true)
	select {
	case <-shelfStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for singles shelf")
	}

	// Seed running HookTest, unfinished tracksRead / album.read, and open Cloud dialog.
	s.HookTests = map[string]HookTest{"h1": {seq: 7, Running: true}}
	s.tracksRead["job-unfinished"] = true
	s.Search.Album.read["alb-job-unfinished"] = true
	s.OpenCloudDialog(CloudModeUpload, "a-us", "")

	// DetachForRebind mid-flight:
	// - US search stays Stale & PendingConnect (NOT promoted to fresh JP!)
	// - Artist shelf stays Switching & DisplayInclude()==albums & MoreArtist blocked
	// - Running HookTest & unfinished tracksRead/album.read are cleared
	// - Cloud dialog stays open, but UploadCloudRecord is blocked while !AccountsConfirmed()
	s.DetachForRebind()
	if !s.Search.Stale || !s.Search.PendingConnect() || s.Search.Status != SearchLoading {
		t.Fatalf("mid-switch DetachForRebind broke stale guard: stale=%v pending=%v status=%v", s.Search.Stale, s.Search.PendingConnect(), s.Search.Status)
	}
	if !s.Search.Artist.Switching || s.Search.Artist.DisplayInclude() != domain.ArtistIncludeAlbums || !s.Search.Artist.pendingConnect {
		t.Fatalf("mid-shelf-switch DetachForRebind broke artist switching: switching=%v display=%q pending=%v", s.Search.Artist.Switching, s.Search.Artist.DisplayInclude(), s.Search.Artist.pendingConnect)
	}
	if s.HookTests["h1"].Running {
		t.Fatal("DetachForRebind left HookTests[h1].Running stuck true")
	}
	if s.tracksRead["job-unfinished"] || s.Search.Album.read["alb-job-unfinished"] {
		t.Fatal("DetachForRebind left unfinished tracksRead/album.read markers stuck")
	}

	// Rebind onto c2: both JP search and "singles" page 0 resume automatically;
	// cloud action while !AccountsConfirmed() is blocked and draft stays open.
	s.Rebind(c2)
	s.MoreArtist() // must NOT paginate old shelf's NextOffset=25 into singles!
	s.UploadCloudRecord(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-1"}, false, nil)
	if s.Cloud == nil {
		t.Fatal("blocked cloud action dropped user's open Cloud dialog draft")
	}
	if s.Cloud.Pending["submit"] {
		t.Fatal("blocked cloud action unexpectedly marked Pending[submit]=true before accounts reconfirmed")
	}
	if cloudPostCalls.Load() != 0 {
		t.Fatalf("cloud upload fired before accounts reconfirmed: %d", cloudPostCalls.Load())
	}

	th.Until(func() bool {
		return !s.Search.Stale &&
			s.Search.Status == SearchReady &&
			s.Search.Result != nil &&
			s.Search.Result.Albums != nil &&
			len(s.Search.Result.Albums.Items) == 1 &&
			s.Search.Result.Albums.Items[0].Name == "JP タイトル" &&
			singlesCalls.Load() > 0 &&
			!s.Search.Artist.Switching &&
			s.Search.Artist.LoadedInclude == domain.ArtistIncludeSingles &&
			len(s.Search.Artist.Albums.Items) == 1 &&
			s.Search.Artist.Albums.Items[0].ID == "s-1"
	})
	if cloudPostCalls.Load() != 0 {
		t.Fatalf("cloud upload asynchronously fired before accounts reconfirmed: %d", cloudPostCalls.Load())
	}
	if singlesBadOff.Load() != 0 {
		t.Fatalf("MoreArtist leaked old shelf NextOffset into singles shelf (%d bad requests)", singlesBadOff.Load())
	}
}
