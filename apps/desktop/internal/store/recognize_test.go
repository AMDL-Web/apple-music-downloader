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

func TestRecognizeBackendSwitchAndSameClientReconnect(t *testing.T) {
	t.Parallel()
	newBackend := func(key, songID, title string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{})
			case "GET /api/v1/downloads/events":
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				<-r.Context().Done()
			case "POST /api/v1/recognize":
				testkit.Reply(w, http.StatusOK, client.RecognizeResult{
					Matched:    true,
					Storefront: "us",
					Match:      client.RecognizeMatch{Matched: true, ShazamKey: key, Title: title, Artist: "Artist"},
					Song:       &client.SearchHit{Type: "song", ID: songID, Name: title},
				})
			default:
				http.NotFound(w, r)
			}
		})
	}

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	cA := testkit.Serve(t, newBackend("key-a", "song-a", "Song A"))
	cB := testkit.Serve(t, newBackend("key-b", "song-b", "Song B"))
	s.Connect(cA)
	t.Cleanup(s.Close)

	sig := client.RecognizeSignature{URI: "data:audio/vnd.shazam.sig;base64,AA==", SampleMS: 4000}
	seqA := s.BeginRecognizeDecoding("clip-a.m4a", 64)
	s.RecognizeSignatures(seqA, "clip-a.m4a", 64, "us", []client.RecognizeSignature{sig})
	th.Until(func() bool { return !s.Recognize.Busy && s.Recognize.Result != nil })
	if len(s.Recognize.History) != 1 || s.Recognize.Result.Match.ShazamKey != "key-a" {
		t.Fatalf("unexpected match state: result=%+v hist=%d", s.Recognize.Result, len(s.Recognize.History))
	}

	// Ordinary navigation / pending cancel preserves both Result and History.
	seqBeforeNav := s.RecognizeSeq()
	s.CancelRecognizePending()
	if s.RecognizeSeq() <= seqBeforeNav || s.Recognize.Result == nil || len(s.Recognize.History) != 1 {
		t.Fatalf("CancelRecognizePending dropped Result or History: seq=%d(was %d) result=%v hist=%d",
			s.RecognizeSeq(), seqBeforeNav, s.Recognize.Result != nil, len(s.Recognize.History))
	}

	// Simulate a backend error before disconnecting.
	errSeq := s.BeginRecognizeDecoding("bad.m4a", 32)
	s.FailRecognize(errSeq, "backend A failure")
	seqBeforeClose := s.RecognizeSeq()

	// Close clears active Error/Result while keeping session History and advancing seq.
	s.Close()
	seqAfterClose := s.RecognizeSeq()
	if seqAfterClose <= seqBeforeClose {
		t.Fatalf("Close regressed or froze RecognizeSeq: got %d, want > %d", seqAfterClose, seqBeforeClose)
	}
	if s.Recognize.Err != "" || s.Recognize.Result != nil {
		t.Fatalf("Close left active recognize state: err=%q result=%+v", s.Recognize.Err, s.Recognize.Result)
	}
	if len(s.Recognize.History) != 1 || s.Recognize.History[0].Result.Match.ShazamKey != "key-a" {
		t.Fatalf("Close mistakenly cleared session History: %+v", s.Recognize.History)
	}

	// Reconnecting to the same backend preserves session History and keeps seq monotonic.
	cAReconnect, err := client.New(cA.Base())
	if err != nil {
		t.Fatal(err)
	}
	s.Connect(cAReconnect)
	seqAfterReconnect := s.RecognizeSeq()
	if seqAfterReconnect <= seqAfterClose {
		t.Fatalf("same-client reconnect regressed or froze RecognizeSeq: got %d, want > %d", seqAfterReconnect, seqAfterClose)
	}
	if len(s.Recognize.History) != 1 || s.Recognize.History[0].Result.Match.ShazamKey != "key-a" {
		t.Fatalf("same-client reconnect mistakenly cleared session History: %+v", s.Recognize.History)
	}

	// Restoring history sets active Result; switching to backend B via Connect(nil)+Connect(cB)
	// (matching app.connect) must clear Result, Err, and History while advancing seq monotonically.
	s.SelectRecognizeHistory(0)
	if s.Recognize.Result == nil {
		t.Fatal("SelectRecognizeHistory did not restore Result")
	}
	seqBeforeSwitch := s.RecognizeSeq()
	s.Connect(nil)
	s.Connect(cB)
	seqAfterSwitch := s.RecognizeSeq()
	if seqAfterSwitch <= seqBeforeSwitch {
		t.Fatalf("backend switch regressed or froze RecognizeSeq: got %d, want > %d", seqAfterSwitch, seqBeforeSwitch)
	}
	if s.Recognize.Result != nil || s.Recognize.Err != "" || len(s.Recognize.History) != 0 {
		t.Fatalf("backend switch leaked previous backend recognize state: result=%+v err=%q hist=%d",
			s.Recognize.Result, s.Recognize.Err, len(s.Recognize.History))
	}

	// Stale generation tokens from backend A must never be accepted on backend B.
	for _, stale := range []uint64{0, seqA, errSeq, seqBeforeSwitch} {
		s.FailRecognize(stale, "stale error from backend A")
		if s.Recognize.Err != "" {
			t.Fatalf("stale seq %d overwrote Err=%q on backend B", stale, s.Recognize.Err)
		}
		if s.BeginRecognizeDecodingFor(stale, "stale.m4a", 16) {
			t.Fatalf("stale seq %d entered decoding on backend B", stale)
		}
		if s.RecognizeContext(stale).Err() == nil {
			t.Fatalf("stale seq %d returned active context on backend B", stale)
		}
	}

	// New recognition on backend B succeeds cleanly with a strictly higher generation.
	seqB := s.BeginRecognizeDecoding("clip-b.m4a", 64)
	if seqB <= seqAfterSwitch {
		t.Fatalf("backend B seq %d did not advance past %d", seqB, seqAfterSwitch)
	}
	s.RecognizeSignatures(seqB, "clip-b.m4a", 64, "us", []client.RecognizeSignature{sig})
	th.Until(func() bool { return !s.Recognize.Busy && s.Recognize.Result != nil })
	if s.Recognize.Result.Match.ShazamKey != "key-b" || len(s.Recognize.History) != 1 || s.Recognize.History[0].Result.Match.ShazamKey != "key-b" {
		t.Fatalf("backend B match state corrupted: result=%+v hist=%+v", s.Recognize.Result, s.Recognize.History)
	}
}
