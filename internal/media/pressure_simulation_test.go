package media

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/limits"
)

type networkRun struct {
	peak, final, stalls, suppressed int
	kibPerSec                       float64
}

// One Range lease per 100ms tick, 200 KiB/s per stream. A short album
// loses one primary per second. A replenished playlist spends 300ms
// selecting each replacement. On the lossy link, streams above 24 stall
// for 30s before retrying. Only payload samples drive admission here.
func simulateBandwidth(t *testing.T, primary int, churn, narrow, lossy, adaptive bool) (result networkRun) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		g := newSegmentPoolFor(16, false).bandwidth
		begin := func() {
			if adaptive {
				g.begin()
			}
		}
		end := func() {
			if adaptive {
				g.end(0, false)
			}
		}
		for range primary {
			begin()
		}
		album := primary == 10
		ticks := 600
		if album {
			ticks = 100
		}
		var total int
		var silent [defaultMaxGlobalExtraConns]int
		for tick := range ticks {
			if album && tick > 0 && tick%10 == 0 {
				primary--
				end()
			}
			if churn {
				switch tick % 20 {
				case 2, 7, 11, 16:
					primary--
					end()
				case 5, 10, 14, 19:
					primary++
					begin()
				}
			}
			var loans []func()
			for range primary * (defaultPerTrackSegments - 1) {
				release, ok := g.sem.TryAcquire()
				if !ok {
					break
				}
				loans = append(loans, release)
			}
			n := primary + len(loans)
			result.peak = max(result.peak, n)
			result.final = n
			if lossy {
				for i := range silent {
					if 24+i >= n {
						silent[i] = 0
						continue
					}
					silent[i]++
					if silent[i] == 300 {
						result.stalls++
						silent[i] = 0
					}
				}
				n = min(n, 24)
			}
			rate := n * 200
			if narrow {
				rate = min(rate, 768)
			}
			total += rate
			time.Sleep(100 * time.Millisecond)
			if adaptive {
				g.add(int64(rate) * 1024 / 10)
			}
			for _, release := range loans {
				release()
			}
			synctest.Wait()
		}
		result.kibPerSec = float64(total) / float64(ticks)
		result.suppressed = g.snapshot().Suppressions
		for range primary {
			end()
		}
		if g.sem.Load() != 0 || g.snapshot().Primary != 0 {
			t.Fatal("undrained Range pool")
		}
	})
	return result
}

func TestPressureBandwidthSimulation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		primary              int
		churn, narrow, lossy bool
	}{
		{"single", 1, false, false, false},
		{"four", 4, false, false, false},
		{"album", 10, false, false, false},
		{"playlist", 16, true, false, false},
		{"narrow", 16, false, true, false},
		{"narrow-churn", 16, true, true, false},
		{"narrow-loss", 16, false, true, true},
		{"narrow-tail", 10, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := simulateBandwidth(t, tc.primary, tc.churn, tc.narrow, tc.lossy, false)
			after := simulateBandwidth(t, tc.primary, tc.churn, tc.narrow, tc.lossy, true)
			t.Logf("static -> adaptive: %.2f -> %.2f KiB/s, peak %d -> %d, final %d -> %d, stalls/retries %d -> %d, cuts %d",
				before.kibPerSec, after.kibPerSec, before.peak, after.peak, before.final, after.final, before.stalls, after.stalls, after.suppressed)
			if tc.primary == 1 && (after != before || after.kibPerSec != 800) {
				t.Error("single-track 4x lost")
			}
			if !tc.narrow && (after.kibPerSec < 0.97*before.kibPerSec || after.final != before.final || after.suppressed != 0) {
				t.Error("useful concurrency lost")
			}
			if tc.narrow && (after.kibPerSec != 768 || after.peak >= before.peak || after.suppressed == 0 || (tc.primary == 16 && after.final != 16)) {
				t.Error("saturated link did not converge")
			}
			if tc.lossy && (before.stalls == 0 || after.stalls != 0) {
				t.Error("failed to avoid stalled connections")
			}
		})
	}
}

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
