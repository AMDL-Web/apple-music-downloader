package media

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/logging"
)

const (
	// minLiveDecryptBytes skips spawning a speculative live-decrypt session for
	// tiny payloads smaller than any valid fragmented MP4 init+fragment.
	minLiveDecryptBytes int64 = 512

	// maxLiveDecryptSessions caps concurrent speculative live-decrypt sessions
	// so multi-track downloads do not multiply simultaneous checkpoint +
	// flat-*.m4a write streams on slow Btrfs/HDD/NTFS volumes or double peak
	// temp_dir usage when max_parallel_downloads is high.
	maxLiveDecryptSessions = 2
)

func liveDecryptSlots(decryptSlots int) int {
	return min(max(decryptSlots, 1), maxLiveDecryptSessions)
}

var (
	// errCheckpointReadShort is returned if the OS reports EOF on the read handle
	// before reaching stream.published (for example on a non-coherent remote FS).
	// downloadEnhancedCodec treats it as a transparent fallback to a fresh disk
	// decrypt from rawPath.
	errCheckpointReadShort = errors.New("checkpoint tail reader hit short EOF before published offset")
	errStreamReset         = errors.New("checkpoint stream reset")
)

// checkpointStream coordinates one sequential writer (fileSink) and one live
// reader (checkpointTailReader) sharing the same on-disk checkpoint file.
// The writer never blocks on the reader; the reader only reads bytes already
// committed to the OS file descriptor (published) and yields its decrypt permit
// while waiting for new bytes from the network.
type checkpointStream struct {
	mu        sync.Mutex
	cond      *sync.Cond
	path      string
	published int64
	total     int64
	eof       bool
	aborted   bool
	abortErr  error
}

func newCheckpointStream(path string, initialPublished, total int64) *checkpointStream {
	s := &checkpointStream{
		path:      path,
		published: initialPublished,
		total:     total,
	}
	s.cond = sync.NewCond(&s.mu)
	return s
}

func (s *checkpointStream) publish(n int64) {
	if s == nil || n <= 0 {
		return
	}
	s.mu.Lock()
	s.published += n
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *checkpointStream) markEOF() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.eof = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *checkpointStream) abort(err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.aborted {
		s.aborted = true
		s.abortErr = err
	}
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *checkpointStream) totalBytes() int64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	total := s.total
	if total <= 0 && s.eof {
		total = s.published
	}
	s.mu.Unlock()
	return total
}

// checkpointTailReader reads a growing checkpoint file sequentially from byte 0
// up to stream.published. Whenever it catches up to the writer before EOF, it
// releases its decryptLimit permit before sleeping on cond.Wait() and
// re-acquires the permit once more bytes arrive, preventing slow network
// transfers from starving other tracks on low-core CPUs.
type checkpointTailReader struct {
	ctx           context.Context
	stream        *checkpointStream
	f             *os.File
	pos           int64
	acquirePermit func(context.Context) (func(), error)
	releasePermit func()
	onWaitPermit  func(waiting bool)
	stopCtx       func() bool
	waitNS        atomic.Int64
	closed        bool
}

func (s *checkpointStream) openReader(
	ctx context.Context,
	acquirePermit func(context.Context) (func(), error),
	onWaitPermit func(waiting bool),
) (*checkpointTailReader, error) {
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	r := &checkpointTailReader{
		ctx:           ctx,
		stream:        s,
		f:             f,
		acquirePermit: acquirePermit,
		onWaitPermit:  onWaitPermit,
	}
	r.stopCtx = context.AfterFunc(ctx, func() {
		s.mu.Lock()
		s.cond.Broadcast()
		s.mu.Unlock()
	})
	return r, nil
}

func (r *checkpointTailReader) ensurePermit() error {
	if r.releasePermit != nil || r.acquirePermit == nil {
		return nil
	}
	if r.onWaitPermit != nil {
		r.onWaitPermit(true)
	}
	waitStart := time.Now()
	rel, err := r.acquirePermit(r.ctx)
	r.waitNS.Add(int64(time.Since(waitStart)))
	if r.onWaitPermit != nil {
		r.onWaitPermit(false)
	}
	if err != nil {
		return err
	}
	r.releasePermit = rel
	return nil
}

func (r *checkpointTailReader) dropPermit() {
	if r.releasePermit != nil {
		rel := r.releasePermit
		r.releasePermit = nil
		rel()
	}
}

func (r *checkpointTailReader) waitDuration() time.Duration {
	if r == nil {
		return 0
	}
	return time.Duration(r.waitNS.Load())
}

