package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestStoreRuleSamplesAndImportRules(t *testing.T) {
	t.Parallel()
	_, c := testkit.Demo(t, time.Now)
	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	s.Connect(c)
	t.Cleanup(s.Close)
	s.WatchServer()

	th.Until(func() bool { return s.Server.Rules != nil })

	var (
		gotSamples []client.RuleSample
		sampleErr  string
		sampleDone bool
	)
	s.RuleSamples(func(samples []client.RuleSample, reason string) {
		gotSamples = samples
		sampleErr = reason
		sampleDone = true
	})
	th.Until(func() bool { return sampleDone })
	if sampleErr != "" || len(gotSamples) == 0 {
		t.Fatalf("RuleSamples failed: err=%q samples=%d", sampleErr, len(gotSamples))
	}

	const bundle = `{
		"version": 1,
		"rules": [
			{"version": 1, "name": "Rule A", "actions": [{"processor": "normalize", "params": {"field": "album", "ops": "nfc", "apply_to": "both"}}]},
			{"version": 1, "name": "Rule B", "actions": [{"processor": "remove_tag", "params": {"tag_key": "COMPOSER"}}]}
		]
	}`
	var (
		added      []client.Rule
		importErr  string
		importDone bool
	)
	s.ImportRules(bundle, func(rules []client.Rule, reason string) {
		added = rules
		importErr = reason
		importDone = true
	})
	th.Until(func() bool { return importDone })
	if importErr != "" || len(added) != 2 {
		t.Fatalf("ImportRules failed: err=%q added=%d", importErr, len(added))
	}
	if len(s.Server.Rules.Rules) != 2 {
		t.Fatalf("Server.Rules not updated after ImportRules: %+v", s.Server.Rules.Rules)
	}

	// Concurrent imports must each invoke their callback and retain all added rules.
	const singleA = `{"version":1,"name":"Concurrent A","actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`
	const singleB = `{"version":1,"name":"Concurrent B","actions":[{"processor":"remove_tag","params":{"tag_key":"PUBLISHER"}}]}`
	callbacks := 0
	s.ImportRules(singleA, func(rules []client.Rule, reason string) {
		if reason != "" || len(rules) != 1 {
			t.Errorf("concurrent import A: err=%q len=%d", reason, len(rules))
		}
		callbacks++
	})
	s.ImportRules(singleB, func(rules []client.Rule, reason string) {
		if reason != "" || len(rules) != 1 {
			t.Errorf("concurrent import B: err=%q len=%d", reason, len(rules))
		}
		callbacks++
	})
	th.Until(func() bool { return callbacks == 2 })
	if len(s.Server.Rules.Rules) != 4 {
		t.Fatalf("concurrent imports dropped rules: callbacks=%d store=%d", callbacks, len(s.Server.Rules.Rules))
	}
}

func TestPutRuleAndImportRulesOfflineAndSupersededCallbacks(t *testing.T) {
	t.Parallel()

	// 1. Offline PutRule and ImportRules must immediately invoke done with StoreNotConnected.
	sOffline := New(func(fn func()) { fn() }, nil)
	var putCalled, importCalled bool
	var putReason, importReason string
	sOffline.PutRule("r1", client.RuleWrite{}, func(reason string) {
		putCalled = true
		putReason = reason
	})
	sOffline.ImportRules(`{"version":1,"rules":[]}`, func(_ []client.Rule, reason string) {
		importCalled = true
		importReason = reason
	})
	if !putCalled || putReason != locales.StoreNotConnected() {
		t.Fatalf("offline PutRule = (%v, %q), want (true, %q)", putCalled, putReason, locales.StoreNotConnected())
	}
	if !importCalled || importReason != locales.StoreNotConnected() {
		t.Fatalf("offline ImportRules = (%v, %q), want (true, %q)", importCalled, importReason, locales.StoreNotConnected())
	}

	// 2. Superseded PutRule must invoke the earlier callback with ErrSaveSuperseded.
	firstEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads":
			_ = json.NewEncoder(w).Encode(client.DownloadList{Downloads: []domain.Job{}, EventCursor: 1})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/rules/r1":
			mu.Lock()
			calls++
			call := calls
			mu.Unlock()
			if call == 1 {
				firstEntered <- struct{}{}
				select {
				case <-releaseFirst:
				case <-r.Context().Done():
					return
				}
			}
			_ = json.NewEncoder(w).Encode(client.Rule{ID: "r1", Name: "Rule 1", Enabled: true})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.Connect(c)
	t.Cleanup(s.Close)

	var firstDone, secondDone bool
	var firstReason, secondReason string
	s.PutRule("r1", client.RuleWrite{}, func(reason string) {
		firstDone = true
		firstReason = reason
	})
	testkit.Await(t, firstEntered)
	s.PutRule("r1", client.RuleWrite{}, func(reason string) {
		secondDone = true
		secondReason = reason
	})
	th.Until(func() bool { return secondDone })
	close(releaseFirst)
	th.Until(func() bool { return firstDone })

	if secondReason != "" {
		t.Fatalf("second PutRule reason = %q, want empty", secondReason)
	}
	if firstReason != ErrSaveSuperseded {
		t.Fatalf("superseded PutRule reason = %q, want %q", firstReason, ErrSaveSuperseded)
	}
}
