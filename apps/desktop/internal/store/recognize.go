package store

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/playerrpc"
)

const (
	maxRecognizeHistory         = 12
	recognizePlaybackPrefetchTO = 12 * time.Second
)

// RecognizeHistoryEntry records one matched clip from the current session.
type RecognizeHistoryEntry struct {
	FileName string
	Source   string // "mic", "system", or "file"
	At       time.Time
	Result   client.RecognizeResult
}

// RecognizeState holds the current audio recognition attempt (file, live mic,
// or system loopback audio) and session history.
type RecognizeState struct {
	Busy           bool
	Listening      bool
	Stage          string // "decoding", "matching", or "listening"
	FileName       string
	FileSize       int64
	ListenSource   string // "mic" or "system"
	ListenElapsed  time.Duration
	ListenLevel    float32
	ListenHasAudio bool
	ListenAttempt  int
	ProbeInFlight  bool
	Result         *client.RecognizeResult
	Err            string
	ErrKind        string
	History        []RecognizeHistoryEntry

	seq             uint64
	reqCtx          context.Context
	reqCancel       context.CancelFunc
	owner           recognizeOwner
	prefetchKey     string
	prefetchDone    bool
	prefetchWaiters []func()
}

// A file picker can outlive its account before Busy is set. A successful
// match can outlive it while waiting for automatic playback. Keep the owner
// for the entire generation, including both of these idle intervals.
type recognizeOwner struct {
	defaultAccount, regionalAccount, region string
	known                                   bool
}

func (s *Store) recognizeOwner() recognizeOwner {
	sf := s.SearchRegion()
	return recognizeOwner{s.browseOwner(""), s.browseOwner(sf), sf, s.Server.Accounts != nil}
}

func (s *Store) onRecognizeAccountChanged() {
	r := &s.Recognize
	if r.seq == 0 {
		return
	}
	next := s.recognizeOwner()
	if !r.owner.known {
		// A first account snapshot on a cold connection establishes the owner.
		r.owner = next
	} else if next != r.owner {
		s.CancelRecognizePending()
	}
}

func (s *Store) nextRecognizeSeq() uint64 {
	r := &s.Recognize
	if r.reqCancel != nil {
		r.reqCancel()
	}
	r.reqCtx, r.reqCancel = nil, nil
	r.prefetchKey, r.prefetchDone, r.prefetchWaiters = "", false, nil
	r.owner = s.recognizeOwner()
	r.seq++
	return r.seq
}

// RecognizeContext returns a cancellable context bound to the active
// recognition generation seq. Advancing seq (stop, leave, supersede,
// account switch, reset) or closing the store cancels it.
func (s *Store) RecognizeContext(seq uint64) context.Context {
	if s == nil || seq == 0 || seq != s.Recognize.seq {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}
	r := &s.Recognize
	if r.reqCtx == nil {
		parent := s.ctx
		if parent == nil {
			parent = context.Background()
		}
		r.reqCtx, r.reqCancel = context.WithCancel(parent)
	}
	return r.reqCtx
}

// RecognizeSeq returns the current recognition generation token.
func (s *Store) RecognizeSeq() uint64 {
	if s == nil {
		return 0
	}
	return s.Recognize.seq
}

// BeginRecognizeListen starts a new live audio capture session ("mic" or
// "system") and returns its sequence token.
func (s *Store) BeginRecognizeListen(source string) uint64 {
	if source != "system" {
		source = "mic"
	}
	r := &s.Recognize
	s.nextRecognizeSeq()
	r.Busy = false
	r.Listening = true
	r.Stage = "listening"
	r.FileName = ""
	r.FileSize = 0
	r.ListenSource = source
	r.ListenElapsed = 0
	r.ListenLevel = 0
	r.ListenHasAudio = false
	r.ListenAttempt = 0
	r.ProbeInFlight = false
	r.Result = nil
	r.Err = ""
	r.ErrKind = ""
	s.markDirty(DirtyRecognize)
	return r.seq
}

// UpdateRecognizeListen publishes live elapsed time, normalized audio level,
// and whether non-silent audio has been detected for the active session.
func (s *Store) UpdateRecognizeListen(seq uint64, elapsed time.Duration, level float32, hasAudio bool) {
	r := &s.Recognize
	if !r.Listening || seq != r.seq {
		return
	}
	r.ListenElapsed = elapsed
	r.ListenLevel = level
	if hasAudio {
		r.ListenHasAudio = true
	}
	s.markDirty(DirtyRecognize)
}