func (r *checkpointTailReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if err := r.ctx.Err(); err != nil {
			r.dropPermit()
			return 0, err
		}

		r.stream.mu.Lock()
		avail := r.stream.published - r.pos
		eof := r.stream.eof
		aborted := r.stream.aborted
		abortErr := r.stream.abortErr
		r.stream.mu.Unlock()

		if aborted {
			r.dropPermit()
			if abortErr != nil {
				return 0, abortErr
			}
			return 0, context.Canceled
		}
		if avail > 0 {
			if err := r.ensurePermit(); err != nil {
				return 0, err
			}
			want := int64(len(p))
			if avail < want {
				want = avail
			}
			n, err := r.f.Read(p[:want])
			r.pos += int64(n)
			if n > 0 {
				if err == io.EOF {
					err = nil
				}
				return n, err
			}
			if err == io.EOF {
				return 0, errCheckpointReadShort
			}
			return 0, err
		}
		if eof {
			// Hold the decrypt permit through progressive-mux trailer finalization.
			if err := r.ensurePermit(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}

		// Caught up to the download head while the transfer is still running:
		// yield decryptLimit so other ready tracks can use the CPU.
		r.dropPermit()

		waitStart := time.Now()
		r.stream.mu.Lock()
		for r.stream.published <= r.pos && !r.stream.eof && !r.stream.aborted && r.ctx.Err() == nil {
			r.stream.cond.Wait()
		}
		r.stream.mu.Unlock()
		r.waitNS.Add(int64(time.Since(waitStart)))
	}
}

func (r *checkpointTailReader) Close() error {
	if r == nil || r.closed {
		return nil
	}
	r.closed = true
	if r.stopCtx != nil {
		r.stopCtx()
	}
	r.dropPermit()
	if r.f != nil {
		return r.f.Close()
	}
	return nil
}

// liveDecryptSession runs decrypt + progressive M4A muxing asynchronously while
// an Enhanced HLS checkpoint is still downloading. It never mutates trackRun or
// publishes item progress directly; downloadEnhancedCodec claims it on attempt
// 1 and publishes all stage transitions from the track's own goroutine.
type liveDecryptSession struct {
	ctx        context.Context
	cancel     context.CancelFunc
	stream     *checkpointStream
	dlDoneOnce sync.Once
	dlDoneCh   chan struct{}

	// startedCh closes once the background goroutine has decided whether to run
	// decryption (started == true) or bail out cleanly (started == false).
	startedCh chan struct{}
	started   atomic.Bool
	done      chan struct{}
	claimed   atomic.Bool

	waitingPermit atomic.Bool
	progressBits  atomic.Uint64
	progressCh    chan struct{}

	mu            sync.Mutex
	staged        stagedFile
	cleanupStaged func()
	err           error
	workDuration  time.Duration
}

func startLiveDecrypt(
	parentCtx context.Context,
	d *Downloader,
	backend mediaBackend,
	codec, songID string,
	keys []string,
	reserve headReserveSpec,
	keysDone <-chan struct{},
	keysReady func() bool,
	stream *checkpointStream,
) *liveDecryptSession {
	liveCtx, cancel := context.WithCancel(parentCtx)
	s := &liveDecryptSession{
		ctx:        liveCtx,
		cancel:     cancel,
		stream:     stream,
		dlDoneCh:   make(chan struct{}),
		startedCh:  make(chan struct{}),
		done:       make(chan struct{}),
		progressCh: make(chan struct{}, 1),
	}

	go s.run(d, backend, codec, songID, keys, reserve, keysDone, keysReady)
	return s
}

