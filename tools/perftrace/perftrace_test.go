package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseSlogTextAndQuotedValues(t *testing.T) {
	t.Parallel()
	const sample = `
2026-12-08T12:00:00Z amdl[123]: time=2026-12-08T12:00:00.100Z level=INFO msg="job queued" job_id=job_1
time=2026-12-08T12:00:00.250Z level=DEBUG msg="perf span" stage=pending_resolve start_ns=1700000000100000000 end_ns=1700000000250000000 dur_ms=150 job_id=job_1 adam_id=1558534271 added_ns=1700000000000000000 detail=song
time=2026-12-08T12:00:00.900Z level=DEBUG msg="perf span" stage=cdn_download start_ns=1700000000300000000 end_ns=1700000000900000000 dur_ms=600 job_id=job_1 item_id=item_1 adam_id=1558534271 codec=alac bytes=31457280
time=2026-12-08T12:00:00.910Z level=DEBUG msg="track timings" job_id=job_1 item_id=item_1 adam_id=1558534271 title="Hotel \"Live\" California" artist=Eagles album="Hotel California" codec=alac bit_depth=24 sample_rate=192000 bytes=31457280 start_ns=1700000000250000000 end_ns=1700000000910000000 total_ms=660 download_ms=600
`
	parsed, err := parseInput(strings.NewReader(sample))
	if err != nil {
		t.Fatalf("parseInput: %v", err)
	}
	if len(parsed.Spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(parsed.Spans))
	}
	if parsed.Spans[0].Stage != "pending_resolve" || parsed.Spans[0].AddedNS != 1700000000000000000 {
		t.Fatalf("unexpected first span: %+v", parsed.Spans[0])
	}
	if parsed.Spans[1].Bytes != 31457280 || parsed.Spans[1].Codec != "alac" {
		t.Fatalf("unexpected second span: %+v", parsed.Spans[1])
	}
	if len(parsed.Timings) != 1 {
		t.Fatalf("got %d timings, want 1", len(parsed.Timings))
	}
	if parsed.Timings[0].Title != `Hotel "Live" California` || parsed.Timings[0].BitDepth != 24 || parsed.Timings[0].SampleRate != 192000 {
		t.Fatalf("unexpected track timing: %+v", parsed.Timings[0])
	}
}

func TestParseAPILogsJSONAndNDJSON(t *testing.T) {
	t.Parallel()
	apiJSON := `{
		"logs": [
			{"sequence": 1, "level": "debug", "message": "perf span", "attributes": {"stage": "select_stream", "start_ns": 1000000000, "end_ns": 1200000000, "dur_ms": 200, "job_id": "job_a", "item_id": "item_a", "adam_id": "42", "codec": "ec3"}},
			{"sequence": 2, "level": "info", "message": "unrelated", "attributes": {"foo": "bar"}}
		],
		"next_cursor": 2
	}`
	parsed, err := parseInput(strings.NewReader(apiJSON))
	if err != nil {
		t.Fatalf("parseInput API JSON: %v", err)
	}
	if len(parsed.Spans) != 1 || parsed.Spans[0].Stage != "select_stream" || parsed.Spans[0].Codec != "ec3" {
		t.Fatalf("unexpected parsed API spans: %+v", parsed.Spans)
	}

	ndjson := `{"sequence":1,"level":"debug","message":"perf span","attributes":{"stage":"tag","start_ns":1000,"end_ns":3000000,"dur_ms":2.999,"job_id":"job_b","item_id":"item_b"}}` + "\n"
	parsed2, err := parseInput(strings.NewReader(ndjson))
	if err != nil {
		t.Fatalf("parseInput NDJSON: %v", err)
	}
	if len(parsed2.Spans) != 1 || parsed2.Spans[0].Stage != "tag" {
		t.Fatalf("unexpected NDJSON spans: %+v", parsed2.Spans)
	}
}

