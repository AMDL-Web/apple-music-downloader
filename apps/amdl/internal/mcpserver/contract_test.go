package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"amdl/internal/capability"
	"amdl/internal/client"
)

func TestMCPConfigRedactsALACRepairRemoteToken(t *testing.T) {
	t.Parallel()
	var (
		mu          sync.Mutex
		savedToken  = "repair-secret-tok"
		savedLevel  = "info"
		lastPutBody map[string]any
	)
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			lastPutBody = body
			if dl, ok := body["download"].(map[string]any); ok {
				if tok, ok := dl["alac_repair_remote_token"].(string); ok {
					savedToken = tok
				}
			}
			if lg, ok := body["logging"].(map[string]any); ok {
				if lvl, ok := lg["level"].(string); ok {
					savedLevel = lvl
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"config": map[string]any{
				"logging": map[string]any{"level": savedLevel},
				"download": map[string]any{
					"alac_repair_remote_url":   "https://repair.example.com",
					"alac_repair_remote_token": savedToken,
				},
			},
			"persisted": true,
		})
	}))

	// 1. Full get_config must mask download.alac_repair_remote_token even when wrapper is absent.
	all, isErr := s.call(t, "get_config", map[string]any{})
	if isErr {
		t.Fatalf("get_config all failed: %v", all)
	}
	cfg, _ := all["config"].(map[string]any)
	dl, _ := cfg["download"].(map[string]any)
	if dl["alac_repair_remote_token"] != "..." {
		t.Fatalf("get_config all download.alac_repair_remote_token = %v, want \"...\"", dl["alac_repair_remote_token"])
	}

	// 2. Keyed get_config must mask download.alac_repair_remote_token.
	one, isErr := s.call(t, "get_config", map[string]any{"keys": []string{"download.alac_repair_remote_token"}})
	if isErr || one["download.alac_repair_remote_token"] != "..." {
		t.Fatalf("get_config keyed download.alac_repair_remote_token = %v (isErr=%v), want \"...\"", one, isErr)
	}

	// 3. Round-tripping the redacted "..." placeholder alongside another field must not overwrite the real token.
	rtOut, isErr := s.call(t, "set_config", map[string]any{
		"changes": map[string]any{
			"download.alac_repair_remote_token": dl["alac_repair_remote_token"],
			"logging.level":                     "debug",
		},
	})
	if isErr {
		t.Fatalf("set_config roundtrip failed: %v", rtOut)
	}
	mu.Lock()
	gotToken := savedToken
	gotLevel := savedLevel
	gotPut := lastPutBody
	mu.Unlock()
	if gotToken != "repair-secret-tok" {
		t.Fatalf("roundtrip overwrote savedToken to %q, want %q (PUT body=%v)", gotToken, "repair-secret-tok", gotPut)
	}
	if gotLevel != "debug" {
		t.Fatalf("roundtrip logging.level = %q, want debug", gotLevel)
	}
	if rtCfg, _ := rtOut["config"].(map[string]any); rtCfg["download.alac_repair_remote_token"] != "..." {
		t.Fatalf("roundtrip echo download.alac_repair_remote_token = %v, want \"...\"", rtCfg["download.alac_repair_remote_token"])
	}

	// 4. Explicit token update still reaches backend and its echo remains masked.
	setOut, isErr := s.call(t, "set_config", map[string]any{"changes": map[string]any{"download.alac_repair_remote_token": "updated-secret-tok"}})
	if isErr {
		t.Fatalf("set_config failed: %v", setOut)
	}
	mu.Lock()
	gotToken = savedToken
	mu.Unlock()
	if gotToken != "updated-secret-tok" {
		t.Fatalf("explicit set_config savedToken = %q, want updated-secret-tok", gotToken)
	}
	setCfg, _ := setOut["config"].(map[string]any)
	if setCfg["download.alac_repair_remote_token"] != "..." {
		t.Fatalf("set_config echo download.alac_repair_remote_token = %v, want \"...\"", setCfg["download.alac_repair_remote_token"])
	}
}

