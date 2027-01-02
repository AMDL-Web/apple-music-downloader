package ui

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestRunningAlbumCoverageBeforeProjection(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "album"}
	r := store.Record{Ref: ref, ReleaseTrackCount: 12, Rollup: domain.Rollup{TracksWanted: 1}}
	a.Store.SeedQueue([]store.Record{r})
	j := &store.Job{Job: domain.Job{ID: "run", Type: "album", ResourceKind: ref.Kind, ResourceID: ref.ID, Status: domain.JobRunning, TotalItems: 1}, Progress: 0.5}
	if bar, _ := a.jobAlbum(j); bar.Live != 0.5/12 || a.jobCount(j) != "0/12 · 4%" {
		t.Fatalf("selected track before overview upsert: %+v, %q", bar, a.jobCount(j))
	}
	r.TracksDone = 1
	a.Store.SeedQueue([]store.Record{r})
	if bar, _ := a.jobAlbum(j); bar.Live != 1.0/12 {
		t.Fatalf("already saved track counted twice: %+v", bar)
	}

	r.TracksWanted = 2
	a.Store.SeedQueue([]store.Record{r})
	j.TotalItems, j.CompletedItems, j.Progress = 2, 1, 0.75
	assertLive := func(want float64) {
		t.Helper()
		p, ok := a.queueCoverage(j)
		bar, _ := a.jobAlbum(j)
		if !ok || math.Abs(p.InFlight-want) > 1e-9 || math.Abs(bar.Live-(1+want)/12) > 1e-9 || p.TracksDone != 1 || j.TotalItems != 2 {
			t.Fatalf("in-flight want %v, coverage %+v, bar %+v", want, p, bar)
		}
	}
	assertLive(0.5)
	j.Items = []domain.JobItem{
		{AdamID: "one", Slot: domain.SlotMain, Status: domain.ItemCompleted},
		{AdamID: "two", Slot: domain.SlotMain, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.5}},
		{AdamID: "two", Slot: "aac", Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.8}},
		{AdamID: "one", Slot: "lyrics", Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.9}},
	}
	j.TotalItems = len(j.Items)
	p, ok := a.queueCoverage(j)
	if !ok || math.Abs(p.InFlight-0.45) > 1e-9 {
		t.Fatalf("main audio only: %+v", p)
	}
	j.Items = nil
	j.Progress = 0.9
	j.TotalItems = 2
	j.CompletedItems = 0
	assertLive(1)
	j.Status = domain.JobCompleted
	assertLive(0)
}

func TestAlbumCoverageAcrossSidebarAndTray(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, total := range []int{12, 0} {
		a, _ := newTestApp(remoteSettings())
		a.Screen = ScreenQueue
		now := time.Now()
		half := 0.5
		running := func(id string) domain.Job {
			return domain.Job{
				ID: id, Type: "album", Title: id, ArtistName: "Artist", ResourceKind: domain.ResourceAlbum, ResourceID: id,
				Status: domain.JobRunning, TotalItems: 1, Progress: &half, CreatedAt: now, StartedAt: &now,
				AlbumProgress: &domain.AlbumProgress{ReleaseTrackCount: total, TracksWanted: 1, InFlight: 0.5},
			}
		}
		a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{running("focus")}, StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1}})
		a.Sync()
		side, main, mini := locales.SidebarTracksProgress(0, 12), locales.DetailFinishedCount(0, 12), "0/12 · 4%"
		if total == 0 {
			side, main, mini = "0/—", "0/—", "0/—"
		}
		tt := stillTester(a.View, 1280, 900)
		tt.Frame()
		if texts := tt.Texts(); !slices.Contains(texts, side) || slices.Contains(texts, locales.SidebarTracksProgress(0, 1)) {
			t.Errorf("sidebar want %q: %q", side, texts)
		}
		tt.Close()
		a, act := newTestApp(remoteSettings())
		a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{running("focus"), running("mini")}, StatusCounts: domain.JobStatusCounts{Running: 2, Total: 2}})
		a.Store.FocusNow("focus")
		a.Sync()
		a.Act = &panelWindow{fakeActions: act, shown: 460}
		a.PanelOpened()
		panel := stillTester(a.Panel, PanelWidth, 600)
		panel.Frame()
		texts := slices.Clone(panel.Texts())
		if at := slices.Index(texts, main); at >= 0 {
			texts = slices.Delete(texts, at, at+1)
		} else {
			t.Errorf("panel primary missing %q: %q", main, texts)
		}
		if !slices.Contains(texts, mini) || slices.Contains(texts, "0/1 · 50%") {
			t.Errorf("panel want %q and %q: %q", main, mini, texts)
		}
		panel.Close()
		a.PanelClosed()
	}
}
