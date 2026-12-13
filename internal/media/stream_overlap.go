package media

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/logging"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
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

// errCheckpointReadShort is returned if the OS reports EOF on the read handle
// before reaching stream.Published (for example on a non-coherent remote FS).
// downloadEnhancedCodec treats it as a transparent fallback to a fresh disk
// decrypt from rawPath.
var errCheckpointReadShort = cdnhttp.ErrCheckpointReadShort

type checkpointStream = cdnhttp.CheckpointStream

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
	waitDuration  time.Duration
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

	reader, err := s.stream.OpenReader(
		s.ctx,
		func(ctx context.Context) (func(), error) {
			if d.decryptLimit == nil {
				return func() {}, nil
			}
			if rel, ok := d.decryptLimit.TryAcquire(); ok {
				return rel, nil
			}
			s.waitingPermit.Store(true)
			defer s.waitingPermit.Store(false)
			return d.decryptLimit.Acquire(ctx)
		},
		nil,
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
		size:    s.stream.TotalBytes(),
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
		sampleRate: func(sr int) {
			staged.sampleRate = sr
		},
		headFaststart: func(ok bool) {
			staged.headFaststart = ok
		},
		loudness: func(apple *ammp4.Loudness, pcm *trackLoudness) {
			staged.appleLoudness = apple
			staged.pcmLoudness = pcm
		},
	})
	_ = reader.Close()
	workEnd := time.Now()
	waitDur := reader.WaitDuration()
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
		s.waitDuration = waitDur
		s.mu.Unlock()
		return
	}

	s.mu.Lock()
	s.staged = staged
	s.cleanupStaged = cleanup
	s.workDuration = workDur
	s.waitDuration = waitDur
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
		s.stream.Abort(context.Canceled)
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