// FinishRecognizeNoMatch completes an active listening session as unmatched
// (for example, when system audio remained silent until timeout).
func (s *Store) FinishRecognizeNoMatch(seq uint64) {
	r := &s.Recognize
	if !r.Listening || seq != r.seq {
		return
	}
	s.nextRecognizeSeq()
	r.Listening = false
	r.Busy = false
	r.ProbeInFlight = false
	r.Stage = ""
	r.ListenLevel = 0
	r.Result = &client.RecognizeResult{Matched: false}
	r.Err = ""
	s.markDirty(DirtyRecognize)
}

// StopRecognizeListen ends the active live capture session cleanly without
// setting an error.
func (s *Store) StopRecognizeListen(seq uint64) {
	r := &s.Recognize
	if seq != 0 && seq != r.seq {
		return
	}
	if !r.Listening {
		return
	}
	s.nextRecognizeSeq()
	r.Listening = false
	r.ProbeInFlight = false
	r.Stage = ""
	r.ListenLevel = 0
	s.markDirty(DirtyRecognize)
}

func recognitionFailure(err error) (message string, rateLimited bool) {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && (apiErr.Status == http.StatusTooManyRequests || apiErr.Code == "upstream_rate_limited") {
		return locales.RecognizeRateLimited(), true
	}
	return err.Error(), false
}

// ProbeRecognizeListen submits a progressive Shazam signature while capture
// keeps running. On a match, it finishes the session and invokes onDone with
// matched=true and the matched result so the caller can stop hardware capture
// immediately and optionally hand off synced playback.
func (s *Store) ProbeRecognizeListen(seq uint64, storefront string, sig client.RecognizeSignature, final bool, onDone func(matched bool, res client.RecognizeResult)) {
	r := &s.Recognize
	if !r.Listening || seq != r.seq || r.ProbeInFlight {
		return
	}
	c := s.client
	if c == nil {
		if onDone != nil {
			onDone(false, client.RecognizeResult{})
		}
		s.FailRecognize(seq, "Backend is not connected")
		return
	}
	reqCtx := s.RecognizeContext(seq)
	source := r.ListenSource
	if source == "" {
		source = "mic"
	}
	r.ProbeInFlight = true
	r.ListenAttempt++
	s.markDirty(DirtyRecognize)

	go func() {
		res, err := c.RecognizeSignatures(reqCtx, storefront, []client.RecognizeSignature{sig})
		if reqCtx.Err() != nil {
			return
		}
		s.postIf(reqCtx, func() {
			if seq != r.seq || !r.Listening {
				return
			}
			r.ProbeInFlight = false
			if err != nil {
				message, rateLimited := recognitionFailure(err)
				if final || rateLimited {
					s.nextRecognizeSeq()
					r.Listening = false
					r.Busy = false
					r.Stage = ""
					r.ListenLevel = 0
					r.Result = nil
					r.Err = message
					r.ErrKind = ""
					s.markDirty(DirtyRecognize)
					if onDone != nil {
						onDone(false, client.RecognizeResult{})
					}
					return
				}
				s.markDirty(DirtyRecognize)
				return
			}
			if res.Matched {
				r.Listening = false
				r.Busy = false
				r.Stage = ""
				r.ListenLevel = 0
				s.recordRecognizeResult("", source, res)
				if onDone != nil {
					onDone(true, res)
				}
				return
			}
			if final {
				s.nextRecognizeSeq()
				r.Listening = false
				r.Busy = false
				r.Stage = ""
				r.ListenLevel = 0
				copied := res
				r.Result = &copied
				r.Err = ""
				s.markDirty(DirtyRecognize)
				if onDone != nil {
					onDone(false, res)
				}
				return
			}
			s.markDirty(DirtyRecognize)
		})
	}()
}

// BeginRecognizeFile reserves a recognition generation token for an async
// file picker or drop read. Retire a previous decode even if this picker
// is cancelled, but keep completed matches visible until a file is chosen.
func (s *Store) BeginRecognizeFile() uint64 {
	s.CancelRecognizePending()
	return s.Recognize.seq
}

// BeginRecognizeDecoding marks a new file clip recognition attempt in the
// decoding phase and returns a sequence token so stale callbacks are ignored.
func (s *Store) BeginRecognizeDecoding(fileName string, size int64) uint64 {
	seq := s.BeginRecognizeFile()
	s.BeginRecognizeDecodingFor(seq, fileName, size)
	return seq
}

