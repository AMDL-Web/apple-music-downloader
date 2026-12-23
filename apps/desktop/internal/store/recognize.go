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
	At       time.Time
	Result   client.RecognizeResult
}

// RecognizeState holds the current audio clip recognition attempt and session history.
type RecognizeState struct {
	Busy     bool
	Stage    string // "decoding" or "matching"
	FileName string
	FileSize int64
	Result   *client.RecognizeResult
	Err      string
	History  []RecognizeHistoryEntry

	seq uint64
}

// BeginRecognizeDecoding marks a new clip recognition attempt in the decoding phase
// and returns a sequence token so stale callbacks are ignored.
func (s *Store) BeginRecognizeDecoding(fileName string, size int64) uint64 {
	r := &s.Recognize
	r.seq++
	r.Busy = true
	r.Stage = "decoding"
	r.FileName = fileName
	r.FileSize = size
	r.Result = nil
	r.Err = ""
	s.markDirty(DirtyRecognize)
	return r.seq
}

// FailRecognize records a local decode or validation error for seq.
func (s *Store) FailRecognize(seq uint64, msg string) {
	r := &s.Recognize
	if seq != 0 && seq != r.seq {
		return
	}
	r.Busy = false
	r.Stage = ""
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
	r.Stage = ""
	if err != nil {
		r.Err = err.Error()
		s.markDirty(DirtyRecognize)
		return
	}
	copied := res
	r.Result = &copied
	r.Err = ""
	if copied.Matched {
		entry := RecognizeHistoryEntry{
			FileName: fileName,
			At:       time.Now(),
			Result:   copied,
		}
		// Deduplicate adjacent identical match by song ID or shazam key.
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
	r.Stage = ""
	r.FileName = ""
	r.FileSize = 0
	r.Result = nil
	r.Err = ""
	s.markDirty(DirtyRecognize)
}

// ClearRecognizeHistory removes all session recognition history entries.
func (s *Store) ClearRecognizeHistory() {
	s.Recognize.History = nil
	s.markDirty(DirtyRecognize)
}
