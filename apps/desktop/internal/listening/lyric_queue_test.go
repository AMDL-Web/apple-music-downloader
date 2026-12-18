package listening

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestLyricPromotionAndShutdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		release := make(chan struct{})
		var calls, active atomic.Int32
		q := NewLyricQueue(ctx, func(ctx context.Context, id, _ string) ([]Line, error) {
			calls.Add(1)
			active.Add(1)
			defer active.Add(-1)
			if id == "2" {
				select {
				case <-release:
					return []Line{{Text: id}}, nil
				case <-ctx.Done():
				}
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		var seen []string
		emit := func(lines []Line) { seen = append(seen, lines[0].Text) }
		q.Select("1", "en", emit)
		q.Prefetch("3", "en")
		synctest.Wait()
		q.Prefetch("2", "en")
		q.Select("2", "en", emit)
		q.Prefetch("4", "en")
		synctest.Wait()
		if calls.Load() != 4 || active.Load() != 2 {
			t.Fatalf("expected only the promoted read and one prediction; calls=%d active=%d", calls.Load(), active.Load())
		}
		close(release)
		synctest.Wait()
		q.Select("4", "en", emit)
		q.Prefetch("5", "en")
		synctest.Wait()
		cancel()
		q.Wait()
		if len(seen) != 1 || seen[0] != "2" || active.Load() != 0 {
			t.Fatalf("stale lyric or leaked worker: %v, active=%d", seen, active.Load())
		}
	})
}

func TestLyricPredictionMisses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, language string }{
		{"language changed", "ja"}, {"empty result", "en"}, {"failed request", "en"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls int
			q := NewLyricQueue(t.Context(), func(_ context.Context, _, language string) ([]Line, error) {
				calls++
				if calls == 1 && language == "en" {
					if tc.name == "failed request" {
						return nil, context.DeadlineExceeded
					}
					return []Line{}, nil
				}
				return []Line{{Text: language}}, nil
			})
			q.Prefetch("2", tc.language)
			q.Wait()
			var got []Line
			hit := q.Select("2", "en", func(lines []Line) { got = lines })
			q.Wait()
			if hit != nil || calls != 2 || len(got) != 1 || got[0].Text != "en" {
				t.Fatalf("bad speculative result reused: hit=%v calls=%d answer=%v", hit, calls, got)
			}
		})
	}
}
