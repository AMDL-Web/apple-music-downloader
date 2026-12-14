package media

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/limits"
)

// Deterministic fluid model. Both runs use the real semaphores. The static
// path follows the pre-controller lifecycle (release on EOF and remux).
// One job, 16 downloads, 4 decrypt slots, 24 lookahead, 3 cross-volume
// copies. 48 tracks of 12..36 MiB or synchronized 24 MiB bursts.
// Equal bandwidth sharing in 10 ms ticks.
// Count partial and complete checkpoints plus a same-sized remuxed file.
// No destination-side .part bytes, page cache, or speculative live outputs.
type diskRun struct {
	peakBytes, secondHalfPeak int64
	peakPost                  int
	p95, p99, wall            time.Duration
	mibPerSec                 float64
}

func simulateDisk(t *testing.T, adaptive, crossVolume, burst bool) (result diskRun) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		const tick = 10 * time.Millisecond
		const tracks = 48
		type track struct {
			size, received, copied            int64
			flight, download, remuxed, finish func()
			eof, queued, started              time.Time
		}
		dl, flight := limits.NewSemaphore(16), limits.NewSemaphore(20)
		p := newDiskPressure(dl, flight)
		var work [tracks]track
		var total int64
		for i := range work {
			work[i].size = int64(12+(i*7)%25) << 20
			if burst {
				work[i].size = 24 << 20
			}
			total += work[i].size
		}
		var waits []time.Duration
		var copying []*track
		var queue []*track
		start := time.Now()
		done := 0
		for done < tracks {
			if time.Since(start) > 2*time.Minute {
				t.Fatal("pipeline stopped draining")
			}
			active, post, running := 0, 0, 0
			var staged int64
			for i := range work {
				w := &work[i]
				if w.copied == w.size {
					continue
				}
				if running == 24 {
					break
				}
				running++
				staged += w.received
				if !w.eof.IsZero() {
					post++
					if !w.queued.IsZero() {
						staged += w.size
					}
					continue
				}
				if w.flight == nil {
					w.flight, _ = flight.TryAcquire()
				}
				if w.flight != nil && w.download == nil {
					w.download, _ = dl.TryAcquire()
					if adaptive && w.download != nil && p.yieldQueued(w.download, w.flight) {
						w.download, w.flight = nil, nil
					}
				}
				if w.download != nil {
					active++
				}
			}
			result.peakBytes = max(result.peakBytes, staged)
			if done >= tracks/2 {
				result.secondHalfPeak = max(result.secondHalfPeak, staged)
			}
			result.peakPost = max(result.peakPost, post)
			time.Sleep(tick)
			now := time.Now()
			speed := (120 << 20) / 100 / max(active, 1)
			decrypt := 4
			for i := range work {
				w := &work[i]
				if w.download == nil {
					continue
				}
				if w.eof.IsZero() {
					w.received = min(w.size, w.received+int64(speed))
					if w.received == w.size {
						w.eof = now
						if adaptive {
							w.remuxed, w.finish = p.downloaded(w.size, w.download, w.flight)
						} else {
							w.download()
							w.remuxed = w.flight
							w.finish = func() {}
						}
					}
				} else if w.queued.IsZero() && decrypt > 0 && now.Sub(w.eof) >= 2*tick {
					decrypt--
					w.remuxed()
					w.queued = now
					queue = append(queue, w)
				}
			}
			share := int64((20 << 20) / 100 / max(len(copying), 1))
			pending := copying[:0]
			for _, w := range copying {
				w.copied = min(w.size, w.copied+share)
				if w.copied < w.size {
					pending = append(pending, w)
					continue
				}
				if adaptive {
					p.commit(w.started.Sub(w.queued), now.Sub(w.started))
				}
				w.finish()
				done++
			}
			copying = pending
			for len(queue) > 0 && len(copying) < maxParallelCrossFSCommits {
				w := queue[0]
				queue = queue[1:]
				w.started = now
				waits = append(waits, now.Sub(w.queued))
				if crossVolume {
					copying = append(copying, w)
				} else {
					w.copied = w.size
					w.finish()
					done++
				}
			}
		}
		if dl.Load() != 0 || flight.Load() != 0 || p.snapshot().Post != 0 {
			t.Fatal("undrained pipeline")
		}
		slices.Sort(waits)
		result.p95, result.p99 = waits[(tracks*95-1)/100], waits[(tracks*99-1)/100]
		result.wall = time.Since(start)
		result.mibPerSec = float64(total) / (1 << 20) / result.wall.Seconds()
		if !crossVolume && p.snapshot().Cuts != 0 {
			t.Fatal("fast sink throttled")
		}
	})
	return result
}

func TestPressureDiskSimulation(t *testing.T) {
	t.Parallel()
	for _, slow := range []bool{false, true} {
		before, after := simulateDisk(t, false, slow, false), simulateDisk(t, true, slow, false)
		for i, r := range []diskRun{before, after} {
			t.Logf("cross-volume=%t adaptive=%t staged=%.3f MiB second-half=%.3f MiB post=%d wait p95=%s p99=%s wall=%s throughput=%.3f MiB/s", slow, i == 1, float64(r.peakBytes)/(1<<20), float64(r.secondHalfPeak)/(1<<20), r.peakPost, r.p95, r.p99, r.wall, r.mibPerSec)
		}
		if !slow && before != after {
			t.Error("fast path diverged")
		}
		if slow && (after.peakBytes >= before.peakBytes || after.secondHalfPeak >= before.secondHalfPeak || after.peakPost >= before.peakPost || after.p95 >= before.p95 || after.p99 >= before.p99 || after.wall > before.wall*105/100) {
			t.Error("slow sink did not improve within wall-time budget")
		}
	}
}

func TestPressureBurstSimulation(t *testing.T) {
	t.Parallel()
	before, after := simulateDisk(t, false, true, true), simulateDisk(t, true, true, true)
	for i, r := range []diskRun{before, after} {
		t.Logf("burst adaptive=%t staged=%.3f MiB second-half=%.3f MiB post=%d wait p95=%s p99=%s wall=%s throughput=%.3f MiB/s", i == 1, float64(r.peakBytes)/(1<<20), float64(r.secondHalfPeak)/(1<<20), r.peakPost, r.p95, r.p99, r.wall, r.mibPerSec)
	}
	if after.peakBytes >= before.peakBytes || after.secondHalfPeak >= before.secondHalfPeak || after.peakPost > 16 || after.wall > before.wall*105/100 {
		t.Error("burst overflow")
	}
}
