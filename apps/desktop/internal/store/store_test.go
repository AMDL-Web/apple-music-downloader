package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/progress"
)

type recorder struct {
	finished []string
	batches  []BatchSummary
}

func (r *recorder) BatchFinished(sum BatchSummary) {
	r.batches = append(r.batches, sum)
	if sum.SingleJob != nil {
		r.finished = append(r.finished, sum.SingleJob.ID+":"+string(sum.SingleJob.Status))
		return
	}
	r.finished = append(r.finished, fmt.Sprintf("batch:ok=%d,fail=%d,tracks=%d", sum.CompletedJobs, sum.FailedJobs, sum.TracksDownloaded))
}

// newTestStore has no client, so it starts no goroutines: the apply methods
// run as the UI thread would run them.
func newTestStore(t *testing.T) (*Store, *recorder) {
	t.Helper()
	rec := &recorder{}
	s := New(func(fn func()) { fn() }, rec)
	return s, rec
}

func at(min int) time.Time { return time.Date(2026, 10, 30, 10, min, 0, 0, time.Local) }

func TestSnapshotAndFeedKeepBackendOrder(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	// A batch submitted together shares created_at and lists in submission order.
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "b1", CreatedAt: at(5)}, {ID: "b2", CreatedAt: at(5)}, {ID: "old", CreatedAt: at(1), Status: domain.JobCompleted},
	}, StatusCounts: domain.JobStatusCounts{Completed: 1, Queued: 2, Total: 3}})
	s.applyMessage(domain.DownloadFeedMessage{Type: "download_upserted", Job: &domain.Job{ID: "new", CreatedAt: at(9), Status: domain.JobQueued},
		StatusCounts: domain.JobStatusCounts{Completed: 1, Queued: 3, Total: 4}})
	var ids []string
	for _, j := range s.Jobs {
		ids = append(ids, j.ID)
	}
	if fmt.Sprint(ids) != "[new b1 b2 old]" {
		t.Errorf("order %v", ids)
	}
	if s.Count(TabActive) != 3 || s.Count(TabAll) != 4 {
		t.Errorf("counts %+v", s.Counts)
	}
	s.applyMessage(domain.DownloadFeedMessage{Type: "download_deleted", JobID: "b1"})
	if s.Job("b1") != nil || len(s.Jobs) != 3 {
		t.Error("deleted job still listed")
	}
}

func TestNotifiesOnlyRunsSeenUnfinished(t *testing.T) {
	t.Parallel()
	s, rec := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "done-before", Status: domain.JobCompleted}, {ID: "run", Status: domain.JobRunning},
	}})
	upsert := func(id string, st domain.JobStatus) {
		s.applyMessage(domain.DownloadFeedMessage{Type: "download_upserted", Job: &domain.Job{ID: id, Status: st}})
	}
	upsert("done-before", domain.JobCompleted) // a late motion-cover update of a finished job
	upsert("run", domain.JobCompleted)
	upsert("run", domain.JobCompleted) // the same state again
	// A per-job lifecycle event can carry the end before the feed does.
	s.applyEvent("run", domain.Event{ID: 99, Type: domain.EventJobFinished, Payload: mustJSON(domain.Job{ID: "run", Status: domain.JobCompleted})})
	upsert("run", domain.JobQueued) // retried: a new run
	upsert("run", domain.JobFailed)
	upsert("cancelled", domain.JobRunning)
	upsert("cancelled", domain.JobCancelled)
	if want := "[run:completed run:failed]"; fmt.Sprint(rec.finished) != want {
		t.Errorf("notified %v, want %s", rec.finished, want)
	}
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestEventsOlderThanSnapshotOnlyLog(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{{ID: "j", Status: domain.JobRunning, TotalItems: 1}}})
	s.applyDetail("j", client.DownloadDetail{
		Job:         domain.Job{ID: "j", Status: domain.JobRunning, TotalItems: 1},
		Items:       []domain.JobItem{{ID: "i", Index: 1, Status: domain.ItemDecrypting, Progress: domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.5}}},
		EventCursor: 10,
	})
	old := domain.JobItem{ID: "i", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.2}}
	s.applyEvent("j", domain.Event{ID: 5, ItemID: "i", Type: domain.EventItemProgress, Payload: mustJSON(old)})
	if got := s.Job("j").Items[0].Status; got != domain.ItemDecrypting {
		t.Fatalf("history overwrote the snapshot: status %s", got)
	}
	done := domain.JobItem{ID: "i", Index: 1, Status: domain.ItemCompleted, FileSize: 41_000_000}
	s.applyEvent("j", domain.Event{ID: 11, ItemID: "i", Type: domain.EventItemCompleted, Payload: mustJSON(done)})
	j := s.Job("j")
	if j.Items[0].Status != domain.ItemCompleted || math.Abs(j.Progress-1) > 1e-9 {
		t.Fatalf("item %+v, progress %v", j.Items[0], j.Progress)
	}
	if len(j.Activity) != 1 || j.Activity[0].Text != "Track 1 saved · 41.0 MB" {
		t.Errorf("activity %+v", j.Activity)
	}
}