func TestStartDownloadInvalidIncludeReturnsInvalidRequest(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	out, isErr := s.call(t, "start_download", map[string]any{
		"urls":    []string{"https://music.apple.com/us/artist/x/1"},
		"include": "bogus",
	})
	e := errorOf(t, out)
	if !isErr || e["code"] != "invalid_request" {
		t.Fatalf("start_download invalid include = %v (isErr=%v), want invalid_request", out, isErr)
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid include sent %d HTTP requests, want 0", hits.Load())
	}
}

func TestListJobsAndGetJobValidateSchemaBoundsAndEnum(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))

	for _, args := range []map[string]any{
		{"limit": 0},
		{"limit": -5},
		{"limit": 201},
		{"offset": -1},
	} {
		out, isErr := s.call(t, "list_jobs", args)
		e := errorOf(t, out)
		if !isErr || e["code"] != "invalid_request" {
			t.Errorf("list_jobs(%v) = %v (isErr=%v), want invalid_request", args, out, isErr)
		}
	}

	for _, badDetail := range []string{"", "verbose"} {
		out, isErr := s.call(t, "get_job", map[string]any{"job_id": "job_a", "detail": badDetail})
		e := errorOf(t, out)
		if !isErr || e["code"] != "invalid_request" {
			t.Errorf("get_job(detail=%q) = %v (isErr=%v), want invalid_request", badDetail, out, isErr)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("invalid list_jobs/get_job calls hit backend %d times, want 0", hits.Load())
	}
}

func TestListJobsQueryForwardingAndRowShaping(t *testing.T) {
	t.Parallel()
	var gotQuery atomic.Value
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/downloads" {
			http.NotFound(w, r)
			return
		}
		gotQuery.Store(r.URL.RawQuery)
		if r.URL.Query().Get("q") == "fail_backend" {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"code":"store_error","message":"sqlite busy"}}`)
			return
		}
		fmt.Fprintf(w, `{"downloads":[`+jobJSON+`],"total":7,"offset":10,"status_counts":{"running":1,"completed":6}}`, "running", 1)
	}))

	out, isErr := s.call(t, "list_jobs", map[string]any{
		"status": []string{"running", "queued"},
		"type":   []string{"album"},
		"q":      "IGOR",
		"limit":  25,
		"offset": 10,
	})
	if isErr {
		t.Fatalf("list_jobs failed: %v", out)
	}
	wantQ := "limit=25&offset=10&q=IGOR&status=running%2Cqueued&type=album"
	if got := gotQuery.Load().(string); got != wantQ {
		t.Errorf("query = %q, want %q", got, wantQ)
	}
	jobs, _ := out["jobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["id"] != "job_a" || out["total"] != float64(7) || out["offset"] != float64(10) {
		t.Fatalf("list_jobs output = %v", out)
	}
	counts, _ := out["status_counts"].(map[string]any)
	if counts["completed"] != float64(6) {
		t.Errorf("status_counts = %v", counts)
	}

	// Backend APIError propagates cleanly as a structured tool error.
	errOut, isErr := s.call(t, "list_jobs", map[string]any{"q": "fail_backend"})
	if e := errorOf(t, errOut); !isErr || e["code"] != "store_error" {
		t.Fatalf("list_jobs backend error = %v (isErr=%v), want store_error", errOut, isErr)
	}
}

func TestGetJobSummaryFullAndNotFound(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads/job_a":
			fmt.Fprintf(w, `{"job":`+jobJSON+`,"items":[%s],"hooks":[],"event_cursor":42}`, "completed", 2, itemJSON("i1", 1, "completed"))
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"job_not_found","message":"missing"}}`)
		}
	}))

	// Default (summary) returns compact summary shape with album_progress and tracks.
	sum, isErr := s.call(t, "get_job", map[string]any{"job_id": "job_a"})
	if isErr || sum["id"] != "job_a" || sum["album_progress"] == nil || sum["event_cursor"] != nil {
		t.Fatalf("get_job summary = %v (isErr=%v)", sum, isErr)
	}

	// detail="full" returns raw DownloadDetail including event_cursor and nested job object.
	full, isErr := s.call(t, "get_job", map[string]any{"job_id": "job_a", "detail": "full"})
	if isErr || full["event_cursor"] != float64(42) || full["job"].(map[string]any)["id"] != "job_a" {
		t.Fatalf("get_job full = %v (isErr=%v)", full, isErr)
	}

	// 404 propagates job_not_found.
	nf, isErr := s.call(t, "get_job", map[string]any{"job_id": "job_missing"})
	if e := errorOf(t, nf); !isErr || e["code"] != "job_not_found" {
		t.Fatalf("get_job missing = %v (isErr=%v), want job_not_found", nf, isErr)
	}
}