// BeginRecognizeDecodingFor transitions pending request seq into decoding.
func (s *Store) BeginRecognizeDecodingFor(seq uint64, fileName string, size int64) bool {
	r := &s.Recognize
	if seq == 0 || seq != r.seq {
		return false
	}
	r.Busy = true
	r.Listening = false
	r.ProbeInFlight = false
	r.Stage = "decoding"
	r.FileName = fileName
	r.FileSize = size
	r.ListenSource = ""
	r.ListenElapsed = 0
	r.ListenLevel = 0
	r.ListenHasAudio = false
	r.Result = nil
	r.Err = ""
	r.ErrKind = ""
	s.markDirty(DirtyRecognize)
	return true
}

// CancelRecognizePending invalidates in-flight file/live/auto-play callbacks
// and clears active Busy/Listening state while keeping Result and History.
func (s *Store) CancelRecognizePending() {
	r := &s.Recognize
	s.nextRecognizeSeq()
	wasBusy := r.Busy
	changed := r.Busy || r.Listening || r.ProbeInFlight || r.Stage != "" || r.ListenLevel != 0
	r.Busy, r.Listening, r.ProbeInFlight, r.Stage, r.ListenLevel = false, false, false, "", 0
	if wasBusy {
		r.FileName, r.FileSize = "", 0
	}
	if changed {
		s.markDirty(DirtyRecognize)
	}
}

// resetRecognizeView cancels in-flight recognition work and clears active
// result/error state on connection reset while preserving session history and
// advancing seq monotonically so stale callbacks can never match a later run.
func (s *Store) resetRecognizeView() {
	r := &s.Recognize
	if r.seq == 0 && r.reqCancel == nil && !r.Busy && !r.Listening && !r.ProbeInFlight &&
		r.Stage == "" && r.FileName == "" && r.FileSize == 0 && r.ListenSource == "" &&
		r.ListenElapsed == 0 && r.ListenLevel == 0 && !r.ListenHasAudio && r.ListenAttempt == 0 &&
		r.Result == nil && r.Err == "" {
		return
	}
	s.nextRecognizeSeq()
	r.Busy, r.Listening, r.ProbeInFlight, r.Stage = false, false, false, ""
	r.FileName, r.FileSize, r.ListenSource = "", 0, ""
	r.ListenElapsed, r.ListenLevel, r.ListenHasAudio, r.ListenAttempt = 0, 0, false, 0
	r.Result = nil
	r.Err = ""
	r.ErrKind = ""
}

// ClearRecognizeError clears any displayed recognition error without disturbing
// session history or a completed match.
func (s *Store) ClearRecognizeError() {
	r := &s.Recognize
	if r.Err == "" && r.ErrKind == "" {
		return
	}
	r.Err, r.ErrKind = "", ""
	s.markDirty(DirtyRecognize)
}

// ClassifyRecognizeError maps low-level audio capture / backend errors into a
// structured error kind so the Recognize screen can render localized copy and
// re-translate dynamically on locale switches.
func ClassifyRecognizeError(msg string) (kind, text string) {
	trimmed := strings.TrimSpace(msg)
	if trimmed == "" {
		return "", ""
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.Contains(lower, "permission denied"),
		strings.Contains(lower, "access is denied"),
		strings.Contains(lower, "notallowederror"),
		strings.Contains(lower, "authorization"),
		strings.Contains(lower, "privacy"):
		return "permission", locales.RecognizeErrPermission()
	case strings.Contains(lower, "no default"),
		strings.Contains(lower, "no audio"),
		strings.Contains(lower, "no capture device"),
		strings.Contains(lower, "no input device"),
		strings.Contains(lower, "device not found"),
		strings.Contains(lower, "notfounderror"):
		return "no_device", locales.RecognizeErrNoDevice()
	case strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "pulseaudio"),
		strings.Contains(lower, "pipewire"),
		strings.Contains(lower, "pa_context"),
		strings.Contains(lower, "alsa"),
		strings.Contains(lower, "audio daemon"),
		strings.Contains(lower, "server unavailable"),
		strings.Contains(lower, "connect to audio"),
		strings.Contains(lower, "wasapi"),
		strings.Contains(lower, "coreaudio"):
		return "audio_service", locales.RecognizeErrAudioService()
	}
	return "", trimmed
}

