package ui

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// Public ATDD acceptance tests for Desktop UI Option B album task unification
// and smooth legacy hook editing compatibility.
func TestPartialAlbumQueueShowsAlbumIdentityAndWholeAlbumCount(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "j-partial", Type: "album", Status: domain.JobCompleted,
			Title: "SCIENCE FICTION", ArtistName: "Hikaru Utada",
			ResourceKind: domain.ResourceAlbum, ResourceID: "1736889999",
			TotalItems: 1, CompletedItems: 1, CreatedAt: now, StartedAt: &now, FinishedAt: &now,
		}},
	})
	a.Store.Job("j-partial").Items = []domain.JobItem{{
		ID: "it-1", JobID: "j-partial", Index: 1, AdamID: "1736889901", Title: "One Last Kiss",
		Status: domain.ItemCompleted, FileSize: 88_500_000,
	}}
	a.Store.SeedQueue([]store.Record{{
		Ref:               domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "1736889999"},
		Name:              "SCIENCE FICTION",
		By:                "Hikaru Utada",
		ResolvedAt:        true,
		WantedAll:         false,
		ReleaseTrackCount: 26,
		ActivityAt:        now,
		Rollup:            domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}})
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	texts := tt.Texts()
	if !tt.HasText("SCIENCE FICTION") {
		t.Errorf("queue missing album title SCIENCE FICTION: %q", texts)
	}
	if tt.HasText("One Last Kiss") {
		t.Errorf("queue masqueraded partial album as single track title One Last Kiss: %q", texts)
	}
	if !tt.HasText("1/26") {
		t.Errorf("queue row missing whole-album partial count 1/26: %q", texts)
	}
	if tt.HasText(locales.QueueStatusDone()) {
		t.Errorf("partial album (1/26) should not display Done pill in queue: %q", texts)
	}
}

func TestSingleTrackReleaseStillShowsDoneInQueue(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "j-single-rel", Type: "album", Status: domain.JobCompleted,
			Title: "One Last Kiss - Single", ArtistName: "Hikaru Utada",
			ResourceKind: domain.ResourceAlbum, ResourceID: "1555000001",
			TotalItems: 1, CompletedItems: 1, CreatedAt: now, StartedAt: &now, FinishedAt: &now,
		}},
	})
	a.Store.SeedQueue([]store.Record{{
		Ref:               domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "1555000001"},
		Name:              "One Last Kiss - Single",
		By:                "Hikaru Utada",
		ResolvedAt:        true,
		WantedAll:         false,
		ReleaseTrackCount: 1,
		ActivityAt:        now,
		Rollup:            domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}})
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("1/1") {
		t.Errorf("1-track single release missing 1/1 count: %q", tt.Texts())
	}
	if !tt.HasText(locales.QueueStatusDone()) {
		t.Errorf("1-track single release should display Done pill: %q", tt.Texts())
	}
}

func TestHookEditorOmitsLegacyTypesForNewAndPreservesThemOnEdit(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	presets := []client.HookPreset{{
		ID: "ntfy", Name: "ntfy", Kind: "notify",
		Fields: []client.HookField{{Key: "topic", Label: "Topic"}},
	}}

	t.Run("new_hook_omits_legacy_types", func(t *testing.T) {
		a, run := demoOver(t, map[string]http.HandlerFunc{
			"GET /api/v1/hooks": func(w http.ResponseWriter, _ *http.Request) {
				testkit.Reply(w, http.StatusOK, client.Hooks{Enabled: true})
			},
			"GET /api/v1/hooks/presets": func(w http.ResponseWriter, _ *http.Request) {
				testkit.Reply(w, http.StatusOK, map[string]any{"presets": presets})
			},
		})
		a.GoSettings("hooks")
		tt := stillTester(a.View, 1280, 900)
		defer tt.Close()
		run(func() bool { return a.Store.Server.Hooks != nil && a.Store.Server.HookPresets != nil })
		for range 4 {
			tt.Frame()
		}
		if err := tt.Click("ntfy"); err != nil {
			t.Fatalf("open new hook ntfy: %v in %q", err, tt.Texts())
		}
		tt.Frame()
		if tt.HasText(locales.HookTypeSongs()) || tt.HasText(locales.HookTypeArtists()) {
			t.Errorf("new hook editor still offers legacy Songs/Artists types: %q", tt.Texts())
		}
	})

	t.Run("edit_legacy_hook_preserves_filter", func(t *testing.T) {
		var (
			mu    sync.Mutex
			saved []string
			entry = client.HookEntry{
				Name:     "legacy-ntfy",
				Enabled:  true,
				Type:     "webhook",
				Preset:   "ntfy",
				Origin:   "https://ntfy.sh",
				Events:   []string{"job_finished"},
				JobTypes: []string{"song"},
				Revision: "rev-1",
			}
		)
		a, run := demoOver(t, map[string]http.HandlerFunc{
			"GET /api/v1/hooks": func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				e := entry
				mu.Unlock()
				testkit.Reply(w, http.StatusOK, client.Hooks{Enabled: true, Entries: []client.HookEntry{e}})
			},
			"GET /api/v1/hooks/presets": func(w http.ResponseWriter, _ *http.Request) {
				testkit.Reply(w, http.StatusOK, map[string]any{"presets": presets})
			},
			"PUT /api/v1/hooks/{name}": func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Events   []string `json:"events"`
					JobTypes []string `json:"job_types"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				saved = slices.Clone(body.JobTypes)
				entry.Events = slices.Clone(body.Events)
				entry.JobTypes = slices.Clone(body.JobTypes)
				entry.Revision = "rev-2"
				e := entry
				mu.Unlock()
				testkit.Reply(w, http.StatusOK, e)
			},
		})
		a.GoSettings("hooks")
		tt := stillTester(a.View, 1280, 900)
		defer tt.Close()
		run(func() bool { return a.Store.Server.Hooks != nil && a.Store.Server.HookPresets != nil })
		for range 4 {
			tt.Frame()
		}
		for _, step := range []string{"More actions for legacy-ntfy", "Edit…", "Failed"} {
			if err := tt.Click(step); err != nil {
				t.Fatalf("edit legacy hook %s: %v in %q", step, err, tt.Texts())
			}
		}
		if err := tt.Click(locales.ActionSave()); err != nil {
			t.Fatalf("save legacy hook: %v", err)
		}
		run(func() bool {
			mu.Lock()
			defer mu.Unlock()
			return saved != nil
		})
		mu.Lock()
		gotSaved := slices.Clone(saved)
		mu.Unlock()
		if !slices.Equal(gotSaved, []string{"song"}) {
			t.Fatalf("saving legacy song hook wrote job_types = %v, want [song] (must not widen to [])", gotSaved)
		}
	})
}