func TestGetStatusFullAndPartialSectionFailures(t *testing.T) {
	t.Parallel()

	t.Run("all sections succeed", func(t *testing.T) {
		t.Parallel()
		s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/system":
				fmt.Fprint(w, `{"version":"2.7.0","simulate":false}`)
			case "/api/v1/health":
				fmt.Fprint(w, `{"status":"ok","database":"ok"}`)
			case "/api/v1/wrapper/status":
				fmt.Fprint(w, `{"ready":true,"logged_in":true,"regions":["us"]}`)
			case "/api/v1/accounts":
				fmt.Fprint(w, `{"accounts":[{"id":"a1","region":"us"}]}`)
			case "/api/v1/library-sync":
				fmt.Fprint(w, `{"enabled":true}`)
			default:
				http.NotFound(w, r)
			}
		}))
		out, isErr := s.call(t, "get_status", map[string]any{})
		if isErr {
			t.Fatalf("get_status failed: %v", out)
		}
		for _, key := range []string{"system", "health", "wrapper", "accounts", "library_sync"} {
			if out[key] == nil {
				t.Errorf("get_status missing section %q: %v", key, out)
			}
		}
	})

	t.Run("partial sub-endpoint failures isolate into section errors", func(t *testing.T) {
		t.Parallel()
		s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/system":
				fmt.Fprint(w, `{"version":"2.7.0"}`)
			case "/api/v1/health":
				w.WriteHeader(http.StatusInternalServerError)
			case "/api/v1/wrapper/status":
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"error":{"code":"wrapper_unavailable","message":"wrapper down"}}`)
			case "/api/v1/accounts":
				w.WriteHeader(http.StatusBadGateway)
			case "/api/v1/library-sync":
				fmt.Fprint(w, `{"enabled":false}`)
			default:
				http.NotFound(w, r)
			}
		}))
		out, isErr := s.call(t, "get_status", map[string]any{})
		if isErr {
			t.Fatalf("partial failures should not fail get_status: %v", out)
		}
		if _, hasHealth := out["health"]; hasHealth {
			t.Errorf("failed /health should be omitted, got %v", out["health"])
		}
		wErr := errorOf(t, out["wrapper"].(map[string]any))
		if wErr["code"] != "wrapper_unavailable" {
			t.Errorf("wrapper error = %v, want wrapper_unavailable", wErr)
		}
		if out["accounts"].(map[string]any)["error"] == nil {
			t.Errorf("accounts failure missing error object: %v", out["accounts"])
		}
		if out["library_sync"].(map[string]any)["enabled"] != false {
			t.Errorf("library_sync = %v, want enabled=false", out["library_sync"])
		}
	})

	t.Run("system endpoint failure returns server_unreachable", func(t *testing.T) {
		t.Parallel()
		s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"code":"internal_error","message":"boom"}}`)
		}))
		out, isErr := s.call(t, "get_status", map[string]any{})
		if e := errorOf(t, out); !isErr || e["code"] != "server_unreachable" {
			t.Fatalf("get_status when /system fails = %v (isErr=%v), want server_unreachable", out, isErr)
		}
	})
}

