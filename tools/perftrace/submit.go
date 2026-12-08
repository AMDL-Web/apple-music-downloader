package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type apiClient struct {
	baseURL string
	http    *http.Client
}

func newAPIClient(baseURL string) *apiClient {
	return &apiClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

type logsAPIResponse struct {
	Logs           []apiLogEntry `json:"logs"`
	NextCursor     uint64        `json:"next_cursor"`
	OldestSequence uint64        `json:"oldest_sequence"`
	Truncated      bool          `json:"truncated"`
}

func (c *apiClient) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GET %s: status %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, out)
}

func (c *apiClient) sendJSON(ctx context.Context, method, path string, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out != nil && len(bytes.TrimSpace(body)) > 0 {
		return json.Unmarshal(body, out)
	}
	return nil
}

// latestLogCursor returns the current newest log sequence number.
func (c *apiClient) latestLogCursor(ctx context.Context) (uint64, error) {
	var resp logsAPIResponse
	if err := c.getJSON(ctx, "/api/v1/logs?limit=1", &resp); err != nil {
		return 0, err
	}
	return resp.NextCursor, nil
}

// fetchLogs fetches all debug log records after afterCursor (or all retained
// debug records when afterCursor == 0) using forward cursor pagination.
func (c *apiClient) fetchLogs(ctx context.Context, afterCursor uint64) (*ParsedLog, bool, error) {
	out := &ParsedLog{}
	cursor := afterCursor
	truncated := false

	if cursor == 0 {
		// Probe the oldest retained sequence so we page chronologically from
		// the start of the ring rather than tailing only the last 1000 entries.
		var probe logsAPIResponse
		if err := c.getJSON(ctx, "/api/v1/logs?limit=1", &probe); err != nil {
			return nil, false, err
		}
		if probe.OldestSequence > 1 {
			cursor = probe.OldestSequence - 1
		}
	}

	firstPage := true
	for {
		q := url.Values{}
		q.Set("level", "debug")
		q.Set("limit", "1000")
		if cursor > 0 {
			q.Set("after", strconv.FormatUint(cursor, 10))
		}
		var page logsAPIResponse
		if err := c.getJSON(ctx, "/api/v1/logs?"+q.Encode(), &page); err != nil {
			return nil, truncated, err
		}
		if page.Truncated {
			truncated = true
		}
		for _, entry := range page.Logs {
			out.ingestAPIEntry(entry)
		}
		if page.NextCursor == 0 || page.NextCursor == cursor {
			break
		}
		// When cursor started at 0 and the first page returned fewer than 1000
		// entries, all retained debug records were already returned.
		if firstPage && cursor == 0 && len(page.Logs) < 1000 {
			break
		}
		firstPage = false
		cursor = page.NextCursor
	}
	return out, truncated, nil
}

// enableDebugLogging switches the server's runtime logging.level to "debug"
// when it is not already debug, returning a cleanup function that restores the
// previous level.
func (c *apiClient) enableDebugLogging(ctx context.Context) (restore func(), err error) {
	var cfgResp struct {
		Config struct {
			Logging struct {
				Level string `json:"level"`
			} `json:"logging"`
		} `json:"config"`
	}
	if err := c.getJSON(ctx, "/api/v1/config", &cfgResp); err != nil {
		return nil, fmt.Errorf("read server config: %w", err)
	}
	prev := strings.TrimSpace(cfgResp.Config.Logging.Level)
	if strings.EqualFold(prev, "debug") {
		return func() {}, nil
	}
	if err := c.sendJSON(ctx, http.MethodPut, "/api/v1/config", map[string]any{
		"logging": map[string]any{"level": "debug"},
	}, nil); err != nil {
		return nil, fmt.Errorf("enable debug logging: %w", err)
	}
	return func() {
		if prev == "" {
			return
		}
		restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.sendJSON(restoreCtx, http.MethodPut, "/api/v1/config", map[string]any{
			"logging": map[string]any{"level": prev},
		}, nil)
	}, nil
}

type submitAPIResponse struct {
	Accepted int `json:"accepted"`
	Rejected int `json:"rejected"`
	Results  []struct {
		URL    string `json:"url"`
		Status string `json:"status"`
		Job    *struct {
			ID string `json:"id"`
		} `json:"job"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"results"`
}

type downloadsListResponse struct {
	Downloads []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"downloads"`
	StatusCounts struct {
		Queued  int `json:"queued"`
		Running int `json:"running"`
	} `json:"status_counts"`
}

type pendingListResponse struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
}

// submitAndWait submits urls via POST /api/v1/downloads and waits until all
// resulting pending adds and download jobs finish. It returns the job IDs
// observed during the run so callers can scope the report cleanly.
func (c *apiClient) submitAndWait(ctx context.Context, urls []string, overrides map[string]any, pollInterval time.Duration) ([]string, error) {
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}

	// Snapshot existing jobs before submit so we can recognize newly created
	// jobs spawned asynchronously by pending song/artist resolution.
	preJobs := map[string]bool{}
	var preList downloadsListResponse
	if err := c.getJSON(ctx, "/api/v1/downloads?limit=200", &preList); err == nil {
		for _, j := range preList.Downloads {
			preJobs[j.ID] = true
		}
	}

	payload := map[string]any{"urls": urls}
	if len(overrides) > 0 {
		payload["overrides"] = overrides
	}
	var submitResp submitAPIResponse
	if err := c.sendJSON(ctx, http.MethodPost, "/api/v1/downloads", payload, &submitResp); err != nil {
		return nil, fmt.Errorf("submit downloads: %w", err)
	}
	if submitResp.Accepted == 0 {
		return nil, errors.New("server accepted 0 URLs (already downloaded or invalid)")
	}

	tracked := map[string]bool{}
	hadPending := false
	for _, r := range submitResp.Results {
		if r.Job != nil && r.Job.ID != "" {
			tracked[r.Job.ID] = true
		}
		if r.Status == "pending" {
			hadPending = true
		}
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		var pendingResp pendingListResponse
		pendingCount := 0
		if err := c.getJSON(ctx, "/api/v1/library/pending?state=pending", &pendingResp); err == nil {
			pendingCount = len(pendingResp.Items)
		}

		var list downloadsListResponse
		if err := c.getJSON(ctx, "/api/v1/downloads?limit=200", &list); err != nil {
			return nil, fmt.Errorf("poll downloads: %w", err)
		}
		activeTracked := 0
		for _, j := range list.Downloads {
			if !preJobs[j.ID] {
				tracked[j.ID] = true
			}
			if tracked[j.ID] && (j.Status == "queued" || j.Status == "running") {
				activeTracked++
			}
		}

		// Wait until all pending adds resolved and all tracked jobs reached a
		// terminal status (and if only pending adds were submitted, wait until
		// at least one job appeared or pending drained).
		if pendingCount == 0 && activeTracked == 0 && (!hadPending || len(tracked) > 0 || list.StatusCounts.Queued+list.StatusCounts.Running == 0) {
			break
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for downloads: %w", ctx.Err())
		case <-ticker.C:
		}
	}

	ids := make([]string, 0, len(tracked))
	for id := range tracked {
		ids = append(ids, id)
	}
	return ids, nil
}
