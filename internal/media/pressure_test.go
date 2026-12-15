package media

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/config"
	"amdl/internal/limits"
)

func takePermit(t *testing.T, sem *limits.Semaphore) func() {
	t.Helper()
	release, ok := sem.TryAcquire()
	if !ok {
		t.Fatal("no free permit")
	}
	return release
}

func TestPressureRangeShutdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, drain := range []bool{true, false} {
			pool := newSegmentPoolFor(2, true)
			g := pool.controller()
			d := &Downloader{segmentPool: pool, background: &sync.WaitGroup{}}
			a, b := takePermit(t, g.sem), takePermit(t, g.sem)
			for range 4 {
				g.begin()
			}
			g.end(1, true)
			synctest.Wait()
			if s := d.withConfig(d.cfg).PressureSnapshot().Bandwidth; s.Borrowed != 2 || s.Extra != 0 || s.Retries != 1 || s.Stalls != 1 || s.ProbeInMS != 10000 || g.sem.Load() != 4 {
				t.Fatalf("saturated reservation: %+v, load=%d", s, g.sem.Load())
			}
			if drain {
				if err := d.Wait(t.Context()); err != nil || g.sem.Load() != 2 {
					t.Fatalf("shutdown: %v, load=%d", err, g.sem.Load())
				}
			}
			var wg sync.WaitGroup
			wg.Go(a)
			wg.Go(b)
			for range 3 {
				wg.Go(func() { g.end(0, false) })
			}
			wg.Wait()
			if s := g.snapshot(); s.Primary != 0 || s.Extra != 2 || s.Borrowed != 0 || g.sem.Load() != 0 {
				t.Fatalf("leaked permit: %+v", s)
			}
			pool.extraConns = limits.NewSemaphore(1)
			if pool.controller() != nil || d.PressureSnapshot().Bandwidth.Extra != 1 {
				t.Fatal("controller still attached to replaced semaphore")
			}
		}
	})
}

func TestPressureRangeBackoffAndRecovery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := newSegmentPoolFor(16, false).controller()
		for range 16 {
			g.begin()
		}
		defer func() {
			for range 16 {
				g.end(0, false)
			}
		}()
		report := g.progress(nil)
		done := int64(80 << 20)
		report(done, 0)
		sample := func(kib int64) bandwidthStats {
			var loans []func()
			for range g.snapshot().Extra {
				loans = append(loans, takePermit(t, g.sem))
			}
			time.Sleep(bandwidthWindow)
			done += kib * 1024 / 2
			report(done, 0)
			for _, r := range loans {
				r()
			}
			synctest.Wait()
			return g.snapshot()
		}
		if s := sample(768); s.BytesPerSecond != 768<<10 || s.Extra != 8 {
			t.Fatalf("resume prefix counted or no probe: %+v", s)
		}
		for _, seconds := range []int{10, 20, 30, 30} {
			if s := sample(768); s.Extra != 0 {
				t.Fatalf("flat probe: %+v", s)
			}
			for range 2*seconds - 1 {
				if s := sample(768); s.Extra != 0 {
					t.Fatalf("reopened before %ds: %+v", seconds, s)
				}
			}
			if s := sample(768); s.Extra != 2 {
				t.Fatalf("missing bounded probe at %ds: %+v", seconds, s)
			}
		}
		if s := sample(864); s.Extra != 12 {
			t.Fatalf("positive gradient ignored: %+v", s)
		}
		if s := sample(400); s.Extra >= 12 {
			t.Fatalf("did not reconsider a link slowdown: %+v", s)
		}
	})
}

func TestPressureRangeLoansReplacingPrimaries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := newSegmentPoolFor(16, false).controller()
		for range 10 {
			g.begin()
		}
		var loans []func()
		for _, want := range []int{6, 8, 10} {
			if s := g.snapshot(); s.Extra != want {
				t.Fatalf("probe across churn: %+v, want %d extra", s, want)
			}
			for len(loans) < want {
				loans = append(loans, takePermit(t, g.sem))
			}
			time.Sleep(bandwidthWindow)
			// 100 KiB/s per stream, below the fast-path threshold.
			g.add(int64(g.snapshot().Primary+want) * 50 << 10)
			if want == 6 {
				g.end(0, false)
				g.end(0, false)
			}
		}
		if s := g.snapshot(); s.Extra != 12 || s.Suppressions != 0 {
			t.Fatalf("neutral replacement mistaken for saturation: %+v", s)
		}
		for _, release := range loans {
			release()
		}
		for range 8 {
			g.end(0, false)
		}
	})
}

