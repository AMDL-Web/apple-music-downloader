// Command perftrace parses AMDL debug "perf span" and "track timings" logs,
// reconstructs microsecond-accurate parallel execution timelines per job and
// track, diagnoses exposed waits and bottlenecks, and renders terminal text,
// Markdown tables, structured JSON, Perfetto/Chrome Trace JSON, and
// self-contained interactive Gantt HTML charts.
//
// Offline log analysis (slog text, /api/v1/logs JSON, NDJSON, or stdin):
//
//	go run ./tools/perftrace -in amdl.log -format md -html trace.html
//	docker logs amdl 2>&1 | go run ./tools/perftrace -in - -last 3 -format json
//
// Live capture from a running AMDL server (reads GET /api/v1/logs directly):
//
//	go run ./tools/perftrace -url http://127.0.0.1:8080 -last 5 -html trace.html
//
// One-shot live benchmark (auto-enables debug logging, submits URL(s), waits
// for completion, restores original log level, and writes outputs):
//
//	go run ./tools/perftrace -url http://127.0.0.1:8080 \
//	  -submit https://music.apple.com/jp/song/1558534271 \
//	  -format md -json after.json -html trace.html -chrome-trace trace.pftrace.json
//
// Before / after comparison against a saved -json baseline:
//
//	go run ./tools/perftrace -in after.log -compare before.json -format md
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "perftrace: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("perftrace", flag.ContinueOnError)
	fs.SetOutput(stderr)

	inPath := fs.String("in", "", "input log file path (slog text, /api/v1/logs JSON, or NDJSON; '-' for stdin)")
	serverURL := fs.String("url", "", "running AMDL base URL (e.g. http://127.0.0.1:8080) to fetch /api/v1/logs")
	var submitURLs stringSliceFlag
	fs.Var(&submitURLs, "submit", "Apple Music URL to submit to -url, wait for completion, and trace (repeatable)")
	overridesRaw := fs.String("overrides", "", "optional JSON download overrides object used with -submit")
	waitTimeout := fs.Duration("timeout", 5*time.Minute, "timeout for -url HTTP requests and -submit completion")

	var jobFilter stringSliceFlag
	fs.Var(&jobFilter, "job", "filter to specific job_id(s) (repeatable or comma-separated)")
	lastN := fs.Int("last", 0, "keep only the last N jobs (0 = all)")
	sinceRaw := fs.String("since", "", "include only spans ending at or after this RFC3339 timestamp")

	format := fs.String("format", "text", "stdout format: text, md, json, none")
	jsonOut := fs.String("json", "", "write structured JSON report to this file (usable as -compare baseline)")
	htmlOut := fs.String("html", "", "write self-contained interactive Gantt HTML chart to this file")
	chromeOut := fs.String("chrome-trace", "", "write Chrome Trace / Perfetto JSON to this file")
	rawOut := fs.String("raw-out", "", "write raw parsed spans/timings JSON to this file")
	comparePath := fs.String("compare", "", "compare against a baseline -json report or log file")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if *inPath == "" && *serverURL == "" {
		return errors.New("provide -in <path|-> or -url <http://host:port>")
	}
	if *inPath != "" && *serverURL != "" {
		return errors.New("specify only one of -in or -url")
	}
	if len(submitURLs) > 0 && *serverURL == "" {
		return errors.New("-submit requires -url")
	}

	var since time.Time
	if strings.TrimSpace(*sinceRaw) != "" {
		var err error
		since, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(*sinceRaw))
		if err != nil {
			return fmt.Errorf("parse -since: %w", err)
		}
	}

	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()
	ctx, cancel := context.WithTimeout(sigCtx, *waitTimeout)
	defer cancel()

	var (
		parsed         *ParsedLog
		sourceDesc     string
		submitFailures []string
		err            error
	)

	if *inPath != "" {
		parsed, sourceDesc, err = loadFromPath(*inPath, stdin)
		if err != nil {
			return err
		}
	} else {
		client := newAPIClient(*serverURL)
		sourceDesc = *serverURL
		var afterCursor uint64
		if len(submitURLs) > 0 {
			var overrides map[string]any
			if strings.TrimSpace(*overridesRaw) != "" {
				if err := json.Unmarshal([]byte(*overridesRaw), &overrides); err != nil {
					return fmt.Errorf("parse -overrides JSON: %w", err)
				}
			}
			restore, err := client.enableDebugLogging(ctx)
			if err != nil {
				return err
			}
			defer restore()

			afterCursor, err = client.latestLogCursor(ctx)
			if err != nil {
				return fmt.Errorf("read initial log cursor: %w", err)
			}
			outcome, err := client.submitAndWait(ctx, submitURLs, overrides, 250*time.Millisecond)
			if err != nil {
				return err
			}
			submitFailures = outcome.Failures
			if len(jobFilter) == 0 && len(outcome.JobIDs) > 0 {
				jobFilter = append(jobFilter, outcome.JobIDs...)
			}
		}
		var truncated bool
		parsed, truncated, err = client.fetchLogs(ctx, afterCursor)
		if err != nil {
			return fmt.Errorf("fetch logs from %s: %w", *serverURL, err)
		}
		if truncated {
			fmt.Fprintln(stderr, "perftrace: warning: server log buffer truncated before cursor; increase logging.buffer_size for large runs")
		}
	}

	if *rawOut != "" {
		if err := writeJSONFile(*rawOut, parsed); err != nil {
			return fmt.Errorf("write -raw-out: %w", err)
		}
	}

	report := analyze(parsed, sourceDesc, FilterOptions{
		JobIDs: jobFilter,
		Last:   *lastN,
		Since:  since,
	})

	if *comparePath != "" {
		base, err := loadBaselineReport(*comparePath)
		if err != nil {
			return fmt.Errorf("load -compare baseline: %w", err)
		}
		report.Comparison = compareReports(base, report)
	}

	if *jsonOut != "" {
		if err := writeWithFile(*jsonOut, func(w io.Writer) error { return renderJSON(w, report) }); err != nil {
			return fmt.Errorf("write -json: %w", err)
		}
	}
	if *htmlOut != "" {
		if err := writeWithFile(*htmlOut, func(w io.Writer) error { return renderHTML(w, report) }); err != nil {
			return fmt.Errorf("write -html: %w", err)
		}
	}
	if *chromeOut != "" {
		if err := writeWithFile(*chromeOut, func(w io.Writer) error { return renderChromeTrace(w, report) }); err != nil {
			return fmt.Errorf("write -chrome-trace: %w", err)
		}
	}

	switch strings.ToLower(strings.TrimSpace(*format)) {
	case "text":
		err = renderText(stdout, report)
	case "md", "markdown":
		err = renderMarkdown(stdout, report)
	case "json":
		err = renderJSON(stdout, report)
	case "none":
		err = nil
	default:
		return fmt.Errorf("unsupported -format %q (use text, md, json, or none)", *format)
	}
	if err != nil {
		return err
	}
	if len(submitFailures) > 0 {
		return fmt.Errorf("submitted download(s) did not complete cleanly: %s", strings.Join(submitFailures, "; "))
	}
	return nil
}

func loadFromPath(path string, stdin io.Reader) (*ParsedLog, string, error) {
	if path == "-" {
		parsed, err := parseInput(stdin)
		return parsed, "stdin", err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	parsed, err := parseInput(f)
	return parsed, path, err
}

func loadBaselineReport(path string) (*Report, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var report Report
	if err := json.Unmarshal(raw, &report); err == nil && len(report.Jobs) > 0 {
		if report.Source == "" {
			report.Source = path
		}
		return &report, nil
	}
	parsed, err := parseInput(strings.NewReader(string(raw)))
	if err != nil {
		return nil, err
	}
	return analyze(parsed, path, FilterOptions{}), nil
}

func writeJSONFile(path string, v any) error {
	return writeWithFile(path, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	})
}

func writeWithFile(path string, fn func(io.Writer) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	err = fn(f)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
