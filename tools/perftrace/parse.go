package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

// AlbumPrefetchProgress is present only for background album batches.
// FirstReadyMS is zero for an immediate hit and negative if none arrived.
type AlbumPrefetchProgress struct {
	Albums       int     `json:"albums"`
	FirstReadyMS float64 `json:"first_ready_ms"`
	Missing      int     `json:"missing"`
	Failed       bool    `json:"failed"`
}

// ResolveTimings describes work within a resolution span. These values
// overlap the enclosing span and must not be added to job wall time.
type ResolveTimings struct {
	*AlbumPrefetchProgress
	StorefrontMS  float64 `json:"storefront_ms,omitempty"`
	CatalogReadMS float64 `json:"catalog_read_ms,omitempty"`
	RecordWriteMS float64 `json:"record_write_ms,omitempty"`
	AMPReadyMS    float64 `json:"amp_ready_ms,omitempty"`
	AMPGateMS     float64 `json:"amp_gate_ms,omitempty"`
	AMPHeadersMS  float64 `json:"amp_headers_ms,omitempty"`
	AMPAttempts   int64   `json:"amp_attempts,omitempty"`
	AMP429        int64   `json:"amp_429,omitempty"`
}

// RawSpan is one "perf span" debug log record parsed from slog text output,
// GET /api/v1/logs JSON, or NDJSON.
type RawSpan struct {
	ResolveTimings
	Time    time.Time `json:"time,omitempty"`
	Stage   string    `json:"stage"`
	StartNS int64     `json:"start_ns"`
	EndNS   int64     `json:"end_ns"`
	DurMS   float64   `json:"dur_ms"`
	JobID   string    `json:"job_id,omitempty"`
	ItemID  string    `json:"item_id,omitempty"`
	AdamID  string    `json:"adam_id,omitempty"`
	Codec   string    `json:"codec,omitempty"`
	Bytes   int64     `json:"bytes,omitempty"`
	WorkMS  float64   `json:"work_ms,omitempty"`
	WaitMS  float64   `json:"wait_ms,omitempty"`
	Tracks  int       `json:"tracks,omitempty"`
	AddedNS int64     `json:"added_ns,omitempty"`
	Detail  string    `json:"detail,omitempty"`
	Err     string    `json:"err,omitempty"`
}

// TrackTiming is one "track timings" debug log record emitted when a track
// finishes, carrying track metadata and coarse per-stage totals.
type TrackTiming struct {
	Time          time.Time `json:"time,omitempty"`
	JobID         string    `json:"job_id,omitempty"`
	ItemID        string    `json:"item_id,omitempty"`
	AdamID        string    `json:"adam_id,omitempty"`
	Title         string    `json:"title,omitempty"`
	Artist        string    `json:"artist,omitempty"`
	Album         string    `json:"album,omitempty"`
	Codec         string    `json:"codec,omitempty"`
	BitDepth      int       `json:"bit_depth,omitempty"`
	SampleRate    int       `json:"sample_rate,omitempty"`
	Bitrate       int       `json:"bitrate,omitempty"`
	Bytes         int64     `json:"bytes,omitempty"`
	StartNS       int64     `json:"start_ns,omitempty"`
	EndNS         int64     `json:"end_ns,omitempty"`
	TotalMS       int64     `json:"total_ms"`
	ResolveMS     int64     `json:"resolve_ms"`
	SelectMS      int64     `json:"select_ms"`
	EnrichMS      int64     `json:"enrich_ms"`
	EnrichWaitMS  int64     `json:"enrich_wait_ms"`
	CoverMS       int64     `json:"cover_ms,omitempty"`
	LyricsMS      int64     `json:"lyrics_ms,omitempty"`
	CoverBytes    int64     `json:"cover_bytes,omitempty"`
	CoverCacheHit bool      `json:"cover_cache_hit,omitempty"`
	KeyWaitMS     int64     `json:"key_wait_ms"`
	DownloadMS    int64     `json:"download_ms"`
	DecryptMS     int64     `json:"decrypt_ms"`
	DecryptWorkMS int64     `json:"decrypt_work_ms"`
	VerifyMS      int64     `json:"verify_ms"`
	TagMS         int64     `json:"tag_ms"`
	CommitMS      int64     `json:"commit_ms"`

	CatalogMasterMS   int64  `json:"catalog_master_ms,omitempty"`
	CatalogMasterHits int64  `json:"catalog_master_hits,omitempty"`
	DeviceManifestMS  int64  `json:"device_manifest_ms,omitempty"`
	StoreGateMS       int64  `json:"store_gate_ms,omitempty"`
	StoreRequestMS    int64  `json:"store_request_ms,omitempty"`
	StoreAttempts     int64  `json:"store_attempts,omitempty"`
	Store429          int64  `json:"store_429,omitempty"`
	DeviceMasterMS    int64  `json:"device_master_ms,omitempty"`
	MediaPlaylistMS   int64  `json:"media_playlist_ms,omitempty"`
	WaitInFlightMS    int64  `json:"wait_inflight_ms,omitempty"`
	WaitDownloadMS    int64  `json:"wait_download_ms,omitempty"`
	CDNDownloadMS     *int64 `json:"cdn_download_ms,omitempty"`
}

