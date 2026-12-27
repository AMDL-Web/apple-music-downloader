package hooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/domain"
	"amdl/internal/hookpreset"
)

func TestDebounceCoalescesBatchWithEmptyJobIDAndNoPendingLock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var payloads []Payload
		var events []domain.Event
		rec := func(_ context.Context, ev domain.Event) error {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			return nil
		}
		delivered := make(chan struct{}, 4)
		d := NewDispatcher(Config{Enabled: true, Entries: []Entry{{
			Name:            "plex",
			Type:            "webhook",
			Preset:          "plex",
			Events:          []string{"job_finished"},
			DebounceSeconds: 3,
			URL:             "http://example.test/library/sections/all/refresh",
			Method:          http.MethodGet,
		}}}, rec, discardLogger())
		d.runner = runnerFunc(func(_ context.Context, _ Entry, p Payload) error {
			mu.Lock()
			payloads = append(payloads, p)
			mu.Unlock()
			delivered <- struct{}{}
			return nil
		})

		for _, id := range []string{"j1", "j2", "j3"} {
			d.Dispatch("job_finished", domain.Job{ID: id, Type: "album", CompletedItems: 5}, nil)
			// Debounced hooks must NOT hold per-job Pending (which would block SSE/delete).
			if d.Pending(id) {
				t.Fatalf("debounced hook marked job %s Pending=true", id)
			}
			synctest.Sleep(time.Second)
		}

		// After j3, 1s has elapsed; delivery must wait until the full 3s window expires.
		synctest.Sleep(2*time.Second - time.Nanosecond)
		select {
		case <-delivered:
			t.Fatal("debounced batch fired before debounce window expired")
		default:
		}
		synctest.Sleep(time.Nanosecond)

		select {
		case <-delivered:
		case <-time.After(time.Second):
			t.Fatal("debounced batch did not fire")
		}
		if err := d.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(payloads) != 1 {
			t.Fatalf("deliveries = %d, want 1 coalesced batch", len(payloads))
		}
		if payloads[0].CoalescedCount != 3 || payloads[0].Job.ID != "j3" {
			t.Fatalf("batch payload = %+v, want coalesced_count=3 last job=j3", payloads[0])
		}
		for _, ev := range events {
			if ev.JobID != "" {
				t.Errorf("debounced audit event has non-empty job_id %q: %+v", ev.JobID, ev)
			}
		}
	})
}

func TestDebounceCancelsOnTargetReplaceOrDisableAndFlushesOnShutdown(t *testing.T) {
	t.Parallel()

	t.Run("retarget cancels stale batch", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var calls int32
			d := NewDispatcher(Config{Enabled: true, Entries: []Entry{{
				Name: "plex", Type: "webhook", Preset: "plex", Events: []string{"job_finished"},
				DebounceSeconds: 4, URL: "http://old.local/refresh", Method: http.MethodGet,
			}}}, nil, discardLogger())
			d.runner = runnerFunc(func(_ context.Context, e Entry, _ Payload) error {
				atomic.AddInt32(&calls, 1)
				t.Errorf("unexpected delivery to %s", e.URL)
				return nil
			})
			d.Dispatch("job_finished", domain.Job{ID: "j1", Type: "album", CompletedItems: 1}, nil)
			// Replace target with same name during debounce window.
			d.SetConfig(Config{Enabled: true, Entries: []Entry{{
				Name: "plex", Type: "webhook", Preset: "plex", Events: []string{"job_finished"},
				DebounceSeconds: 4, URL: "http://new.local/refresh", Method: http.MethodGet,
			}}})
			synctest.Sleep(5 * time.Second)
			if err := d.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			if atomic.LoadInt32(&calls) != 0 {
				t.Fatalf("stale batch delivered %d times after retarget", calls)
			}
		})
	})

	t.Run("shutdown flushes pending batch once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var calls int32
			var gotCount int32
			d := NewDispatcher(Config{Enabled: true, Entries: []Entry{{
				Name: "plex", Type: "webhook", Preset: "plex", Events: []string{"job_finished"},
				DebounceSeconds: 60, URL: "http://plex.local/refresh", Method: http.MethodGet,
			}}}, nil, discardLogger())
			d.runner = runnerFunc(func(_ context.Context, _ Entry, p Payload) error {
				atomic.AddInt32(&calls, 1)
				atomic.StoreInt32(&gotCount, int32(p.CoalescedCount))
				return nil
			})
			d.Dispatch("job_finished", domain.Job{ID: "j1", Type: "album", CompletedItems: 1}, nil)
			d.Dispatch("job_finished", domain.Job{ID: "j2", Type: "album", CompletedItems: 2}, nil)
			if err := d.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			if atomic.LoadInt32(&calls) != 1 || atomic.LoadInt32(&gotCount) != 2 {
				t.Fatalf("shutdown flush calls=%d count=%d, want 1 and 2", calls, gotCount)
			}
		})
	})
}

