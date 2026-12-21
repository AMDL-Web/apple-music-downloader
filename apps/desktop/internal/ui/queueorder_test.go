package ui

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// queueApp is the queue over the demo backend with three jobs waiting: the
// demo's own and two more of albums it has no active download of, behind
// the two it runs.
func queueApp(t *testing.T) (*App, func(until func() bool)) {
	t.Helper()
	a, run := demoApp(t)
	a.Screen = ScreenQueue
	run(func() bool { return a.Store.Loaded })
	// Started from home's dock, whose answer adds them at once.
	a.Store.SetOmniText("https://music.apple.com/us/album/salt-static/920004\nhttps://music.apple.com/us/album/tidal-rooms/920002")
	run(func() bool { return len(a.Store.Startable()) == 2 })
	a.Store.Submit()
	// The feed may arrive before Submit finishes. Wait for both so a late
	// notice cannot cover the next action. Its translated wording varies.
	run(func() bool { return len(a.Store.Queued()) == 3 && !a.Store.Omni.Submitting })
	return a, run
}

// queueTester shows a's queue in a window tall enough that no row of Up
// next sits by the list's foot, where a drag would scroll the list; the
// sidebar closed, the keyboard reaches the rows with fewer keys.
func queueTester(a *App) *ui.Tester {
	a.Settings.HideSidebar = true
	return stillTester(a.View, 1100, 1100)
}

func queuedIDs(a *App) []string {
	var ids []string
	for _, j := range a.Store.Queued() {
		ids = append(ids, j.ID)
	}
	return ids
}

// backendQueue is the queue as the backend lists it, as the app reads it
// on its next start: the queued jobs by queue_order (the demo lists every
// job, newest first, whatever the query asks).
func backendQueue(t *testing.T, a *App) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, err := a.Store.Client().Downloads(ctx, client.ListQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var queued []domain.Job
	for _, j := range l.Downloads {
		if j.Status == domain.JobQueued {
			queued = append(queued, j)
		}
	}
	slices.SortFunc(queued, func(x, y domain.Job) int { return cmp.Compare(*x.QueueOrder, *y.QueueOrder) })
	var ids []string
	for _, j := range queued {
		ids = append(ids, j.ID)
	}
	return ids
}

// The keyboard/menu test moves the same job first → last → first. A late
// feed update for the first move can match the final order before the final
// request arrives. Require both observations in the same UI-thread turn.
func waitForQueueMove(t *testing.T, a *App, run func(func() bool), want []string) {
	t.Helper()
	run(func() bool {
		var prev *int64
		for _, id := range want {
			j := a.Store.Job(id)
			if j == nil || j.QueueOrder == nil || (prev != nil && *prev >= *j.QueueOrder) {
				return false
			}
			prev = j.QueueOrder
		}
		return slices.Equal(backendQueue(t, a), want)
	})
	if got := queuedIDs(a); !slices.Equal(got, want) {
		t.Fatalf("after the move, Up next shows %v, want %v", got, want)
	}
}

func TestAQueuedJobDragsToRunFirst(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := queueApp(t)
	tt := queueTester(a)
	q := a.Store.Queued()
	before := queuedIDs(a)
	last, first := q[2], q[0]
	x, y := drag(t, tt, last.Name(), first.Name())
	if want := []string{last.ID, before[0], before[1]}; !slices.Equal(a.qd.order, want) {
		t.Errorf("held over the first queued job, Up next shows %v, want %v", a.qd.order, want)
	}
	if got := backendQueue(t, a); !slices.Equal(got, before) {
		t.Errorf("the queue moved before the job was let go: %v", got)
	}
	tt.Release(ui.Point{X: x, Y: y})
	tt.Frame()
	want := []string{last.ID, before[0], before[1]}
	if got := queuedIDs(a); !slices.Equal(got, want) || a.qd.item != "" {
		t.Errorf("let go, Up next shows %v, dragging %q", got, a.qd.item)
	}
	waitForQueueMove(t, a, run, want)
}