func (s *liveDecryptSession) run(
	d *Downloader,
	backend mediaBackend,
	codec, songID string,
	keys []string,
	reserve headReserveSpec,
	keysDone <-chan struct{},
	keysReady func() bool,
) {
	defer close(s.done)
	defer s.cancel()

	startDecided := false
	markNotStarted := func() {
		if !startDecided {
			startDecided = true
			close(s.startedCh)
		}
	}
	defer markNotStarted()

	// Wait for keys before touching liveDecryptLimit or decryptLimit. If the
	// download completes first, bail out cleanly so downloadEnhancedCodec runs
	// prepareKeys to promote the key out of the background prefetch lane.
	if len(keys) > 0 {
		if keysDone == nil || keysReady == nil {
			return
		}
		if !keysReady() {
			select {
			case <-keysDone:
				if !keysReady() {
					return
				}
			case <-s.dlDoneCh:
				return
			case <-s.ctx.Done():
				return
			}
		}
	}

	if s.ctx.Err() != nil {
		return
	}

	// Bound concurrent speculative live-decrypt sessions so weak-CPU / NAS
	// hosts do not accumulate simultaneous flat-*.m4a write streams and temp
	// files while many tracks download in parallel.
	var releaseLive func()
	if d.liveDecryptLimit != nil {
		var ok bool
		releaseLive, ok = d.liveDecryptLimit.TryAcquire()
		if !ok {
			return
		}
		defer releaseLive()
	}

	if s.ctx.Err() != nil {
		return
	}

	staged, cleanup, err := backend.stage(encryptedMedia{codec: codec})
	if err != nil {
		return
	}

	reader, err := s.stream.openReader(
		s.ctx,
		func(ctx context.Context) (func(), error) {
			if d.decryptLimit == nil {
				return func() {}, nil
			}
			return d.decryptLimit.Acquire(ctx)
		},
		func(waiting bool) {
			s.waitingPermit.Store(waiting)
		},
	)
	if err != nil {
		cleanup()
		return
	}

	s.started.Store(true)
	startDecided = true
	close(s.startedCh)

	workStart := time.Now()
	decErr := backend.decrypt(s.ctx, decryptRequest{
		codec:   codec,
		songID:  songID,
		input:   reader,
		size:    s.stream.totalBytes(),
		staged:  staged,
		keys:    keys,
		reserve: reserve,
	}, decryptHooks{
		progress: func(p float64) {
			s.progressBits.Store(math.Float64bits(clampFrac(p)))
			select {
			case s.progressCh <- struct{}{}:
			default:
			}
		},
		inlineChecked: func(check inlineAudioCheck) {
			c := check
			staged.inlineCheck = &c
		},
		outputCodec: func(c string) {
			staged.codec = c
		},
	})
	_ = reader.Close()
	workEnd := time.Now()
	waitDur := reader.waitDuration()
	workDur := max(workEnd.Sub(workStart)-waitDur, 0)
	spanAttrs := []any{
		"codec", codec,
		"work_ms", logging.RoundMS(workDur),
		"wait_ms", logging.RoundMS(waitDur),
	}
	if decErr != nil {
		spanAttrs = append(spanAttrs, "err", decErr.Error())
	}
	logging.RecordPerfSpan(s.ctx, d.logger, "live_decrypt_mux", workStart, workEnd, spanAttrs...)

	if decErr != nil {
		cleanup()
		s.mu.Lock()
		s.err = decErr
		s.workDuration = workDur
		s.mu.Unlock()
		return
	}

	s.mu.Lock()
	s.staged = staged
	s.cleanupStaged = cleanup
	s.workDuration = workDur
	s.mu.Unlock()
}

// notifyDownloadDone tells a session still waiting on key prefetch that the
// download has finished and it should bail out if keys are not already warm.
func (s *liveDecryptSession) notifyDownloadDone() {
	if s == nil {
		return
	}
	s.dlDoneOnce.Do(func() {
		close(s.dlDoneCh)
	})
}

// claim transfers ownership of this session to the first decrypt attempt.
// Subsequent attempts (retries) receive false and fall back to disk decrypt.
func (s *liveDecryptSession) claim() bool {
	if s == nil {
		return false
	}
	return s.claimed.CompareAndSwap(false, true)
}

// abort cancels the session, waits for its goroutine to exit and close its
// file handle, and deletes any unclaimed staged output file.
func (s *liveDecryptSession) abort() {
	if s == nil {
		return
	}
	s.notifyDownloadDone()
	s.cancel()
	if s.stream != nil {
		s.stream.abort(context.Canceled)
	}
	<-s.done
	s.cleanupUnclaimedStaged()
}

// abortUnclaimed aborts the session only if no decrypt attempt claimed it.
func (s *liveDecryptSession) abortUnclaimed() {
	if s == nil {
		return
	}
	if s.claimed.CompareAndSwap(false, true) {
		s.abort()
	}
}

func (s *liveDecryptSession) cleanupUnclaimedStaged() {
	s.mu.Lock()
	cleanup := s.cleanupStaged
	s.cleanupStaged = nil
	s.mu.Unlock()
	if cleanup != nil {
		cleanup()
	}
}

// awaitStart waits for the session to decide whether live decryption started.
// Because notifyDownloadDone has already run before downloadSelectedEnhancedMedia
// returns, this unblocks immediately.
func (s *liveDecryptSession) awaitStart(ctx context.Context) bool {
	if s == nil {
		return false
	}
	select {
	case <-s.startedCh:
		return s.started.Load()
	case <-ctx.Done():
		s.abort()
		return false
	}
}

func (s *liveDecryptSession) isDone() bool {
	if s == nil {
		return true
	}
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *liveDecryptSession) progress() float64 {
	if s == nil {
		return 0
	}
	return math.Float64frombits(s.progressBits.Load())
}

// takeResult returns the completed session's staged output, cleanup function,
// active work duration, and error. Caller must have observed <-s.done.
func (s *liveDecryptSession) takeResult() (stagedFile, func(), time.Duration, error) {
	s.mu.Lock()
	staged := s.staged
	cleanup := s.cleanupStaged
	s.cleanupStaged = nil
	workDur := s.workDuration
	err := s.err
	s.mu.Unlock()
	if cleanup == nil {
		cleanup = func() {}
	}
	return staged, cleanup, workDur, err
}

func wrapReleaseWithLive(releaseInFlight func(), live *liveDecryptSession) func() {
	if live == nil {
		return releaseInFlight
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			live.abortUnclaimed()
			if releaseInFlight != nil {
				releaseInFlight()
			}
		})
	}
}
