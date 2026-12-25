package store

import (
	"context"
	"net/http"
	"testing"

	"amdl/apps/desktop/internal/testkit"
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

func TestRecognizeRequestCancellation(t *testing.T) {
	t.Parallel()
	for _, via := range []string{"file", "listen"} {
		for _, action := range []string{"stop", "replace", "listen", "history", "reset", "switch", "close", "sync"} {
			t.Run(via+"/"+action, func(t *testing.T) {
				th := testkit.NewThread(t)
				entered, release := make(chan struct{}), make(chan struct{})
				var req context.Context
				s := New(th.Post, nil)
				s.ctx = t.Context()
				s.client = testkit.Client(t, "http://test", testkit.Override(nil, map[string]http.HandlerFunc{
					"POST /api/v1/recognize": func(w http.ResponseWriter, r *http.Request) {
						req = r.Context()
						close(entered)
						select {
						case <-req.Done():
						case <-release:
							testkit.Reply(w, http.StatusOK, client.RecognizeResult{Matched: true, Match: client.RecognizeMatch{Matched: true, ShazamKey: "new"}})
						}
					},
				}))
				defer close(release)
				s.Server.Accounts = []client.Account{{ID: "us", Region: "us", Enabled: true, State: client.AccountActive, Default: true}}
				s.Recognize.History = []RecognizeHistoryEntry{{Result: client.RecognizeResult{Matched: true, Match: client.RecognizeMatch{ShazamKey: "previous"}}}}
				sig := client.RecognizeSignature{URI: "data:audio/vnd.shazam.sig;base64,AA==", SampleMS: 4000}
				if via == "file" {
					seq := s.BeginRecognizeDecoding("clip", 64)
					s.RecognizeSignatures(seq, "clip", 64, "us", []client.RecognizeSignature{sig})
				} else {
					s.ProbeRecognizeListen(s.BeginRecognizeListen("mic"), "us", sig, false, nil)
				}
				testkit.Await(t, entered)
				before := s.RecognizeSeq()
				switch action {
				case "stop":
					if via == "file" {
						s.CancelRecognizePending()
					} else {
						s.StopRecognizeListen(before)
					}
				case "replace":
					s.BeginRecognizeFile()
				case "listen":
					s.BeginRecognizeListen("mic")
				case "history":
					s.SelectRecognizeHistory(0)
				case "reset":
					s.ResetRecognize()
				case "switch":
					s.Server.Accounts[0].ID = "other"
					s.accountListChanged()
				case "close":
					s.Close()
				case "sync":
					s.Server.Accounts[0].LibrarySync = true
					s.accountListChanged()
					if req.Err() != nil || s.RecognizeSeq() != before {
						t.Fatal("unrelated account edit interrupted recognition")
					}
					release <- struct{}{}
					th.Until(func() bool { return s.Recognize.Result != nil })
					if got := s.Recognize.Result.Match.ShazamKey; got != "new" {
						t.Fatalf("unexpected match %s", got)
					}
					return
				}
				if req.Err() == nil {
					t.Fatal("request still active after retiring the attempt")
				}
				if s.RecognizeSeq() == before || s.Recognize.Busy || s.Recognize.ProbeInFlight || s.Recognize.Listening != (action == "listen") || s.Recognize.Err != "" || len(s.Recognize.History) != 1 {
					t.Fatalf("retired recognition state = %+v", s.Recognize)
				}
				if action == "history" && (s.Recognize.Result == nil || s.Recognize.Result.Match.ShazamKey != "previous") {
					t.Fatal("history selection was not preserved")
				}
			})
		}
	}
}

func TestRecognizeAccountChangeRetiresPendingPickerAndPlayback(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"picker", "playback"} {
		t.Run(step, func(t *testing.T) {
			s := New(func(fn func()) { fn() }, nil)
			s.Server.Accounts = []client.Account{{ID: "a", Region: "us", Enabled: true, Default: true, State: client.AccountActive}}
			seq := s.BeginRecognizeFile()
			if step == "playback" {
				s.recordRecognizeResult("", "mic", client.RecognizeResult{Matched: true, Match: client.RecognizeMatch{ShazamKey: "completed"}})
				seq = s.RecognizeSeq()
			}
			s.Server.Accounts[0].ID = "b"
			s.accountListChanged()
			if s.RecognizeSeq() == seq {
				t.Errorf("%s still belongs to the departed account", step)
			}
			if step == "playback" && (s.Recognize.Result == nil || len(s.Recognize.History) != 1) {
				t.Fatal("completed match was erased")
			}
		})
	}
}