func TestNowPrefersEarliestProgressRunningJobAndManualFocus(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	early, mid, late := at(1), at(4), at(7)
	// 1. When all running jobs are at 0%, pick the earliest-started job
	// (matching backend FIFO claimSeq priority) rather than the newest 0% job.
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "a", Status: domain.JobRunning, StartedAt: &early, CreatedAt: at(9), TotalItems: 10},
		{ID: "b", Status: domain.JobRunning, StartedAt: &mid, CreatedAt: at(5), TotalItems: 10},
		{ID: "c", Status: domain.JobRunning, StartedAt: &late, CreatedAt: at(0), TotalItems: 10},
		{ID: "q", Status: domain.JobQueued, CreatedAt: at(10)},
	}})
	if n := s.Now(); n == nil || n.ID != "a" {
		t.Fatalf("all 0%%: now = %v, want a (earliest started)", n)
	}

	// 2. If "a" stays at 0% while "b" gains real progress first, Now switches to "b".
	progB := 0.25
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job:  &domain.Job{ID: "b", Status: domain.JobRunning, StartedAt: &mid, CreatedAt: at(5), TotalItems: 10, CompletedItems: 2, Progress: &progB},
	})
	if n := s.Now(); n == nil || n.ID != "b" {
		t.Fatalf("b gained progress first: now = %v, want b", n)
	}

	// 3. When "a" later gets progress too, Hero stays stably on "b" (no thrashing).
	progA := 0.10
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job:  &domain.Job{ID: "a", Status: domain.JobRunning, StartedAt: &early, CreatedAt: at(9), TotalItems: 10, CompletedItems: 1, Progress: &progA},
	})
	if n := s.Now(); n == nil || n.ID != "b" {
		t.Fatalf("a gained progress second: now = %v, want stable b", n)
	}

	// 4. Manual FocusNow / StepNow overrides auto selection across running jobs.
	s.FocusNow("c")
	if n := s.Now(); n == nil || n.ID != "c" {
		t.Fatalf("after FocusNow(c): now = %v, want c", n)
	}
	s.StepNow(1) // wraps c -> a
	if n := s.Now(); n == nil || n.ID != "a" {
		t.Fatalf("after StepNow(+1): now = %v, want a", n)
	}
	s.StepNow(-1) // wraps a -> c
	if n := s.Now(); n == nil || n.ID != "c" {
		t.Fatalf("after StepNow(-1): now = %v, want c", n)
	}

	// 5. Once pinned job "c" finishes, Now falls back cleanly to earliest progressing job ("b").
	fin := at(20)
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job:  &domain.Job{ID: "c", Status: domain.JobCompleted, StartedAt: &late, FinishedAt: &fin, CreatedAt: at(0), TotalItems: 10, CompletedItems: 10},
	})
	if n := s.Now(); n == nil || n.ID != "b" {
		t.Fatalf("after pinned job finished: now = %v, want b", n)
	}
}

func TestRunningJobsOrdersByStartTimeAscending(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	t1, t2, t3 := at(1), at(2), at(3)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "r3", Status: domain.JobRunning, StartedAt: &t3, CreatedAt: at(30)},
		{ID: "r2", Status: domain.JobRunning, StartedAt: &t2, CreatedAt: at(20)},
		{ID: "r1", Status: domain.JobRunning, StartedAt: &t1, CreatedAt: at(10)},
		{ID: "q1", Status: domain.JobQueued, CreatedAt: at(40)},
	}})
	run := s.RunningJobs()
	want := []string{"r1", "r2", "r3"}
	if len(run) != len(want) {
		t.Fatalf("RunningJobs() len = %d, want %d", len(run), len(want))
	}
	for i, w := range want {
		if run[i].ID != w {
			t.Fatalf("RunningJobs()[%d] = %q, want %q (oldest started first)", i, run[i].ID, w)
		}
	}
}

func TestSummaryCountsToday(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.now = func() time.Time { return at(30) }
	yesterday, today := at(30).Add(-24*time.Hour), at(2)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "r", Status: domain.JobRunning, TotalItems: 4, CompletedItems: 1, SkippedItems: 1},
		{ID: "f1", Status: domain.JobFailed, FinishedAt: &today},
		{ID: "f0", Status: domain.JobFailed, FinishedAt: &yesterday},
		{ID: "q", Status: domain.JobQueued},
	}})
	sum := s.Summary()
	if sum.Running != 1 || sum.Queued != 1 || sum.TracksDone != 2 || sum.TracksTotal != 4 || sum.FailedToday != 1 {
		t.Errorf("summary %+v", sum)
	}
	if math.Abs(sum.Progress-0.5) > 1e-9 {
		t.Errorf("progress %v, want 0.5 from the counters", sum.Progress)
	}
}

// An album downloaded five times is one finished download: the hero, the
// cover row and today's counts take each record once, by its latest run.
func TestARecordDownloadedAgainCountsOnce(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.now = func() time.Time { return at(30) }
	var runs []domain.Job
	for i := range 5 {
		done := at(i + 1)
		runs = append(runs, domain.Job{ID: fmt.Sprintf("a%d", i), Status: domain.JobCompleted, FinishedAt: &done, CompletedItems: 10,
			ResourceKind: domain.ResourceAlbum, ResourceID: "1"})
	}
	st := at(7)
	runs = append(runs, domain.Job{ID: "st", Type: "station", Status: domain.JobCompleted, FinishedAt: &st, CompletedItems: 3})
	s.ApplySnapshot(client.DownloadList{Downloads: runs})
	finished := s.Finished()
	if len(finished) != 2 || finished[0].ID != "st" || finished[1].ID != "a4" {
		ids := []string{}
		for _, j := range finished {
			ids = append(ids, j.ID)
		}
		t.Errorf("finished %v, want the station then the album's latest run", ids)
	}
	if sum := s.Summary(); sum.CompletedToday != 2 || sum.TracksToday != 13 {
		t.Errorf("today: %d downloads, %d tracks, want 2 and 13", sum.CompletedToday, sum.TracksToday)
	}
}

func TestFindLinksAndRunningMatch(t *testing.T) {
	t.Parallel()
	text := "IGOR https://music.apple.com/us/album/igor/1463409338, and\nhttps://music.apple.com/cn/album/1858184006 again https://music.apple.com/us/album/igor/1463409338"
	links := FindLinks(text)
	if fmt.Sprint(links) != "[https://music.apple.com/us/album/igor/1463409338 https://music.apple.com/cn/album/1858184006]" {
		t.Fatalf("links %q", links)
	}
	s, _ := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "j", Status: domain.JobRunning, Input: "https://music.apple.com/cn/album/x/1858184006?i=1858184010"},
	}})
	l := &Link{State: LinkReady, Lookup: client.Lookup{Type: "album", ID: "1858184006"}}
	if j := s.Running(l); j == nil || j.ID != "j" {
		t.Errorf("running = %v", j)
	}
	l.Lookup.ID = "1463409338"
	if s.Running(l) != nil {
		t.Error("an album nobody downloads matched")
	}
}

