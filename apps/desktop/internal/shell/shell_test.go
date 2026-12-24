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

func testSingleBatch(id, resourceID string, status domain.JobStatus) store.BatchSummary {
	j := testJob(id, resourceID, status)
	sum := store.BatchSummary{SingleJob: j}
	if status == domain.JobFailed {
		sum.FailedJobs = 1
	} else {
		sum.CompletedJobs = 1
		sum.TracksDownloaded = j.TotalItems
	}
	return sum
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

	// First failed batch starts delivering and holds the worker open.
	s.BatchFinished(testSingleBatch("job-1", "", domain.JobFailed))
	<-firstStarted

	// A burst of distinct failed/completed batches while the first is in flight
	// must coalesce onto the single Windows notification ID instead of spawning
	// one goroutine or temporary tray icon per batch.
	for i := 2; i <= 40; i++ {
		status := domain.JobFailed
		resID := ""
		if i%5 == 0 {
			status = domain.JobCompleted
			resID = fmt.Sprintf("alb-%d", i)
		}
		s.BatchFinished(testSingleBatch(fmt.Sprintf("job-%d", i), resID, status))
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
		if req.opts.ID != downloadNotificationID {
			t.Errorf("delivery[%d].ID = %q, want %q", i, req.opts.ID, downloadNotificationID)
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

	s.BatchFinished(testSingleBatch("job-0", "res-0", domain.JobCompleted))
	<-firstStarted

	// Flood past maxPendingNotifications to verify bounded saturation.
	totalQueued := maxPendingNotifications + 10
	for i := 1; i <= totalQueued; i++ {
		s.BatchFinished(testSingleBatch(fmt.Sprintf("job-%d", i), fmt.Sprintf("res-%d", i), domain.JobFailed))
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

	s.BatchFinished(testSingleBatch("job-1", "res-1", domain.JobFailed))
	<-started

	// Close must cancel the in-flight notification, wait for the worker to exit,
	// clear active notifications, and only then destroy the permanent tray icon.
	s.Close()
	// Repeated Close and post-Close BatchFinished/ClearNotifications must be safe no-ops.
	s.Close()
	s.BatchFinished(testSingleBatch("job-2", "res-2", domain.JobFailed))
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

	s.BatchFinished(testSingleBatch("job-42", "res-42", domain.JobCompleted))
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

	s.BatchFinished(testSingleBatch("job-1", "res-1", domain.JobFailed))
	<-started
	s.BatchFinished(testSingleBatch("job-2", "res-2", domain.JobFailed))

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

func TestBatchNotificationSummariesAndClickRouting(t *testing.T) {
	t.Parallel()

	delivered := make(chan notifyRequest, 8)
	var openedJobs []string
	var openedQueue int

	s := newShell(Options{
		Notify:    func() bool { return true },
		OpenJob:   func(id string) { openedJobs = append(openedJobs, id) },
		OpenQueue: func() { openedQueue++ },
	}, "darwin")
	s.notificationsSupported = func() bool { return true }
	s.deliverNotification = func(ctx context.Context, req notifyRequest) error {
		delivered <- req
		return nil
	}
	defer s.Close()

	// 1. Multi-song batch (12 single-track jobs): title shows 12 tracks, click opens queue.
	s.BatchFinished(store.BatchSummary{
		CompletedJobs:    12,
		TracksDownloaded: 12,
		Bytes:            120 << 20,
	})
	req1 := <-delivered
	if req1.opts.ID != downloadNotificationID {
		t.Fatalf("multi-job ID = %q, want %q", req1.opts.ID, downloadNotificationID)
	}
	if req1.jobID != "" {
		t.Fatalf("multi-job jobID = %q, want empty", req1.jobID)
	}
	if req1.opts.Title == "" || req1.opts.Body == "" {
		t.Fatalf("multi-job empty title/body: %+v", req1.opts)
	}
	s.handleNotificationClick(req1.opts.ID)
	if openedQueue != 1 || len(openedJobs) != 0 {
		t.Fatalf("multi-job click routed to queue=%d jobs=%v, want queue=1 jobs=[]", openedQueue, openedJobs)
	}

	// 2. Multi-album batch with mixed failures.
	s.BatchFinished(store.BatchSummary{
		CompletedJobs:    3,
		FailedJobs:       2,
		TracksDownloaded: 28,
	})
	req2 := <-delivered
	if req2.opts.ID != downloadNotificationID || req2.jobID != "" {
		t.Fatalf("mixed batch req = %+v", req2)
	}
	s.handleNotificationClick(req2.opts.ID)
	if openedQueue != 2 {
		t.Fatalf("mixed batch click queue count = %d, want 2", openedQueue)
	}

	// 3. All-failed multi-job batch.
	s.BatchFinished(store.BatchSummary{FailedJobs: 4})
	req3 := <-delivered
	if req3.opts.Title == "" || req3.opts.Body == "" {
		t.Fatalf("all-failed batch empty title/body: %+v", req3.opts)
	}

	// 4. Single-job batch routes click directly to OpenJob.
	s.BatchFinished(testSingleBatch("job-single", "res-single", domain.JobCompleted))
	req4 := <-delivered
	if req4.jobID != "job-single" {
		t.Fatalf("single-job jobID = %q, want job-single", req4.jobID)
	}
	s.handleNotificationClick(req4.opts.ID)
	if len(openedJobs) != 1 || openedJobs[0] != "job-single" {
		t.Fatalf("single-job click routed to jobs=%v, want [job-single]", openedJobs)
	}
}

func TestParseBrowserNotifyState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		isSecure      bool
		hasAPI        bool
		directBlocked bool
		rawPerm       string
		want          NotifyPermission
		available     bool
	}{
		{name: "insecure beats missing API", isSecure: false, hasAPI: false, want: NotifyPermInsecure, available: false},
		{name: "insecure beats granted", isSecure: false, hasAPI: true, rawPerm: "granted", want: NotifyPermInsecure, available: false},
		{name: "missing API", isSecure: true, hasAPI: false, want: NotifyPermUnsupported, available: false},
		{name: "direct constructor blocked (e.g. Android Chrome)", isSecure: true, hasAPI: true, directBlocked: true, rawPerm: "granted", want: NotifyPermUnsupported, available: false},
		{name: "default prompt", isSecure: true, hasAPI: true, rawPerm: "default", want: NotifyPermPrompt, available: true},
		{name: "granted", isSecure: true, hasAPI: true, rawPerm: "granted", want: NotifyPermGranted, available: true},
		{name: "denied", isSecure: true, hasAPI: true, rawPerm: "denied", want: NotifyPermDenied, available: false},
		{name: "unknown falls back to prompt", isSecure: true, hasAPI: true, rawPerm: "", want: NotifyPermPrompt, available: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := parseBrowserNotifyState(tc.isSecure, tc.hasAPI, tc.directBlocked, tc.rawPerm)
			if got != tc.want {
				t.Fatalf("parseBrowserNotifyState(%v, %v, %v, %q) = %v, want %v", tc.isSecure, tc.hasAPI, tc.directBlocked, tc.rawPerm, got, tc.want)
			}
			if got.Available() != tc.available {
				t.Fatalf("(%v).Available() = %v, want %v", got, got.Available(), tc.available)
			}
		})
	}
}

func TestIsAndroidChromiumUA(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ua   string
		want bool
	}{
		{"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36", true},
		{"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36 EdgA/131.0.0.0", true},
		{"Mozilla/5.0 (Android 14; Mobile; rv:132.0) Gecko/132.0 Firefox/132.0", false},
		{"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36", false},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15", false},
	}
	for _, tc := range cases {
		if got := isAndroidChromiumUA(tc.ua); got != tc.want {
			t.Errorf("isAndroidChromiumUA(%q) = %v, want %v", tc.ua, got, tc.want)
		}
	}
}

