package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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
	synctest.Test(t, testFollowTTYRedrawsProgressOnStallTick)
}

func testFollowTTYRedrawsProgressOnStallTick(t *testing.T) {
	c, err := client.NewWith("http://backend.test", silentJobTransport{})
	if err != nil {
		t.Fatal(err)
	}
	var stderr syncBuffer
	const tickInterval = 15 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e := &env{ctx: ctx, c: c, ErrTTY: true, Stderr: &stderr}
	done := make(chan error, 1)
	go func() {
		_, err := e.follow(ctx, "job_a", false, watchOpts{progressTick: tickInterval})
		done <- err
	}()
	synctest.Wait()
	redraws := func() int { return strings.Count(stderr.String(), "\r\x1b[K") }
	if got := redraws(); got != 1 {
		t.Fatalf("initial redraws = %d, want 1", got)
	}
	for tick := 1; tick <= 2; tick++ {
		time.Sleep(tickInterval)
		synctest.Wait()
		if got := redraws(); got != tick+1 {
			t.Fatalf("redraws after tick %d = %d, want %d", tick, got, tick+1)
		}
	}
	cancel()
	<-done
}

// Keep the event stream open and silent until the follower cancels it.
type silentJobTransport struct{}

func (silentJobTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/events") {
		reader, writer := io.Pipe()
		context.AfterFunc(r.Context(), func() { writer.CloseWithError(r.Context().Err()) })
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"job":{"id":"job_a","input":"x","type":"album","status":"running","title":"IGOR","total_items":1,"completed_items":0,"skipped_items":0,"failed_items":0,"cancelled_items":0,"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:01:00Z"},"items":[{"id":"i1","index":1,"status":"downloading","progress":{"resolved":true,"download":0.5}}],"hooks":[],"event_cursor":9}`))}, nil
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

func TestDownloadSongWaitTracksPendingToCompletion(t *testing.T) {
	const songURL = "https://music.apple.com/us/song/idol/1680872726"
	var pendingPolls int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, `{"accepted":1,"rejected":0,"results":[{"url":%q,"status":"pending","pending_id":7}]}`, songURL)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending":
			mu.Lock()
			pendingPolls++
			n := pendingPolls
			mu.Unlock()
			if n == 1 {
				fmt.Fprint(w, `{"items":[{"id":7,"kind":"song","catalog_id":"1680872726","source":"manual","priority":1,"paused":false,"added_at":"2026-10-30T10:00:00Z","attempts":0,"state":"pending","storefront":"us"}]}`)
				return
			}
			fmt.Fprint(w, `{"items":[]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/albums":
			fmt.Fprint(w, `{"items":[{"id":"1680872700","name":"Idol - Single","artist_name":"YOASOBI","active_job_id":"job_a","activity_at":"2026-10-30T10:00:01Z"}],"total":1}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/albums/1680872700":
			fmt.Fprint(w, `{"id":"1680872700","active_job_id":"job_a","tracks":[{"song_id":"1680872726","files":[{"slot":"main","audio_state":"pending"}]}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/job_a":
			fmt.Fprint(w, detailJSON("completed", "[]"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	r := run(t, srv, "", "download", songURL, "--wait", "--timeout", "5s")
	var got map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &got) != nil || got["id"] != "job_a" || got["status"] != "completed" {
		t.Fatalf("download song --wait = %+v", r)
	}
}

func TestDownloadSongWaitReportsPendingResolveFailure(t *testing.T) {
	const songURL = "https://music.apple.com/us/song/missing/999"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, `{"accepted":1,"rejected":0,"results":[{"url":%q,"status":"pending","pending_id":8}]}`, songURL)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending":
			fmt.Fprint(w, `{"items":[{"id":8,"kind":"song","catalog_id":"999","source":"manual","priority":1,"paused":false,"added_at":"2026-10-30T10:00:00Z","attempts":1,"last_error":"song 999 not in storefront us","state":"failed","storefront":"us"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	r := run(t, srv, "", "download", songURL, "--wait", "--timeout", "5s")
	if r.code != exitJobFailed || errorCode(t, r.stderr) != "job_failed" || !strings.Contains(r.stderr, "not in storefront") {
		t.Fatalf("failed pending song = %+v", r)
	}
}

func TestDownloadSongWaitTimesOutWhileStillPending(t *testing.T) {
	const songURL = "https://music.apple.com/us/song/slow/111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, `{"accepted":1,"rejected":0,"results":[{"url":%q,"status":"pending","pending_id":9}]}`, songURL)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending":
			fmt.Fprint(w, `{"items":[{"id":9,"kind":"song","catalog_id":"111","source":"manual","priority":1,"paused":false,"added_at":"2026-10-30T10:00:00Z","attempts":0,"state":"pending","storefront":"us"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	r := run(t, srv, "", "download", songURL, "--wait", "--timeout", "40ms")
	if r.code != exitWaitTimeout || errorCode(t, r.stderr) != "wait_timeout" {
		t.Fatalf("timed out pending song = %+v", r)
	}
}