func TestStartDownloadOverridesAndPendingEdgeOutcomes(t *testing.T) {
	t.Parallel()
	var gotBody atomic.Value
	const (
		uMulti  = "https://music.apple.com/us/artist/m/1"
		uHave   = "https://music.apple.com/us/song/h/2"
		uDone   = "https://music.apple.com/us/song/d/3"
		uFail   = "https://music.apple.com/us/song/f/4"
		uRemove = "https://music.apple.com/us/song/r/5"
	)
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotBody.Store(body)
			urls := body["urls"].([]any)
			w.WriteHeader(http.StatusAccepted)
			var results []string
			for _, raw := range urls {
				u := raw.(string)
				switch u {
				case uMulti:
					results = append(results, fmt.Sprintf(`{"url":%q,"status":"pending","pending_id":11}`, u))
				case uHave:
					results = append(results, fmt.Sprintf(`{"url":%q,"status":"pending","pending_id":12}`, u))
				case uDone:
					results = append(results, fmt.Sprintf(`{"url":%q,"status":"pending","pending_id":13}`, u))
				case uFail:
					results = append(results, fmt.Sprintf(`{"url":%q,"status":"pending","pending_id":14}`, u))
				case uRemove:
					results = append(results, fmt.Sprintf(`{"url":%q,"status":"pending","pending_id":15}`, u))
				}
			}
			fmt.Fprintf(w, `{"accepted":%d,"rejected":0,"results":[%s]}`, len(results), strings.Join(results, ","))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending/11":
			fmt.Fprint(w, `{"pending_id":11,"status":"job_created","resource":{"kind":"artist","id":"1"},"job_ids":["job_1","job_2"],"updated_at":"2026-10-30T10:00:00Z"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending/12":
			fmt.Fprint(w, `{"pending_id":12,"status":"completed","already_downloaded":true,"resource":{"kind":"album","id":"99"},"updated_at":"2026-10-30T10:00:00Z"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending/13":
			fmt.Fprint(w, `{"pending_id":13,"status":"completed","already_downloaded":false,"resource":{"kind":"album","id":"100"},"updated_at":"2026-10-30T10:00:00Z"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending/14":
			fmt.Fprint(w, `{"pending_id":14,"status":"failed","error":"not in storefront","updated_at":"2026-10-30T10:00:00Z"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending/15":
			fmt.Fprint(w, `{"pending_id":15,"status":"removed","updated_at":"2026-10-30T10:00:00Z"}`)
		default:
			http.NotFound(w, r)
		}
	}))

	// 1. Invalid resolve_timeout_s bounds rejected before HTTP call.
	for _, bad := range []int{-1, maxResolveTimeoutS + 1} {
		out, isErr := s.call(t, "start_download", map[string]any{"urls": []string{uMulti}, "resolve_timeout_s": bad})
		if e := errorOf(t, out); !isErr || e["code"] != "invalid_request" {
			t.Errorf("resolve_timeout_s=%d = %v, want invalid_request", bad, out)
		}
	}

	// 2. Mixed batch: multi-job pending + already_downloaded with codec_priority hint + completed + failed + removed.
	out, isErr := s.call(t, "start_download", map[string]any{
		"urls":                []string{uMulti, uHave, uDone, uFail, uRemove},
		"codec_priority":      []string{"alac", "aac"},
		"codec_fallback":      false,
		"max_sample_rate":     96000,
		"max_bit_depth":       24,
		"music_video_quality": "2160p",
	})
	if isErr {
		t.Fatalf("mixed start_download failed: %v", out)
	}
	body := gotBody.Load().(map[string]any)
	ov := body["overrides"].(map[string]any)
	if ov["codec_alternative"] != false || ov["alac_max_sample_rate"] != float64(96000) ||
		ov["alac_max_bit_depth"] != float64(24) || ov["music_video_quality"] != "2160p" {
		t.Errorf("overrides = %v", ov)
	}

	acc := out["accepted"].([]any)
	if len(acc) != 3 {
		t.Fatalf("accepted = %v, want 3", acc)
	}
	m0 := acc[0].(map[string]any)
	if m0["job_id"] != "job_1" || len(m0["job_ids"].([]any)) != 2 {
		t.Errorf("multi-job pending = %v, want job_id=job_1 and 2 job_ids", m0)
	}
	m1 := acc[1].(map[string]any)
	if m1["status"] != "already_downloaded" || !strings.Contains(m1["hint"].(string), "download_resource") {
		t.Errorf("already_downloaded pending = %v, want download_resource hint", m1)
	}
	m2 := acc[2].(map[string]any)
	if m2["status"] != "accepted" {
		t.Errorf("completed non-already_downloaded pending = %v, want status=accepted", m2)
	}

	rej := out["rejected"].([]any)
	if len(rej) != 2 || rej[0].(map[string]any)["code"] != "pending_resolve_failed" || rej[1].(map[string]any)["code"] != "pending_removed" {
		t.Fatalf("rejected = %v, want pending_resolve_failed then pending_removed", rej)
	}

	// 3. When every pending URL fails, start_download surfaces no_urls_accepted error with details.rejected.
	failOut, isErr := s.call(t, "start_download", map[string]any{"urls": []string{uFail}})
	e := errorOf(t, failOut)
	if !isErr || e["code"] != "no_urls_accepted" {
		t.Fatalf("all-failed pending = %v (isErr=%v), want no_urls_accepted", failOut, isErr)
	}
	detRej := e["details"].(map[string]any)["rejected"].([]any)
	if len(detRej) != 1 || detRej[0].(map[string]any)["code"] != "pending_resolve_failed" {
		t.Errorf("details.rejected = %v", detRej)
	}
}

