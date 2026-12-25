package client

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Upgrade migration tool identifiers, scopes, and lifecycle states shared by
// the HTTP client, in-memory demo backend, and WASM-safe desktop UI.
const (
	UpgradeToolFaststartM4A = "faststart-m4a-v1"
	UpgradeToolALACToFLAC   = "alac-to-flac-v1"
	UpgradeToolALACRepair   = "alac-remote-repair-v1"

	UpgradeScopeDB  = "db"
	UpgradeScopeDir = "dir"

	UpgradeCoverModeAllJPEG   = "all_jpeg"
	UpgradeCoverModeOversized = "oversized"
	UpgradeCoverModeNone      = "none"

	UpgradeStateIdle      = "idle"
	UpgradeStateScanning  = "scanning"
	UpgradeStateRunning   = "running"
	UpgradeStateDone      = "done"
	UpgradeStateCancelled = "cancelled"
	UpgradeStateFailed    = "failed"
)

// UpgradeBoolPtr returns a pointer to b for optional boolean fields.
func UpgradeBoolPtr(b bool) *bool { return &b }

// UpgradeIntPtr returns a pointer to n for optional integer fields.
func UpgradeIntPtr(n int) *int { return &n }

// UpgradeOptions configures a scan or run of an upgrade migration tool.
type UpgradeOptions struct {
	Scope            string `json:"scope,omitempty"`
	Dir              string `json:"dir,omitempty"`
	PreserveModTime  *bool  `json:"preserve_mtime,omitempty"`
	CompressionLevel *int   `json:"flac_compression_level,omitempty"`
	CoverMode        string `json:"cover_mode,omitempty"`
}

// UpgradeProbeDamagedFile describes one actionable ALAC .m4a file whose
// upstream Apple Music source has known or detected ALAC escape-frame damage.
type UpgradeProbeDamagedFile struct {
	Path                string `json:"path"`
	DamagedEscapeFrames int    `json:"damaged_escape_frames,omitempty"`
	PatchedPackets      int    `json:"patched_packets,omitempty"`
	Concealed           bool   `json:"concealed,omitempty"`
	Untouched           bool   `json:"untouched,omitempty"`
	SampleRate          int    `json:"sample_rate,omitempty"`
	FrameIndices        []int  `json:"frame_indices,omitempty"`
	SamplesPerFrame     uint32 `json:"samples_per_frame,omitempty"`
}

// UpgradeProbeSummary summarizes a read-only upgrade scan.
type UpgradeProbeSummary struct {
	Scanned           int                       `json:"scanned"`
	Actionable        int                       `json:"actionable"`
	MetadataPadding   int                       `json:"metadata_padding,omitempty"`
	PaddingChecked    bool                      `json:"padding_checked,omitempty"`
	Compliant         int                       `json:"compliant"`
	Unsupported       int                       `json:"unsupported"`
	Missing           int                       `json:"missing"`
	EstimatedBytes    int64                     `json:"estimated_bytes"`
	OversizedCovers   int                       `json:"oversized_covers,omitempty"`
	DamagedSources    int                       `json:"damaged_sources,omitempty"`
	DamagedFiles      []UpgradeProbeDamagedFile `json:"damaged_files,omitempty"`
	ExistingFLAC      int                       `json:"existing_flac,omitempty"`
	ExistingFLACFiles []string                  `json:"existing_flac_files,omitempty"`
	DBPathSync        int                       `json:"db_path_sync,omitempty"`
	DBPathSyncFiles   []string                  `json:"db_path_sync_files,omitempty"`
	Scope             string                    `json:"scope"`
	CompletedAt       *time.Time                `json:"completed_at,omitempty"`
}

func (t *UpgradeTool) PaddingOnly() bool {
	return t != nil && t.ID == UpgradeToolFaststartM4A && t.Probe != nil &&
		t.Probe.Actionable > 0 && t.Probe.MetadataPadding == t.Probe.Actionable
}

