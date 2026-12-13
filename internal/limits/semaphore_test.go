package limits_test

import (
	"context"
	"testing"
	"testing/synctest"

	"amdl/internal/limits"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/wrapper"
)

func TestSharedSchedulingContextAndGate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		job := limits.WithPriority(ctx, 7)
		if rank, ok := wrapper.PriorityFromContext(job); !ok || rank != 7 {
			t.Fatalf("remote job priority = (%d, %t)", rank, ok)
		}
		track := wrapper.WithSubpriority(job, 9)
		if sub, ok := limits.SubpriorityFromContext(track); !ok || sub != 9 {
			t.Fatalf("track subpriority = (%d, %t)", sub, ok)
		}

		// All three clients must use the same queue, not translated copies.
		cover := cdnhttp.CoverFetchOptions{Gate: limits.NewRequestGate(1, 10, 1)}
		var catalog *ampapi.RequestGate = cover.Gate
		hold, err := catalog.Acquire(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		order := make(chan string, 2)
		enqueue := func(ctx context.Context, name string) {
			go func() {
				release, err := cover.Gate.Acquire(ctx, false)
				if err != nil {
					t.Error(err)
					return
				}
				order <- name
				release()
			}()
			synctest.Wait()
		}
		enqueue(track, "later")
		enqueue(ampapi.WithSubpriority(job, 1), "earlier")
		hold()
		if first, second := <-order, <-order; first != "earlier" || second != "later" {
			t.Fatalf("track order = %s, %s", first, second)
		}
	})
}