func TestItemEventsRecountTracks(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	stale := domain.Job{ID: "j", Status: domain.JobRunning, TotalItems: 2}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{stale}})
	s.applyDetail("j", client.DownloadDetail{
		Job:         stale,
		Items:       []domain.JobItem{{ID: "a", Index: 1, Status: domain.ItemDownloading}, {ID: "b", Index: 2, Status: domain.ItemDownloading}},
		EventCursor: 10,
	})
	// Item events carry only the track; the job's counters must follow it.
	s.applyEvent("j", domain.Event{ID: 11, ItemID: "a", Type: domain.EventItemCompleted, Payload: mustJSON(domain.JobItem{ID: "a", Index: 1, Status: domain.ItemCompleted})})
	s.applyEvent("j", domain.Event{ID: 12, ItemID: "b", Type: domain.EventItemFailed, Payload: mustJSON(domain.JobItem{ID: "b", Index: 2, Status: domain.ItemFailed})})
	j := s.Job("j")
	if j.CompletedItems != 1 || j.FailedItems != 1 || j.Done() != 1 {
		t.Fatalf("counters completed=%d failed=%d done=%d, want 1, 1, 1", j.CompletedItems, j.FailedItems, j.Done())
	}
}

// AVG SPEED was empty until the first track finished, because only finished
// tracks' file sizes counted: the bytes of tracks still downloading count too,
// and a finished track counts once, by its file size.
func TestAvgSpeedCountsTracksStillDownloading(t *testing.T) {
	t.Parallel()
	started := at(0)
	j := &Job{Job: domain.Job{ID: "j", Status: domain.JobRunning, StartedAt: &started}}
	j.Items = []domain.JobItem{
		{ID: "a", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.5, DownloadBytes: 30 << 20}},
		{ID: "b", Index: 2, Status: domain.ItemDecrypting, Progress: domain.ItemProgress{Download: 1, DownloadBytes: 20 << 20}},
	}
	if got, want := j.AvgSpeed(started.Add(10*time.Second)), float64(5<<20); got != want {
		t.Fatalf("avg speed with nothing finished = %v, want %v", got, want)
	}
	// Track b finishes: its file size replaces its download bytes.
	j.Items[1] = domain.JobItem{ID: "b", Index: 2, Status: domain.ItemCompleted, FileSize: 21 << 20, Progress: domain.ItemProgress{Download: 1, DownloadBytes: 20 << 20}}
	if got, want := j.AvgSpeed(started.Add(10*time.Second)), float64(51<<20)/10; got != want {
		t.Fatalf("avg speed after one finished = %v, want %v", got, want)
	}
}

// A track working through the finish phase must not reset the time-left
// estimate: Left showed "—" for the whole of a job's second half because every
// finished track stepped the job's progress back and the estimate began again.
func TestRemainingSurvivesTracksFinishing(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	now := at(0)
	s.SetClock(func() time.Time { return now })
	job := domain.Job{ID: "j", Status: domain.JobRunning, TotalItems: 2}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job}})
	got := domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1}
	remuxed := got
	remuxed.Remuxed = true
	verified := remuxed
	verified.Verified = true
	tagged := verified
	tagged.Tagged = true
	s.applyDetail("j", client.DownloadDetail{Job: job, EventCursor: 1, Items: []domain.JobItem{
		{ID: "a", Index: 1, Status: domain.ItemRemuxing, Progress: got},
		{ID: "b", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true}},
	}})
	finish := []domain.JobItem{
		{ID: "a", Index: 1, Status: domain.ItemSaving, Progress: remuxed},
		{ID: "a", Index: 1, Status: domain.ItemSaving, Progress: verified},
		{ID: "a", Index: 1, Status: domain.ItemTagging, Progress: verified},
		{ID: "a", Index: 1, Status: domain.ItemTagging, Progress: tagged},
		{ID: "a", Index: 1, Status: domain.ItemCompleted, Progress: tagged},
	}
	id := int64(1)
	send := func(it domain.JobItem) {
		id++
		s.applyEvent("j", domain.Event{ID: id, ItemID: it.ID, Type: domain.EventItemProgress, Payload: mustJSON(it)})
	}
	for step := 1; step <= 12; step++ {
		now = at(0).Add(time.Duration(step) * 2 * time.Second)
		send(domain.JobItem{ID: "b", Index: 2, Status: domain.ItemDownloading,
			Progress: domain.ItemProgress{Resolved: true, Download: float64(step) / 14}})
		if step <= len(finish) {
			send(finish[step-1])
		}
		if r := s.Job("j").Remaining; step >= 3 && r <= 0 {
			t.Fatalf("step %d: no time left estimate while progress rises (progress %.3f)", step, s.Job("j").Progress)
		}
	}
}

func TestRemainingTracksDecryptBottleneckAndAgesOnStall(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	now := at(0)
	s.now = func() time.Time { return now }
	const total = 20
	job := domain.Job{ID: "j", Status: domain.JobRunning, TotalItems: total}
	items := make([]domain.JobItem, total)
	for i := range items {
		items[i] = domain.JobItem{
			ID:       fmt.Sprintf("t%d", i+1),
			Index:    i + 1,
			Status:   domain.ItemWaitingDecrypt,
			Progress: domain.ItemProgress{Resolved: true, Download: 1},
		}
	}
	s.applyDetail("j", client.DownloadDetail{Job: job, EventCursor: 1, Items: items})
	doneProg := domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, Remuxed: true, Verified: true, Tagged: true, Saved: true}
	var id int64 = 1
	for i := range 6 {
		now = at(0).Add(time.Duration(i+1) * 2 * time.Second) // 1 track every 2s -> 14 tracks left = 28s at t=12s
		id++
		it := domain.JobItem{ID: fmt.Sprintf("t%d", i+1), Index: i + 1, Status: domain.ItemCompleted, Progress: doneProg}
		s.applyEvent("j", domain.Event{ID: id, ItemID: it.ID, Type: domain.EventItemProgress, Payload: mustJSON(it)})
	}
	j := s.Job("j")
	if got := j.RemainingAt(now); got < 26*time.Second || got > 30*time.Second {
		t.Fatalf("decrypt-bound remaining at 6/20 = %v, want ~28s", got)
	}
	if aged := j.RemainingAt(now.Add(12 * time.Second)); aged <= j.RemainingAt(now) {
		t.Fatalf("stalled remaining did not age upward: %v <= %v", aged, j.RemainingAt(now))
	}
	if expired := j.RemainingAt(now.Add(progress.RateWindow + time.Second)); expired != 0 {
		t.Fatalf("remaining after full stall window = %v, want 0", expired)
	}
}