func TestDebounceTimerShutdownSetConfigRace(t *testing.T) {
	t.Parallel()
	for i := range 20 {
		raceAtExpiry := i%2 == 1
		synctest.Test(t, func(t *testing.T) {
			var calls int32
			cfg := Config{Enabled: true, Entries: []Entry{{
				Name: "plex", Type: "webhook", Preset: "plex", Events: []string{"job_finished"},
				DebounceSeconds: 1, URL: "http://plex.local/refresh", Method: http.MethodGet,
			}}}
			d := NewDispatcher(cfg, nil, discardLogger())
			d.runner = runnerFunc(func(_ context.Context, _ Entry, _ Payload) error {
				atomic.AddInt32(&calls, 1)
				return nil
			})
			d.Dispatch("job_finished", domain.Job{ID: "j1", Type: "album", CompletedItems: 1}, nil)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				if raceAtExpiry {
					time.Sleep(time.Second)
				}
				d.SetConfig(Config{Enabled: false})
			}()
			go func() {
				defer wg.Done()
				if raceAtExpiry {
					time.Sleep(time.Second)
				}
				_ = d.Shutdown(context.Background())
			}()
			wg.Wait()
			if got := atomic.LoadInt32(&calls); got > 1 {
				t.Fatalf("batch executed %d times, want at most 1", got)
			}
		})
	}
}

func TestSystemEventDispatchAndLegacyNotifyUpgrade(t *testing.T) {
	t.Parallel()
	var gotBody string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = string(raw)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Seed a legacy SQLite notify preset carrying hookpreset.LegacyMessage.
	legacyEntry := Entry{
		Name:   "tg",
		Type:   "webhook",
		Preset: "telegram",
		Events: []string{"job_finished"},
		URL:    srv.URL,
		Method: http.MethodPost,
		Body:   hookpreset.LegacyMessage + `{"chat_id": "123", "text": {{json $m}}}`,
	}
	st := newMemHookStore(true, []Entry{legacyEntry})
	d := NewDispatcher(Config{Enabled: true, Entries: []Entry{legacyEntry}}, nil, discardLogger())
	ed := NewEditor(st, nil, d)

	// Editing events to add account_auth_failed must upgrade LegacyMessage in place.
	evs := []string{"job_finished", EventAccountAuthFailed}
	if _, err := ed.PutWebhook("tg", WebhookPatch{Events: &evs}); err != nil {
		t.Fatalf("PutWebhook adding system event to legacy preset: %v", err)
	}

	d.DispatchSystem(EventAccountAuthFailed, SystemPayload{
		Account: &AccountAlertPayload{
			AccountID: "acc1", AccountName: "JP Test", Region: "jp",
			Reason: "session_expired", NeedsLogin: true,
		},
	})
	if err := d.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	var decoded struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal([]byte(gotBody), &decoded); err != nil {
		t.Fatalf("decode telegram body %q: %v", gotBody, err)
	}
	if decoded.ChatID != "123" {
		t.Errorf("chat_id = %q, want 123 (credentials preserved)", decoded.ChatID)
	}
	if !strings.Contains(decoded.Text, "JP Test (jp)") || !strings.Contains(decoded.Text, "session expired") {
		t.Errorf("system alert text = %q, want account session expired message", decoded.Text)
	}
}

