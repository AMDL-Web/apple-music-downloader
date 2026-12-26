package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestTrackStateShowsRepairingALACDuringSaving(t *testing.T) {
	t.Parallel()
	ic, text, active := stateLabel(&domain.JobItem{
		Status:        domain.ItemSaving,
		StatusMessage: "repairing ALAC",
	})
	if !active || ic != icBolt || text != locales.TrackStateRepairingALAC() {
		t.Fatalf("stateLabel(repairing ALAC) = (ic==bolt:%v, %q, %v), want (true, %q, true)",
			ic == icBolt, text, active, locales.TrackStateRepairingALAC())
	}
}

func TestAlbumRepairALACButtonShowsPendingThenErrorAndWarnToasts(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var mode atomic.Int32 // 0 = failed 502, 1 = no_match
	release := make(chan struct{})
	var reqCount atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/library/albums/alb-r/repair-alac", func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		if n == 1 {
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		if mode.Load() == 0 {
			_ = json.NewEncoder(w).Encode(client.RecordALACRepairResult{
				Repaired: 0,
				Skipped:  0,
				Failed:   2,
				Items: []client.RecordALACRepairItem{
					{SongID: "s1", Status: "error", Error: "alacrepair: remote HTTP 503: reference service temporarily unavailable"},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(client.RecordALACRepairResult{
			Repaired: 0,
			Skipped:  1,
			Failed:   0,
			Items: []client.RecordALACRepairItem{
				{SongID: "s1", Status: "not_found", Reason: "not_found"},
			},
		})
	})
	mux.HandleFunc("/api/v1/library/albums/alb-r", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "alb-r", "name": "Fate/stay night", "storefront": "cn",
			"tracks": []map[string]any{{
				"song_id": "s1", "name": "Unite", "audio_state": "done",
				"files": []map[string]any{{
					"slot": "main", "audio_state": "done", "file_size": 12345, "sample_rate": 44100,
					"alac_damage": map[string]any{"damaged_escape_frames": 2, "frame_indices": []int{10, 20}},
				}},
			}},
		})
	})
	mux.HandleFunc("/api/v1/downloads/job-r", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.DownloadDetail{
			Job: domain.Job{
				ID: "job-r", Type: "album", Status: domain.JobCompleted,
				ResourceKind: domain.ResourceAlbum, ResourceID: "alb-r",
				Title: "Fate/stay night", TotalItems: 1, CompletedItems: 1,
				Input: "https://music.apple.com/cn/album/fate/alb-r",
			},
			Items: []domain.JobItem{{
				ID: "it-1", JobID: "job-r", Index: 1, AdamID: "s1",
				Status: domain.ItemCompleted, SampleRate: 44100,
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{10, 20}},
			}},
		})
	})
	mux.HandleFunc("/api/v1/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"config": map[string]any{
				"download": map[string]any{
					"check_integrity":            true,
					"alac_repair_remote_enabled": true,
					"alac_repair_remote_url":     "https://repair.example.com",
				},
			},
		})
	})
	mux.HandleFunc("/api/v1/downloads/job-r/events", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	queue := make(chan func(), 64)
	post := func(fn func()) { queue <- fn }
	su, _ := fakeSetup(post)
	a := &App{
		Store:        store.New(post, nil),
		Art:          artwork.New(post),
		Settings:     remoteSettings(),
		Act:          &fakeActions{},
		Theme:        "dark",
		Setup:        su,
		FlatBackdrop: true,
	}
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	a.Store.Connect(c)
	defer a.Store.Close()
	a.Store.Config.Values = map[string]any{
		"download": map[string]any{
			"check_integrity":            true,
			"alac_repair_remote_enabled": true,
			"alac_repair_remote_url":     "https://repair.example.com",
		},
	}

	job := domain.Job{
		ID: "job-r", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-r",
		Title: "Fate/stay night", TotalItems: 1, CompletedItems: 1,
		Input: "https://music.apple.com/cn/album/fate/alb-r",
	}
	a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job}})
	a.Store.DetailID = "job-r"
	a.Screen = ScreenAlbum
	a.Store.Search.Album = store.AlbumPage{
		ID:     "alb-r",
		Status: store.SearchReady,
		Hit:    client.SearchHit{Type: "album", ID: "alb-r", Name: "Fate/stay night", URL: job.Input},
		Run: store.PageRun{
			Key: "album:alb-r:job-r:completed",
			OK:  true,
			ALACDamage: map[string]client.RecordFileDamage{
				"s1": {SampleRate: 44100, Damage: &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{10, 20}}},
			},
		},
	}

	tt := ui.NewTester(a.View, 1280, 820)
	drain := func(cond func() bool) {
		t.Helper()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			for {
				select {
				case fn := <-queue:
					fn()
					a.Sync()
				default:
					goto doneDrain
				}
			}
		doneDrain:
			tt.Frame()
			if cond() {
				return
			}
			select {
			case fn := <-queue:
				fn()
				a.Sync()
			case <-timer.C:
				t.Fatalf("timed out waiting for UI condition; notice=%+v", a.Store.Notice)
			}
		}
	}

	a.Sync()
	tt.Frame()

	// Click Repair ALAC -> immediately shows NoticePending toast & button switches to Repairing…
	if err := tt.Click(locales.ActionRepairALAC()); err != nil {
		t.Fatalf("Click(%q): %v (texts=%q)", locales.ActionRepairALAC(), err, tt.Texts())
	}
	tt.Frame()

	if a.Store.Notice.Kind != store.NoticePending || a.Store.Notice.Error || a.Store.Notice.Text != locales.AlacRepairStarting() {
		t.Fatalf("start notice = %+v, want NoticePending %q", a.Store.Notice, locales.AlacRepairStarting())
	}
	if !tt.HasText(locales.ActionRepairingALAC()) {
		t.Fatalf("expected busy button label %q while request in flight", locales.ActionRepairingALAC())
	}

	// Unblock first response (failed=2 with HTTP 503) -> NoticeError with real error, NOT no-match.
	close(release)
	drain(func() bool { return a.sig.albumRepairingID.Peek() == "" && a.Store.Notice.Kind == store.NoticeError })
	if a.Store.Notice.Kind != store.NoticeError || !a.Store.Notice.Error || !strings.Contains(a.Store.Notice.Text, "HTTP 503") {
		t.Fatalf("failed notice = %+v, want NoticeError containing HTTP 503", a.Store.Notice)
	}

	// Second click with true no-match (repaired=0, failed=0) -> NoticeWarn, NOT green OK.
	mode.Store(1)
	if err := tt.Click(locales.ActionRepairALAC()); err != nil {
		t.Fatalf("second Click(%q): %v", locales.ActionRepairALAC(), err)
	}
	drain(func() bool { return a.sig.albumRepairingID.Peek() == "" && a.Store.Notice.Kind == store.NoticeWarn })
	if a.Store.Notice.Kind != store.NoticeWarn || a.Store.Notice.Error || a.Store.Notice.Text != locales.AlacRepairNoMatch() {
		t.Fatalf("no-match notice = %+v, want NoticeWarn %q", a.Store.Notice, locales.AlacRepairNoMatch())
	}
}