func TestShellSyncThrottlesProgressAndFlushesTransitions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	type update struct {
		title string
		tip   string
	}
	var updates []update
	s := newShell(Options{KeepAwake: func() bool { return false }}, "darwin")
	s.nowFunc = func() time.Time { return now }
	s.setBadge = func(int) {}
	s.setTrayText = func(title, tip string) {
		updates = append(updates, update{title: title, tip: tip})
	}

	makeSum := func(running, queued, done, total int, id string, status domain.JobStatus, progress float64) store.Summary {
		var j *store.Job
		if id != "" {
			prog := progress
			j = &store.Job{
				Job: domain.Job{
					ID:         id,
					Status:     status,
					TotalItems: total,
					Progress:   &prog,
				},
			}
		}
		return store.Summary{
			Running:     running,
			Queued:      queued,
			TracksDone:  done,
			TracksTotal: total,
			Now:         j,
		}
	}

	// First running update flushes immediately.
	s.Sync(makeSum(1, 0, 0, 10, "j1", domain.JobRunning, 0.10))
	if len(updates) != 1 || updates[0].title != "10%" {
		t.Fatalf("initial sync = %+v", updates)
	}

	// Progress-only updates within 250ms are throttled.
	now = now.Add(33 * time.Millisecond)
	s.Sync(makeSum(1, 0, 0, 10, "j1", domain.JobRunning, 0.20))
	now = now.Add(100 * time.Millisecond)
	s.Sync(makeSum(1, 0, 1, 10, "j1", domain.JobRunning, 0.30))
	if len(updates) != 1 {
		t.Fatalf("progress ticks leaked past throttle: %+v", updates)
	}

	// Once 250ms elapses, progress update flushes.
	now = now.Add(120 * time.Millisecond)
	s.Sync(makeSum(1, 0, 1, 10, "j1", domain.JobRunning, 0.40))
	if len(updates) != 2 || updates[1].title != "40%" {
		t.Fatalf("post-interval sync = %+v", updates)
	}

	// Active job switch flushes immediately even inside the 250ms window.
	now = now.Add(10 * time.Millisecond)
	s.Sync(makeSum(1, 0, 1, 10, "j2", domain.JobRunning, 0.05))
	if len(updates) != 3 || updates[2].title != "5%" {
		t.Fatalf("active job switch did not flush immediately: %+v", updates)
	}

	// Queued count change flushes immediately.
	now = now.Add(10 * time.Millisecond)
	s.Sync(makeSum(1, 2, 1, 10, "j2", domain.JobRunning, 0.08))
	if len(updates) != 4 || updates[3].title != "8%" {
		t.Fatalf("queued count change did not flush immediately: %+v", updates)
	}

	// Running -> 0 transition flushes immediately.
	now = now.Add(10 * time.Millisecond)
	s.Sync(makeSum(0, 0, 0, 0, "", "", 0))
	if len(updates) != 5 || updates[4].title != "" || updates[4].tip != "AMDL" {
		t.Fatalf("idle transition did not flush immediately: %+v", updates)
	}
}