func TestWebhookHeaderTemplateAndHMACSignature(t *testing.T) {
	t.Parallel()
	const secret = "super-secret-key"
	var gotSig, gotTitleHeader string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get(SignatureHeader)
		gotTitleHeader = r.Header.Get("X-AMDL-Title")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	entry := Entry{
		Name:   "signed",
		Type:   "webhook",
		Events: []string{"job_finished"},
		URL:    srv.URL,
		Method: http.MethodPost,
		Headers: map[string]string{
			"X-AMDL-Title": "{{.job.title}} ({{.event}})",
		},
		Body:   `{"event": {{json .event}}, "title": {{json .job.title}}}`,
		Secret: secret,
	}
	payload := Payload{
		Event: "job_finished",
		Job:   JobPayload{ID: "j1", Title: "Midnight"},
	}
	if err := (&webhookRunner{client: srv.Client()}).Run(context.Background(), entry, payload); err != nil {
		t.Fatalf("webhook Run: %v", err)
	}
	if gotTitleHeader != "Midnight (job_finished)" {
		t.Fatalf("X-AMDL-Title = %q, want Midnight (job_finished)", gotTitleHeader)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("signature = %q, want %q over body %q", gotSig, wantSig, string(gotBody))
	}

	// Signed request must NOT follow HTTP redirects.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL, http.StatusFound)
	}))
	defer redirectSrv.Close()
	entry.URL = redirectSrv.URL
	if err := (&webhookRunner{client: redirectSrv.Client()}).Run(context.Background(), entry, payload); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("signed redirect error = %v, want unexpected status 302", err)
	}

	// CR/LF header injection must be rejected without echoing the value.
	entry.URL = srv.URL
	payload.Job.Title = "Bad\r\nInjected: secret-val"
	if err := (&webhookRunner{client: srv.Client()}).Run(context.Background(), entry, payload); err == nil || strings.Contains(err.Error(), "secret-val") {
		t.Fatalf("header injection error = %v, want redacted CR/LF rejection", err)
	}
}

func TestDebounceRetainsBatchAcrossUnrelatedConfigUpdateAndShutsDownCleanly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var got []Payload
		plex := Entry{
			Name:            "plex",
			Type:            "webhook",
			Preset:          "plex",
			Events:          []string{"job_finished"},
			URL:             "https://plex.example/library/sections/all/refresh",
			DebounceSeconds: 5,
		}
		d := NewDispatcher(Config{Enabled: true, Entries: []Entry{plex}}, nil, discardLogger())
		d.runner = runnerFunc(func(_ context.Context, _ Entry, p Payload) error {
			mu.Lock()
			got = append(got, p)
			mu.Unlock()
			return nil
		})

		d.DispatchRun("job_finished", domain.Job{ID: "j1", Type: "album", Status: domain.JobCompleted, CompletedItems: 1}, nil, RunContext{})

		// Update an unrelated hook: plex batch must keep version sync and NOT leak WaitGroup.
		other := Entry{Name: "notify", Type: "webhook", Events: []string{"job_failed"}, URL: "https://ntfy.example/a"}
		d.SetConfig(Config{Enabled: true, Entries: []Entry{plex, other}})

		d.DispatchRun("job_finished", domain.Job{ID: "j2", Type: "album", Status: domain.JobCompleted, CompletedItems: 1}, nil, RunContext{})

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := d.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown timed out (WaitGroup leak): %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(got) != 1 || got[0].CoalescedCount != 2 || got[0].Job.ID != "j2" {
			t.Fatalf("deliveries = %+v, want 1 coalesced batch with count=2 and last job j2", got)
		}
	})
}