// RecognizeErrorText returns the current recognition error localized in the
// active UI language.
func (r *RecognizeState) RecognizeErrorText() string {
	switch r.ErrKind {
	case "permission":
		return locales.RecognizeErrPermission()
	case "no_device":
		return locales.RecognizeErrNoDevice()
	case "audio_service":
		return locales.RecognizeErrAudioService()
	case "capture_failed":
		return locales.RecognizeErrCaptureFailed()
	case "not_connected":
		return locales.StoreNotConnected()
	}
	return r.Err
}

// FailRecognize records a local decode, capture, or validation error for seq.
// Zero or stale tokens are ignored so late callbacks cannot clobber newer runs.
func (s *Store) FailRecognize(seq uint64, msg string) {
	r := &s.Recognize
	if seq == 0 || seq != r.seq {
		return
	}
	s.nextRecognizeSeq()
	r.Busy, r.Listening, r.ProbeInFlight, r.Stage = false, false, false, ""
	r.FileName, r.FileSize, r.ListenElapsed, r.ListenLevel, r.ListenHasAudio = "", 0, 0, 0, false
	r.Result = nil
	r.ErrKind, r.Err = ClassifyRecognizeError(msg)
	s.markDirty(DirtyRecognize)
}

// FailRecognizeCapture records an audio capture failure with structured
// localization, falling back to a generic localized capture failure rather than
// leaking raw English driver errors.
func (s *Store) FailRecognizeCapture(seq uint64, msg string) {
	r := &s.Recognize
	if seq == 0 || seq != r.seq {
		return
	}
	s.nextRecognizeSeq()
	r.Busy, r.Listening, r.ProbeInFlight, r.Stage = false, false, false, ""
	r.FileName, r.FileSize, r.ListenElapsed, r.ListenLevel, r.ListenHasAudio = "", 0, 0, 0, false
	r.Result = nil
	kind, text := ClassifyRecognizeError(msg)
	if kind == "" {
		kind, text = "capture_failed", locales.RecognizeErrCaptureFailed()
	}
	r.ErrKind, r.Err = kind, text
	s.markDirty(DirtyRecognize)
}

// RecognizeSignatures submits client-computed Shazam signatures to the backend.
func (s *Store) RecognizeSignatures(seq uint64, fileName string, size int64, storefront string, sigs []client.RecognizeSignature) {
	r := &s.Recognize
	if seq == 0 {
		seq = s.nextRecognizeSeq()
	} else if seq != r.seq {
		return
	}
	c := s.client
	if c == nil {
		s.FailRecognize(seq, locales.StoreNotConnected())
		s.Recognize.ErrKind = "not_connected"
		return
	}
	reqCtx := s.RecognizeContext(seq)
	r.Busy = true
	r.Listening = false
	r.Stage = "matching"
	r.FileName = fileName
	r.FileSize = size
	r.Result = nil
	r.Err = ""
	r.ErrKind = ""
	s.markDirty(DirtyRecognize)

	go func() {
		res, err := c.RecognizeSignatures(reqCtx, storefront, sigs)
		if reqCtx.Err() != nil {
			return
		}
		s.postIf(reqCtx, func() {
			s.finishRecognize(seq, fileName, res, err)
		})
	}()
}

func (s *Store) finishRecognize(seq uint64, fileName string, res client.RecognizeResult, err error) {
	r := &s.Recognize
	if seq != r.seq {
		return
	}
	r.Busy = false
	r.Listening = false
	r.Stage = ""
	if err != nil {
		s.nextRecognizeSeq()
		r.Result = nil
		r.Err, _ = recognitionFailure(err)
		r.ErrKind = ""
		s.markDirty(DirtyRecognize)
		return
	}
	s.recordRecognizeResult(fileName, "file", res)
}

func (s *Store) recordRecognizeResult(fileName, source string, res client.RecognizeResult) {
	r := &s.Recognize
	s.nextRecognizeSeq()
	copied := res
	r.Result = &copied
	r.Err = ""
	r.ErrKind = ""
	r.ListenSource = source
	if copied.Matched {
		entry := RecognizeHistoryEntry{
			FileName: fileName,
			Source:   source,
			At:       time.Now(),
			Result:   copied,
		}
		filtered := make([]RecognizeHistoryEntry, 0, min(len(r.History)+1, maxRecognizeHistory))
		filtered = append(filtered, entry)
		for _, prev := range r.History {
			if len(filtered) >= maxRecognizeHistory {
				break
			}
			if sameRecognizeEntry(prev.Result, copied) {
				continue
			}
			filtered = append(filtered, prev)
		}
		r.History = filtered
	}
	s.markDirty(DirtyRecognize)
}