// A running job's speed shows a new figure at most every two seconds,
// whatever arrives meanwhile, so it does not jump with each track's burst.
func TestTheShownSpeedHoldsItsFigureAWhile(t *testing.T) {
	t.Parallel()
	start := at(0)
	j := &Job{Job: domain.Job{Status: domain.JobRunning, StartedAt: &start}, Items: []domain.JobItem{{Status: domain.ItemDownloading}}}
	j.Items[0].Progress.DownloadBytes = 10 << 20
	first := j.ShownSpeed(start.Add(10 * time.Second))
	if first <= 0 {
		t.Fatalf("a job 10 MB in shows speed %v", first)
	}
	j.Items[0].Progress.DownloadBytes = 30 << 20
	if got := j.ShownSpeed(start.Add(11 * time.Second)); got != first {
		t.Errorf("a second on, a burst of 20 MB moved the speed from %v to %v", first, got)
	}
	if got := j.ShownSpeed(start.Add(12 * time.Second)); got == first {
		t.Errorf("two seconds on, the speed still shows %v", got)
	}
}

// A job's activity lists each event once, newest first, however the live
// stream and a replay from its start arrive: a live follower that saw the
// last tracks and the finish ends with the job, and the replay the album
// page starts then brings every event again, oldest first.
func TestActivityListsEachEventOnceNewestFirst(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{{ID: "j", Status: domain.JobRunning, TotalItems: 3}}})
	saved := func(id int64, index int, sec int) domain.Event {
		it := domain.JobItem{ID: fmt.Sprint("i", index), Index: index, Status: domain.ItemCompleted}
		return domain.Event{ID: id, ItemID: it.ID, Type: domain.EventItemCompleted, CreatedAt: at(0).Add(time.Duration(sec) * time.Second), Payload: mustJSON(it)}
	}
	queued := domain.Event{ID: 1, Type: domain.EventJobQueued, CreatedAt: at(0), Payload: mustJSON(domain.Job{ID: "j", Status: domain.JobQueued})}
	finished := domain.Event{ID: 9, Type: domain.EventJobFinished, CreatedAt: at(0).Add(43 * time.Second), Payload: mustJSON(domain.Job{ID: "j", Status: domain.JobCompleted})}
	live := []domain.Event{saved(7, 2, 42), saved(8, 3, 43), finished}
	replay := []domain.Event{queued, saved(5, 1, 39), saved(7, 2, 42), saved(8, 3, 43), finished}
	for _, e := range live {
		s.applyEvent("j", e)
	}
	for _, e := range replay {
		s.applyEvent("j", e)
	}
	var got []string
	for _, a := range s.Job("j").Activity {
		got = append(got, a.Text)
	}
	want := []string{"Finished", "Track 3 saved", "Track 2 saved", "Track 1 saved", "Queued"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("activity %q, want %q", got, want)
	}
}

// A run of one song is not the album its link names, whatever the record
// says: with the album's record never made, or removed, the album link
// pasted while the song's run is queued is still ready to add.
func TestASongRunIsNotItsAlbumLinkRunning(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "j", Type: "song", Status: domain.JobQueued, Input: "https://music.apple.com/cn/album/x/1782838884?i=1782838897"},
	}})
	album := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "1782838884"}
	for _, c := range []struct {
		name string
		mark *domain.ResourceMark
		gone bool
	}{
		{"no record", nil, false},
		{"record removed", &domain.ResourceMark{Kind: album.Kind, ID: album.ID, State: domain.RecordComplete, WantedAll: true}, true},
	} {
		if c.gone {
			s.Records.gone[album] = true
		}
		l := &Link{State: LinkReady, Lookup: client.Lookup{Type: "album", ID: album.ID, TrackCount: 5, Resource: c.mark}}
		if j := s.Running(l); j != nil {
			t.Errorf("%s: the album link is running %s, the run of one of its songs, want it ready", c.name, j.ID)
		}
	}
}

// A run of an album record that wants only the songs added one by one does
// not hold the album: its link and its hit offer the add, which the backend
// accepts, and a run of the whole album still holds them.
func TestASongsRunLeavesItsAlbumToAdd(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "j", Type: "album", Status: domain.JobRunning, Input: "https://music.apple.com/cn/album/x/1858184006"},
	}})
	song := &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "1858184006", State: domain.RecordNone, TracksWanted: 1, ActiveJobID: "j"}
	l := &Link{State: LinkReady, Lookup: client.Lookup{Type: "album", ID: "1858184006", TrackCount: 5, Resource: song}}
	if j := s.Running(l); j != nil {
		t.Errorf("the album link of a one-song record is running %s, want it ready", j.ID)
	}
	hit := client.SearchHit{Type: "album", ID: "1858184006", TrackCount: 5, Resource: song}
	if m, _ := s.HitMark(hit); m != MarkPartial {
		t.Errorf("the album hit of a one-song record reads %v, want partial", m)
	}
	whole := *song
	whole.WantedAll, whole.TracksWanted = true, 5
	l.Lookup.Resource, hit.Resource = &whole, &whole
	if j := s.Running(l); j == nil || j.ID != "j" {
		t.Errorf("the album link of a whole-album run is running %v, want j", j)
	}
	if m, id := s.HitMark(hit); m != MarkActive || id != "j" {
		t.Errorf("the album hit of a whole-album run reads %v %q, want active j", m, id)
	}
}

