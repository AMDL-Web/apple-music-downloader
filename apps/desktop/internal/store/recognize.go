package store

import (
	"bytes"
	"strings"
	"time"

	"amdl/internal/client"
)

const maxRecognizeHistory = 12

// RecognizeHistoryEntry records one matched clip from the current session.
type RecognizeHistoryEntry struct {
	FileName string
	Source   string // "mic" or "file"
	At       time.Time
	Result   client.RecognizeResult
}

// RecognizeState holds the current audio recognition attempt (file or live mic)
// and session history.
type RecognizeState struct {
	Busy          bool
	Listening     bool
	Stage         string // "decoding", "matching", or "listening"
	FileName      string
	FileSize      int64
	ListenElapsed time.Duration
	ListenLevel   float32
	ListenAttempt int
	ProbeInFlight bool
	Result        *client.RecognizeResult
	Err           string
	History       []RecognizeHistoryEntry

	seq uint64
}

// BeginRecognizeListen starts a new live microphone listening session and
// returns its sequence token.
func (s *Store) BeginRecognizeListen() uint64 {
	r := &s.Recognize
	r.seq++
	r.Busy = false
	r.Listening = true
	r.Stage = "listening"
	r.FileName = ""
	r.FileSize = 0
	r.ListenElapsed = 0
	r.ListenLevel = 0
	r.ListenAttempt = 0
	r.ProbeInFlight = false
	r.Result = nil
	r.Err = ""
	s.markDirty(DirtyRecognize)
	return r.seq
}

// UpdateRecognizeListen publishes live elapsed time and normalized audio level
// for the active listening session.
func (s *Store) UpdateRecognizeListen(seq uint64, elapsed time.Duration, level float32) {
	r := &s.Recognize
	if !r.Listening || seq != r.seq {
		return
	}
	r.ListenElapsed = elapsed
	r.ListenLevel = level
	s.markDirty(DirtyRecognize)
}

// StopRecognizeListen ends the active microphone session cleanly without
// setting an error.
func (s *Store) StopRecognizeListen(seq uint64) {
	r := &s.Recognize
	if seq != 0 && seq != r.seq {
		return
	}
	if !r.Listening {
		return
	}
	r.seq++
	r.Listening = false
	r.ProbeInFlight = false
	r.Stage = ""
	r.ListenLevel = 0
	s.markDirty(DirtyRecognize)
}

// ProbeRecognizeListen submits a progressive Shazam signature while the
// microphone keeps recording. On a match, it finishes the session and invokes
// onDone so the caller stops hardware capture at once.
func (s *Store) ProbeRecognizeListen(seq uint64, storefront string, sig client.RecognizeSignature, final bool, onDone func()) {
	r := &s.Recognize
	if !r.Listening || seq != r.seq || r.ProbeInFlight {
		return
	}
	c, ctx := s.client, s.ctx
	if c == nil {
		if onDone != nil {
			onDone()
		}
		s.FailRecognize(seq, "Backend is not connected")
		return
	}
	r.ProbeInFlight = true
	r.ListenAttempt++
	s.markDirty(DirtyRecognize)

	go func() {
		res, err := c.RecognizeSignatures(ctx, storefront, []client.RecognizeSignature{sig})
		s.postIf(ctx, func() {
			if seq != r.seq || !r.Listening {
				return
			}
			r.ProbeInFlight = false
			if err != nil {
				if final || strings.Contains(strings.ToLower(err.Error()), "rate") {
					r.Listening = false
					r.Stage = ""
					r.ListenLevel = 0
					r.Err = err.Error()
					s.markDirty(DirtyRecognize)
					if onDone != nil {
						onDone()
					}
					return
				}
				// Transient probe error on an intermediate window: keep listening for the next window.
				s.markDirty(DirtyRecognize)
				return
			}
			if res.Matched {
				r.Listening = false
				r.Busy = false
				r.Stage = ""
				r.ListenLevel = 0
				s.recordRecognizeResult("", "mic", res)
				if onDone != nil {
					onDone()
				}
				return
			}
			if final {
				r.Listening = false
				r.Busy = false
				r.Stage = ""
				r.ListenLevel = 0
				copied := res
				r.Result = &copied
				r.Err = ""
				s.markDirty(DirtyRecognize)
				if onDone != nil {
					onDone()
				}
				return
			}
			s.markDirty(DirtyRecognize)
		})
	}()
}