func sameRecognizeEntry(a, b client.RecognizeResult) bool {
	if a.Song != nil && b.Song != nil && a.Song.ID != "" && a.Song.ID == b.Song.ID {
		return true
	}
	return a.Match.ShazamKey != "" && a.Match.ShazamKey == b.Match.ShazamKey
}

// SelectRecognizeHistory restores a previous match into the primary view.
func (s *Store) SelectRecognizeHistory(idx int) {
	r := &s.Recognize
	if idx < 0 || idx >= len(r.History) {
		return
	}
	entry := r.History[idx]
	copied := entry.Result
	s.nextRecognizeSeq()
	r.Busy, r.Listening, r.ProbeInFlight, r.Stage = false, false, false, ""
	r.FileName, r.FileSize, r.ListenSource = entry.FileName, 0, entry.Source
	r.ListenElapsed, r.ListenLevel, r.ListenHasAudio = 0, 0, false
	r.Result = &copied
	r.Err = ""
	s.markDirty(DirtyRecognize)
}

// ResetRecognize clears the current active match/error while keeping history.
func (s *Store) ResetRecognize() {
	r := &s.Recognize
	s.nextRecognizeSeq()
	r.Busy = false
	r.Listening = false
	r.ProbeInFlight = false
	r.Stage = ""
	r.FileName = ""
	r.FileSize = 0
	r.ListenSource = ""
	r.ListenElapsed = 0
	r.ListenLevel = 0
	r.ListenHasAudio = false
	r.Result = nil
	r.Err = ""
	s.markDirty(DirtyRecognize)
}

// ClearRecognizeHistory removes all session recognition history entries.
func (s *Store) ClearRecognizeHistory() {
	s.Recognize.History = nil
	s.markDirty(DirtyRecognize)
}

// PrefetchRecognizedPlayback warms the Apple Music HLS M3U8 manifest and
// FairPlay content keys in the background for a newly recognized song so
// clicking Play starts immediately. Safe to call repeatedly; deduplicates
// back-to-back requests for the same song/storefront/stream tuple.
func (s *Store) PrefetchRecognizedPlayback(songID, storefront string, stream playerstate.Stream) {
	s.PrefetchRecognizedPlaybackWith(songID, storefront, stream, nil)
}

// PrefetchRecognizedPlaybackWith warms M3U8 and FairPlay keys like
// PrefetchRecognizedPlayback and invokes onReady on the UI thread as soon as
// the warm-up finishes (or immediately if already warmed for the same key).
func (s *Store) PrefetchRecognizedPlaybackWith(songID, storefront string, stream playerstate.Stream, onReady func()) {
	if s == nil || s.client == nil || s.ctx == nil {
		if onReady != nil {
			onReady()
		}
		return
	}
	songID = strings.TrimSpace(songID)
	storefront = strings.TrimSpace(storefront)
	if songID == "" {
		if onReady != nil {
			onReady()
		}
		return
	}
	st := stream.Normalized()
	key := songID + "|" + storefront + "|" + st.Level + "|" + st.Atmos + "|" + st.Policy
	r := &s.Recognize
	if r.seq == 0 {
		s.nextRecognizeSeq()
	}
	if r.prefetchKey == key {
		if r.prefetchDone {
			if onReady != nil {
				onReady()
			}
			return
		}
		if onReady != nil {
			r.prefetchWaiters = append(r.prefetchWaiters, onReady)
		}
		return
	}
	r.prefetchKey = key
	r.prefetchDone = false
	r.prefetchWaiters = nil
	if onReady != nil {
		r.prefetchWaiters = append(r.prefetchWaiters, onReady)
	}

	c := s.client
	parent := s.RecognizeContext(r.seq)
	go func() {
		ctx, cancel := context.WithTimeout(parent, recognizePlaybackPrefetchTO)
		defer cancel()
		_, _ = c.Player().Resolve(ctx, playerrpc.ResolveRequest{
			SongID:     songID,
			Storefront: storefront,
			Level:      st.Level,
			Atmos:      st.Atmos,
			Policy:     st.Policy,
			Ahead:      true,
		})
		s.postIf(parent, func() {
			if r.prefetchKey != key {
				return
			}
			r.prefetchDone = true
			waiters := r.prefetchWaiters
			r.prefetchWaiters = nil
			for _, fn := range waiters {
				if fn != nil {
					fn()
				}
			}
		})
	}()
}