func TestAnalyzeDiagnosticsCompareAndRender(t *testing.T) {
	t.Parallel()
	baseNS := int64(1700000000_000_000_000)
	ms := func(v float64) int64 { return baseNS + int64(v*1e6) }

	beforeLog := &ParsedLog{
		Spans: []RawSpan{
			{Stage: "record_resolve", StartNS: ms(0), EndNS: ms(200), DurMS: 200, JobID: "job_old"},
			{Stage: "track_resolve", StartNS: ms(200), EndNS: ms(420), DurMS: 220, JobID: "job_old", ItemID: "i1", AdamID: "100"},
			{Stage: "select_stream", StartNS: ms(420), EndNS: ms(920), DurMS: 500, JobID: "job_old", ItemID: "i1", AdamID: "100", Codec: "alac"},
			{Stage: "cdn_download", StartNS: ms(920), EndNS: ms(1920), DurMS: 1000, JobID: "job_old", ItemID: "i1", AdamID: "100", Codec: "alac"},
			{Stage: "prepare_keys", StartNS: ms(1920), EndNS: ms(2100), DurMS: 180, JobID: "job_old", ItemID: "i1", AdamID: "100", Codec: "alac"},
			{Stage: "enrich_wait", StartNS: ms(2100), EndNS: ms(2180), DurMS: 80, JobID: "job_old", ItemID: "i1", AdamID: "100"},
			{Stage: "commit", StartNS: ms(2180), EndNS: ms(2185), DurMS: 5, JobID: "job_old", ItemID: "i1", AdamID: "100", Codec: "alac", Bytes: 52428800},
			{Stage: "save_album_cover", StartNS: ms(200), EndNS: ms(2300), DurMS: 2100, JobID: "job_old"},
		},
		Timings: []TrackTiming{
			{JobID: "job_old", ItemID: "i1", AdamID: "100", Title: "Song </script>", Artist: "Artist", Codec: "alac", BitDepth: 24, SampleRate: 96000, Bytes: 52428800, StartNS: ms(200), EndNS: ms(2185), TotalMS: 1985},
		},
	}

	afterLog := &ParsedLog{
		Spans: []RawSpan{
			{Stage: "record_resolve", StartNS: ms(0), EndNS: ms(180), DurMS: 180, JobID: "job_new"},
			{Stage: "track_resolve", StartNS: ms(180), EndNS: ms(180.1), DurMS: 0.1, JobID: "job_new", ItemID: "i2", AdamID: "100"},
			{Stage: "select_stream", StartNS: ms(180.1), EndNS: ms(480.1), DurMS: 300, JobID: "job_new", ItemID: "i2", AdamID: "100", Codec: "alac"},
			{Stage: "cdn_download", StartNS: ms(480.1), EndNS: ms(1480.1), DurMS: 1000, JobID: "job_new", ItemID: "i2", AdamID: "100", Codec: "alac"},
			{Stage: "prefetch_keys", StartNS: ms(480.2), EndNS: ms(820.2), DurMS: 340, JobID: "job_new", ItemID: "i2", AdamID: "100"},
			{Stage: "live_decrypt_mux", StartNS: ms(820.3), EndNS: ms(1475.0), DurMS: 654.7, WorkMS: 28.4, WaitMS: 626.3, JobID: "job_new", ItemID: "i2", AdamID: "100", Codec: "alac"},
			{Stage: "enrich_cover", StartNS: ms(480.2), EndNS: ms(550.2), DurMS: 70, JobID: "job_new", ItemID: "i2", AdamID: "100"},
			{Stage: "commit", StartNS: ms(1481.0), EndNS: ms(1482.0), DurMS: 1, JobID: "job_new", ItemID: "i2", AdamID: "100", Codec: "alac", Bytes: 52428800},
		},
		Timings: []TrackTiming{
			{JobID: "job_new", ItemID: "i2", AdamID: "100", Title: "Song </script>", Artist: "Artist", Codec: "alac", BitDepth: 24, SampleRate: 96000, Bytes: 52428800, StartNS: ms(180), EndNS: ms(1482), TotalMS: 1302},
		},
	}

	before := analyze(beforeLog, "before.log", FilterOptions{})
	after := analyze(afterLog, "after.log", FilterOptions{})

	// Verify diagnostic codes on before report.
	codes := map[string]bool{}
	for _, f := range before.Findings {
		codes[f.Code] = true
	}
	for _, want := range []string{"per_track_metadata", "exposed_key_wait", "exposed_enrich_wait", "cover_outlasted_tracks", "slow_stream_select"} {
		if !codes[want] {
			t.Errorf("expected finding %q in before report, got %v", want, codes)
		}
	}

	if after.Summary.WarnCount != 0 {
		t.Errorf("expected 0 warnings in clean after report, got %d (%+v)", after.Summary.WarnCount, after.Findings)
	}
	if after.Jobs[0].Tracks[0].ThroughputMiBS != 50 {
		t.Errorf("throughput = %.2f, want 50.00 MiB/s", after.Jobs[0].Tracks[0].ThroughputMiBS)
	}
	if after.Jobs[0].Tracks[0].HiddenOverlapMS < 430 {
		t.Errorf("hidden_overlap_ms = %.1f, want >= 430", after.Jobs[0].Tracks[0].HiddenOverlapMS)
	}

	after.Comparison = compareReports(before, after)
	if after.Comparison.MatchedTracks != 1 || after.Comparison.DeltaTotalMS >= 0 {
		t.Fatalf("expected speedup in comparison, got %+v", after.Comparison)
	}

	var textBuf, mdBuf, jsonBuf, chromeBuf, htmlBuf bytes.Buffer
	if err := renderText(&textBuf, after); err != nil {
		t.Fatalf("renderText: %v", err)
	}
	if !strings.Contains(textBuf.String(), "Compare vs before.log") {
		t.Errorf("text output missing comparison section")
	}
	if err := renderMarkdown(&mdBuf, after); err != nil {
		t.Fatalf("renderMarkdown: %v", err)
	}
	if !strings.Contains(mdBuf.String(), "Before / After Comparison") {
		t.Errorf("markdown output missing comparison table")
	}
	if err := renderJSON(&jsonBuf, after); err != nil {
		t.Fatalf("renderJSON: %v", err)
	}
	var roundTrip Report
	if err := json.Unmarshal(jsonBuf.Bytes(), &roundTrip); err != nil {
		t.Fatalf("unmarshal rendered JSON: %v", err)
	}
	if err := renderChromeTrace(&chromeBuf, after); err != nil {
		t.Fatalf("renderChromeTrace: %v", err)
	}
	var ct struct {
		TraceEvents []chromeTraceEvent `json:"traceEvents"`
	}
	if err := json.Unmarshal(chromeBuf.Bytes(), &ct); err != nil || len(ct.TraceEvents) < 5 {
		t.Fatalf("invalid chrome trace output: err=%v count=%d", err, len(ct.TraceEvents))
	}
	if err := renderHTML(&htmlBuf, after); err != nil {
		t.Fatalf("renderHTML: %v", err)
	}
	htmlStr := htmlBuf.String()
	if strings.Contains(htmlStr, `Song </script>`) {
		t.Errorf("HTML output did not escape </script> inside embedded JSON")
	}
	if !strings.Contains(htmlStr, `Song \u003c/script\u003e`) {
		t.Errorf("HTML output missing escaped JSON title")
	}
}

