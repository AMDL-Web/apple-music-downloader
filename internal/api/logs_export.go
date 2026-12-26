package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/hooks"
	"amdl/internal/logging"
	"amdl/internal/media"
)

const (
	exportMaxFailedJobs        = 20
	exportMaxRouteJobs         = 20
	exportRoutePageSize        = 128
	exportMaxEventsPerJob      = 30
	exportSummaryRecentErrsMax = 10
)

// RuntimePressure is a point-in-time sample, not a history of the exported runs.
type RuntimePressure struct {
	media.Pressure
	Catalog applemusic.CatalogPressure `json:"catalog"`
}

type exportedRouteEvent struct {
	ID        int64            `json:"id"`
	JobID     string           `json:"job_id"`
	Type      domain.EventType `json:"type"`
	Phase     string           `json:"phase"`
	CreatedAt time.Time        `json:"created_at"`
	Payload   routePayload     `json:"payload"`
}

// Never forward raw run_events messages, arbitrary map keys or new upstream
// attributes. Only region codes and explicitly recognized counters are useful.
type routePayload struct {
	TargetRegion        string                   `json:"target_region,omitempty"`
	PeerRegion          string                   `json:"peer_region,omitempty"`
	SameRegionAccounts  *int                     `json:"same_region_accounts,omitempty"`
	PrimaryRequests     *int                     `json:"primary_requests,omitempty"`
	CrossRegionRequests *int                     `json:"cross_region_requests,omitempty"`
	CrossRegionRefusals *int                     `json:"cross_region_refusals,omitempty"`
	PeerCounts          map[string]int           `json:"peer_counts,omitempty"`
	CacheHits           *media.PlaybackCacheHits `json:"cache_hits,omitempty"`
}

type exportedFailureJob struct {
	ID           string                 `json:"id"`
	Input        string                 `json:"input"`
	Title        string                 `json:"title,omitempty"`
	Artist       string                 `json:"artist,omitempty"`
	ResourceKind string                 `json:"resource_kind,omitempty"`
	ResourceID   string                 `json:"resource_id,omitempty"`
	Status       domain.JobStatus       `json:"status"`
	Error        string                 `json:"error,omitempty"`
	CreatedAt    time.Time              `json:"created_at"`
	UpdatedAt    time.Time              `json:"updated_at"`
	FailedItems  []exportedFailureItem  `json:"failed_items,omitempty"`
	RecentEvents []exportedFailureEvent `json:"recent_events,omitempty"`
}

type exportedFailureItem struct {
	ID            string            `json:"id"`
	AdamID        string            `json:"adam_id"`
	Title         string            `json:"title,omitempty"`
	Codec         string            `json:"codec,omitempty"`
	Status        domain.ItemStatus `json:"status"`
	Attempt       int               `json:"attempt,omitempty"`
	MaxAttempts   int               `json:"max_attempts,omitempty"`
	StatusMessage string            `json:"status_message,omitempty"`
	Error         string            `json:"error,omitempty"`
	OutputPath    string            `json:"output_path,omitempty"`
}

type exportedFailureEvent struct {
	ID        int64            `json:"id"`
	ItemID    string           `json:"item_id,omitempty"`
	Type      domain.EventType `json:"type"`
	Phase     string           `json:"phase,omitempty"`
	Message   string           `json:"message,omitempty"`
	CreatedAt time.Time        `json:"created_at"`
}

