package media

import (
	"context"
	"testing"
	"testing/synctest"

	"amdl/internal/limits"
)

func TestCompletionAffinityFinishingTailWinsNextDownloadSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sem := limits.NewSemaphore(16)
		ctx := t.Context()

		// Album A (claimSeq=1, 16 tracks) gets 15 tracks into the 16-slot pool,
		// and Album B (claimSeq=2, 16 tracks) grabs the 16th slot.
		trackerA, ctxA := attachJobCompletionTracker(limits.WithPriority(ctx, limits.JobNormalPriority(1)), 16)
		trackerB, ctxB := attachJobCompletionTracker(limits.WithPriority(ctx, limits.JobNormalPriority(2)), 16)

		var held []func()
		for i := range 15 {
			tCtx := trackerA.withTrack(limits.WithSubpriority(ctxA, int64(i)), i)
			rel, err := sem.Acquire(tCtx)
			if err != nil {
				t.Fatalf("album A track %d acquire: %v", i, err)
			}
			noteTransferStarted(tCtx)
			held = append(held, rel)
		}
		{
			tCtx := trackerB.withTrack(limits.WithSubpriority(ctxB, 0), 0)
			rel, err := sem.Acquire(tCtx)
			if err != nil {
				t.Fatalf("album B track 0 acquire: %v", err)
			}
			noteTransferStarted(tCtx)
			held = append(held, rel)
		}

		// Album B's tracks 1..3 queue first (earlier arrival, lower track index
		// than Album A's track 15).
		won := make(chan string, 4)
		for i := 1; i <= 3; i++ {
			idx := i
			tCtx := trackerB.withTrack(limits.WithSubpriority(ctxB, int64(idx)), idx)
			go func() {
				rel, err := sem.Acquire(tCtx)
				if err != nil {
					return
				}
				won <- "B"
				rel()
			}()
		}
		synctest.Wait()

		// Album A's final track (index 15) queues after Album B's tracks.
		aLastCtx := trackerA.withTrack(limits.WithSubpriority(ctxA, 15), 15)
		go func() {
			rel, err := sem.Acquire(aLastCtx)
			if err != nil {
				return
			}
			won <- "A-last"
			rel()
		}()
		synctest.Wait()

		// Release 1 permit: Album A's 16th track MUST win ahead of Album B's tracks.
		held[0]()
		if got := <-won; got != "A-last" {
			t.Fatalf("first freed permit went to %q, want %q", got, "A-last")
		}
		for _, rel := range held[1:] {
			rel()
		}
	})
}

func TestCompletionAffinityNearlyDoneLaterAlbumPreemptsOlderLargeAlbum(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sem := limits.NewSemaphore(1)
		ctx := t.Context()

		// Hold the single slot while setting up contention.
		blocker, err := sem.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}

		// Album A (older, claimSeq=1, 20 tracks): only 2 started, 18 unstarted.
		trackerA, ctxA := attachJobCompletionTracker(limits.WithPriority(ctx, limits.JobNormalPriority(1)), 20)
		for i := range 2 {
			trackerA.markTransferStarted(i)
		}

		// Album B (newer, claimSeq=2, 12 tracks): 11 started, ONLY 1 unstarted!
		trackerB, ctxB := attachJobCompletionTracker(limits.WithPriority(ctx, limits.JobNormalPriority(2)), 12)
		for i := range 11 {
			trackerB.markTransferStarted(i)
		}

		order := make(chan string, 3)
		go func() {
			rel, err := sem.Acquire(trackerA.withTrack(limits.WithSubpriority(ctxA, 2), 2))
			if err != nil {
				return
			}
			order <- "A"
			rel()
		}()
		synctest.Wait()

		go func() {
			tCtx := trackerB.withTrack(limits.WithSubpriority(ctxB, 11), 11)
			rel, err := sem.Acquire(tCtx)
			if err != nil {
				return
			}
			noteTransferStarted(tCtx)
			order <- "B-last"
			rel()
		}()
		synctest.Wait()

		blocker()
		first, second := <-order, <-order
		if first != "B-last" || second != "A" {
			t.Fatalf("acquire order = [%s, %s], want [B-last, A]", first, second)
		}
	})
}

func TestCompletionAffinityUnstartedSingleDoesNotStarveOlderLargeAlbum(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sem := limits.NewSemaphore(1)
		ctx := t.Context()

		blocker, err := sem.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}

		// Album A (claimSeq=1, 20 tracks) has 5 started, 15 unstarted.
		trackerA, ctxA := attachJobCompletionTracker(limits.WithPriority(ctx, limits.JobNormalPriority(1)), 20)
		for i := range 5 {
			trackerA.markTransferStarted(i)
		}
		// Brand-new Single B (claimSeq=2, 1 track) has 0 started.
		trackerB, ctxB := attachJobCompletionTracker(limits.WithPriority(ctx, limits.JobNormalPriority(2)), 1)

		order := make(chan string, 2)
		go func() {
			rel, err := sem.Acquire(trackerB.withTrack(limits.WithSubpriority(ctxB, 0), 0))
			if err != nil {
				return
			}
			order <- "single-B"
			rel()
		}()
		synctest.Wait()

		go func() {
			rel, err := sem.Acquire(trackerA.withTrack(limits.WithSubpriority(ctxA, 5), 5))
			if err != nil {
				return
			}
			order <- "album-A"
			rel()
		}()
		synctest.Wait()

		blocker()
		first, second := <-order, <-order
		if first != "album-A" || second != "single-B" {
			t.Fatalf("unstarted single preempted older album: order = [%s, %s], want [album-A, single-B]", first, second)
		}
	})
}

func TestCompletionAffinityFinalTrackOutranksTailAndRespectsInteractiveAndBackground(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sem := limits.NewSemaphore(1)
		ctx := t.Context()

		blocker, err := sem.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}

		// Album A (claimSeq=1, 16 tracks): 14 started, 2 unstarted (Tail rank 2).
		trackerA, ctxA := attachJobCompletionTracker(limits.WithPriority(ctx, limits.JobNormalPriority(1)), 16)
		for i := range 14 {
			trackerA.markTransferStarted(i)
		}

		// Album B (claimSeq=2, 10 tracks): all 10 started, 9 finished -> 1 unfinished (FinalTrack).
		trackerB, ctxB := attachJobCompletionTracker(limits.WithPriority(ctx, limits.JobNormalPriority(2)), 10)
		for i := range 10 {
			trackerB.markTransferStarted(i)
		}

		order := make(chan string, 4)
		enqueue := func(label string, wCtx context.Context) {
			go func() {
				rel, err := sem.Acquire(wCtx)
				if err != nil {
					return
				}
				order <- label
				rel()
			}()
			synctest.Wait()
		}

		// Enqueue in reverse priority order to prove promotion re-heaps live waiters.
		enqueue("background", limits.WithPriority(ctx, limits.BackgroundPriority))
		enqueue("tail-A", trackerA.withTrack(limits.WithSubpriority(ctxA, 14), 14))
		enqueue("final-B", trackerB.withTrack(limits.WithSubpriority(ctxB, 9), 9))
		enqueue("interactive", ctx)

		// Finish 9 of 10 tracks of Album B AFTER its waiter is already queued in sem,
		// verifying live PriorityPromoter heap upgrade.
		for i := range 9 {
			trackerB.markFinished(i)
		}

		blocker()
		got := []string{<-order, <-order, <-order, <-order}
		want := []string{"interactive", "final-B", "tail-A", "background"}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("priority order = %v, want %v", got, want)
			}
		}
	})
}