func TestDecodeFeedResourceAcceptsRawJSONAndTypedRecords(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"id":"123","name":"Test Album","artist_name":"Artist","state":"partial","tracks_done":2,"tracks_wanted":10}`)
	r, ok := decodeFeedResource(domain.DownloadFeedMessage{
		Type:         "resource_updated",
		ResourceKind: domain.ResourceAlbum,
		ResourceID:   "123",
		Resource:     raw,
	})
	if !ok || r.Ref.ID != "123" || r.Name != "Test Album" || r.TracksDone != 2 {
		t.Fatalf("raw decode = (%+v, %v)", r, ok)
	}
	r2, ok := decodeFeedResource(domain.DownloadFeedMessage{
		Type:         "resource_updated",
		ResourceKind: domain.ResourcePlaylist,
		ResourceID:   "pl.1",
		Resource:     client.PlaylistRecord{ID: "pl.1", Name: "Mix"},
	})
	if !ok || r2.Ref.Kind != domain.ResourcePlaylist || r2.Name != "Mix" {
		t.Fatalf("typed decode = (%+v, %v)", r2, ok)
	}
}

func TestDerivedListCachesInvalidateOnMutations(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{
		{ID: "j1", Status: domain.JobCompleted, FinishedAt: &now, CompletedItems: 5},
		{ID: "j2", Status: domain.JobQueued, CreatedAt: now, TotalItems: 3},
	}})
	f1 := s.Finished()
	f2 := s.Finished()
	if len(f1) != 1 || &f1[0] != &f2[0] {
		t.Fatalf("expected cached Finished slice across unchanged reads")
	}
	q1 := s.Queued()
	q2 := s.Queued()
	if len(q1) != 1 || &q1[0] != &q2[0] {
		t.Fatalf("expected cached Queued slice across unchanged reads")
	}
	if sum := s.Summary(); sum.Queued != 1 || sum.CompletedToday != 1 || sum.TracksToday != 5 {
		t.Fatalf("unexpected initial summary: %+v", sum)
	}
	// Feed upsert transitions j2 to completed and invalidates every derived cache in O(1).
	s.ApplyMessage(domain.DownloadFeedMessage{
		Type: "download_upserted",
		Job:  &domain.Job{ID: "j2", Status: domain.JobCompleted, CreatedAt: now, FinishedAt: &now, TotalItems: 3, CompletedItems: 3},
	})
	if got := s.Finished(); len(got) != 2 {
		t.Fatalf("Finished after upsert = %d, want 2", len(got))
	}
	if got := s.Queued(); len(got) != 0 {
		t.Fatalf("Queued after upsert = %d, want 0", len(got))
	}
	if sum := s.Summary(); sum.Queued != 0 || sum.CompletedToday != 2 || sum.TracksToday != 8 {
		t.Fatalf("unexpected summary after upsert: %+v", sum)
	}
	// Midnight rollover invalidates Summary even when jobsVer is unchanged.
	nextDay := now.Add(24 * time.Hour)
	s.SetClock(func() time.Time { return nextDay })
	if sum := s.Summary(); sum.CompletedToday != 0 || sum.TracksToday != 0 {
		t.Fatalf("Summary did not roll over at midnight: %+v", sum)
	}
	// Manual test-only in-place mutation invalidates via InvalidateJobs.
	s.byID["j2"].Status = domain.JobRunning
	s.InvalidateJobs()
	if got := s.Now(); got == nil || got.ID != "j2" {
		t.Fatalf("Now after InvalidateJobs = %v, want j2", got)
	}
	if got := s.Finished(); len(got) != 1 {
		t.Fatalf("Finished after InvalidateJobs = %d, want 1", len(got))
	}
}

// WatchAccounts uses SetQuietPost so periodic polls that return the exact same
// account list do not trigger redundant full-window redraws.
func TestWatchAccountsSkipsRedrawWhenUnchanged(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	accounts := []client.Account{{ID: "a", Region: "us", Default: true, Enabled: true}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/accounts":
			mu.Lock()
			resp := struct {
				Accounts []client.Account `json:"accounts"`
			}{Accounts: accounts}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	quietCh := make(chan func() bool, 8)
	s := New(func(fn func()) { fn() }, nil)
	s.SetQuietPost(func(fn func() bool) { quietCh <- fn })
	clock := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return clock })

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.client = c
	s.ctx, s.cancel = context.WithCancel(context.Background())
	t.Cleanup(func() { s.cancel() })

	poll := func() bool {
		t.Helper()
		s.WatchAccounts()
		select {
		case fn := <-quietCh:
			return fn()
		case <-time.After(5 * time.Second):
			t.Fatal("WatchAccounts never delivered")
			return false
		}
	}

	if !poll() {
		t.Fatalf("first WatchAccounts poll reported no change; want redraw")
	}
	clock = clock.Add(ServerEvery + time.Second)
	if poll() {
		t.Errorf("second identical WatchAccounts poll requested redraw; want no redraw")
	}
	mu.Lock()
	accounts = append(accounts, client.Account{ID: "b", Region: "jp", Position: 1, Enabled: true})
	mu.Unlock()
	clock = clock.Add(ServerEvery + time.Second)
	if !poll() {
		t.Errorf("changed WatchAccounts poll skipped redraw; want redraw")
	}
}

func TestFindLinksExtractsAndNormalizesISRC(t *testing.T) {
	t.Parallel()
	got := FindLinks("Try ISRC:us-ug1-19-01472, https://music.apple.com/us/album/igor/1463409338, isrc:USUG11901472 and isrc:JP:JPP302300157.")
	want := []string{
		"isrc:USUG11901472",
		"https://music.apple.com/us/album/igor/1463409338",
		"isrc:jp:JPP302300157",
	}
	if len(got) != len(want) {
		t.Fatalf("FindLinks = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("FindLinks[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if bad := FindLinks("isrc:bad isrc:12345"); len(bad) != 0 {
		t.Fatalf("FindLinks accepted invalid ISRC: %v", bad)
	}
}

func TestOmniboxStandaloneISRCEntersSearchWhileBatchesStayLinks(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)

	// Single standalone isrc: -> search mode, not link preview.
	s.SetOmniText("  isrc:USUM71703861 \n")
	if len(s.Omni.Links) != 0 {
		t.Fatalf("standalone ISRC Links = %d, want 0", len(s.Omni.Links))
	}
	if got := s.Omni.Query(); got != "isrc:USUM71703861" {
		t.Fatalf("standalone ISRC Query() = %q, want %q", got, "isrc:USUM71703861")
	}
	if term, long := SearchTerm(s.Omni.Text, len(s.Omni.Links) > 0); term != "isrc:USUM71703861" || long {
		t.Fatalf("SearchTerm = (%q, %v), want (%q, false)", term, long, "isrc:USUM71703861")
	}

	s.SetOmniText("isrc:jp:JPP302300157")
	if len(s.Omni.Links) != 0 || s.Omni.Query() != "isrc:jp:JPP302300157" {
		t.Fatalf("storefront ISRC: Links=%d Query=%q", len(s.Omni.Links), s.Omni.Query())
	}

	// Two ISRCs -> batch link mode.
	s.SetOmniText("isrc:USUM71703861\nisrc:TWK970300503")
	if len(s.Omni.Links) != 2 || s.Omni.Query() != "" {
		t.Fatalf("two ISRCs: Links=%d Query=%q, want 2 links and empty query", len(s.Omni.Links), s.Omni.Query())
	}

	// Mixed ISRC + Apple Music URL -> batch link mode.
	s.SetOmniText("isrc:USUM71703861 https://music.apple.com/us/album/igor/1463409338")
	if len(s.Omni.Links) != 2 || s.Omni.Query() != "" {
		t.Fatalf("mixed ISRC + URL: Links=%d Query=%q, want 2 links and empty query", len(s.Omni.Links), s.Omni.Query())
	}
}

// Cold-start per-job detail at cursor 11 arriving before the initial feed
// snapshot at cursor 10 must NOT reject the initial snapshot: snapshotIn and
// Loaded must still become true while job-a keeps its newer cursor-11 state.
func TestColdStartDetailAheadOfInitialSnapshotStillMarksLoaded(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.applyDetail("job-a", client.DownloadDetail{
		Job:         domain.Job{ID: "job-a", Status: domain.JobCompleted},
		EventCursor: 11,
	})
	if s.snapshotIn || s.Loaded {
		t.Fatalf("precondition failed: snapshotIn=%v Loaded=%v before initial snapshot", s.snapshotIn, s.Loaded)
	}

	s.ApplySnapshot(client.DownloadList{
		EventCursor:  10,
		Total:        2,
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Total: 2},
		Downloads: []domain.Job{
			{ID: "job-a", Status: domain.JobRunning},
			{ID: "job-b", Status: domain.JobQueued},
		},
	})
	if !s.snapshotIn {
		t.Fatalf("initial snapshot at cursor 10 was rejected after cold-start detail cursor 11")
	}
	if j := s.Job("job-a"); j == nil || j.Status != domain.JobCompleted {
		t.Fatalf("job-a rolled back by older initial snapshot: %+v", j)
	}
	if j := s.Job("job-b"); j == nil || j.Status != domain.JobQueued {
		t.Fatalf("job-b missing from initial snapshot: %+v", j)
	}
	if s.Counts.Total != 2 || s.Counts.Completed != 1 || s.Counts.Queued != 1 || s.Counts.Running != 0 {
		t.Fatalf("Counts after initial snapshot merge = %+v, want {Queued:1 Completed:1 Total:2}", s.Counts)
	}
}

// End-to-end FollowFeed cold-start regression: per-job detail at cursor 11
// arrives before the initial GET /downloads snapshot at cursor 10; once the
// initial snapshot and SSE replay event 11 arrive, snapshotIn and Loaded both
// become true while job-a stays completed.
func TestColdStartFollowFeedDetailAheadMarksLoaded(t *testing.T) {
	t.Parallel()
	allowInit := make(chan struct{})
	initHit := make(chan struct{})
	var initOnce sync.Once
	event11Sent := make(chan struct{})
	var evOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/downloads":
			initOnce.Do(func() { close(initHit) })
			select {
			case <-allowInit:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`{"downloads":[{"id":"job-a","status":"running"},{"id":"job-b","status":"queued"}],"event_cursor":10,"total":2,"status_counts":{"running":1,"queued":1,"total":2}}`))
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("id: 11\ndata: {\"type\":\"download_upserted\",\"event_id\":11,\"job\":{\"id\":\"job-a\",\"status\":\"completed\"},\"status_counts\":{\"queued\":1,\"completed\":1,\"total\":2}}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			evOnce.Do(func() { close(event11Sent) })
			<-r.Context().Done()
		case "/api/v1/queue/counts":
			_, _ = w.Write([]byte(`{"active":1,"done":1,"failed":0}`))
		case "/api/v1/queue":
			_, _ = w.Write([]byte(`{"rows":[],"total":0,"has_more":false}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	var (
		mu       sync.Mutex
		s        *Store
		loadedCh = make(chan struct{})
		loadOnce sync.Once
	)
	runUI := func(fn func()) {
		mu.Lock()
		defer mu.Unlock()
		fn()
		if s != nil && s.snapshotIn && s.Loaded {
			loadOnce.Do(func() { close(loadedCh) })
		}
	}
	s = New(runUI, nil)
	defer func() { runUI(func() { s.Close() }) }()

	runUI(func() { s.Connect(c) })

	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-initHit:
	case <-timer.C:
		t.Fatalf("timed out waiting for initial GET /downloads")
	}

	// Cold-start detail arrives at cursor 11 before initial snapshot cursor 10.
	runUI(func() {
		s.applyDetail("job-a", client.DownloadDetail{
			Job:         domain.Job{ID: "job-a", Status: domain.JobCompleted},
			EventCursor: 11,
		})
	})

	// Release initial snapshot (cursor 10) and wait for SSE event 11 + Loaded.
	close(allowInit)
	select {
	case <-event11Sent:
	case <-timer.C:
		t.Fatalf("timed out waiting for SSE event 11")
	}
	select {
	case <-loadedCh:
	case <-timer.C:
		t.Fatalf("timed out waiting for snapshotIn && Loaded after cold-start detail cursor 11")
	}

	runUI(func() {
		if !s.snapshotIn || !s.Loaded {
			t.Fatalf("expected snapshotIn=true Loaded=true, got snapshotIn=%v Loaded=%v", s.snapshotIn, s.Loaded)
		}
		if j := s.Job("job-a"); j == nil || j.Status != domain.JobCompleted {
			t.Fatalf("job-a = %+v, want completed", j)
		}
		if j := s.Job("job-b"); j == nil || j.Status != domain.JobQueued {
			t.Fatalf("job-b = %+v, want queued", j)
		}
	})
}

