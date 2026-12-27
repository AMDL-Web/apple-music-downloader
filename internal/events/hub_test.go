package events

import (
	"runtime"
	"sync"
	"testing"
	"testing/synctest"

	"amdl/internal/domain"
)

func received(ch <-chan struct{}) bool {
	select {
	case _, ok := <-ch:
		return ok
	default:
		return false
	}
}

func TestHubWakesSubscriberOfTheJob(t *testing.T) {
	hub := NewHub()
	ch, cancel := hub.Subscribe("job-1")
	defer cancel()
	other, cancelOther := hub.Subscribe("job-2")
	defer cancelOther()

	hub.Publish(domain.Event{ID: 1, JobID: "job-1", Type: domain.EventItemProgress})

	// Publish wakes synchronously, so the wake is already pending.
	if !received(ch) {
		t.Fatal("subscriber of job-1 was not woken")
	}
	if received(other) {
		t.Fatal("subscriber of job-2 was woken by a job-1 event")
	}
}

func TestHubWakeWithoutAnEvent(t *testing.T) {
	hub := NewHub()
	ch, cancel := hub.Subscribe("job-1")
	defer cancel()
	all, cancelAll := hub.SubscribeAll()
	defer cancelAll()
	hub.Wake("job-1")
	if !received(ch) {
		t.Fatal("subscriber of job-1 was not woken")
	}
	if received(all) {
		t.Fatal("an overview subscriber was woken by a per-job wake")
	}
}

func TestHubCoalescesWakes(t *testing.T) {
	hub := NewHub()
	ch, cancel := hub.Subscribe("job-1")
	defer cancel()

	for i := 0; i < 5; i++ {
		hub.Publish(domain.Event{ID: int64(i), JobID: "job-1", Type: domain.EventItemProgress})
	}
	if !received(ch) {
		t.Fatal("no wake pending after five publishes")
	}
	if received(ch) {
		t.Fatal("five publishes left more than one pending wake")
	}
	hub.Publish(domain.Event{ID: 6, JobID: "job-1", Type: domain.EventItemCompleted})
	if !received(ch) {
		t.Fatal("a publish after the wake was consumed did not wake again")
	}
}

func TestHubOverviewWakesOnlyOnMilestones(t *testing.T) {
	hub := NewHub()
	ch, cancel := hub.SubscribeAll()
	defer cancel()

	hub.Publish(domain.Event{ID: 1, JobID: "job-1", Type: domain.EventItemProgress})
	hub.Publish(domain.Event{ID: 2, JobID: "job-1", Type: domain.EventCodecSelected})
	if received(ch) {
		t.Fatal("overview subscriber woken by a per-item detail event")
	}
	hub.Publish(domain.Event{ID: 3, JobID: "job-2", Type: domain.EventJobDeleted})
	if !received(ch) {
		t.Fatal("overview subscriber not woken by job_deleted")
	}
}

func TestHubCancelIsIdempotentAndClosesChannel(t *testing.T) {
	hub := NewHub()
	ch, cancel := hub.Subscribe("job-1")
	all, cancelAll := hub.SubscribeAll()
	cancel()
	cancel()
	cancelAll()
	cancelAll()

	if _, ok := <-ch; ok {
		t.Fatal("job channel still open after cancel")
	}
	if _, ok := <-all; ok {
		t.Fatal("overview channel still open after cancel")
	}
	// Publishing after cancel must not panic on a closed channel.
	hub.Publish(domain.Event{ID: 1, JobID: "job-1", Type: domain.EventJobFinished})
	if len(hub.subs) != 0 || len(hub.allSubs) != 0 {
		t.Fatalf("hub kept %d job maps and %d overview subscribers after cancel", len(hub.subs), len(hub.allSubs))
	}
}

func TestHubPublishNeverBlocksOnSlowSubscriber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewHub()
		// Never read from either channel: a slow SSE client.
		_, cancel := hub.Subscribe("job-1")
		defer cancel()
		_, cancelAll := hub.SubscribeAll()
		defer cancelAll()

		done := make(chan struct{})
		go func() {
			for i := 0; i < 100; i++ {
				hub.Publish(domain.Event{ID: int64(i), JobID: "job-1", Type: domain.EventJobStarted})
			}
			close(done)
		}()
		synctest.Wait() // the publisher has finished or is durably blocked
		if !isClosed(done) {
			t.Fatal("Publish blocked on a subscriber that never reads")
		}
	})
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestHubConcurrentSubscribePublishCancel(t *testing.T) {
	hub := NewHub()
	const jobs = 8
	const perJob = 4

	var wg sync.WaitGroup
	for j := 0; j < jobs; j++ {
		jobID := string(rune('a' + j))
		for s := 0; s < perJob; s++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ch, cancel := hub.Subscribe(jobID)
				go func() {
					for range ch {
					}
				}()
				runtime.Gosched() // let publishes interleave with the subscription
				cancel()
				cancel()
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				hub.Publish(domain.Event{ID: int64(i), JobID: jobID, Type: domain.EventItemCompleted})
			}
		}()
	}
	wg.Wait()

	hub.mu.RLock()
	remaining := len(hub.subs)
	hub.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("hub retained %d job subscription maps after cancel", remaining)
	}
}