// ParsedLog holds all perf spans and track timing summaries extracted from an
// input stream.
type ParsedLog struct {
	Spans   []RawSpan     `json:"spans"`
	Timings []TrackTiming `json:"timings"`
}

// apiLogEntry matches internal/logging.Entry serialized by GET /api/v1/logs.
type apiLogEntry struct {
	Sequence   uint64         `json:"sequence"`
	Time       time.Time      `json:"time"`
	Level      string         `json:"level"`
	Message    string         `json:"message"`
	Attributes map[string]any `json:"attributes"`
}

// parseInput reads r and extracts perf spans and track timings from any
// supported format: GET /api/v1/logs JSON, JSON array of log entries,
// previously exported ParsedLog JSON, NDJSON, or slog text logs.
func parseInput(r io.Reader) (*ParsedLog, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read input: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return &ParsedLog{}, nil
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		if parsed, ok := tryParseJSONDocument(trimmed); ok {
			return parsed, nil
		}
	}

	out := &ParsedLog{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if line[0] == '{' {
			var entry apiLogEntry
			if err := json.Unmarshal([]byte(line), &entry); err == nil && entry.Message != "" {
				out.ingestAPIEntry(entry)
				continue
			}
		}
		out.ingestTextLine(line)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan input: %w", err)
	}
	return out, nil
}

func tryParseJSONDocument(data []byte) (*ParsedLog, bool) {
	if data[0] == '[' {
		var entries []apiLogEntry
		if err := json.Unmarshal(data, &entries); err == nil {
			out := &ParsedLog{}
			for _, e := range entries {
				out.ingestAPIEntry(e)
			}
			return out, true
		}
		return nil, false
	}

	// Single JSON object: either GET /api/v1/logs wrapper {"logs":[...]} or a
	// saved ParsedLog {"spans":[...],"timings":[...]}.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, false
	}
	if logsRaw, ok := probe["logs"]; ok {
		var entries []apiLogEntry
		if err := json.Unmarshal(logsRaw, &entries); err == nil {
			out := &ParsedLog{}
			for _, e := range entries {
				out.ingestAPIEntry(e)
			}
			return out, true
		}
	}
	if _, hasSpans := probe["spans"]; hasSpans {
		var parsed ParsedLog
		if err := json.Unmarshal(data, &parsed); err == nil {
			return &parsed, true
		}
	}
	return nil, false
}

