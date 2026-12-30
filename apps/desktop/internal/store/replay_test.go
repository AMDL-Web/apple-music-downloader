package store

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
)

func TestReplayAvailableAndAccounts(t *testing.T) {
	t.Parallel()
	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	t.Cleanup(s.Close)

	if s.ReplayAvailable() {
		t.Fatal("empty store should not report ReplayAvailable")
	}

	s.Server.Accounts = []client.Account{
		{ID: "disabled", Enabled: false, AppleLibrary: true, State: client.AccountActive},
		{ID: "library-off", Enabled: true, AppleLibrary: false, State: client.AccountActive},
		{ID: "needs-login", Enabled: true, AppleLibrary: true, NeedsLogin: true, State: client.AccountActive},
		{ID: "locked", Enabled: true, AppleLibrary: true, Locked: true, State: client.AccountActive},
		{ID: "missing", Enabled: true, AppleLibrary: true, State: client.AccountMissing},
	}
	if s.ReplayAvailable() {
		t.Fatal("ineligible accounts should not report ReplayAvailable")
	}
	if got := s.ReplayAccounts(); len(got) != 0 {
		t.Fatalf("ReplayAccounts = %+v, want empty", got)
	}

	s.Server.Accounts = append(s.Server.Accounts, client.Account{
		ID: "ok-cn", Region: "cn", Enabled: true, AppleLibrary: true, State: client.AccountActive,
	})
	if !s.ReplayAvailable() {
		t.Fatal("active unlocked enabled personal-library account should report ReplayAvailable")
	}
	if got := s.ReplayAccounts(); len(got) != 1 || got[0].ID != "ok-cn" {
		t.Fatalf("ReplayAccounts = %+v, want [ok-cn]", got)
	}
}

func TestReplayStoreLoadsPaginatesAndNotifies(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/downloads":
			_, _ = w.Write([]byte(`{"downloads":[],"total":0,"offset":0,"status_counts":{}}`))
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			<-r.Context().Done()
		case "/api/v1/replay/index":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","items":[{"id":"year-2026","period":"year","year":2026,"default":true}],"years":[2026],"has_all_time":true,"default_period_id":"year-2026","is_end_of_year":false}`))
		case "/api/v1/replay/periods/year-2026":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","id":"year-2026","period":"year","year":2026,"listen_time_in_minutes":4200,"unique_song_count":100,"unique_artist_count":30,"unique_album_count":20,"unique_genre_count":5,"unique_playlist_count":2,"unique_station_count":1,"top_song_count":50,"achieved_milestone_count":2}`))
		case "/api/v1/replay/years/2026/months":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","year":2026,"is_end_of_year":false,"default_month":3,"months":[{"id":"month-2026-3","year":2026,"month":3,"listen_time_in_minutes":500,"unique_song_count":50,"unique_artist_count":15,"unique_album_count":10,"unique_genre_count":3,"unique_playlist_count":1,"unique_station_count":0,"top_song_count":15}]}`))
		case "/api/v1/replay/years/2026/abridged":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","year":2026,"months":[{"id":"month-2026-3","year":2026,"month":3,"listen_time_in_minutes":500,"unique_artist_count":15,"top_songs":[],"top_artists":[],"top_albums":[]}]}`))
		case "/api/v1/replay/years/2026/milestones":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","year":2026,"milestones":[{"id":"ms-1","kind":"total-minutes-listened","status":"achieved","value":"5000","top_artists":[],"top_songs":[],"top_albums":[]}]}`))
		case "/api/v1/replay/periods/year-2026/views/top-songs":
			if r.URL.Query().Get("next") != "" {
				_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","period_id":"year-2026","name":"top-songs","count":2,"items":[{"rank":2,"item":{"id":"s2","type":"songs","name":"Song 2"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","period_id":"year-2026","name":"top-songs","count":2,"items":[{"rank":1,"item":{"id":"s1","type":"songs","name":"Song 1"}}],"next":"/v1/me/music-summaries/year-2026/view/top-songs?offset=1"}`))
		case "/api/v1/replay/periods/year-2026/share-asset":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","period_id":"year-2026","template_url":"https://cdn/{w}x{h}.{f}","url":"https://cdn/1080x1920.png","format":"png","width":1080,"height":1920}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	t.Cleanup(s.Close)

	var revCallbacks atomic.Uint64
	s.SetReplayOnChange(func(rev uint64) { revCallbacks.Store(rev) })

	s.Connect(c)
	s.Server.Accounts = []client.Account{{ID: "a1", Region: "cn", Enabled: true, State: client.AccountActive}}
	_ = s.TakeDirty()

	s.LoadReplayIndex("a1", false)
	th.Until(func() bool { return s.ReplayState().Index.Loaded })
	if s.DirtyMask()&DirtyReplay == 0 || revCallbacks.Load() == 0 {
		t.Fatalf("expected DirtyReplay and revision callback: mask=%#x rev=%d", s.DirtyMask(), revCallbacks.Load())
	}
	if snap := s.ReplayState(); snap.Index.Data == nil || snap.Index.Data.DefaultPeriodID != "year-2026" {
		t.Fatalf("Index = %+v", snap.Index)
	}

	s.LoadReplayPeriod("a1", "year-2026", false)
	s.LoadReplayMonths("a1", 2026, false)
	s.LoadReplayAbridged("a1", 2026, false)
	s.LoadReplayMilestones("a1", 2026, false)
	th.Until(func() bool {
		st := s.ReplayState()
		return st.Period("year-2026").Loaded && st.MonthIndex(2026).Loaded && st.AbridgedYear(2026).Loaded && st.MilestonesYear(2026).Loaded
	})

	// Initial view load, then paginate via Next cursor and verify items append.
	s.LoadReplayView("a1", "year-2026", "top-songs", client.ReplayViewQuery{Limit: 1})
	th.Until(func() bool { return s.ReplayState().View("year-2026", "top-songs").Loaded })
	next := s.ReplayState().View("year-2026", "top-songs").Data.Next
	s.LoadReplayView("a1", "year-2026", "top-songs", client.ReplayViewQuery{Next: next})
	th.Until(func() bool {
		v := s.ReplayState().View("year-2026", "top-songs")
		return !v.LoadingMore && v.Data != nil && len(v.Data.Items) == 2
	})
	if items := s.ReplayState().View("year-2026", "top-songs").Data.Items; items[0].Item.ID != "s1" || items[1].Item.ID != "s2" {
		t.Fatalf("paginated items = %+v", items)
	}

	// Share asset with callback.
	var gotShare client.ReplayShareAsset
	var shareDone atomic.Bool
	s.FetchReplayShareAsset("a1", "year-2026", client.ReplayShareAssetQuery{AssetKind: "yearly-summary"}, func(a client.ReplayShareAsset, err error) {
		if err == nil {
			gotShare = a
		}
		shareDone.Store(true)
	})
	th.Until(func() bool { return shareDone.Load() })
	if gotShare.Width != 1080 || !s.ReplayState().Share.Loaded {
		t.Fatalf("share = %+v, state=%+v", gotShare, s.ReplayState().Share)
	}

	// Switching accounts clears cached state cleanly.
	s.SetReplayAccount("a2")
	if snap := s.ReplayState(); snap.Account != "a2" || snap.Index.Loaded || len(snap.Periods) != 0 {
		t.Fatalf("expected clean reset on account switch: %+v", snap)
	}
}
