package shell

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/domain"
)

func testJob(id, resourceID string, status domain.JobStatus) *store.Job {
	return &store.Job{
		Job: domain.Job{
			ID:           id,
			Type:         "album",
			Title:        "Album " + id,
			ArtistName:   "Artist",
			ResourceKind: "album",
			ResourceID:   resourceID,
			Status:       status,
			TotalItems:   1,
			FailedItems:  1,
			Error:        "download failed",
		},
	}
}

func TestWindowsNotificationsReuseSingleIDAndSerializeBurst(t *testing.T) {
	t.Parallel()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	delivered := make(chan notifyRequest, 8)
	var inFlight atomic.Int32
	var maxConcurrent atomic.Int32

	s := newShell(Options{
		Notify:  func() bool { return true },
		OpenJob: func(string) {},
	}, "windows")
	s.notificationsSupported = func() bool { return true }
	s.deliverNotification = func(ctx context.Context, req notifyRequest) error {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		if req.jobID == "job-1" {
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		delivered <- req
		return nil
	}
	defer s.Close()

	// First failed job starts delivering and holds the worker open.
	s.JobFinished(testJob("job-1", "", domain.JobFailed))
	<-firstStarted

	// A burst of distinct failed/completed jobs while the first is in flight
	// must coalesce onto the single Windows notification ID instead of spawning
	// one goroutine or temporary tray icon per job.
	for i := 2; i <= 40; i++ {
		status := domain.JobFailed
		resID := ""
		if i%5 == 0 {
			status = domain.JobCompleted
			resID = fmt.Sprintf("alb-%d", i)
		}
		s.JobFinished(testJob(fmt.Sprintf("job-%d", i), resID, status))
	}
	close(releaseFirst)

	var got []notifyRequest
	for range 2 {
		select {
		case req := <-delivered:
			got = append(got, req)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for notifications; got %d", len(got))
		}
	}

	if maxConcurrent.Load() != 1 {
		t.Fatalf("max concurrent deliveries = %d, want 1", maxConcurrent.Load())
	}
	if len(got) != 2 {
		t.Fatalf("delivered %d notifications, want 2 (in-flight + coalesced latest)", len(got))
	}
	for i, req := range got {
		if req.opts.ID != windowsDownloadNotificationID {
			t.Errorf("delivery[%d].ID = %q, want %q", i, req.opts.ID, windowsDownloadNotificationID)
		}
		if len(req.opts.Image) == 0 {
			t.Errorf("delivery[%d] missing Windows notification icon", i)
		}
	}
	if got[0].jobID != "job-1" || got[1].jobID != "job-40" {
		t.Fatalf("delivered job IDs = [%q, %q], want [job-1, job-40]", got[0].jobID, got[1].jobID)
	}
}

func TestNonWindowsNotificationsKeepDistinctIDsAndCapQueue(t *testing.T) {
	t.Parallel()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	delivered := make(chan notifyRequest, maxPendingNotifications+4)

	s := newShell(Options{
		Notify:  func() bool { return true },
		OpenJob: func(string) {},
	}, "darwin")
	s.notificationsSupported = func() bool { return true }
	s.deliverNotification = func(ctx context.Context, req notifyRequest) error {
		if req.jobID == "job-0" {
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		delivered <- req
		return nil
	}
	defer s.Close()

	s.JobFinished(testJob("job-0", "res-0", domain.JobCompleted))
	<-firstStarted

	// Flood past maxPendingNotifications to verify bounded saturation.
	totalQueued := maxPendingNotifications + 10
	for i := 1; i <= totalQueued; i++ {
		s.JobFinished(testJob(fmt.Sprintf("job-%d", i), fmt.Sprintf("res-%d", i), domain.JobFailed))
	}
	close(releaseFirst)

	wantCount := 1 + maxPendingNotifications
	var got []notifyRequest
	for range wantCount {
		select {
		case req := <-delivered:
			got = append(got, req)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for notifications; got %d/%d", len(got), wantCount)
		}
	}

	if got[0].opts.ID != "album:res-0/completed" {
		t.Fatalf("first ID = %q, want album:res-0/completed", got[0].opts.ID)
	}
	if got[1].opts.ID != fmt.Sprintf("album:res-%d/failed", 11) {
		t.Fatalf("oldest retained queued ID = %q, want album:res-11/failed", got[1].opts.ID)
	}
	if got[len(got)-1].opts.ID != fmt.Sprintf("album:res-%d/failed", totalQueued) {
		t.Fatalf("newest retained queued ID = %q, want album:res-%d/failed", got[len(got)-1].opts.ID, totalQueued)
	}
}

func TestCloseCancelsInFlightAndClearsBeforeTrayDestroy(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	var mu sync.Mutex
	var events []string
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	s := newShell(Options{
		Notify:  func() bool { return true },
		OpenJob: func(string) {},
	}, "windows")
	s.notificationsSupported = func() bool { return true }
	s.deliverNotification = func(ctx context.Context, req notifyRequest) error {
		close(started)
		<-ctx.Done()
		record("worker_canceled")
		return ctx.Err()
	}
	s.clearNotifications = func() { record("clear_notifications") }
	s.destroyTray = func() { record("destroy_tray") }
	s.offClick = func() { record("off_click") }

	s.JobFinished(testJob("job-1", "res-1", domain.JobFailed))
	<-started

	// Close must cancel the in-flight notification, wait for the worker to exit,
	// clear active notifications, and only then destroy the permanent tray icon.
	s.Close()
	// Repeated Close and post-Close JobFinished/ClearNotifications must be safe no-ops.
	s.Close()
	s.JobFinished(testJob("job-2", "res-2", domain.JobFailed))
	s.ClearNotifications()

	mu.Lock()
	defer mu.Unlock()
	want := []string{"worker_canceled", "off_click", "clear_notifications", "destroy_tray"}
	if len(events) != len(want) {
		t.Fatalf("close order = %v, want %v", events, want)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("close order[%d] = %q, want %q (full: %v)", i, events[i], want[i], events)
		}
	}
}

func TestClearNotificationsDropsPendingAndPreservesClickRouting(t *testing.T) {
	t.Parallel()

	delivered := make(chan notifyRequest, 4)
	var opened, closed []string

	s := newShell(Options{
		Notify:  func() bool { return true },
		OpenJob: func(id string) { opened = append(opened, id) },
	}, "darwin")
	s.notificationsSupported = func() bool { return true }
	s.deliverNotification = func(ctx context.Context, req notifyRequest) error {
		delivered <- req
		return nil
	}
	s.closeNotification = func(id string) { closed = append(closed, id) }
	var clearCount int
	s.clearNotifications = func() { clearCount++ }
	defer s.Close()

	s.JobFinished(testJob("job-42", "res-42", domain.JobCompleted))
	req := <-delivered

	// Simulates macOS OnDidBecomeActive clearing Notification Center before the
	// asynchronous notification-click callback runs on the main loop.
	s.ClearNotifications()
	if clearCount != 1 {
		t.Fatalf("clearCount = %d, want 1", clearCount)
	}
	// Calling ClearNotifications again with no new notification is a no-op.
	s.ClearNotifications()
	if clearCount != 1 {
		t.Fatalf("second clearCount = %d, want 1", clearCount)
	}

	s.handleNotificationClick(req.opts.ID)
	if len(opened) != 1 || opened[0] != "job-42" {
		t.Fatalf("opened = %v, want [job-42]", opened)
	}
	if len(closed) != 1 || closed[0] != "album:res-42/completed" {
		t.Fatalf("closed = %v, want [album:res-42/completed]", closed)
	}
}

func TestClearNotificationsCancelsInFlightAndDropsQueued(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	canceled := make(chan struct{})
	var deliveredCount atomic.Int32

	s := newShell(Options{
		Notify:  func() bool { return true },
		OpenJob: func(string) {},
	}, "windows")
	s.notificationsSupported = func() bool { return true }
	s.deliverNotification = func(ctx context.Context, req notifyRequest) error {
		deliveredCount.Add(1)
		close(started)
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	}
	var clearCount atomic.Int32
	s.clearNotifications = func() { clearCount.Add(1) }
	defer s.Close()

	s.JobFinished(testJob("job-1", "res-1", domain.JobFailed))
	<-started
	s.JobFinished(testJob("job-2", "res-2", domain.JobFailed))

	s.ClearNotifications()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight notification cancellation")
	}
	if clearCount.Load() != 1 {
		t.Fatalf("clearCount = %d, want 1", clearCount.Load())
	}
	// Ensure the queued second notification was dropped and never delivered.
	s.Close()
	if deliveredCount.Load() != 1 {
		t.Fatalf("deliveredCount = %d, want 1", deliveredCount.Load())
	}
}