// UpgradeProgress captures live scan or migration progress.
type UpgradeProgress struct {
	Phase           string     `json:"phase"`
	Processed       int        `json:"processed"`
	Total           int        `json:"total"`
	Migrated        int        `json:"migrated"`
	Skipped         int        `json:"skipped"`
	Failed          int        `json:"failed"`
	BytesDone       int64      `json:"bytes_done"`
	BytesTotal      int64      `json:"bytes_total"`
	CurrentItem     string     `json:"current_item,omitempty"`
	RateBytesPerSec int64      `json:"rate_bytes_per_sec,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
}

// UpgradeRunSummary summarizes the outcome of a completed or cancelled run.
type UpgradeRunSummary struct {
	Migrated     int        `json:"migrated"`
	Synced       int        `json:"synced,omitempty"`
	Skipped      int        `json:"skipped"`
	Failed       int        `json:"failed"`
	BytesWritten int64      `json:"bytes_written"`
	DurationMS   int64      `json:"duration_ms"`
	LastError    string     `json:"last_error,omitempty"`
	Cancelled    bool       `json:"cancelled,omitempty"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
}

// UpgradeTool is one registered upgrade migration tool reported by the server.
type UpgradeTool struct {
	SupportsTagPadding bool                 `json:"supports_tag_padding,omitempty"`
	ID                 string               `json:"id"`
	MinVersion         string               `json:"min_version"`
	State              string               `json:"state"`
	Dismissed          bool                 `json:"dismissed"`
	DismissedAt        *time.Time           `json:"dismissed_at,omitempty"`
	Options            UpgradeOptions       `json:"options"`
	Probe              *UpgradeProbeSummary `json:"probe,omitempty"`
	Progress           *UpgradeProgress     `json:"progress,omitempty"`
	LastRun            *UpgradeRunSummary   `json:"last_run,omitempty"`
	LastError          string               `json:"last_error,omitempty"`
}

// UpgradeList is the response of GET /api/v1/system/upgrades.
type UpgradeList struct {
	Tools []UpgradeTool `json:"tools"`
}

// ListUpgrades returns all registered upgrade migration tools and their state.
func (c *Client) ListUpgrades(ctx context.Context) (UpgradeList, error) {
	var out UpgradeList
	err := c.do(ctx, http.MethodGet, "/api/v1/system/upgrades", nil, nil, &out)
	return out, err
}

// ScanUpgrade triggers an asynchronous dry-run scan for toolID.
func (c *Client) ScanUpgrade(ctx context.Context, toolID string, opts UpgradeOptions) (UpgradeTool, error) {
	var out UpgradeTool
	err := c.do(ctx, http.MethodPost, "/api/v1/system/upgrades/"+url.PathEscape(toolID)+"/scan", nil, opts, &out, http.StatusAccepted, http.StatusOK)
	return out, err
}

// RunUpgrade starts migrating files with toolID.
func (c *Client) RunUpgrade(ctx context.Context, toolID string, opts UpgradeOptions) (UpgradeTool, error) {
	var out UpgradeTool
	err := c.do(ctx, http.MethodPost, "/api/v1/system/upgrades/"+url.PathEscape(toolID)+"/run", nil, opts, &out, http.StatusAccepted, http.StatusOK)
	return out, err
}

// CancelUpgrade requests cancellation of an active scan or run of toolID.
func (c *Client) CancelUpgrade(ctx context.Context, toolID string) (UpgradeTool, error) {
	var out UpgradeTool
	err := c.do(ctx, http.MethodPost, "/api/v1/system/upgrades/"+url.PathEscape(toolID)+"/cancel", nil, nil, &out)
	return out, err
}

// DismissUpgrade persists whether toolID's first-run guide has been dismissed.
func (c *Client) DismissUpgrade(ctx context.Context, toolID string, dismissed bool) (UpgradeTool, error) {
	var out UpgradeTool
	body := map[string]bool{"dismissed": dismissed}
	err := c.do(ctx, http.MethodPost, "/api/v1/system/upgrades/"+url.PathEscape(toolID)+"/dismiss", nil, body, &out)
	return out, err
}