func TestNotifyShareRoutesClickAndRespectsPlatformID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		goos   string
		wantID string
	}{
		{goos: "darwin", wantID: shareNotificationID},
		{goos: "windows", wantID: downloadNotificationID},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			t.Parallel()
			delivered := make(chan notifyRequest, 2)
			var openedJob string
			var openedQueue bool
			s := newShell(Options{
				Notify:    func() bool { return true },
				OpenJob:   func(id string) { openedJob = id },
				OpenQueue: func() { openedQueue = true },
			}, tc.goos)
			s.notificationsSupported = func() bool { return true }
			s.deliverNotification = func(_ context.Context, req notifyRequest) error {
				delivered <- req
				return nil
			}
			defer s.Close()

			s.NotifyShare("Download started", "Album — Artist", "job-99")
			select {
			case req := <-delivered:
				if req.opts.ID != tc.wantID {
					t.Fatalf("notification ID = %q, want %q", req.opts.ID, tc.wantID)
				}
				if req.opts.Title != "Download started" || req.opts.Body != "Album — Artist" {
					t.Fatalf("unexpected opts: %+v", req.opts)
				}
				s.handleNotificationClick(req.opts.ID)
				if openedJob != "job-99" || openedQueue {
					t.Fatalf("click routed to job=%q queue=%v, want job-99", openedJob, openedQueue)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for share notification")
			}

			openedJob = ""
			s.NotifyShare("Could not start download", "No Apple Music link found.", "")
			select {
			case req := <-delivered:
				s.handleNotificationClick(req.opts.ID)
				if openedJob != "" || !openedQueue {
					t.Fatalf("click without jobID routed to job=%q queue=%v, want queue", openedJob, openedQueue)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for fallback share notification")
			}
		})
	}
}
