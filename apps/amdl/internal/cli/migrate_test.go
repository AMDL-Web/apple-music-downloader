package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fastMigratePoll(t *testing.T) {
	t.Helper()
	was := migratePoll
	migratePoll = time.Millisecond
	t.Cleanup(func() { migratePoll = was })
}

func migrateServer(t *testing.T, finalState, finalErr string) (srv *httptest.Server, gets *atomic.Int32) {
	t.Helper()
	gets = &atomic.Int32{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/scan"):
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"id":"alac-to-flac-v1","min_version":"2.5.0","state":"scanning","options":{"scope":"db"}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/run"):
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"id":"alac-to-flac-v1","min_version":"2.5.0","state":"running","options":{"scope":"db"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/system/upgrades":
			if gets.Add(1) < 2 {
				fmt.Fprint(w, `{"tools":[{"id":"alac-to-flac-v1","min_version":"2.5.0","state":"running","progress":{"phase":"run","processed":1,"total":3}}]}`)
				return
			}
			errJSON := ""
			if finalErr != "" {
				errJSON = fmt.Sprintf(`,"last_error":%q`, finalErr)
			}
			fmt.Fprintf(w, `{"tools":[{"id":"alac-to-flac-v1","min_version":"2.5.0","state":%q%s,"probe":{"scanned":3,"actionable":2,"compliant":1,"unsupported":0,"missing":0,"estimated_bytes":1024,"scope":"db"},"last_run":{"migrated":2,"skipped":0,"failed":0,"bytes_written":1024,"duration_ms":50}}]}`, finalState, errJSON)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, gets
}

func TestMigrateScanWaitPrintsFinalSnapshot(t *testing.T) {
	fastMigratePoll(t)
	srv, gets := migrateServer(t, "idle", "")
	r := run(t, srv, "", "migrate", "scan", "alac-to-flac-v1", "--scope", "db", "--wait", "--timeout", "30s")
	var out struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Probe struct {
			Actionable int `json:"actionable"`
		} `json:"probe"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil || r.code != 0 || out.ID != "alac-to-flac-v1" || out.State != "idle" || out.Probe.Actionable != 2 {
		t.Fatalf("got %+v (%v)", r, err)
	}
	if gets.Load() != 2 {
		t.Errorf("%d polls, want 2", gets.Load())
	}
}

func TestMigrateRunWaitReturnsFailureExitCode(t *testing.T) {
	fastMigratePoll(t)
	srv, _ := migrateServer(t, "failed", "disk full")
	r := run(t, srv, "", "migrate", "run", "alac-to-flac-v1", "--scope", "db", "--cover-mode", "all_jpeg", "--preserve-mtime", "--wait", "--timeout", "30s", "--yes")
	if r.code != exitJobFailed || errorCode(t, r.stderr) != "migration_failed" || !strings.Contains(r.stderr, "disk full") {
		t.Fatalf("got %+v", r)
	}
	if !strings.Contains(r.stdout, `"state": "failed"`) && !strings.Contains(r.stdout, `"state":"failed"`) {
		t.Fatalf("stdout did not include final tool snapshot: %s", r.stdout)
	}
}

func TestMigrateRunWaitTimesOutWhileRunning(t *testing.T) {
	srv, gets := migrateServer(t, "done", "")
	r := run(t, srv, "", "migrate", "run", "alac-to-flac-v1", "--wait", "--timeout", "0", "--yes")
	if r.code != exitWaitTimeout || errorCode(t, r.stderr) != "wait_timeout" || !strings.Contains(r.stdout, `"alac-to-flac-v1"`) || gets.Load() != 0 {
		t.Fatalf("got %+v after %d polls", r, gets.Load())
	}
}