func TestWaitForJobGoneTimeoutAndContextCancellation(t *testing.T) {
	t.Parallel()

	t.Run("deleted job returns job_not_found", func(t *testing.T) {
		t.Parallel()
		s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"job_not_found","message":"gone"}}`)
		}))
		out, isErr := s.call(t, "wait_for_job", map[string]any{"job_id": "job_gone", "timeout_s": 5})
		if e := errorOf(t, out); !isErr || e["code"] != "job_not_found" {
			t.Fatalf("wait_for_job gone = %v (isErr=%v), want job_not_found", out, isErr)
		}
	})

	t.Run("timeout on running job returns done=false without tool error", func(t *testing.T) {
		t.Parallel()
		s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/events") {
				w.Header().Set("Content-Type", "text/event-stream")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			fmt.Fprintf(w, `{"job":`+jobJSON+`,"items":[],"hooks":[],"event_cursor":1}`, "running", 0)
		}))
		out, isErr := s.call(t, "wait_for_job", map[string]any{"job_id": "job_a", "timeout_s": 1})
		if isErr || out["done"] != false || out["job"].(map[string]any)["status"] != "running" {
			t.Fatalf("wait_for_job timeout = %v (isErr=%v), want done=false running", out, isErr)
		}
	})

	t.Run("caller context cancellation aborts wait promptly", func(t *testing.T) {
		t.Parallel()
		streamOpen := make(chan struct{}, 1)
		s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/events") {
				w.Header().Set("Content-Type", "text/event-stream")
				w.(http.Flusher).Flush()
				select {
				case streamOpen <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				return
			}
			fmt.Fprintf(w, `{"job":`+jobJSON+`,"items":[],"hooks":[],"event_cursor":1}`, "running", 0)
		}))
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-streamOpen
			cancel()
		}()
		start := time.Now()
		_, err := s.cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      toolCallRead,
			Arguments: map[string]any{"tool": "wait_for_job", "arguments": map[string]any{"job_id": "job_a", "timeout_s": 60}},
		})
		if err == nil {
			t.Fatal("expected cancellation error from CallTool")
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("cancelled wait_for_job took %v, want prompt exit", elapsed)
		}
	})
}

func TestFilterStdioFramesOversizedLineAndBatchValidation(t *testing.T) {
	t.Parallel()

	// Oversized line (> maxLine) produces -32700 Parse error and recovers cleanly for the next valid line.
	inR, inW := io.Pipe()
	pr, pw := io.Pipe()
	var errOut bytes.Buffer
	sw := &syncWriteCloser{w: &errOut}

	const maxLine = 128
	go filterStdioFrames(inR, pw, sw, maxLine)

	validFrame := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	dupBatch := `[{"jsonrpc":"2.0","id":7,"method":"ping"},{"jsonrpc":"2.0","id":7,"method":"ping"}]`
	badElemBatch := `[{}]`

	go func() {
		defer inW.Close()
		_, _ = io.WriteString(inW, "   \n") // blank line ignored
		_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"`+strings.Repeat("x", maxLine+32)+`"}`+"\n")
		_, _ = io.WriteString(inW, dupBatch+"\n")
		_, _ = io.WriteString(inW, badElemBatch+"\n")
		_, _ = io.WriteString(inW, validFrame+"\n")
	}()

	forwarded, err := io.ReadAll(pr)
	if err != nil {
		t.Fatalf("read forwarded frames: %v", err)
	}
	if strings.TrimSpace(string(forwarded)) != validFrame {
		t.Fatalf("forwarded = %q, want only %q", string(forwarded), validFrame)
	}

	// Verify all three error responses were written in order.
	sc := bufio.NewScanner(&errOut)
	var codes []int64
	var msgs []string
	for sc.Scan() {
		var resp struct {
			Error struct {
				Code    int64  `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
			t.Fatalf("error line not valid JSON: %q", sc.Text())
		}
		codes = append(codes, resp.Error.Code)
		msgs = append(msgs, resp.Error.Message)
	}
	wantCodes := []int64{jsonrpc.CodeParseError, jsonrpc.CodeInvalidRequest, jsonrpc.CodeInvalidRequest}
	if len(codes) != len(wantCodes) {
		t.Fatalf("error responses = %v (%v), want %v", codes, msgs, wantCodes)
	}
	for i := range wantCodes {
		if codes[i] != wantCodes[i] {
			t.Errorf("error[%d] code = %d (%q), want %d", i, codes[i], msgs[i], wantCodes[i])
		}
	}
	if !strings.Contains(msgs[0], "maximum line length") || !strings.Contains(msgs[1], "duplicate batch request id") {
		t.Errorf("unexpected error messages: %v", msgs)
	}
}

func TestWrapAndCheckArgsNullAndTypeValidation(t *testing.T) {
	t.Parallel()
	schema := obj(map[string]any{
		"s":    str,
		"n":    map[string]any{"type": "number"},
		"flag": toggle,
		"objs": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
	})
	var gotArgs map[string]any
	h := wrap(schema, func(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
		gotArgs = args
		return map[string]any{"ok": true}, nil
	})
	invoke := func(rawJSON string) (map[string]any, bool) {
		res, err := h(context.Background(), &mcp.CallToolRequest{
			Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(rawJSON)},
		})
		if err != nil {
			t.Fatalf("wrap(%s): %v", rawJSON, err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatalf("unmarshal result: %v", err)
		}
		return out, res.IsError
	}

	// Non-object JSON arguments return invalid_request.
	if out, isErr := invoke(`["not","object"]`); !isErr || errorOf(t, out)["code"] != "invalid_request" {
		t.Errorf("array args = %v (isErr=%v), want invalid_request", out, isErr)
	}
	// Type mismatches for number and array-of-objects.
	for _, raw := range []string{`{"n":"3.14"}`, `{"objs":"nope"}`, `{"objs":[1]}`} {
		if out, isErr := invoke(raw); !isErr || errorOf(t, out)["code"] != "invalid_request" {
			t.Errorf("args %s = %v (isErr=%v), want invalid_request", raw, out, isErr)
		}
	}
	// Null counts as absent and is deleted before handler runs; valid number and objects pass.
	if out, isErr := invoke(`{"s":null,"n":3.5,"flag":true,"objs":[{"k":"v"}]}`); isErr || out["ok"] != true {
		t.Fatalf("valid args with null = %v (isErr=%v)", out, isErr)
	}
	if _, present := gotArgs["s"]; present {
		t.Errorf("null argument s was not removed: %v", gotArgs)
	}
}

func TestConcurrentToolCallsRaceFree(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/system":
			fmt.Fprint(w, `{"version":"2.7.0"}`)
		case "/api/v1/health":
			fmt.Fprint(w, `{"status":"ok"}`)
		case "/api/v1/wrapper/status":
			fmt.Fprint(w, `{"ready":true,"logged_in":true,"regions":["us"]}`)
		case "/api/v1/accounts":
			fmt.Fprint(w, `{"accounts":[]}`)
		case "/api/v1/library-sync":
			fmt.Fprint(w, `{"enabled":false}`)
		case "/api/v1/downloads":
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusAccepted)
				fmt.Fprintf(w, `{"accepted":1,"rejected":0,"results":[{"url":"https://music.apple.com/us/album/x/1","status":"accepted","job":`+jobJSON+`}]}`, "queued", 0)
				return
			}
			fmt.Fprintf(w, `{"downloads":[`+jobJSON+`],"total":1,"offset":0,"status_counts":{"queued":1}}`, "queued", 0)
		case "/api/v1/downloads/job_a":
			fmt.Fprintf(w, `{"job":`+jobJSON+`,"items":[],"hooks":[],"event_cursor":1}`, "completed", 2)
		case "/api/v1/config":
			fmt.Fprint(w, `{"config":{"logging":{"level":"debug"},"wrapper":{"token":"secret"}},"persisted":true}`)
		default:
			http.NotFound(w, r)
		}
	}))

	callRawErr := func(name string, args map[string]any) (map[string]any, bool, error) {
		p := &mcp.CallToolParams{Name: name, Arguments: args}
		p.SetProgressToken("p1")
		res, err := s.cs.CallTool(context.Background(), p)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", name, err)
		}
		if len(res.Content) == 0 {
			return nil, res.IsError, fmt.Errorf("%s returned empty content", name)
		}
		tc, ok := res.Content[0].(*mcp.TextContent)
		if !ok {
			return nil, res.IsError, fmt.Errorf("%s returned %T, want *mcp.TextContent", name, res.Content[0])
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
			return nil, res.IsError, fmt.Errorf("%s answered %q: %w", name, tc.Text, err)
		}
		return out, res.IsError, nil
	}
	callErr := func(name string, args map[string]any) (map[string]any, bool, error) {
		c, ok := capability.Find(name)
		if !ok || c.Tool != name {
			return nil, false, fmt.Errorf("unknown capability %q", name)
		}
		return callRawErr(callerFor(effectiveSafety(c)), map[string]any{"tool": name, "arguments": args})
	}

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			var (
				out   map[string]any
				isErr bool
				err   error
			)
			switch id % 6 {
			case 0:
				out, isErr, err = callRawErr(toolSearch, map[string]any{"query": "download"})
			case 1:
				out, isErr, err = callErr("get_status", map[string]any{})
			case 2:
				out, isErr, err = callErr("list_jobs", map[string]any{"limit": 10})
			case 3:
				out, isErr, err = callErr("get_job", map[string]any{"job_id": "job_a"})
			case 4:
				out, isErr, err = callErr("start_download", map[string]any{"urls": []string{"https://music.apple.com/us/album/x/1"}})
			case 5:
				out, isErr, err = callErr("set_config", map[string]any{"changes": map[string]any{"logging.level": "debug"}})
				if err == nil && !isErr {
					if cfg, _ := out["config"].(map[string]any); cfg["logging.level"] != "debug" {
						errs <- fmt.Errorf("worker %d: unexpected set_config %v", id, out)
						return
					}
				}
			}
			if err != nil {
				errs <- fmt.Errorf("worker %d transport/decode error: %w", id, err)
				return
			}
			if isErr {
				errs <- fmt.Errorf("worker %d returned tool error: %v", id, out)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestRunExitsCleanlyOnContextCancel(t *testing.T) {
	t.Parallel()
	c, err := client.New("http://127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	defer inW.Close()
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, c, "test", inR, &out)
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not exit promptly after context cancellation")
	}
}