func TestLiveAPICaptureAndSubmit(t *testing.T) {
	t.Parallel()
	var (
		mu           sync.Mutex
		logLevel     = "info"
		levelHistory []string
		submitted    bool
		pollCount    int
		baseNS       = time.Now().UnixNano()
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config": map[string]any{"logging": map[string]any{"level": logLevel}},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			var body struct {
				Logging struct {
					Level string `json:"level"`
				} `json:"logging"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			logLevel = body.Logging.Level
			levelHistory = append(levelHistory, logLevel)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config": map[string]any{"logging": map[string]any{"level": logLevel}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			submitted = true
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"accepted": 1,
				"results": []map[string]any{
					{"url": "https://music.apple.com/jp/song/123", "status": "accepted", "job": map[string]any{"id": "job_live"}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads":
			if !submitted {
				_ = json.NewEncoder(w).Encode(map[string]any{"downloads": []any{}})
				return
			}
			pollCount++
			status := "running"
			if pollCount >= 2 {
				status = "completed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"downloads": []map[string]any{{"id": "job_live", "status": status}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/logs":
			after := r.URL.Query().Get("after")
			if !submitted {
				_ = json.NewEncoder(w).Encode(map[string]any{"logs": []any{}, "next_cursor": 10, "oldest_sequence": 1})
				return
			}
			// Simulate two-page forward pagination after cursor 10.
			switch after {
			case "10":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"logs": []apiLogEntry{{
						Sequence: 11, Level: "debug", Message: "perf span",
						Attributes: map[string]any{
							"stage": "cdn_download", "job_id": "job_live", "item_id": "item_live",
							"adam_id": "123", "codec": "alac", "start_ns": baseNS, "end_ns": baseNS + int64(500*time.Millisecond), "dur_ms": 500.0,
						},
					}},
					"next_cursor": 11, "oldest_sequence": 1,
				})
			case "11":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"logs": []apiLogEntry{{
						Sequence: 12, Level: "debug", Message: "track timings",
						Attributes: map[string]any{
							"job_id": "job_live", "item_id": "item_live", "adam_id": "123",
							"title": "Test Song", "artist": "Test Artist", "codec": "alac",
							"bytes": int64(10485760), "start_ns": baseNS, "end_ns": baseNS + int64(510*time.Millisecond), "total_ms": int64(510),
						},
					}},
					"next_cursor": 12, "oldest_sequence": 1,
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"logs": []any{}, "next_cursor": 12, "oldest_sequence": 1})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "report.json")
	htmlPath := filepath.Join(dir, "gantt.html")
	chromePath := filepath.Join(dir, "trace.json")

	var stdout, stderr bytes.Buffer
	err := run([]string{
		"-url", srv.URL,
		"-submit", "https://music.apple.com/jp/song/123",
		"-format", "md",
		"-json", jsonPath,
		"-html", htmlPath,
		"-chrome-trace", chromePath,
	}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("run: %v (stderr=%s)", err, stderr.String())
	}

	mu.Lock()
	finalLevel := logLevel
	hist := append([]string(nil), levelHistory...)
	mu.Unlock()
	if finalLevel != "info" || len(hist) != 2 || hist[0] != "debug" || hist[1] != "info" {
		t.Fatalf("expected debug toggle and restore to info, got level=%q history=%v", finalLevel, hist)
	}
	if !strings.Contains(stdout.String(), "Test Artist — Test Song") {
		t.Fatalf("markdown output missing track title: %s", stdout.String())
	}
	for _, p := range []string{jsonPath, htmlPath, chromePath} {
		if info, err := os.Stat(p); err != nil || info.Size() == 0 {
			t.Errorf("expected non-empty output file %s: err=%v", p, err)
		}
	}
}