func TestPressureRangeCancellation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		pool := newSegmentPoolFor(2, true)
		g := pool.controller()
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})}
		ctx, cancel := context.WithCancel(t.Context())
		held := takePermit(t, g.sem)
		other := takePermit(t, g.sem)
		var wg sync.WaitGroup
		for _, owner := range []string{"a", "b"} {
			wg.Go(func() {
				_, err := downloadToCheckpointWithSegments(ctx, client, "https://cdn.test/file", dir, owner, owner, 0, defaultSegmentConfig(pool), nil)
				if !errors.Is(err, context.Canceled) {
					t.Errorf("cancel: %v", err)
				}
			})
		}
		synctest.Wait()
		if g.sem.Load() != 3 || g.snapshot().Primary != 2 {
			t.Fatal("expected two transfers and one queued reservation")
		}
		cancel()
		wg.Wait()
		held()
		other()
		if s := g.snapshot(); s.Primary != 0 || s.Stalls != 0 || g.sem.Load() != 0 {
			t.Fatalf("after cancel: %+v", s)
		}
	})
}

func TestPressureDownloadPriorityAndDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dl, flight := limits.NewSemaphore(4), limits.NewSemaphore(8)
		p := newDiskPressure(dl, flight)
		var finish []func()
		for _, mib := range []int64{480, 416, 64, 64} {
			remuxed, done := p.downloaded(mib<<20, takePermit(t, dl), takePermit(t, flight))
			remuxed()
			finish = append(finish, done)
			time.Sleep(300 * time.Millisecond)
		}
		if s := p.snapshot(); s.Downloads != 2 || s.Post != 4 || s.CheckpointBytes != 1<<30 {
			t.Fatalf("pressure=%+v", s)
		}
		// Four pending outputs leave one of the five slots for transfers.
		a := takePermit(t, dl)
		type permit struct {
			id      int
			release func()
			err     error
		}
		results := make(chan permit, 3)
		wait := func(ctx context.Context, id int) {
			r, err := dl.Acquire(limits.WithPriority(ctx, int64(id)))
			results <- permit{id, r, err}
		}
		ctx, cancel := context.WithCancel(t.Context())
		go wait(t.Context(), 8)
		synctest.Wait()
		go wait(t.Context(), 2)
		go wait(ctx, 1)
		synctest.Wait()
		cancel()
		if r := <-results; r.id != 1 || !errors.Is(r.err, context.Canceled) {
			t.Fatalf("cancel=%+v", r)
		}
		a()
		high := <-results
		if high.id != 2 || high.err != nil {
			t.Fatalf("first waiter=%+v", high)
		}
		finish[0]()
		finish[1]()
		low := <-results
		if low.id != 8 || low.err != nil || p.snapshot().Downloads != 3 {
			t.Fatal("expansion did not release one waiter")
		}
		var wg sync.WaitGroup
		for _, release := range append(finish, high.release, low.release) {
			wg.Go(release)
			wg.Go(release)
		}
		wg.Wait()
		if s := p.snapshot(); s.Post != 0 || s.CheckpointBytes != 0 || s.Minimum != 2 || s.Downloads != 4 || dl.Load() != 0 || flight.Load() != 0 {
			t.Fatalf("after drain=%+v dl=%d flight=%d", s, dl.Load(), flight.Load())
		}
	})
}

func TestPressureCommitWaitAndFloor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "stage"), filepath.Join(dir, "final")
	if err := os.WriteFile(src, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		dl, flight := limits.NewSemaphore(3), limits.NewSemaphore(7)
		p := newDiskPressure(dl, flight)
		commit := limits.NewSemaphore(1)
		release := takePermit(t, commit)
		done := make(chan error, 1)
		go func() {
			_, err := commitToOutput(src, dst, commit, func(string, string) error { return syscall.EXDEV }, p)
			done <- err
		}()
		synctest.Wait()
		time.Sleep(time.Second)
		release()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if s := p.snapshot(); s.CommitWait < 100*time.Millisecond || commit.Load() != 0 {
			t.Fatalf("missing queue measurement: %+v", s)
		}
		for _, limit := range []int{3, 1, 2} {
			if limit != 3 {
				dl = limits.NewSemaphore(limit)
				p = newDiskPressure(dl, flight)
				p.commit(0, 5*time.Second)
			}
			var complete []func()
			for range 4 {
				_, end := p.downloaded(1, takePermit(t, dl), takePermit(t, flight))
				complete = append(complete, end)
				if len(complete) == 3 && p.snapshot().Pressured {
					t.Fatal("a slow commit without overflow should be debounced")
				}
				time.Sleep(time.Second)
			}
			if s := p.snapshot(); s.Downloads != min(2, limit) {
				t.Fatalf("limit %d: %+v", limit, s)
			}
			if limit == 1 {
				// Four pending outputs fill this entire window. Completing
				// one must restore the sole transfer slot even under pressure.
				if release, ok := dl.TryAcquire(); ok {
					release()
					t.Fatal("full window admitted another transfer")
				}
				complete[0]()
				takePermit(t, dl)()
			}
			for _, end := range complete {
				end()
			}
			if dl.Load() != 0 || flight.Load() != 0 {
				t.Fatal("leaked permits")
			}
		}
	})
}

func TestPressureReplacementAndCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newTestDownloader(&Downloader{cfg: simulateConfig(t)})
		d.downloadLimit = limits.NewSemaphore(1)
		if s := d.PressureSnapshot().Disk; s.Downloads != 1 || d.DownloadWindow() != 1 {
			t.Fatalf("stale ceiling after pool replacement: %+v", s)
		}
		held := takePermit(t, d.downloadLimit)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := d.downloadSelectedEnhancedMedia(ctx, selectedDownloadMedia{}, "aac", "owner", "out", &keyPrefetch{}, noStage)
			done <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("wait=%v", err)
		}
		held()
		m, err := d.downloadSelectedEnhancedMedia(t.Context(), selectedDownloadMedia{}, "aac", "owner", "out", &keyPrefetch{}, noStage)
		if err != nil {
			t.Fatal(err)
		}
		m.release()
		if d.downloadLimit.Load() != 0 || d.inFlightLimit.Load() != 0 || d.disk.downloads.sem.Load() != 0 {
			t.Fatal("replacement permit leaked")
		}
	})
}

func TestPressureBacklogSurvivesEarlyPermitReturn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newTestDownloader(&Downloader{cfg: simulateConfig(t)})
		m, err := d.withConfig(d.cfg).downloadSelectedEnhancedMedia(t.Context(), selectedDownloadMedia{estimatedBytes: 1 << 20}, "aac", "owner", "out", &keyPrefetch{}, noStage)
		if err != nil {
			t.Fatal(err)
		}
		defer m.release()
		m.remuxed()
		m.remuxed()
		if s := d.PressureSnapshot().Disk; s.Post != 1 || s.CheckpointBytes != 1<<20 || d.downloadLimit.Load() != 0 || d.inFlightLimit.Load() != 0 {
			t.Fatalf("remux must free fast-path permits but keep the checkpoint visible: %+v", s)
		}
		m.release()
		if s := d.PressureSnapshot().Disk; s.Post != 0 || s.CheckpointBytes != 0 {
			t.Fatalf("post cleanup: %+v", s)
		}
	})
}

func TestPressureImmediateCutAndCooldown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			count int
			size  int64
		}{{8, 16 << 20}, {2, 256 << 20}} {
			dl, flight := limits.NewSemaphore(16), limits.NewSemaphore(20)
			p := newDiskPressure(dl, flight)
			var finish []func()
			for i := range tc.count + 2 {
				if i == tc.count {
					time.Sleep(249 * time.Millisecond)
				}
				if i == tc.count+1 {
					time.Sleep(time.Millisecond)
				}
				remuxed, done := p.downloaded(tc.size, takePermit(t, dl), takePermit(t, flight))
				finish = append(finish, done)
				held := flight.Load()
				remuxed()
				s := p.snapshot()
				switch {
				case i < tc.count-1:
					if s.Pressured || flight.Load() != 0 {
						t.Fatalf("throttled early: %+v", s)
					}
				case i < tc.count+1:
					if !s.Pressured || s.Downloads != 8 || flight.Load() != held {
						t.Errorf("first cut missing or repeated before cooldown: %+v flight=%d", s, flight.Load())
					}
				default:
					if s.Downloads != 4 {
						t.Errorf("missing followup cut: %+v", s)
					}
				}
			}
			for _, end := range finish {
				end()
			}
			if dl.Load() != 0 || flight.Load() != 0 {
				t.Fatal("leaked permits after burst")
			}
		}
	})
}

// A track can hold an in-flight slot for key prefetch before the network
// pool shrinks. Returning the queued slot must not start an extra transfer.
func TestPressureRechecksQueuedTransfer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newTestDownloader(&Downloader{cfg: simulateConfig(t)})
		d.downloadLimit = limits.NewSemaphore(16)
		d.inFlightLimit = limits.NewSemaphore(20)
		d.disk = newDiskPressure(d.downloadLimit, d.inFlightLimit)
		var downloads, flights, finish []func()
		// Seven earlier tracks already returned both permits and are tagging.
		for range 7 {
			remuxed, f := d.disk.downloaded(1, takePermit(t, d.downloadLimit), takePermit(t, d.inFlightLimit))
			remuxed()
			finish = append(finish, f)
		}
		for range 16 {
			downloads = append(downloads, takePermit(t, d.downloadLimit))
			flights = append(flights, takePermit(t, d.inFlightLimit))
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			m, err := d.downloadSelectedEnhancedMedia(ctx, selectedDownloadMedia{estimatedBytes: 1 << 20}, "aac", "owner", "out", &keyPrefetch{}, noStage)
			m.release()
			done <- err
		}()
		synctest.Wait()
		for i := range downloads {
			_, f := d.disk.downloaded(1, downloads[i], flights[i])
			finish = append(finish, f)
		}
		synctest.Wait()
		// At Post=23 even the last download slot is parked, plus one waiter.
		if d.downloadLimit.Load() != d.downloadLimit.Limit()+1 {
			t.Errorf("unexpected transfer during burst: %d download permits held", d.downloadLimit.Load())
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("cancel: %v", err)
		}
		for _, f := range finish {
			f()
		}
		if d.inFlightLimit.Load() != 0 || d.downloadLimit.Load() != 0 {
			t.Fatal("permit leaked")
		}
	})
}