// BeginRecognizeDecoding marks a new file clip recognition attempt in the
// decoding phase and returns a sequence token so stale callbacks are ignored.
func (s *Store) BeginRecognizeDecoding(fileName string, size int64) uint64 {
	r := &s.Recognize
	r.seq++
	r.Busy = true
	r.Listening = false
	r.ProbeInFlight = false
	r.Stage = "decoding"
	r.FileName = fileName
	r.FileSize = size
	r.ListenLevel = 0
	r.Result = nil
	r.Err = ""
	s.markDirty(DirtyRecognize)
	return r.seq
}

// FailRecognize records a local decode, microphone, or validation error for seq.
func (s *Store) FailRecognize(seq uint64, msg string) {
	r := &s.Recognize
	if seq != 0 && seq != r.seq {
		return
	}
	r.Busy = false
	r.Listening = false
	r.ProbeInFlight = false
	r.Stage = ""
	r.ListenLevel = 0
	r.Err = strings.TrimSpace(msg)
	s.markDirty(DirtyRecognize)
}

// RecognizeSignatures submits client-computed Shazam signatures to the backend.
func (s *Store) RecognizeSignatures(seq uint64, fileName string, size int64, storefront string, sigs []client.RecognizeSignature) {
	r := &s.Recognize
	if seq == 0 {
		r.seq++
		seq = r.seq
	} else if seq != r.seq {
		return
	}
	c, ctx := s.client, s.ctx
	if c == nil {
		s.FailRecognize(seq, "Backend is not connected")
		return
	}
	r.Busy = true
	r.Listening = false
	r.Stage = "matching"
	r.FileName = fileName
	r.FileSize = size
	r.Result = nil
	r.Err = ""
	s.markDirty(DirtyRecognize)

	go func() {
		res, err := c.RecognizeSignatures(ctx, storefront, sigs)
		s.postIf(ctx, func() {
			s.finishRecognize(seq, fileName, res, err)
		})
	}()
}

// RecognizeFile uploads an audio clip to POST /api/v1/recognize/file.
func (s *Store) RecognizeFile(seq uint64, fileName string, data []byte, storefront string) {
	r := &s.Recognize
	if seq == 0 {
		r.seq++
		seq = r.seq
	} else if seq != r.seq {
		return
	}
	c, ctx := s.client, s.ctx
	if c == nil {
		s.FailRecognize(seq, "Backend is not connected")
		return
	}
	r.Busy = true
	r.Listening = false
	r.Stage = "matching"
	r.FileName = fileName
	r.FileSize = int64(len(data))
	r.Result = nil
	r.Err = ""
	s.markDirty(DirtyRecognize)

	payload := append([]byte(nil), data...)
	go func() {
		res, err := c.RecognizeFile(ctx, storefront, fileName, bytes.NewReader(payload))
		s.postIf(ctx, func() {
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
		r.Err = err.Error()
		s.markDirty(DirtyRecognize)
		return
	}
	s.recordRecognizeResult(fileName, "file", res)
}

func (s *Store) recordRecognizeResult(fileName, source string, res client.RecognizeResult) {
	r := &s.Recognize
	copied := res
	r.Result = &copied
	r.Err = ""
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
	r.Busy = false
	r.Listening = false
	r.ProbeInFlight = false
	r.Stage = ""
	r.FileName = entry.FileName
	r.Result = &copied
	r.Err = ""
	s.markDirty(DirtyRecognize)
}

// ResetRecognize clears the current active match/error while keeping history.
func (s *Store) ResetRecognize() {
	r := &s.Recognize
	r.seq++
	r.Busy = false
	r.Listening = false
	r.ProbeInFlight = false
	r.Stage = ""
	r.FileName = ""
	r.FileSize = 0
	r.ListenElapsed = 0
	r.ListenLevel = 0
	r.Result = nil
	r.Err = ""
	s.markDirty(DirtyRecognize)
}

// ClearRecognizeHistory removes all session recognition history entries.
func (s *Store) ClearRecognizeHistory() {
	s.Recognize.History = nil
	s.markDirty(DirtyRecognize)
}
