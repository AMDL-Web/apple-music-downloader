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
	"sort"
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
		var probe logsAPIResponse
		if err := c.getJSON(ctx, "/api/v1/logs?limit=1", &probe); err != nil {
			return nil, false, err
		}
		if probe.NextCursor == 0 {
			return out, false, nil
		}
		// Store.List without "after" returns only the newest Limit entries
		// (tailing). When the ring has <= 1000 total sequences, a single tail
		// request returns every retained debug record including sequence 1.
		// When sequence 1 is still retained and > 1000 records exist, page
		// forward from after=1 (after checking sequence 1's own tail when
		// needed) so entries 2..NextCursor are never silently dropped.
		if probe.OldestSequence > 1 {
			cursor = probe.OldestSequence - 1
		} else if probe.NextCursor > 1000 {
			cursor = 1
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
		URL      string `json:"url"`
		Status   string `json:"status"`
		Resource *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"resource"`
		Job *struct {
			ID string `json:"id"`
		} `json:"job"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"results"`
}

type downloadJobSummary struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	ResourceKind string `json:"resource_kind"`
	ResourceID   string `json:"resource_id"`
	Error        string `json:"error"`
}

type downloadsListResponse struct {
	Downloads []downloadJobSummary `json:"downloads"`
}

type pendingListResponse struct {
	Items []struct {
		ID        int64  `json:"id"`
		Kind      string `json:"kind"`
		CatalogID string `json:"catalog_id"`
		Error     string `json:"error"`
	} `json:"items"`
}

type submitOutcome struct {
	JobIDs   []string
	Failures []string
}

func resourceKey(kind, id string) string {
	if kind == "" || id == "" {
		return ""
	}
	return kind + ":" + id
}

// submitAndWait submits urls via POST /api/v1/downloads and waits until all
// submitted jobs, deferred accepted resources, and newly created pending adds
// reach terminal states. It avoids waiting on or adopting unrelated background
// jobs when explicit job IDs or resource references are returned, and reports
// any failed/cancelled jobs or failed pending adds in submitOutcome.Failures.
func (c *apiClient) submitAndWait(ctx context.Context, urls []string, overrides map[string]any, pollInterval time.Duration) (submitOutcome, error) {
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}

	preJobs := map[string]bool{}
	var preList downloadsListResponse
	if err := c.getJSON(ctx, "/api/v1/downloads?limit=200", &preList); err == nil {
		for _, j := range preList.Downloads {
			preJobs[j.ID] = true
		}
	}
	prePending := map[int64]bool{}
	preFailedPending := map[int64]bool{}
	var prePendList pendingListResponse
	if err := c.getJSON(ctx, "/api/v1/library/pending?state=pending", &prePendList); err == nil {
		for _, it := range prePendList.Items {
			prePending[it.ID] = true
		}
	}
	var preFailList pendingListResponse
	if err := c.getJSON(ctx, "/api/v1/library/pending?state=failed", &preFailList); err == nil {
		for _, it := range preFailList.Items {
			preFailedPending[it.ID] = true
		}
	}

	payload := map[string]any{"urls": urls}
	if len(overrides) > 0 {
		payload["overrides"] = overrides
	}
	var submitResp submitAPIResponse
	if err := c.sendJSON(ctx, http.MethodPost, "/api/v1/downloads", payload, &submitResp); err != nil {
		return submitOutcome{}, fmt.Errorf("submit downloads: %w", err)
	}
	if submitResp.Accepted == 0 {
		return submitOutcome{}, errors.New("server accepted 0 URLs (already downloaded or invalid)")
	}

	tracked := map[string]string{}   // job_id -> last observed status
	deferredRes := map[string]bool{} // "album:<id>" for accepted-without-job deferred runs
	hasAsyncPending := false
	for _, r := range submitResp.Results {
		switch {
		case r.Job != nil && r.Job.ID != "":
			tracked[r.Job.ID] = "queued"
		case r.Status == "accepted" && r.Resource != nil:
			if rk := resourceKey(r.Resource.Kind, r.Resource.ID); rk != "" {
				deferredRes[rk] = true
			}
		case r.Status == "pending":
			hasAsyncPending = true
		}
	}

	var failures []string
	recordedFail := map[string]bool{}
	addFailure := func(key, msg string) {
		if !recordedFail[key] {
			recordedFail[key] = true
			failures = append(failures, msg)
		}
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		newPendingActive := 0
		if hasAsyncPending {
			var pendingResp pendingListResponse
			if err := c.getJSON(ctx, "/api/v1/library/pending?state=pending", &pendingResp); err == nil {
				for _, it := range pendingResp.Items {
					if !prePending[it.ID] {
						newPendingActive++
					}
				}
			}
			var failedPend pendingListResponse
			if err := c.getJSON(ctx, "/api/v1/library/pending?state=failed", &failedPend); err == nil {
				for _, it := range failedPend.Items {
					if !preFailedPending[it.ID] {
						addFailure(fmt.Sprintf("pending:%d", it.ID),
							fmt.Sprintf("pending %s %s failed: %s", it.Kind, it.CatalogID, it.Error))
					}
				}
			}
		}

		// When we only have explicit job IDs (no deferred resources or async
		// pending adds), poll each tracked job directly via GET /downloads/{id}
		// so unrelated jobs cannot interfere or exceed the list limit.
		activeTracked := 0
		if len(deferredRes) == 0 && !hasAsyncPending {
			for id, st := range tracked {
				if isTerminalJobStatus(st) {
					continue
				}
				var detail struct {
					Job downloadJobSummary `json:"job"`
				}
				if err := c.getJSON(ctx, "/api/v1/downloads/"+url.PathEscape(id), &detail); err != nil {
					return submitOutcome{}, fmt.Errorf("poll job %s: %w", id, err)
				}
				job := detail.Job
				tracked[id] = job.Status
				if !isTerminalJobStatus(job.Status) {
					activeTracked++
				} else if job.Status != "completed" {
					addFailure("job:"+id, fmt.Sprintf("job %s ended with status %s (%s)", id, job.Status, job.Error))
				}
			}
		} else {
			var list downloadsListResponse
			if err := c.getJSON(ctx, "/api/v1/downloads?limit=200", &list); err != nil {
				return submitOutcome{}, fmt.Errorf("poll downloads: %w", err)
			}
			for _, j := range list.Downloads {
				rk := resourceKey(j.ResourceKind, j.ResourceID)
				if !preJobs[j.ID] {
					if deferredRes[rk] {
						tracked[j.ID] = j.Status
						delete(deferredRes, rk)
					} else if hasAsyncPending {
						tracked[j.ID] = j.Status
					}
				}
				if _, ok := tracked[j.ID]; ok {
					tracked[j.ID] = j.Status
					if !isTerminalJobStatus(j.Status) {
						activeTracked++
					} else if j.Status != "completed" {
						addFailure("job:"+j.ID, fmt.Sprintf("job %s ended with status %s (%s)", j.ID, j.Status, j.Error))
					}
				}
			}
		}

		if newPendingActive == 0 && len(deferredRes) == 0 && activeTracked == 0 {
			break
		}

		select {
		case <-ctx.Done():
			return submitOutcome{}, fmt.Errorf("wait for downloads: %w", ctx.Err())
		case <-ticker.C:
		}
	}

	ids := make([]string, 0, len(tracked))
	for id := range tracked {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return submitOutcome{JobIDs: ids, Failures: failures}, nil
}

func isTerminalJobStatus(status string) bool {
	return status == "completed" || status == "failed" || status == "cancelled"
}