// Regression tests for R7 snapshot/detail cursor invariants:
//  1. Recovery snapshot at cursor 8 deleting job-b must keep deletedCursor so a
//     late cursor-7 429 retry snapshot cannot resurrect job-b or bump Total to 2.
//  2. Detail 9 (ALAC damaged) -> global snapshot 12 (no items) -> detail 11
//     (ALAC repaired) must still update Items/Hooks because 11 > snapshotCursor 9.
//  3. Truncated 200-of-201 snapshot must NOT double-count an out-of-window job
//     whose hook detail advanced stateCursor past the snapshot cursor.
func TestSnapshotDeletedCursorDetailItemsAndTruncatedCounts(t *testing.T) {
	t.Parallel()

	t.Run("recovery deletion blocks late older retry snapshot", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestStore(t)
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  6,
			Total:        2,
			StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
			Downloads: []domain.Job{
				{ID: "job-a", Status: domain.JobQueued},
				{ID: "job-b", Status: domain.JobQueued},
			},
		})
		if !s.ApplyRecoverySnapshot(client.DownloadList{
			EventCursor:  8,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-a", Status: domain.JobQueued}},
		}) {
			t.Fatalf("recovery snapshot 8 unexpectedly rejected")
		}
		// Late cursor-7 429 retry snapshot still includes deleted job-b.
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  7,
			Total:        2,
			StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
			Downloads: []domain.Job{
				{ID: "job-a", Status: domain.JobQueued},
				{ID: "job-b", Status: domain.JobQueued},
			},
		})
		if s.Job("job-b") != nil {
			t.Fatalf("late snapshot 7 resurrected deleted job-b: %+v", s.Job("job-b"))
		}
		if len(s.Jobs) != 1 || s.Counts.Total != 1 || s.Counts.Queued != 1 {
			t.Fatalf("unexpected jobs/counts after late snapshot 7: len=%d counts=%+v", len(s.Jobs), s.Counts)
		}
	})

	t.Run("detail 11 after global snapshot 12 still updates items beyond cached detail 9", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestStore(t)
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  9,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-alac", Status: domain.JobCompleted}},
		})
		s.applyDetail("job-alac", client.DownloadDetail{
			Job:         domain.Job{ID: "job-alac", Status: domain.JobCompleted},
			EventCursor: 9,
			Items: []domain.JobItem{{
				ID: "it-1", JobID: "job-alac", Index: 1, Status: domain.ItemCompleted,
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{10, 20}},
			}},
		})
		// Global snapshot 12 advances stateCursor to 12 without touching Items.
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  12,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-alac", Status: domain.JobCompleted}},
		})
		// Detail 11 brings repaired ALAC items (11 > snapshotCursor 9).
		s.applyDetail("job-alac", client.DownloadDetail{
			Job:         domain.Job{ID: "job-alac", Status: domain.JobCompleted},
			EventCursor: 11,
			Items: []domain.JobItem{{
				ID: "it-1", JobID: "job-alac", Index: 1, Status: domain.ItemCompleted,
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 2, FrameIndices: []int{10, 20}, RemoteRepaired: true},
			}},
		})
		j := s.Job("job-alac")
		if j == nil || len(j.Items) != 1 || j.Items[0].ALACDamage == nil || !j.Items[0].ALACDamage.RemoteRepaired {
			t.Fatalf("detail 11 failed to update repaired ALAC item after snapshot 12: %+v", j)
		}
	})

	t.Run("truncated 200-of-201 snapshot does not double-count out-of-window detail job", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestStore(t)
		page := make([]domain.Job, 200)
		for i := range page {
			page[i] = domain.Job{ID: fmt.Sprintf("job-%03d", i+1), Status: domain.JobCompleted}
		}
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  10,
			Total:        201,
			StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
			Downloads:    page,
		})
		// Out-of-window job-201 gets a hook detail update at cursor 15.
		s.DetailID = "job-201"
		s.applyDetail("job-201", client.DownloadDetail{
			Job:         domain.Job{ID: "job-201", Status: domain.JobCompleted},
			EventCursor: 15,
			Hooks:       []domain.HookState{{Name: "notify", Status: "succeeded"}},
		})
		// Next paginated snapshot at cursor 12 still returns top 200 of 201.
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  12,
			Total:        201,
			StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
			Downloads:    page,
		})
		if s.Counts.Total != 201 || s.Counts.Completed != 201 {
			t.Fatalf("truncated snapshot double-counted out-of-window job: counts=%+v, want Total=201 Completed=201", s.Counts)
		}
		if s.Job("job-201") == nil || s.DetailID != "job-201" {
			t.Fatalf("open out-of-window DetailID was lost on truncated snapshot")
		}
	})

	t.Run("R8 #1: detail 9 -> SSE 12 item completed -> late detail 11 does not roll item back", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestStore(t)
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  9,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-it", Status: domain.JobRunning}},
		})
		s.applyDetail("job-it", client.DownloadDetail{
			Job:         domain.Job{ID: "job-it", Status: domain.JobRunning},
			EventCursor: 9,
			Items:       []domain.JobItem{{ID: "it-1", JobID: "job-it", Index: 1, Status: domain.ItemDownloading}},
		})
		// Per-job SSE event 12 completes track it-1.
		s.applyEvent("job-it", domain.Event{
			ID:      12,
			JobID:   "job-it",
			ItemID:  "it-1",
			Type:    domain.EventItemCompleted,
			Payload: mustJSON(domain.JobItem{ID: "it-1", JobID: "job-it", Index: 1, Status: domain.ItemCompleted}),
		})
		// Late detail 11 still shows it-1 downloading; must NOT roll it-1 back.
		s.applyDetail("job-it", client.DownloadDetail{
			Job:         domain.Job{ID: "job-it", Status: domain.JobRunning},
			EventCursor: 11,
			Items:       []domain.JobItem{{ID: "it-1", JobID: "job-it", Index: 1, Status: domain.ItemDownloading}},
		})
		j := s.Job("job-it")
		if j == nil || len(j.Items) != 1 || j.Items[0].Status != domain.ItemCompleted {
			t.Fatalf("late detail 11 rolled item back from SSE 12 completed: %+v", j)
		}
	})

	t.Run("R8 #2: recovery snapshot 15 (200/202) blocks late snapshot 12 (200/201)", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestStore(t)
		page15 := make([]domain.Job, 200)
		page15[0] = domain.Job{ID: "job-new-202", Status: domain.JobQueued}
		for i := 1; i < 200; i++ {
			page15[i] = domain.Job{ID: fmt.Sprintf("job-%03d", i), Status: domain.JobCompleted}
		}
		if !s.ApplyRecoverySnapshot(client.DownloadList{
			EventCursor:  15,
			Total:        202,
			StatusCounts: domain.JobStatusCounts{Queued: 1, Completed: 201, Total: 202},
			Downloads:    page15,
		}) {
			t.Fatalf("recovery snapshot 15 rejected")
		}
		page12 := make([]domain.Job, 200)
		for i := range page12 {
			page12[i] = domain.Job{ID: fmt.Sprintf("job-%03d", i+1), Status: domain.JobCompleted}
		}
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  12,
			Total:        201,
			StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
			Downloads:    page12,
		})
		if s.Job("job-new-202") == nil || s.Counts.Total != 202 || s.Counts.Queued != 1 {
			t.Fatalf("late snapshot 12 dropped job-new-202 or rolled back Total: job=%v counts=%+v", s.Job("job-new-202"), s.Counts)
		}
	})

	t.Run("R8 #3: recovery snapshot 9 with only A blocks late snapshot 8 from introducing unseen deleted B", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestStore(t)
		if !s.ApplyRecoverySnapshot(client.DownloadList{
			EventCursor:  9,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-a", Status: domain.JobQueued}},
		}) {
			t.Fatalf("recovery snapshot 9 rejected")
		}
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  8,
			Total:        2,
			StatusCounts: domain.JobStatusCounts{Queued: 2, Total: 2},
			Downloads: []domain.Job{
				{ID: "job-a", Status: domain.JobQueued},
				{ID: "job-b-never-cached", Status: domain.JobQueued},
			},
		})
		if s.Job("job-b-never-cached") != nil || len(s.Jobs) != 1 || s.Counts.Total != 1 {
			t.Fatalf("late snapshot 8 introduced deleted unseen job-b: len=%d counts=%+v", len(s.Jobs), s.Counts)
		}
	})

	t.Run("R9 #1: same-cursor progress message (EventID == feedCursor) updates job progress", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestStore(t)
		p10, p60 := 0.10, 0.60
		s.ApplySnapshot(client.DownloadList{
			EventCursor:  10,
			Total:        1,
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
			Downloads:    []domain.Job{{ID: "job-prog", Status: domain.JobRunning, Progress: &p10}},
		})
		s.ApplyMessage(domain.DownloadFeedMessage{
			Type:         "download_upserted",
			EventID:      10,
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
			Job:          &domain.Job{ID: "job-prog", Status: domain.JobRunning, Progress: &p60},
		})
		j := s.Job("job-prog")
		if j == nil || j.Job.Progress == nil || *j.Job.Progress != 0.60 {
			t.Fatalf("same-cursor EventID 10 progress tick was dropped: got %+v", j)
		}
	})

	t.Run("R9 #2: out-of-window download_deleted at EventID 11 still removes DetailID after truncated snapshot 12", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestStore(t)
		s.applyDetail("job-201", client.DownloadDetail{
			Job:         domain.Job{ID: "job-201", Status: domain.JobCompleted},
			EventCursor: 10,
		})
		s.DetailID = "job-201"
		page := make([]domain.Job, 200)
		for i := range page {
			page[i] = domain.Job{ID: fmt.Sprintf("job-%03d", i+1), Status: domain.JobCompleted}
		}
		if !s.ApplyRecoverySnapshot(client.DownloadList{
			EventCursor:  12,
			Total:        201,
			StatusCounts: domain.JobStatusCounts{Completed: 201, Total: 201},
			Downloads:    page,
		}) {
			t.Fatalf("truncated recovery snapshot 12 rejected")
		}
		if s.DetailID != "job-201" || s.Job("job-201") == nil {
			t.Fatalf("precondition failed: open out-of-window DetailID not kept")
		}
		// Late delete event 11 for job-201 must still remove job-201 and clear DetailID
		// without rolling back cursor-12 StatusCounts.
		s.ApplyMessage(domain.DownloadFeedMessage{
			Type:         "download_deleted",
			EventID:      11,
			JobID:        "job-201",
			StatusCounts: domain.JobStatusCounts{Completed: 200, Total: 200},
		})
		if s.Job("job-201") != nil || s.DetailID != "" {
			t.Fatalf("out-of-window download_deleted at EventID 11 was swallowed: job=%v detailID=%q", s.Job("job-201"), s.DetailID)
		}
	})
}

func TestStoreQueueOrderMatchesPriorityFirstClaimOrder(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ordA, ordM, ordN, ordResumed := int64(100), int64(200), int64(300), int64(400)
	s.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Queued: 4, Total: 4},
		Downloads: []domain.Job{
			{ID: "A", Status: domain.JobQueued, Priority: domain.PriorityAuto, QueueOrder: &ordA, CreatedAt: now},
			{ID: "M", Status: domain.JobQueued, Priority: domain.PriorityAuto, QueueOrder: &ordM, CreatedAt: now.Add(time.Second)},
			{ID: "N", Status: domain.JobQueued, Priority: domain.PriorityManual, QueueOrder: &ordN, CreatedAt: now.Add(2 * time.Second)},
			{ID: "R", Status: domain.JobQueued, Priority: domain.PriorityNow, QueueOrder: &ordResumed, CreatedAt: now.Add(3 * time.Second)},
		},
	})
	q := s.Queued()
	got := make([]string, len(q))
	for i, j := range q {
		got[i] = j.ID
	}
	want := []string{"R", "N", "A", "M"}
	if !slices.Equal(got, want) {
		t.Fatalf("Store.Queued() = %v, want %v (priority ASC, queue_order ASC)", got, want)
	}
}