func TestAQueueDragGivenUpMovesNothing(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := queueApp(t)
	tt := queueTester(a)
	q := a.Store.Queued()
	before := queuedIDs(a)
	drag(t, tt, q[0].Name(), q[2].Name())
	want := []string{before[1], before[2], before[0]}
	if a.qd.item != before[0] || !slices.Equal(a.qd.order, want) {
		t.Fatalf("before Escape: dragging %q with preview %v, want first job moved to end %v", a.qd.item, a.qd.order, want)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	x, y := center(t, tt, q[1].Name())
	tt.Release(ui.Point{X: x, Y: y})
	tt.Frame()
	if got := queuedIDs(a); !slices.Equal(got, before) || a.qd.item != "" {
		t.Errorf("after Escape, Up next shows %v, dragging %q", got, a.qd.item)
	}
	if got := backendQueue(t, a); !slices.Equal(got, before) {
		t.Errorf("after Escape, the backend has %v", got)
	}
}

func TestTheKeyboardAndMenuMoveAQueuedJob(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := queueApp(t)
	tt := queueTester(a)
	before := queuedIDs(a)
	second := a.Store.Job(before[1]).Name()
	for range 80 {
		if tt.Focused(second) {
			break
		}
		tt.Key(0, ui.KeyTab)
	}
	if !tt.Focused(second) {
		t.Fatalf("Tab never reached %q", second)
	}
	tt.Key(ui.Alt, ui.KeyUp)
	want := []string{before[1], before[0], before[2]}
	if got := queuedIDs(a); !slices.Equal(got, want) {
		t.Errorf("Alt+Up shows %v, want %v", got, want)
	}
	waitForQueueMove(t, a, run, want)
	tt.Frame()
	if !tt.Focused(second) {
		t.Errorf("the job lost the focus as it moved")
	}
	tt.Key(ui.Alt, ui.KeyEnd)
	want = []string{before[0], before[2], before[1]}
	if got := queuedIDs(a); !slices.Equal(got, want) {
		t.Errorf("Alt+End shows %v, want %v", got, want)
	}
	waitForQueueMove(t, a, run, want)
	tt.Frame()
	if err := tt.RightClick(second); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("Run next"); err != nil {
		t.Fatalf("%v in %q", err, tt.Menu())
	}
	want = []string{before[1], before[0], before[2]}
	if got := queuedIDs(a); !slices.Equal(got, want) {
		t.Fatalf("Run next shows %v, want %v", got, want)
	}
	waitForQueueMove(t, a, run, want)
}

func TestAMoveTheQueueOutranRollsBack(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := queueApp(t)
	before := queuedIDs(a)
	// The app still thinks a job that started is waiting, first.
	var started *store.Job
	for _, j := range a.Store.Jobs {
		if j.Status == domain.JobRunning {
			started = j
			break
		}
	}
	zero := int64(-1 << 40)
	started.Status, started.QueueOrder = domain.JobQueued, &zero
	a.Store.InvalidateJobs()
	a.Store.MoveJob(started.ID, 3)
	if got := queuedIDs(a); got[len(got)-1] != started.ID {
		t.Fatalf("the move did not show at once: %v", got)
	}
	run(func() bool { return strings.Contains(a.Store.Notice.Text, "queue changed") })
	// The screen is back to the backend's order; the job that started
	// leaves it as the feed reports it.
	got := queuedIDs(a)
	// Before the next feed update the job is still queued at its old
	// position. After that update it must have left the queue entirely.
	if job := a.Store.Job(started.ID); job != nil && job.Status == domain.JobQueued {
		before = append([]string{started.ID}, before...)
	}
	if !slices.Equal(got, before) {
		t.Errorf("after job_not_queued, Up next shows %v, want %v", got, before)
	}
}

func TestADraggedJobGoesWhereItsCopyIs(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	order := []string{"a", "b", "c"}
	for _, c := range []struct {
		y    float32
		want []string
	}{
		{0, []string{"c", "a", "b"}}, // over the running row: first
		{queueRow + 10, []string{"c", "a", "b"}},
		{2*queueRow + 10, []string{"a", "c", "b"}},
		{9 * queueRow, []string{"a", "b", "c"}}, // past the end: last
	} {
		if got := placeJob(order, "c", c.y, 1); !slices.Equal(got, c.want) {
			t.Errorf("at %v: %v, want %v", c.y, got, c.want)
		}
	}
}

func TestQueuedJobDragPreservesGrabAndLandsWithoutDoubleOffset(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := queueApp(t)
	a.PageMotion = true
	a.Settings.HideSidebar = true
	tt := ui.NewTester(a.View, 1100, 900)
	tt.Frame()

	q := a.Store.Queued()
	r0, ok0 := tt.Find(q[0].Name())
	r2, ok2 := tt.Find(q[2].Name())
	if !ok0 || !ok2 {
		t.Fatalf("missing queued rows: q0=%v q2=%v", ok0, ok2)
	}

	wantGrabX := r2.W * 0.75
	x0, y0 := r2.X+wantGrabX, r2.Y+r2.H/2
	x1, y1 := r0.X+wantGrabX+10, r0.Y+r0.H/2
	tt.Press(ui.Point{X: x0, Y: y0}, 0)
	tt.Advance(16 * time.Millisecond)
	for i := 1; i <= 5; i++ {
		f := float32(i) / 5
		tt.MoveTo(ui.Point{X: x0 + (x1-x0)*f, Y: y0 + (y1-y0)*f})
		tt.Advance(16 * time.Millisecond)
	}
	if a.qd.item != q[2].ID {
		t.Fatalf("expected active drag of %q, got %q", q[2].ID, a.qd.item)
	}
	if math.Abs(float64(a.qd.grabX-wantGrabX)) > 2 {
		t.Errorf("queue grabX = %.1f, want ~%.1f (PointerCancel clobbered grab point)", a.qd.grabX, wantGrabX)
	}

	// Cancel with Escape: row must stay between r0.Y and r2.Y without double-offset
	// or horizontal teleport.
	for range 12 {
		tt.Advance(16 * time.Millisecond)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	rAfterEsc, _ := tt.Find(q[2].Name())
	tt.Release(ui.Point{X: x1, Y: y1})
	if math.Abs(float64(rAfterEsc.X-(r2.X+10))) > 8 {
		t.Errorf("queue after Escape X = %.1f, want ~%.1f", rAfterEsc.X, r2.X+10)
	}
	if rAfterEsc.Y < r0.Y-5 || rAfterEsc.Y > r2.Y+5 {
		t.Errorf("queue after Escape Y = %.1f outside [%.1f, %.1f]", rAfterEsc.Y, r0.Y, r2.Y)
	}
	for range 30 {
		tt.Advance(16 * time.Millisecond)
	}

	// Drag again and drop: land.X must reflect the 10px shift, not +485px.
	r2Now, _ := tt.Find(q[2].Name())
	x0, y0 = r2Now.X+wantGrabX, r2Now.Y+r2Now.H/2
	tt.Press(ui.Point{X: x0, Y: y0}, 0)
	tt.Advance(16 * time.Millisecond)
	for i := 1; i <= 5; i++ {
		f := float32(i) / 5
		tt.MoveTo(ui.Point{X: x0 + (x1-x0)*f, Y: y0 + (y1-y0)*f})
		tt.Advance(16 * time.Millisecond)
	}
	tt.Release(ui.Point{X: x1, Y: y1})
	tt.Frame()
	if math.Abs(float64(a.qd.land.X-10)) > 3 {
		t.Errorf("queue drop land.X = %.1f, want ~10", a.qd.land.X)
	}
}
