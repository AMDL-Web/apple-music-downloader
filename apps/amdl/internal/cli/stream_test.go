package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLogsTailStreamsFilteredNDJSONAndHandlesTimeoutAndCancel(t *testing.T) {
	var gotQuery atomic.Value
	var onConnect atomic.Pointer[chan struct{}]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/logs/stream" {
			http.NotFound(w, r)
			return
		}
		gotQuery.Store(r.URL.RawQuery)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "id: 1\nevent: log\ndata: {\"seq\":1,\"level\":\"error\",\"msg\":\"first\",\"extra\":\"drop\"}\n\n")
		fmt.Fprint(w, "id: 2\nevent: log\ndata: {\"seq\":2,\"level\":\"error\",\"msg\":\"second\",\"extra\":\"drop\"}\n\n")
		w.(http.Flusher).Flush()
		if ch := onConnect.Load(); ch != nil {
			select {
			case *ch <- struct{}{}:
			default:
			}
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	// 1. Filtered NDJSON content, query forwarding, and TTY "live" note via deterministic pipe sync (no clock race).
	pr, pw := io.Pipe()
	var stderr bytes.Buffer
	ctx1, cancel1 := context.WithCancel(context.Background())
	codeCh := make(chan int, 1)
	go func() {
		defer pw.Close()
		codeCh <- Run(ctx1, []string{"logs", "tail", "--server", srv.URL, "--level", "error", "--job-id", "job_a", "--fields", "seq,msg"}, IO{
			Stdin:  strings.NewReader(""),
			Stdout: pw,
			Stderr: &stderr,
			OutTTY: true,
			ErrTTY: true,
			Getenv: func(string) string { return "" },
		})
	}()
	sc := bufio.NewScanner(pr)
	var lines []string
	for len(lines) < 2 && sc.Scan() {
		lines = append(lines, sc.Text())
	}
	cancel1()
	_, _ = io.Copy(io.Discard, pr)
	_ = pr.Close()
	if code := <-codeCh; code != exitInterrupted {
		t.Fatalf("logs tail content run exit = %d (stderr=%s), want %d", code, stderr.String(), exitInterrupted)
	}
	q, _ := gotQuery.Load().(string)
	if !strings.Contains(q, "level=error") || !strings.Contains(q, "job_id=job_a") {
		t.Errorf("logs tail query = %q, want level=error and job_id=job_a", q)
	}
	if len(lines) != 2 || lines[0] != `{"msg":"first","seq":1}` || lines[1] != `{"msg":"second","seq":2}` {
		t.Fatalf("logs tail NDJSON lines = %q", lines)
	}
	if !strings.Contains(stderr.String(), "live") {
		t.Errorf("TTY stderr missing live note: %q", stderr.String())
	}

	// 2. --timeout exits 0 cleanly on an open SSE stream without relying on event-arrival speed.
	tr := runWith(t, opts{srv: srv}, "logs", "tail", "--timeout", "80ms")
	if tr.code != exitOK {
		t.Fatalf("logs tail --timeout = %+v, want exit 0", tr)
	}

	// 3. Parent context cancellation on a fresh live SSE stream exits 130 (exitInterrupted).
	cancelConnected := make(chan struct{}, 1)
	onConnect.Store(&cancelConnected)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-cancelConnected
		cancel()
	}()
	cr := runWith(t, opts{srv: srv, ctx: ctx}, "logs", "tail")
	onConnect.Store(nil)
	if cr.code != exitInterrupted {
		t.Fatalf("cancelled logs tail exit = %d (stderr=%s), want %d", cr.code, cr.stderr, exitInterrupted)
	}

	// 4. Extra positional args rejected with exit 2.
	ur := run(t, srv, "", "logs", "tail", "unexpected")
	if ur.code != exitInput || errorCode(t, ur.stderr) != "usage_error" {
		t.Fatalf("logs tail extra arg = %+v, want exit 2 usage_error", ur)
	}
}