func (p *ParsedLog) ingestAPIEntry(e apiLogEntry) {
	switch e.Message {
	case "perf span":
		span := RawSpan{
			ResolveTimings: ResolveTimings{
				StorefrontMS:  attrFloat64(e.Attributes, "storefront_ms"),
				CatalogReadMS: attrFloat64(e.Attributes, "catalog_read_ms"),
				RecordWriteMS: attrFloat64(e.Attributes, "record_write_ms"),
				AMPReadyMS:    attrFloat64(e.Attributes, "amp_ready_ms"),
				AMPGateMS:     attrFloat64(e.Attributes, "amp_gate_ms"),
				AMPHeadersMS:  attrFloat64(e.Attributes, "amp_headers_ms"),
				AMPAttempts:   attrInt64(e.Attributes, "amp_attempts"),
				AMP429:        attrInt64(e.Attributes, "amp_429"),
			},
			Time:    e.Time,
			Stage:   attrString(e.Attributes, "stage"),
			StartNS: attrInt64(e.Attributes, "start_ns"),
			EndNS:   attrInt64(e.Attributes, "end_ns"),
			DurMS:   attrFloat64(e.Attributes, "dur_ms"),
			JobID:   attrString(e.Attributes, "job_id"),
			ItemID:  attrString(e.Attributes, "item_id"),
			AdamID:  attrString(e.Attributes, "adam_id"),
			Codec:   attrString(e.Attributes, "codec"),
			Bytes:   attrInt64(e.Attributes, "bytes"),
			WorkMS:  attrFloat64(e.Attributes, "work_ms"),
			WaitMS:  attrFloat64(e.Attributes, "wait_ms"),
			Tracks:  attrInt(e.Attributes, "tracks"),
			AddedNS: attrInt64(e.Attributes, "added_ns"),
			Detail:  attrString(e.Attributes, "detail"),
			Err:     attrString(e.Attributes, "err"),
		}
		if span.Stage == "prefetch_albums" {
			span.AlbumPrefetchProgress = &AlbumPrefetchProgress{
				Albums:       attrInt(e.Attributes, "albums"),
				FirstReadyMS: attrFloat64(e.Attributes, "first_ready_ms"),
				Missing:      attrInt(e.Attributes, "missing"),
				Failed:       attrBool(e.Attributes, "failed"),
			}
		}
		if span.Stage != "" {
			if span.DurMS == 0 && span.EndNS > span.StartNS {
				span.DurMS = float64(span.EndNS-span.StartNS) / 1e6
			}
			p.Spans = append(p.Spans, span)
		}
	case "track timings":
		tt := TrackTiming{
			Time:          e.Time,
			JobID:         attrString(e.Attributes, "job_id"),
			ItemID:        attrString(e.Attributes, "item_id"),
			AdamID:        attrString(e.Attributes, "adam_id"),
			Title:         attrString(e.Attributes, "title"),
			Artist:        attrString(e.Attributes, "artist"),
			Album:         attrString(e.Attributes, "album"),
			Codec:         attrString(e.Attributes, "codec"),
			BitDepth:      attrInt(e.Attributes, "bit_depth"),
			SampleRate:    attrInt(e.Attributes, "sample_rate"),
			Bitrate:       attrInt(e.Attributes, "bitrate"),
			Bytes:         attrInt64(e.Attributes, "bytes"),
			StartNS:       attrInt64(e.Attributes, "start_ns"),
			EndNS:         attrInt64(e.Attributes, "end_ns"),
			TotalMS:       attrInt64(e.Attributes, "total_ms"),
			ResolveMS:     attrInt64(e.Attributes, "resolve_ms"),
			SelectMS:      attrInt64(e.Attributes, "select_ms"),
			EnrichMS:      attrInt64(e.Attributes, "enrich_ms"),
			EnrichWaitMS:  attrInt64(e.Attributes, "enrich_wait_ms"),
			CoverMS:       attrInt64(e.Attributes, "cover_ms"),
			LyricsMS:      attrInt64(e.Attributes, "lyrics_ms"),
			CoverBytes:    attrInt64(e.Attributes, "cover_bytes"),
			CoverCacheHit: attrBool(e.Attributes, "cover_cache_hit"),
			KeyWaitMS:     attrInt64(e.Attributes, "key_wait_ms"),
			DownloadMS:    attrInt64(e.Attributes, "download_ms"),
			DecryptMS:     attrInt64(e.Attributes, "decrypt_ms"),
			DecryptWorkMS: attrInt64(e.Attributes, "decrypt_work_ms"),
			VerifyMS:      attrInt64(e.Attributes, "verify_ms"),
			TagMS:         attrInt64(e.Attributes, "tag_ms"),
			CommitMS:      attrInt64(e.Attributes, "commit_ms"),

			CatalogMasterMS:   attrInt64(e.Attributes, "catalog_master_ms"),
			CatalogMasterHits: attrInt64(e.Attributes, "catalog_master_hits"),
			DeviceManifestMS:  attrInt64(e.Attributes, "device_manifest_ms"),
			StoreGateMS:       attrInt64(e.Attributes, "store_gate_ms"),
			StoreRequestMS:    attrInt64(e.Attributes, "store_request_ms"),
			StoreAttempts:     attrInt64(e.Attributes, "store_attempts"),
			Store429:          attrInt64(e.Attributes, "store_429"),
			DeviceMasterMS:    attrInt64(e.Attributes, "device_master_ms"),
			MediaPlaylistMS:   attrInt64(e.Attributes, "media_playlist_ms"),
			WaitInFlightMS:    attrInt64(e.Attributes, "wait_inflight_ms"),
			WaitDownloadMS:    attrInt64(e.Attributes, "wait_download_ms"),
		}
		if _, ok := e.Attributes["cdn_download_ms"]; ok {
			ms := attrInt64(e.Attributes, "cdn_download_ms")
			tt.CDNDownloadMS = &ms
		}
		if tt.JobID != "" || tt.ItemID != "" || tt.AdamID != "" {
			p.Timings = append(p.Timings, tt)
		}
	}
}

