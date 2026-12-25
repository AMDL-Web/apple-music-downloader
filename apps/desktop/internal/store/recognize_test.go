package store

import (
	"testing"

	"amdl/internal/client"
)

func TestRecognizeStoreLifecycle(t *testing.T) {
	t.Parallel()
	newS := func() *Store { return New(func(fn func()) { fn() }, nil) }

	t.Run("ZeroSeqRejected", func(t *testing.T) {
		t.Parallel()
		s := newS()
		seq := s.BeginRecognizeListen("mic")
		if seq == 0 || s.RecognizeSeq() != seq {
			t.Fatalf("seq=%d store=%d, want non-zero match", seq, s.RecognizeSeq())
		}
		s.FailRecognize(0, "late dialog error")
		if !s.Recognize.Listening || s.Recognize.Err != "" {
			t.Fatalf("FailRecognize(0) clobbered active listen: %+v", s.Recognize)
		}
	})

	t.Run("FailClearsStaleResult", func(t *testing.T) {
		t.Parallel()
		s := newS()
		seq := s.BeginRecognizeDecoding("clip.m4a", 128)
		s.Recognize.Result = &client.RecognizeResult{Matched: false}
		s.FailRecognize(seq, "unsupported clip")
		if s.Recognize.Result != nil || s.Recognize.Err != "unsupported clip" || s.Recognize.Busy {
			t.Fatalf("FailRecognize left stale state: %+v", s.Recognize)
		}
		s.FailRecognize(seq, "duplicate late error")
		if s.Recognize.Err != "unsupported clip" {
			t.Fatalf("duplicate FailRecognize overwrote Err=%q", s.Recognize.Err)
		}
	})

	t.Run("SelectHistoryAdvancesSeq", func(t *testing.T) {
		t.Parallel()
		s := newS()
		s.Recognize.History = []RecognizeHistoryEntry{{
			FileName: "old.m4a", Source: "file",
			Result: client.RecognizeResult{Matched: true, Match: client.RecognizeMatch{Matched: true, ShazamKey: "h1", Title: "Old"}},
		}}
		s.Recognize.FileSize, s.Recognize.ListenLevel = 4096, 0.7
		before := s.RecognizeSeq()
		s.SelectRecognizeHistory(0)
		if s.RecognizeSeq() == before || s.Recognize.Result == nil || s.Recognize.Result.Match.Title != "Old" || s.Recognize.FileSize != 0 || s.Recognize.ListenLevel != 0 {
			t.Fatalf("SelectRecognizeHistory seq=%d(was %d) state=%+v", s.RecognizeSeq(), before, s.Recognize)
		}
	})
}