func TestJobsWatchFiltersTypesThrottlesProgressAndHandlesGone(t *testing.T) {
	item1 := `{"id":"i1","job_id":"job_a","adam_id":"1","kind":"song","index":1,"has_lyrics":false,"status":"downloading","progress":{"download":0.5,"decrypt":0,"resolved":true,"remuxed":false,"verified":false,"tagged":false,"saved":false},"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:01Z"}`
	var detailCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads/job_gone":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"job_not_found","message":"gone"}}`)
		case "/api/v1/downloads/job_a":
			if detailCalls.Add(1) == 1 {
				fmt.Fprint(w, detailJSON("running", "[]"))
				return
			}
			fmt.Fprint(w, detailJSON("completed", "[]"))
		case "/api/v1/downloads/job_a/events":
			w.Header().Set("Content-Type", "text/event-stream")
			// Two rapid item_progress events for i1 (second should be throttled by --progress-interval 1m),
			// one item_completed (filtered out by --types), and job_finished.
			fmt.Fprintf(w, "id: 10\nevent: item_progress\ndata: {\"id\":10,\"job_id\":\"job_a\",\"item_id\":\"i1\",\"type\":\"item_progress\",\"payload\":%s,\"created_at\":\"2026-10-30T10:00:01Z\"}\n\n", item1)
			fmt.Fprintf(w, "id: 11\nevent: item_progress\ndata: {\"id\":11,\"job_id\":\"job_a\",\"item_id\":\"i1\",\"type\":\"item_progress\",\"payload\":%s,\"created_at\":\"2026-10-30T10:00:02Z\"}\n\n", item1)
			fmt.Fprint(w, "id: 12\nevent: item_completed\ndata: {\"id\":12,\"job_id\":\"job_a\",\"item_id\":\"i1\",\"type\":\"item_completed\",\"created_at\":\"2026-10-30T10:00:03Z\"}\n\n")
			fmt.Fprint(w, "id: 13\nevent: job_finished\ndata: {\"id\":13,\"job_id\":\"job_a\",\"type\":\"job_finished\",\"created_at\":\"2026-10-30T10:00:04Z\"}\n\n")
			w.(http.Flusher).Flush()
		case "/api/v1/downloads":
			fmt.Fprint(w, `{"downloads":[],"total":0,"offset":0,"event_cursor":1}`)
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: job_updated\ndata: {\"type\":\"job_updated\",\"job\":{\"id\":\"job_a\",\"status\":\"running\"}}\n\n")
			fmt.Fprint(w, "event: job_created\ndata: {\"type\":\"job_created\",\"job\":{\"id\":\"job_b\",\"status\":\"queued\"}}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Single-job watch with --types and --progress-interval throttles second progress event and drops item_completed.
	r := run(t, srv, "", "jobs", "watch", "job_a", "--types", "item_progress,job_finished", "--progress-interval", "1m")
	if r.code != exitOK {
		t.Fatalf("jobs watch job_a = %+v", r)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 NDJSON lines (1 progress + 1 job_finished + 1 job_snapshot), got %d:\n%s", len(lines), r.stdout)
	}
	if !strings.Contains(lines[0], `"id":10`) || !strings.Contains(lines[1], `"id":13`) || !strings.Contains(lines[2], `"job_snapshot"`) {
		t.Errorf("unexpected watch lines:\n%s", r.stdout)
	}

	// 2. Deleted/missing job returns exitNotFound (job_not_found).
	gone := run(t, srv, "", "jobs", "watch", "job_gone")
	if gone.code != exitNotFound || errorCode(t, gone.stderr) != "job_not_found" {
		t.Fatalf("jobs watch job_gone = %+v, want exit 3 job_not_found", gone)
	}

	// 3. Overview feed filters by --types cleanly via deterministic pipe sync (no 80ms clock race).
	pr, pw := io.Pipe()
	var feedErr bytes.Buffer
	fctx, fcancel := context.WithCancel(context.Background())
	fcode := make(chan int, 1)
	go func() {
		defer pw.Close()
		fcode <- Run(fctx, []string{"jobs", "watch", "--server", srv.URL, "--types", "job_created"}, IO{
			Stdin:  strings.NewReader(""),
			Stdout: pw,
			Stderr: &feedErr,
			OutTTY: true,
			ErrTTY: true,
			Getenv: func(string) string { return "" },
		})
	}()
	fsc := bufio.NewScanner(pr)
	var feedLines []string
	if fsc.Scan() {
		feedLines = append(feedLines, fsc.Text())
	}
	fcancel()
	_, _ = io.Copy(io.Discard, pr)
	_ = pr.Close()
	if code := <-fcode; code != exitInterrupted {
		t.Fatalf("jobs watch feed filter run exit = %d (stderr=%s), want %d", code, feedErr.String(), exitInterrupted)
	}
	feedOut := strings.Join(feedLines, "\n")
	if strings.Contains(feedOut, `"job_updated"`) || !strings.Contains(feedOut, `"job_created"`) {
		t.Errorf("feed filter mismatch: %s", feedOut)
	}
	if !strings.Contains(feedErr.String(), "live") {
		t.Errorf("TTY feed stderr missing live note: %q", feedErr.String())
	}

	// 4. Overview feed ends cleanly with exit 0 when --timeout expires on an open stream.
	feedTimeout := runWith(t, opts{srv: srv}, "jobs", "watch", "--types", "job_created", "--timeout", "80ms")
	if feedTimeout.code != exitOK {
		t.Fatalf("jobs watch feed --timeout = %+v, want exit 0", feedTimeout)
	}

	// 5. Too many args fails with exit 2.
	bad := run(t, srv, "", "jobs", "watch", "job_a", "job_b")
	if bad.code != exitInput || errorCode(t, bad.stderr) != "usage_error" {
		t.Fatalf("jobs watch extra args = %+v", bad)
	}
}

func TestDownloadAlreadyHaveHintOverridesEndedHintsAndMultiJobTimeout(t *testing.T) {
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			raw, _ := io.ReadAll(r.Body)
			lastBody = nil
			_ = json.Unmarshal(raw, &lastBody)
			urls := lastBody["urls"].([]any)
			switch urls[0].(string) {
			case "https://music.apple.com/us/album/have/1":
				w.WriteHeader(http.StatusAccepted)
				fmt.Fprint(w, `{"accepted":1,"rejected":0,"results":[{"url":"https://music.apple.com/us/album/have/1","status":"already_downloaded","resource":{"kind":"album","id":"1"}}]}`)
			case "https://music.apple.com/us/album/paused/2":
				w.WriteHeader(http.StatusAccepted)
				fmt.Fprint(w, `{"accepted":1,"rejected":0,"results":[{"url":"https://music.apple.com/us/album/paused/2","status":"accepted","job":{"id":"job_paused","input":"https://music.apple.com/us/album/paused/2","type":"album","status":"cancelled","error":"paused","resource":{"kind":"album","id":"2"},"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"}}]}`)
			case "https://music.apple.com/us/album/gone/3":
				w.WriteHeader(http.StatusAccepted)
				fmt.Fprint(w, `{"accepted":1,"rejected":0,"results":[{"url":"https://music.apple.com/us/album/gone/3","status":"accepted","job":{"id":"job_nf","input":"https://music.apple.com/us/album/gone/3","type":"album","status":"failed","error":"not_in_storefront","resource":{"kind":"album","id":"3"},"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"}}]}`)
			case "https://music.apple.com/us/album/multi/4":
				w.WriteHeader(http.StatusAccepted)
				fmt.Fprint(w, `{"accepted":2,"rejected":0,"results":[
					{"url":"https://music.apple.com/us/album/multi/4","status":"accepted","job":{"id":"job_done","input":"x","type":"album","status":"completed","created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"}},
					{"url":"https://music.apple.com/us/album/multi/4b","status":"duplicate_active","existing_job_id":"job_done"},
					{"url":"https://music.apple.com/us/album/multi/5","status":"accepted","job":{"id":"job_busy","input":"y","type":"album","status":"running","created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"}}
				]}`)
			}
		case r.URL.Path == "/api/v1/downloads/job_paused":
			fmt.Fprint(w, `{"job":{"id":"job_paused","input":"https://music.apple.com/us/album/paused/2","type":"album","status":"cancelled","error":"paused","resource":{"kind":"album","id":"2"},"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"},"items":[],"hooks":[],"event_cursor":1}`)
		case r.URL.Path == "/api/v1/downloads/job_nf":
			fmt.Fprint(w, `{"job":{"id":"job_nf","input":"https://music.apple.com/us/album/gone/3","type":"album","status":"failed","error":"not_in_storefront","resource":{"kind":"album","id":"3"},"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"},"items":[],"hooks":[],"event_cursor":1}`)
		case r.URL.Path == "/api/v1/downloads/job_done":
			fmt.Fprint(w, `{"job":{"id":"job_done","input":"x","type":"album","status":"completed","created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"},"items":[],"hooks":[],"event_cursor":1}`)
		case r.URL.Path == "/api/v1/downloads/job_busy":
			fmt.Fprint(w, `{"job":{"id":"job_busy","input":"y","type":"album","status":"running","created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"},"items":[],"hooks":[],"event_cursor":1}`)
		case strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Full overrides + already_downloaded injects top-level hint naming library download.
	r := run(t, srv, "", "download", "https://music.apple.com/us/album/have/1",
		"--codec", "alac,aac", "--codec-fallback=true", "--max-sample-rate", "96000", "--max-bit-depth", "24", "--video-quality", "2160p")
	var got map[string]any
	if r.code != exitOK || json.Unmarshal([]byte(r.stdout), &got) != nil {
		t.Fatalf("download already_downloaded = %+v", r)
	}
	hint, _ := got["hint"].(string)
	if !strings.Contains(hint, "amdl library download albums 1 --codec alac") {
		t.Errorf("already_downloaded hint = %q", hint)
	}
	ov := lastBody["overrides"].(map[string]any)
	if ov["codec_alternative"] != true || ov["alac_max_sample_rate"] != float64(96000) ||
		ov["alac_max_bit_depth"] != float64(24) || ov["music_video_quality"] != "2160p" {
		t.Errorf("overrides = %v", ov)
	}

	// 2. Paused-cancelled job suggests amdl library resume.
	paused := run(t, srv, "", "download", "https://music.apple.com/us/album/paused/2", "--wait")
	if paused.code != exitJobFailed || errorHint(t, paused.stderr) != "amdl library resume albums 2" {
		t.Fatalf("paused job wait = %+v, want resume hint", paused)
	}

	// 3. Storefront-missing job suggests lookup / library delete instead of retry.
	nf := run(t, srv, "", "download", "https://music.apple.com/us/album/gone/3", "--wait")
	if nf.code != exitJobFailed || !strings.Contains(errorHint(t, nf.stderr), "amdl lookup") || !strings.Contains(errorHint(t, nf.stderr), "amdl library delete albums 3") {
		t.Fatalf("not_in_storefront job wait = %+v", nf)
	}

	// 4. Multi-job wait deduplicates job_done and prints an array [job_done, job_busy] on timeout.
	multi := run(t, srv, "", "download", "https://music.apple.com/us/album/multi/4", "--wait", "--timeout", "40ms")
	var arr []map[string]any
	if multi.code != exitWaitTimeout || errorCode(t, multi.stderr) != "wait_timeout" ||
		json.Unmarshal([]byte(multi.stdout), &arr) != nil || len(arr) != 2 || arr[0]["id"] != "job_done" || arr[1]["id"] != "job_busy" {
		t.Fatalf("multi-job timeout = %+v, want array [job_done, job_busy]", multi)
	}

	// 5. --dry-run prints the POST request without sending it.
	dry := run(t, srv, "", "download", "https://music.apple.com/us/album/have/1", "--codec-fallback=false", "--dry-run")
	var dryOut map[string]any
	if dry.code != exitOK || json.Unmarshal([]byte(dry.stdout), &dryOut) != nil || dryOut["method"] != "POST" {
		t.Fatalf("download --dry-run = %+v", dry)
	}
	if ov := dryOut["body"].(map[string]any)["overrides"].(map[string]any); ov["codec_alternative"] != false {
		t.Errorf("dry-run codec_alternative = %v, want false", ov["codec_alternative"])
	}
}

func TestJobsGetViewsAndValidation(t *testing.T) {
	srv := detailServer(t, "completed", "[]")

	// Default summary omits event_cursor and includes album_progress.
	sum := run(t, srv, "", "jobs", "get", "job_a")
	var got map[string]any
	if sum.code != exitOK || json.Unmarshal([]byte(sum.stdout), &got) != nil || got["album_progress"] == nil || got["event_cursor"] != nil {
		t.Fatalf("jobs get summary = %+v", sum)
	}

	// --view full returns DownloadDetail with event_cursor.
	full := run(t, srv, "", "jobs", "get", "job_a", "--view", "full")
	got = nil
	if full.code != exitOK || json.Unmarshal([]byte(full.stdout), &got) != nil || got["event_cursor"] != float64(9) {
		t.Fatalf("jobs get full = %+v", full)
	}

	// Invalid --view or wrong arg count exits 2.
	for _, args := range [][]string{
		{"jobs", "get"},
		{"jobs", "get", "job_a", "extra"},
		{"jobs", "get", "job_a", "--view", "bogus"},
	} {
		r := run(t, srv, "", args...)
		if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
			t.Errorf("amdl %v = %+v, want exit 2 usage_error", args, r)
		}
	}
}
