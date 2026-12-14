package media

import (
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/limits"
)

// diskPressure is shared by job clones. The original semaphores still own
// priority, cancellation and FIFO ordering. Shrinking only parks idle or
// returning permits, never waits for a holder and never interrupts work.
type diskPressure struct {
	mu                sync.Mutex
	downloads, flight parkedPermits
	diskStats
	highSince, lastCut time.Time
	reclaim            atomic.Bool
}

// CheckpointBytes counts the completed encrypted inputs still in use,
// including resumed bytes. It is not a filesystem free-space estimate.
// CommitWait and CommitWrite are EWMAs of queue and service time.
type diskStats struct {
	Downloads, Minimum, Cuts int
	Pressured                bool
	Post                     int
	CheckpointBytes          int64
	CommitWait, CommitWrite  time.Duration
}

type parkedPermits struct {
	sem    *limits.Semaphore
	parked []func()
}

func (p *parkedPermits) resize(target int, returning func()) {
	want := max(0, p.sem.Limit()-target)
	if returning != nil {
		if len(p.parked) < want {
			p.parked = append(p.parked, returning)
		} else {
			returning()
		}
	}
	for len(p.parked) > want {
		i := len(p.parked) - 1
		p.parked[i]()
		p.parked[i] = nil
		p.parked = p.parked[:i]
	}
	for len(p.parked) < want {
		release, ok := p.sem.TryAcquire()
		if !ok {
			break
		}
		p.parked = append(p.parked, release)
	}
}

func newDiskPressure(downloads, flight *limits.Semaphore) *diskPressure {
	return &diskPressure{
		downloads: parkedPermits{sem: downloads}, flight: parkedPermits{sem: flight},
		diskStats: diskStats{Downloads: downloads.Limit(), Minimum: downloads.Limit()},
	}
}

func (p *diskPressure) snapshot() diskStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.diskStats
}

func (p *diskPressure) commit(wait, write time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.CommitWait += (wait - p.CommitWait) / 4
	p.CommitWrite += (write - p.CommitWrite) / 4
}

func (p *diskPressure) update(now time.Time) {
	ceiling := p.downloads.sem.Limit()
	// The in-flight pool is sized as downloads + decrypts. Once all
	// decrypt and copy slots are accounted for, even short bursts must
	// retain their permits through commit. Debounce milder pressure.
	decrypts := p.flight.sem.Limit() - ceiling
	overflow := p.Post > decrypts+maxParallelCrossFSCommits || p.CheckpointBytes >= 512<<20
	slow := p.CommitWait >= 100*time.Millisecond || p.CommitWrite >= time.Second
	high := p.Post >= 6 || (slow && p.Post >= maxParallelCrossFSCommits)
	switch {
	case p.Post == 0:
		p.highSince = time.Time{}
		p.Downloads = ceiling
		p.Pressured = false
	case overflow || high:
		if p.highSince.IsZero() {
			p.highSince = now
		}
		const interval = 250 * time.Millisecond
		if (overflow || now.Sub(p.highSince) >= interval) && (!p.Pressured || now.Sub(p.lastCut) >= interval) {
			p.Pressured = true
			if p.Downloads > 2 {
				p.Downloads = max(2, p.Downloads/2)
				p.Minimum = min(p.Minimum, p.Downloads)
				p.lastCut = now
				p.Cuts++
			}
		}
	default:
		p.highSince = time.Time{}
		if p.Post <= 2 && p.CheckpointBytes <= 128<<20 {
			p.Downloads = min(ceiling, p.Downloads+1)
			p.Pressured = p.Downloads < ceiling
		}
	}
}

// On a slow sink, even two downloads can outrun it indefinitely. Bound
// the whole pipeline as well, leaving room for all three parallel copies.
func (p *diskPressure) balance(download, flight func()) {
	window := p.flight.sem.Limit()
	if p.Pressured {
		window = min(window, p.Downloads+maxParallelCrossFSCommits)
	}
	p.downloads.resize(p.Downloads, download)
	p.flight.resize(window, flight)
	p.reclaim.Store(len(p.flight.parked) < p.flight.sem.Limit()-window)
}

// In-flight slots are acquired before the download queue. If shrinking
// the pipeline could not park enough slots, reclaim them from these
// waiters before they start any I/O. Each retry parks one more permit
// and re-enters the original priority queue holding neither resource.
func (p *diskPressure) yieldQueued(download, flight func()) bool {
	if p == nil || !p.reclaim.Load() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reclaim.Load() {
		return false
	}
	p.balance(download, flight)
	return true
}

func (p *diskPressure) downloaded(size int64, download, flight func()) (remuxed, finished func()) {
	p.mu.Lock()
	p.Post++
	p.CheckpointBytes += size
	p.update(time.Now())
	p.balance(download, nil)
	p.mu.Unlock()
	// Preserve the original early return on a healthy sink. Keep accounting
	// for the checkpoint until final cleanup even across a finalize retry.
	remuxed = func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if flight != nil && !p.Pressured {
			flight()
			flight = nil
		}
	}
	finished = sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.Post--
		p.CheckpointBytes -= size
		p.update(time.Now())
		p.balance(nil, flight)
		flight = nil
	})
	return remuxed, finished
}

// Fixtures may replace either pool. A parked permit must always belong
// to the semaphore from which it was acquired.
func (d *Downloader) diskController() *diskPressure {
	if p := d.disk; p != nil && p.downloads.sem == d.downloadLimit && p.flight.sem == d.inFlightLimit {
		return p
	}
	return nil
}

func (p *diskPressure) failed(download, flight func()) {
	if p == nil {
		if download != nil {
			download()
		}
		flight()
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.balance(download, flight)
}
