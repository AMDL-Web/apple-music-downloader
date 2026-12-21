// Layout and frame checks, as the shift tests: the race detector adds
// nothing to them, so they run under make test only.

//go:build !race

package ui

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// seededQueue is the queue of a store without a backend, its lists seeded
// with queueRecords and a station's failed run, its accounts in regions.
func seededQueue(t *testing.T, regions ...string) (*App, *ui.Tester) {
	t.Helper()
	a := seededApp(regions...)
	return a, stillTester(a.View, 1280, 900)
}

// seededApp is seededQueue's App, not yet shown.
func seededApp(regions ...string) *App {
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	s := a.Store
	now := time.Now()
	failedAt := now.Add(-150 * time.Minute)
	s.ApplySnapshot(client.DownloadList{StatusCounts: domain.JobStatusCounts{Failed: 1, Total: 1}, Downloads: []domain.Job{
		{ID: "st", Type: "station", Status: domain.JobFailed, Title: "Chill Radio", Storefront: "jp", TotalItems: 10, CompletedItems: 3,
			FailedItems: 1, Error: "the station ended", CreatedAt: failedAt, UpdatedAt: failedAt, FinishedAt: &failedAt},
	}})
	for i, r := range regions {
		s.Server.Accounts = append(s.Server.Accounts, client.Account{ID: fmt.Sprint("acc", i), Region: r, Default: i == 0, Position: i, Enabled: true, State: "active"})
	}
	s.SeedQueue(queueRecords(now))
	return a
}

// Each row is one record or a station's run, and says its region only
// while the accounts span two regions or more: with one, every row would
// say the same.
func TestQueueRowsTagTheirRegionOnlyAcrossRegions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, tt := seededQueue(t, "us")
	for _, name := range []string{"Orchard Lights", "City Pop Essentials", "Late Bloom", "Tidal Rooms", "Chill Radio"} {
		if n := strings.Count(strings.Join(tt.Texts(), "\n"), name); n != 2 {
			t.Errorf("%q shows %d times in the queue, want one row (its label and its title): %q", name, n, tt.Texts())
		}
	}
	for _, tag := range []string{"US", "JP"} {
		if tt.HasText(tag) {
			t.Errorf("with one region, the rows say %q", tag)
		}
	}

	_, tt = seededQueue(t, "us", "jp")
	for _, tag := range []string{"US", "JP"} {
		if !tt.HasText(tag) {
			t.Errorf("with two regions, no row says %q: %q", tag, tt.Texts())
		}
	}
	for _, want := range []string{"2/5", "Paused", "Failed", "Missing", "2 failed", "1 missing"} {
		if !tt.HasText(want) {
			t.Errorf("no %q in the queue: %q", want, tt.Texts())
		}
	}
}

// The queue's first frame already holds its counts and its rows: the
// store is loaded once they are read, so nothing pops in after it.
func TestTheQueuesFirstFrameHoldsItsCountsAndRows(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	a.Screen = ScreenQueue
	s := a.Store
	run(func() bool { return s.Loaded })
	tt := stillTester(a.View, 1280, 1400)
	first := snapLayout(tt)
	for _, want := range []string{"Done · 2", "Failed · 1", "Earlier", "Tidal Rooms"} {
		if !tt.HasText(want) {
			t.Errorf("the first frame has no %q: %q", want, tt.Texts())
		}
	}
	if s.Queue.Counting() || s.Queue.List(store.TabAll).Status != store.SearchReady {
		t.Errorf("loaded before the queue's reads landed")
	}
	tt.Frame()
	if d := snapLayout(tt).layoutDiffers(first); d != "" {
		t.Errorf("the frame after the first differs: %s", d)
	}
}

// Older paginated station downloads that fell out of the 200-job live feed
// snapshot (s.Job(id) == nil) still render in the queue via QueueList.FindRun.
func TestQueueRendersOlderPaginatedStationRunOutsideFeedSnapshot(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	finishedAt := now.Add(-30 * time.Minute)
	oldStation := domain.Job{
		ID: "st-paginated-old", Type: "station", Status: domain.JobFailed,
		Title: "Midnight Synth Radio", Storefront: "jp",
		TotalItems: 8, CompletedItems: 2, FailedItems: 1,
		Error: "station interrupted", CreatedAt: finishedAt, UpdatedAt: finishedAt, FinishedAt: &finishedAt,
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/downloads": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("resource_kind") == "none" {
				status := r.URL.Query().Get("status")
				if status == "" || strings.Contains(status, string(domain.JobFailed)) {
					testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{oldStation}, Total: 1})
					return
				}
			}
			testkit.Reply(w, http.StatusOK, client.DownloadList{})
		},
	})
	a.Screen = ScreenQueue
	s := a.Store
	run(func() bool { return s.Loaded })
	if s.Job(oldStation.ID) != nil {
		t.Fatalf("expected %q to be absent from the live feed snapshot", oldStation.ID)
	}
	if s.Queue.FindRun(oldStation.ID) == nil {
		t.Fatalf("expected Queue.FindRun(%q) to find the paginated station run", oldStation.ID)
	}

	tt := stillTester(a.View, 1280, 1400)
	if !tt.HasText("Midnight Synth Radio") {
		t.Fatalf("All tab dropped older paginated station run: %q", tt.Texts())
	}
	a.Tab = int(store.TabFailed)
	a.Sync()
	tt.Frame()
	if !tt.HasText("Midnight Synth Radio") {
		t.Fatalf("Failed tab dropped older paginated station run: %q", tt.Texts())
	}
}