func (p *ParsedLog) ingestTextLine(line string) {
	if !strings.Contains(line, "perf span") && !strings.Contains(line, "track timings") {
		return
	}
	// Strip any non-logfmt prefix (e.g. journalctl / docker timestamps) before
	// the first "time=" or "level=" token if present.
	if idx := strings.Index(line, "time="); idx > 0 {
		line = line[idx:]
	} else if idx := strings.Index(line, "level="); idx > 0 {
		line = line[idx:]
	}
	kv := parseLogfmtLine(line)
	msg := kv["msg"]
	if msg != "perf span" && msg != "track timings" {
		return
	}
	attrs := make(map[string]any, len(kv))
	for k, v := range kv {
		if k == "time" || k == "level" || k == "msg" {
			continue
		}
		attrs[k] = v
	}
	var ts time.Time
	if raw := kv["time"]; raw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			ts = parsed
		}
	}
	p.ingestAPIEntry(apiLogEntry{
		Time:       ts,
		Level:      strings.ToLower(kv["level"]),
		Message:    msg,
		Attributes: attrs,
	})
}

// parseLogfmtLine parses a Go slog.TextHandler line into key/value pairs,
// unquoting strconv.Quote-formatted values.
func parseLogfmtLine(line string) map[string]string {
	out := make(map[string]string, 16)
	n := len(line)
	i := 0
	for i < n {
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && line[i] != '=' && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		if i >= n || line[i] != '=' {
			for i < n && line[i] != ' ' && line[i] != '\t' {
				i++
			}
			continue
		}
		key := line[keyStart:i]
		i++ // skip '='
		if i >= n {
			out[key] = ""
			break
		}
		var val string
		if line[i] == '"' {
			valStart := i
			i++
			for i < n {
				if line[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if line[i] == '"' {
					i++
					break
				}
				i++
			}
			raw := line[valStart:i]
			if unq, err := strconv.Unquote(raw); err == nil {
				val = unq
			} else {
				val = strings.Trim(raw, `"`)
			}
		} else {
			valStart := i
			for i < n && line[i] != ' ' && line[i] != '\t' {
				i++
			}
			val = line[valStart:i]
		}
		out[key] = val
	}
	return out
}

func attrString(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

func attrInt(m map[string]any, key string) int {
	n := attrInt64(m, key)
	if n < math.MinInt || n > math.MaxInt {
		return 0
	}
	return int(n)
}

func attrInt64(m map[string]any, key string) int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return int64(f)
		}
	case string:
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return int64(f)
		}
	}
	return 0
}

func attrBool(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(x))
		return err == nil && b
	default:
		return false
	}
}

func attrFloat64(m map[string]any, key string) float64 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return f
		}
	case string:
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return f
		}
	}
	return 0
}