func TestPressurePreservesPriorityAcrossShrink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	job := limits.WithPriority(ctx, 1)
	for _, tc := range []struct {
		name      string
		low, high context.Context
	}{
		{"priority", limits.WithPriority(ctx, limits.BackgroundPriority), ctx},
		{"subpriority", limits.WithSubpriority(job, 11), limits.WithSubpriority(job, 10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dl, flight := limits.NewSemaphore(4), limits.NewSemaphore(6)
				d := newTestDownloader(&Downloader{cfg: simulateConfig(t), downloadLimit: dl, inFlightLimit: flight})
				d.disk = newDiskPressure(dl, flight)
				var downloads, flights, finish []func()
				for range 4 {
					downloads = append(downloads, takePermit(t, dl))
					flights = append(flights, takePermit(t, flight))
				}
				started := make(chan string, 2)
				backend := &fallbackTestBackend{onFetch: func(req fetchRequest) (encryptedMedia, error) {
					started <- req.songID
					return encryptedMedia{size: 1}, nil
				}}
				run := func(ctx context.Context, id string) {
					m, err := d.downloadSelectedEnhancedMediaWithBackend(ctx, backend, selectedDownloadMedia{songID: id}, "alac", "job", id, &keyPrefetch{}, noStage)
					if err != nil {
						t.Error(err)
					}
					m.release()
				}
				go run(tc.low, "low")
				synctest.Wait()
				go run(tc.high, "high")
				synctest.Wait()
				if dl.Load() != 6 || flight.Load() != 6 {
					t.Fatal("both tracks must hold flight permits and queue for download")
				}
				// The first two returns shrink downloads to two. All six
				// flight slots are still held against the new window of five.
				// The third return admits exactly one queued transfer.
				for i := range 3 {
					_, done := d.disk.downloaded(512<<20, downloads[i], flights[i])
					finish = append(finish, done)
				}
				synctest.Wait()
				if len(started) != 2 {
					t.Errorf("started %d transfers, want 2", len(started))
				} else if a, b := <-started, <-started; a != "high" || b != "low" {
					t.Errorf("transfer order = %s, %s, want high, low", a, b)
				}
				d.disk.returnPermits(downloads[3], flights[3])
				for _, done := range finish {
					done()
				}
				synctest.Wait()
				if dl.Load() != 0 || flight.Load() != 0 || d.disk.snapshot().Post != 0 {
					t.Fatal("leaked permits after shrink")
				}
			})
		})
	}
}

// A motion cover shares a download permit but has no flight permit. A
// concurrent audio burst can close the window while the cover is in use.
func TestPressureParksReturningMotionCover(t *testing.T) {
	t.Parallel()
	const name = "sq_hevc_2160_hi.mp4"
	srv := newMotionTestServer(t, map[string][]byte{name: make([]byte, 128)}, false)
	cfg := config.Default()
	cfg.Download.MaxParallelDownloads = 4
	cfg.Download.TempDir = t.TempDir()
	d := newTestDownloader(&Downloader{cfg: cfg})
	var finish []func()
	for range 4 {
		remuxed, done := d.disk.downloaded(1, takePermit(t, d.downloadLimit), takePermit(t, d.inFlightLimit))
		remuxed()
		finish = append(finish, done)
	}
	var once sync.Once
	d.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if filepath.Base(req.URL.Path) == name {
			once.Do(func() {
				_, done := d.disk.downloaded(512<<20, takePermit(t, d.downloadLimit), takePermit(t, d.inFlightLimit))
				finish = append(finish, done)
			})
		}
		return srv.Client().Transport.RoundTrip(req)
	})}
	if err := d.downloadMotionCoverFile(t.Context(), srv.URL+"/sq/master.m3u8", filepath.Join(t.TempDir(), "cover.mp4"), "hevc"); err != nil {
		t.Fatal(err)
	}
	if d.downloadLimit.Load() != 4 {
		t.Error("motion cover reopened download slot while post-download backlog filled window")
	}
	for _, done := range finish {
		done()
	}
	if d.downloadLimit.Load() != 0 || d.inFlightLimit.Load() != 0 {
		t.Fatal("leaked permits")
	}
}