// exportLogs serves GET /api/v1/logs/export. It returns either a sanitized
// full diagnostic bundle (.zip, default) or raw filtered logs (.jsonl / .log)
// backed by the always-on flight recorder (memory + rolling disk log).
func (s *Server) exportLogs(w http.ResponseWriter, r *http.Request) {
	filter, format, err := parseExportLogFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	if s.logSystem == nil && s.logStore == nil {
		s.writeLogsUnavailable(w)
		return
	}

	var entries []logging.Entry
	if s.logSystem != nil && s.logSystem.Flight != nil {
		entries = s.logSystem.Flight.Snapshot(filter)
	} else if s.logStore != nil {
		entries = s.logStore.List(filter).Entries
	}

	homeDir := logging.DefaultHomeDir()
	sanitized := make([]logging.Entry, len(entries))
	for i, e := range entries {
		sanitized[i] = logging.SanitizeEntry(e, homeDir)
	}

	stamp := s.clock().UTC().Format("20060102-150405")
	switch format {
	case "jsonl":
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="amdl-logs-%s.jsonl"`, stamp))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		for _, e := range sanitized {
			if raw, err := json.Marshal(e); err == nil {
				_, _ = w.Write(raw)
				_, _ = w.Write([]byte("\n"))
			}
		}
	case "text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="amdl-logs-%s.log"`, stamp))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		for _, e := range sanitized {
			_, _ = w.Write([]byte(logging.FormatTextLine(e) + "\n"))
		}
	case "zip":
		bundle, err := s.buildDiagnosticZip(r.Context(), sanitized, homeDir)
		if err != nil {
			writeError(w, http.StatusInternalServerError, CodeInternalError, "build diagnostic bundle: "+err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="amdl-diagnostics-%s.zip"`, stamp))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(bundle)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bundle)
	}
}

func parseExportLogFilter(r *http.Request) (logging.Filter, string, error) {
	q := r.URL.Query()
	format := strings.TrimSpace(strings.ToLower(q.Get("format")))
	if format == "" {
		format = "zip"
	}
	switch format {
	case "zip", "jsonl", "text":
	default:
		return logging.Filter{}, "", fmt.Errorf("format %q is not supported (want zip, jsonl, or text)", format)
	}

	filter := logging.Filter{
		Component: strings.TrimSpace(q.Get("component")),
		RequestID: strings.TrimSpace(q.Get("request_id")),
		JobID:     strings.TrimSpace(q.Get("job_id")),
		Query:     strings.TrimSpace(q.Get("q")),
	}
	for _, level := range strings.Split(q.Get("level"), ",") {
		if level = strings.TrimSpace(strings.ToLower(level)); level != "" {
			switch level {
			case "debug", "info", "warn", "error":
				filter.Levels = append(filter.Levels, level)
			default:
				return filter, "", fmt.Errorf("level %q is not supported", level)
			}
		}
	}
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100000 {
			return filter, "", errors.New("limit must be an integer between 1 and 100000")
		}
		filter.Limit = limit
	}
	var err error
	if filter.Since, err = parseLogTime(q.Get("since")); err != nil {
		return filter, "", fmt.Errorf("since: %w", err)
	}
	if filter.Until, err = parseLogTime(q.Get("until")); err != nil {
		return filter, "", fmt.Errorf("until: %w", err)
	}
	if !filter.Since.IsZero() && !filter.Until.IsZero() && filter.Since.After(filter.Until) {
		return filter, "", errors.New("since must be before or equal to until")
	}
	return filter, format, nil
}

func (s *Server) buildDiagnosticZip(ctx context.Context, entries []logging.Entry, homeDir string) ([]byte, error) {
	sysInfo := s.buildSystemInfo()
	sysJSON, err := marshalSanitizedJSON(sysInfo, homeDir)
	if err != nil {
		return nil, err
	}

	cfgView, err := redactedConfigView(s.savedConfig())
	if err != nil {
		return nil, err
	}
	cfgJSON, err := marshalSanitizedJSON(cfgView, homeDir)
	if err != nil {
		return nil, err
	}

	failures := s.collectRecentFailures(ctx, homeDir)
	failJSON, err := json.MarshalIndent(failures, "", "  ")
	if err != nil {
		return nil, err
	}
	failJSON = append(failJSON, '\n')

	routes := s.collectRecentRoutes(ctx, homeDir)
	routeJSON, err := json.MarshalIndent(routes, "", "  ")
	if err != nil {
		return nil, err
	}

	summary := s.buildDiagnosticSummary(ctx, sysInfo, entries, failures, homeDir)

	var logsBuf bytes.Buffer
	for _, e := range entries {
		if raw, err := json.Marshal(e); err == nil {
			logsBuf.Write(raw)
			logsBuf.WriteByte('\n')
		}
	}

	type entry struct {
		name string
		data []byte
	}
	files := []entry{
		{"summary.txt", []byte(summary)},
		{"logs.jsonl", logsBuf.Bytes()},
		{"system.json", sysJSON},
		{"config.json", cfgJSON},
		{"recent_failures.json", failJSON},
		{"recent_routes.json", append(routeJSON, '\n')},
	}
	if s.runtimePressure != nil {
		raw, err := json.MarshalIndent(s.runtimePressure(), "", "  ")
		if err != nil {
			return nil, err
		}
		files = append(files, entry{"runtime_pressure.json", append(raw, '\n')})
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	now := s.clock().UTC()
	for _, f := range files {
		hdr := &zip.FileHeader{
			Name:     f.name,
			Method:   zip.Deflate,
			Modified: now,
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := w.Write(f.data); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func routeRegion(raw string) string {
	if len(raw) != 2 || raw[0] < 'A' || raw[0] > 'Z' || raw[1] < 'A' || raw[1] > 'Z' {
		return ""
	}
	return raw
}

// ListEventsAfterLimit is oldest-first. Page to a fixed watermark so a
// long album's closing summary isn't lost behind progress events, and
// ongoing downloads cannot prolong export. Bound both pages and output.
func (s *Server) collectRecentRoutes(ctx context.Context, homeDir string) []exportedRouteEvent {
	out := []exportedRouteEvent{}
	if s.store == nil {
		return out
	}
	jobs, _, err := s.store.ListJobs(ctx, db.JobListFilter{Limit: exportMaxRouteJobs, Sort: "updated_at"})
	if err != nil {
		return out
	}
	until, err := s.store.LatestGlobalEventID(ctx)
	if err != nil {
		return out
	}
	for _, job := range jobs {
		start := len(out)
		for after := int64(0); after < until; {
			page, err := s.store.ListEventsAfterLimit(ctx, job.ID, after, exportRoutePageSize)
			if err != nil {
				return out
			}
			for _, ev := range page {
				if ev.ID > until || ev.Type != domain.EventLoadBalanced {
					continue
				}
				switch ev.Phase {
				case "same_region", "cross_region", "summary":
				default:
					continue
				}
				var payload routePayload
				if err := json.Unmarshal(ev.Payload, &payload); err != nil {
					continue
				}
				payload.TargetRegion = routeRegion(payload.TargetRegion)
				payload.PeerRegion = routeRegion(payload.PeerRegion)
				for region := range payload.PeerCounts {
					if routeRegion(region) == "" {
						delete(payload.PeerCounts, region)
					}
				}
				if len(out)-start == exportMaxEventsPerJob {
					out = append(out[:start], out[start+1:]...)
				}
				out = append(out, exportedRouteEvent{
					ID: ev.ID, JobID: logging.SanitizeExportText(job.ID, homeDir),
					Type: ev.Type, Phase: ev.Phase, CreatedAt: ev.CreatedAt, Payload: payload,
				})
			}
			if len(page) < exportRoutePageSize {
				break
			}
			after = page[len(page)-1].ID
		}
	}
	return out
}

func (s *Server) collectRecentFailures(ctx context.Context, homeDir string) []exportedFailureJob {
	if s.store == nil {
		return []exportedFailureJob{}
	}
	jobs, _, err := s.store.ListJobs(ctx, db.JobListFilter{
		Statuses: []domain.JobStatus{domain.JobFailed},
		Limit:    exportMaxFailedJobs,
	})
	if err != nil || len(jobs) == 0 {
		return []exportedFailureJob{}
	}
	out := make([]exportedFailureJob, 0, len(jobs))
	for _, j := range jobs {
		fj := exportedFailureJob{
			ID:           j.ID,
			Input:        logging.SanitizeExportText(j.Input, homeDir),
			Title:        j.Title,
			Artist:       j.ArtistName,
			ResourceKind: string(j.ResourceKind),
			ResourceID:   j.ResourceID,
			Status:       j.Status,
			Error:        logging.SanitizeExportText(j.Error, homeDir),
			CreatedAt:    j.CreatedAt,
			UpdatedAt:    j.UpdatedAt,
		}
		if items, err := s.store.ListItems(ctx, j.ID); err == nil {
			for _, it := range items {
				if it.Status != domain.ItemFailed && it.Error == "" {
					continue
				}
				fj.FailedItems = append(fj.FailedItems, exportedFailureItem{
					ID:            it.ID,
					AdamID:        it.AdamID,
					Title:         it.Title,
					Codec:         it.Codec,
					Status:        it.Status,
					Attempt:       it.Attempt,
					MaxAttempts:   it.MaxAttempts,
					StatusMessage: logging.SanitizeExportText(it.StatusMessage, homeDir),
					Error:         logging.SanitizeExportText(it.Error, homeDir),
					OutputPath:    logging.SanitizeExportText(it.OutputPath, homeDir),
				})
			}
		}
		if evs, err := s.store.ListEventsAfterLimit(ctx, j.ID, 0, exportMaxEventsPerJob); err == nil {
			for _, ev := range evs {
				phase := logging.SanitizeExportText(ev.Phase, homeDir)
				msg := logging.SanitizeExportText(ev.Message, homeDir)
				if ev.Type == domain.EventHookStarted ||
					ev.Type == domain.EventHookSucceeded ||
					ev.Type == domain.EventHookFailed ||
					ev.Type == domain.EventHookNotice ||
					ev.Type == domain.EventHookFileUpdated ||
					strings.HasPrefix(string(ev.Type), "hook_") {
					// Never export raw hook names containing filesystem paths,
					// command flags, or embedded credentials.
					phase = hooks.SanitizeHookName(ev.Phase)
				}
				if ev.Type == domain.EventHookFailed {
					// Never export raw exec stderr or arbitrary webhook error text.
					msg = hooks.ClassifyFailure(ev.Message).FormatDiagnostic()
				}
				fj.RecentEvents = append(fj.RecentEvents, exportedFailureEvent{
					ID:        ev.ID,
					ItemID:    ev.ItemID,
					Type:      ev.Type,
					Phase:     phase,
					Message:   msg,
					CreatedAt: ev.CreatedAt,
				})
			}
		}
		out = append(out, fj)
	}
	return out
}

func (s *Server) buildDiagnosticSummary(ctx context.Context, sys systemInfo, entries []logging.Entry, failures []exportedFailureJob, homeDir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "AMDL Diagnostic Bundle\n")
	fmt.Fprintf(&b, "Generated: %s\n", s.clock().UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "Version:   %s (commit %s, built %s)\n", sys.Version, sys.Commit, sys.BuildDate)
	fmt.Fprintf(&b, "Runtime:   %s %s/%s | Uptime: %ds | Simulate: %v\n", sys.GoVersion, sys.OS, sys.Arch, sys.UptimeSeconds, sys.Simulate)
	level := "unknown"
	diskStatus := "in-memory only"
	if s.logSystem != nil {
		level = s.logSystem.Level()
		if s.logSystem.Flight != nil && s.logSystem.Flight.DiskPath() != "" {
			if derr := s.logSystem.Flight.DiskError(); derr != nil {
				diskStatus = fmt.Sprintf("degraded (%s)", logging.SanitizeExportText(derr.Error(), homeDir))
			} else {
				diskStatus = logging.AnonymizePath(s.logSystem.Flight.DiskPath(), homeDir)
			}
		}
	}
	fmt.Fprintf(&b, "Logging:   level=%s | exported_entries=%d | flight_disk=%s\n", level, len(entries), diskStatus)
	fmt.Fprintf(&b, "Pools:     workers=%d active=%d queued=%d | downloads=%d decrypts=%d wrapper=%d\n",
		sys.Jobs.Workers, sys.Jobs.Active, sys.Jobs.QueueDepth,
		sys.Pools.Downloads, sys.Pools.Decrypts, sys.Pools.WrapperRequests)
	fmt.Fprintf(&b, "Storage:   relation=%s\n", sys.StorageRelation.Recommendation)
	for _, st := range sys.Storage {
		if st.Error != "" {
			fmt.Fprintf(&b, "  - %s: %s (ERROR: %s)\n", st.Name, logging.AnonymizePath(st.Path, homeDir), logging.SanitizeExportText(st.Error, homeDir))
		} else {
			fmt.Fprintf(&b, "  - %s: %s (free=%s total=%s)\n", st.Name, logging.AnonymizePath(st.Path, homeDir), formatOptionalUint64(st.FreeBytes), formatOptionalUint64(st.TotalBytes))
		}
	}
	if s.accounts != nil {
		if accs, err := s.accounts.List(ctx); err == nil {
			fmt.Fprintf(&b, "Accounts:  %d configured\n", len(accs))
			for _, a := range accs {
				fmt.Fprintf(&b, "  - region=%s state=%s needs_login=%v device_limit=%v\n", a.Region, a.State, a.NeedsLogin, a.DeviceLimitReached)
			}
		}
	}
	if len(sys.PendingRestart) > 0 {
		fmt.Fprintf(&b, "Pending restart keys: %s\n", strings.Join(sys.PendingRestart, ", "))
	}

	var recentErrs []logging.Entry
	for i := len(entries) - 1; i >= 0 && len(recentErrs) < exportSummaryRecentErrsMax; i-- {
		if entries[i].Level == "error" || entries[i].Level == "warn" {
			recentErrs = append(recentErrs, entries[i])
		}
	}
	fmt.Fprintf(&b, "\nRecent Failures in DB: %d\n", len(failures))
	for i, f := range failures {
		if i >= 5 {
			break
		}
		fmt.Fprintf(&b, "  - [%s] %s (%s): %s\n", f.UpdatedAt.UTC().Format("2006-01-02 15:04:05Z"), f.Title, f.ID, f.Error)
	}
	if s.store != nil {
		if st, err := s.store.Stats(ctx, s.clock(), 7); err == nil {
			var failedHooks []db.HookStats
			for _, h := range st.Hooks {
				if h.Failed > 0 {
					failedHooks = append(failedHooks, h)
				}
			}
			if len(failedHooks) > 0 {
				fmt.Fprintf(&b, "\nRecent Hook Failures (7d): %d\n", len(failedHooks))
				for _, h := range failedHooks {
					at := "unknown"
					if h.LastFailedAt != nil {
						at = h.LastFailedAt.UTC().Format("2006-01-02 15:04:05Z")
					}
					safeName := hooks.SanitizeHookName(h.Name)
					if safeName == "" {
						safeName = "hook"
					}
					summary := hooks.ClassifyFailure(h.LastError).FormatDiagnostic()
					fmt.Fprintf(&b, "  - [%s] %s (failed=%d succeeded=%d): %s\n", at, safeName, h.Failed, h.Succeeded, summary)
				}
			}
		}
	}

	fmt.Fprintf(&b, "\nLatest Warnings/Errors (%d):\n", len(recentErrs))
	for i := len(recentErrs) - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "  %s\n", logging.FormatTextLine(recentErrs[i]))
	}
	return b.String()
}

func formatOptionalUint64(v *uint64) string {
	if v == nil {
		return "unknown"
	}
	return strconv.FormatUint(*v, 10)
}

// marshalSanitizedJSON marshals v to indented JSON and applies home-directory
// anonymization + credential redaction across all string values.
func marshalSanitizedJSON(v any, homeDir string) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return nil, err
	}
	sanitized := sanitizeJSONValue(normalized, homeDir)
	out, err := json.MarshalIndent(sanitized, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func sanitizeJSONValue(v any, homeDir string) any {
	switch typed := v.(type) {
	case string:
		return logging.SanitizeExportText(typed, homeDir)
	case map[string]any:
		for k, child := range typed {
			typed[k] = sanitizeJSONValue(child, homeDir)
		}
		return typed
	case []any:
		for i := range typed {
			typed[i] = sanitizeJSONValue(typed[i], homeDir)
		}
		return typed
	default:
		return v
	}
}
