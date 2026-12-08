package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func detailJSON(status string, hooks string) string {
	return fmt.Sprintf(`{"job":{"id":"job_a","input":"x","type":"album","status":%q,"title":"IGOR","total_items":1,
		"completed_items":0,"skipped_items":0,"failed_items":0,"cancelled_items":0,"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:01:00Z"},
		"items":[],"hooks":%s,"event_cursor":9}`, status, hooks)
}

const runningHook = `[{"name":"notify","status":"running"}]`

// detailServer answers the job's detail with the given status and hooks, and
// holds its event stream open the way the backend does while hooks run.
func detailServer(t *testing.T, status, hooks string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, detailJSON(status, hooks))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestJobsWaitReturnsAtTheFinishWhileHooksRun(t *testing.T) {
	srv := detailServer(t, "completed", runningHook)
	r := run(t, srv, "", "jobs", "wait", "job_a", "--timeout", "30s")
	var got map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &got) != nil || got["status"] != "completed" || got["hooks_running"] != true {
		t.Fatalf("got %+v", r)
	}
}

func TestJobsWaitWithoutTimeoutIsASingleLook(t *testing.T) {
	for _, timeout := range []string{"0", "0s", "-5s"} {
		done := run(t, detailServer(t, "completed", "[]"), "", "jobs", "wait", "job_a", "--timeout", timeout)
		var got map[string]any
		if done.code != 0 || json.Unmarshal([]byte(done.stdout), &got) != nil || got["status"] != "completed" {
			t.Errorf("--timeout %s on a finished job: %+v", timeout, done)
		}
		if _, ok := got["hooks_running"]; ok {
			t.Errorf("hooks_running present without hooks: %v", got)
		}
		busy := run(t, detailServer(t, "running", "[]"), "", "jobs", "wait", "job_a", "--timeout", timeout)
		var one map[string]any // a single job's timeout result is an object, not an array
		if busy.code != exitWaitTimeout || errorCode(t, busy.stderr) != "wait_timeout" ||
			json.Unmarshal([]byte(busy.stdout), &one) != nil || one["status"] != "running" {
			t.Errorf("--timeout %s on a running job: %+v", timeout, busy)
		}
	}
}

func TestJobsWatchTimeoutOnAFinishedJobIsNotAWaitTimeout(t *testing.T) {
	srv := detailServer(t, "failed", runningHook)
	r := run(t, srv, "", "jobs", "watch", "job_a", "--timeout", "40ms")
	if r.code != 0 || !strings.Contains(r.stdout, `"job_snapshot"`) || !strings.Contains(r.stdout, `"failed"`) {
		t.Fatalf("got %+v", r)
	}
}

func TestJobsWatchTimeoutOnARunningJob(t *testing.T) {
	srv := detailServer(t, "running", "[]")
	r := run(t, srv, "", "jobs", "watch", "job_a", "--timeout", "40ms")
	var one map[string]any
	if r.code != exitWaitTimeout || errorCode(t, r.stderr) != "wait_timeout" || json.Unmarshal([]byte(r.stdout), &one) != nil {
		t.Fatalf("got %+v", r)
	}
	// The feed without a job id ends normally when its --timeout runs out.
	if r := run(t, srv, "", "jobs", "watch", "--timeout", "40ms"); r.code != 0 || r.stderr != "" {
		t.Errorf("--timeout without a job id: %+v", r)
	}
}

func TestDownloadWaitTimeoutOfOneJobIsAnObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"accepted":1,"rejected":0,"results":[{"input":"https://music.apple.com/us/album/x/1","job":{"id":"job_a","input":"x","type":"album","status":"running","total_items":1,
				"completed_items":0,"skipped_items":0,"failed_items":0,"cancelled_items":0,"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:01:00Z"}}]}`)
			return
		}
		fmt.Fprint(w, detailJSON("running", "[]"))
	}))
	defer srv.Close()
	r := run(t, srv, "", "download", "https://music.apple.com/us/album/x/1", "--wait", "--timeout", "0s")
	var one map[string]any
	if r.code != exitWaitTimeout || json.Unmarshal([]byte(r.stdout), &one) != nil || one["id"] != "job_a" {
		t.Fatalf("got %+v", r)
	}
}

// A link read into records first has no job: --wait follows nothing and
// prints the submit answer, so the caller sees the pending status instead of
// null.
func TestDownloadWaitWithOnlyPendingLinksPrintsTheAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected %s %s: nothing to follow", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"accepted":1,"rejected":0,"results":[{"url":"https://music.apple.com/us/artist/x/1","status":"pending"}]}`)
	}))
	defer srv.Close()
	r := run(t, srv, "", "download", "https://music.apple.com/us/artist/x/1", "--wait")
	var got domain.BatchSubmitResponse
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &got) != nil || len(got.Results) != 1 || got.Results[0].Status != domain.SubmitPending {
		t.Fatalf("got %+v", r)
	}
}

func TestFollowTTYRedrawsProgressOnStallTick(t *testing.T) {
	t.Parallel()
	streamStarted := make(chan struct{})
	releaseStream := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			close(streamStarted)
			select {
			case <-releaseStream:
			case <-r.Context().Done():
			}
			return
		}
		fmt.Fprint(w, `{"job":{"id":"job_a","input":"x","type":"album","status":"running","title":"IGOR","total_items":1,"completed_items":0,"skipped_items":0,"failed_items":0,"cancelled_items":0,"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:01:00Z"},"items":[{"id":"i1","index":1,"status":"downloading","progress":{"resolved":true,"download":0.5}}],"hooks":[],"event_cursor":9}`)
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var stderr syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := &env{ctx: ctx, c: c, ErrTTY: true, Stderr: &stderr}
	done := make(chan error, 1)
	go func() {
		_, ferr := e.follow(ctx, "job_a", false, watchOpts{progressTick: 15 * time.Millisecond})
		done <- ferr
	}()
	<-streamStarted
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(stderr.String(), "\r\x1b[K") >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	close(releaseStream)
	<-done
	if n := strings.Count(stderr.String(), "\r\x1b[K"); n < 3 {
		t.Fatalf("expected periodic TTY progress redraws during stream silence, got %d redraws: %q", n, stderr.String())
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