func TestHubInvalidateCoalescesAndTracksRevisions(t *testing.T) {
	t.Parallel()
	hub := NewHub()
	// Pre-existing invalidation before subscribe must be visible in SnapshotState
	// so new streams do not replay historical beacons on connect.
	hub.Invalidate(domain.StateConfig)
	seen := hub.SnapshotState()
	if got := hub.ChangedState(seen); len(got) != 0 {
		t.Fatalf("ChangedState right after snapshot = %+v, want empty", got)
	}

	ch, cancel := hub.SubscribeAll()
	defer cancel()

	// Multiple invalidations coalesce to a single wake and latest rev per domain.
	hub.Invalidate(domain.StateAccounts, domain.StateHooks)
	hub.Invalidate(domain.StateAccounts)
	if !received(ch) {
		t.Fatal("overview subscriber not woken by Invalidate")
	}
	if received(ch) {
		t.Fatal("coalesced invalidations left more than one pending wake")
	}

	changed := hub.ChangedState(seen)
	if len(changed) != 2 ||
		changed[0] != (domain.StateInvalidation{Domain: domain.StateAccounts, Rev: 2}) ||
		changed[1] != (domain.StateInvalidation{Domain: domain.StateHooks, Rev: 1}) {
		t.Fatalf("ChangedState = %+v, want accounts@2 then hooks@1", changed)
	}
	for _, inv := range changed {
		seen[inv.Domain] = inv.Rev
	}
	if got := hub.ChangedState(seen); len(got) != 0 {
		t.Fatalf("ChangedState after advancing seen = %+v, want empty", got)
	}
}

func TestHubPublishInvalidatesStatsOnTerminalAndHookEvents(t *testing.T) {
	t.Parallel()
	hub := NewHub()
	ch, cancel := hub.SubscribeAll()
	defer cancel()
	seen := hub.SnapshotState()

	hub.Publish(domain.Event{ID: 1, JobID: "j1", Type: domain.EventJobStarted})
	_ = received(ch)
	if got := hub.ChangedState(seen); len(got) != 0 {
		t.Fatalf("job_started should not bump stats rev, got %+v", got)
	}

	// Hook completion is not an overview milestone, yet must wake allSubs via StateStats.
	for i, kind := range []domain.EventType{domain.EventHookSucceeded, domain.EventHookFailed} {
		hub.Publish(domain.Event{ID: int64(i + 2), JobID: "j1", Type: kind})
		if !received(ch) {
			t.Fatalf("overview subscriber not woken by %s", kind)
		}
		changed := hub.ChangedState(seen)
		want := domain.StateInvalidation{Domain: domain.StateStats, Rev: uint64(i + 1)}
		if len(changed) != 1 || changed[0] != want {
			t.Fatalf("ChangedState after %s = %+v, want %+v", kind, changed, want)
		}
		seen[domain.StateStats] = want.Rev
	}
}

func TestHubConcurrentInvalidateAndSnapshot(t *testing.T) {
	t.Parallel()
	hub := NewHub()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d := domain.StateDomains[i%len(domain.StateDomains)]
			for range 100 {
				hub.Invalidate(d)
			}
		}(i)
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seen := hub.SnapshotState()
			for range 100 {
				for _, inv := range hub.ChangedState(seen) {
					seen[inv.Domain] = inv.Rev
				}
			}
		}()
	}
	wg.Wait()
	if got := hub.StateRev(domain.StateAccounts); got == 0 {
		t.Fatalf("expected non-zero rev after concurrent invalidations")
	}
}

func TestHubSubscribeAllWithStateIsAtomic(t *testing.T) {
	t.Parallel()
	hub := NewHub()
	hub.Invalidate(domain.StateHooks)

	wake, cancel, initial := hub.SubscribeAllWithState()
	defer cancel()
	if initial[domain.StateHooks] != 1 {
		t.Fatalf("initial hooks rev = %d, want 1", initial[domain.StateHooks])
	}
	if got := hub.ChangedState(initial); len(got) != 0 {
		t.Fatalf("ChangedState right after SubscribeAllWithState = %+v, want empty", got)
	}

	// An invalidation immediately after subscribe must wake the subscriber and
	// appear in ChangedState(initial), even before the stream loop starts.
	hub.Invalidate(domain.StateAccounts)
	if !received(wake) {
		t.Fatal("SubscribeAllWithState subscriber not woken after Invalidate")
	}
	changed := hub.ChangedState(initial)
	if len(changed) != 1 || changed[0] != (domain.StateInvalidation{Domain: domain.StateAccounts, Rev: 1}) {
		t.Fatalf("ChangedState(initial) = %+v, want accounts@1", changed)
	}
}
