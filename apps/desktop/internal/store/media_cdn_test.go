package store

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/client"
)

func TestMediaCDNApplyRequiresSameMeasurement(t *testing.T) {
	t.Parallel()
	measured := time.Now().UTC()
	newer := measured.Add(time.Second)
	for _, tc := range []struct {
		name         string
		next         client.MediaCDNOptimizeSnapshot
		close, apply bool
	}{
		{"fresh", client.MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &measured}, false, true},
		{"expired", client.MediaCDNOptimizeSnapshot{State: "stale", Note: "expired"}, false, false},
		{"network", client.MediaCDNOptimizeSnapshot{State: "stale", Note: "network_changed"}, false, false},
		{"another run", client.MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &newer}, false, false},
		{"closed", client.MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &measured}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, next := queuedStore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					http.Error(w, "unexpected write", 400)
					return
				}
				_ = json.NewEncoder(w).Encode(tc.next)
			}))
			m := &s.Config.MediaCDNOptimize
			m.Snapshot = client.MediaCDNOptimizeSnapshot{State: "completed", MeasuredAt: &measured}
			var applied bool
			s.CheckMediaCDNOptimize(func() { applied = true })
			f := next()
			if tc.close {
				s.DismissMediaCDNCheck()
			}
			f()
			if applied != tc.apply || m.Loading || m.Err != "" {
				t.Fatalf("applied=%v state=%+v", applied, m)
			}
		})
	}
}

func TestMediaCDNReopenDoesNotReuseStaleChoices(t *testing.T) {
	t.Parallel()
	for _, initial := range []string{"stale", "idle", "completed"} {
		t.Run(initial, func(t *testing.T) {
			t.Parallel()
			var starts atomic.Int32
			s, next := queuedStore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					_ = json.NewEncoder(w).Encode(client.MediaCDNOptimizeSnapshot{State: initial, CurrentValue: "192.0.2.1"})
					return
				}
				var input struct {
					Value string `json:"current_value"`
				}
				if json.NewDecoder(r.Body).Decode(&input) != nil || input.Value != "192.0.2.1" {
					http.Error(w, "wrong input", 400)
					return
				}
				starts.Add(1)
				w.WriteHeader(202)
				_, _ = w.Write([]byte(`{"state":"running"}`))
			}))
			m := &s.Config.MediaCDNOptimize
			m.Snapshot = client.MediaCDNOptimizeSnapshot{State: "completed", Presets: []client.MediaCDNPreset{{ID: "dns", Recommended: true}}}
			s.OpenMediaCDNOptimize("192.0.2.1")
			if len(m.Snapshot.Presets) != 0 || !m.Loading {
				t.Fatal("stale choices shown before check")
			}
			next()()
			if initial == "completed" {
				if starts.Load() != 0 || m.Running() {
					t.Fatal("fresh results triggered unnecessary transfers")
				}
			} else {
				next()()
				if starts.Load() != 1 || !m.Running() {
					t.Fatalf("retest missing: %+v", m)
				}
			}
		})
	}
}
