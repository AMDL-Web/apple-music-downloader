package client

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"amdl/internal/domain"
	"amdl/internal/outputrule"
)

// The response envelopes below mirror schemas of internal/api/openapi.yaml
// whose Go types are unexported in internal/api. Jobs, items and events reuse
// the domain types the backend marshals.

// Health is the HealthResponse schema.
type Health struct {
	Status        string `json:"status"`
	DatabaseError string `json:"database_error,omitempty"`
}

// SystemInfo is the SystemInfo schema.
type SystemInfo struct {
	Version              string    `json:"version"`
	Commit               string    `json:"commit"`
	BuildDate            string    `json:"build_date"`
	GoVersion            string    `json:"go_version"`
	OS                   string    `json:"os"`
	Arch                 string    `json:"arch"`
	StartedAt            time.Time `json:"started_at"`
	UptimeSeconds        int64     `json:"uptime_seconds"`
	Simulate             bool      `json:"simulate"`
	MotionArtworkEnabled bool      `json:"motion_artwork_enabled"`
	DefaultStorefront    string    `json:"default_storefront"`
	Jobs                 struct {
		Workers         int `json:"workers"`
		Active          int `json:"active"`
		QueueDepth      int `json:"queue_depth"`
		QueueCapacity   int `json:"queue_capacity"`
		RecoveryBacklog int `json:"recovery_backlog"`
	} `json:"jobs"`
	Pools struct {
		Downloads       int `json:"downloads"`
		Decrypts        int `json:"decrypts"`
		WrapperRequests int `json:"wrapper_requests"`
	} `json:"pools"`
	Storage         []Storage        `json:"storage"`
	StorageRelation *StorageRelation `json:"storage_relation,omitempty"`
	// PendingRestart names the config keys saved with a value the next
	// start applies.
	PendingRestart []string `json:"pending_restart"`
}

// Storage is one entry of SystemInfo.storage: the free space and topology of
// downloads_dir or temp_dir, or why it could not be read.
type Storage struct {
	Name           string `json:"name"`
	Path           string `json:"path"`
	FreeBytes      int64  `json:"free_bytes,omitempty"`
	TotalBytes     int64  `json:"total_bytes,omitempty"`
	VolumeID       string `json:"volume_id,omitempty"`
	PhysicalDiskID string `json:"physical_disk_id,omitempty"`
	FSType         string `json:"fs_type,omitempty"`
	IsNetwork      *bool  `json:"is_network,omitempty"`
	Error          string `json:"error,omitempty"`
}

// StorageRelation is SystemInfo.storage_relation.
type StorageRelation struct {
	SameVolume       *bool               `json:"same_volume,omitempty"`
	SamePhysicalDisk *bool               `json:"same_physical_disk,omitempty"`
	SameFilesystem   *bool               `json:"same_filesystem,omitempty"`
	Recommendation   string              `json:"recommendation"`
	SuggestedTempDir string              `json:"suggested_temp_dir,omitempty"`
	ProbeCached      bool                `json:"probe_cached"`
	CachedProbe      *StorageProbeResult `json:"cached_probe,omitempty"`
}

// StorageDirProbe is one directory's sequential R/W speed measurement.
type StorageDirProbe struct {
	Path        string  `json:"path"`
	VolumeID    string  `json:"volume_id,omitempty"`
	WriteMBps   float64 `json:"write_mbps,omitempty"`
	ReadMBps    float64 `json:"read_mbps,omitempty"`
	BytesTested int64   `json:"bytes_tested,omitempty"`
	DurationMS  int64   `json:"duration_ms,omitempty"`
	Error       string  `json:"error,omitempty"`
}

// StorageProbeResult is the response of POST /api/v1/system/storage-probe.
type StorageProbeResult struct {
	MeasuredAt       time.Time       `json:"measured_at"`
	Cached           bool            `json:"cached"`
	ActiveDownloads  bool            `json:"active_downloads"`
	SameVolume       *bool           `json:"same_volume,omitempty"`
	SamePhysicalDisk *bool           `json:"same_physical_disk,omitempty"`
	SameFilesystem   *bool           `json:"same_filesystem,omitempty"`
	Recommendation   string          `json:"recommendation"`
	SuggestedTempDir string          `json:"suggested_temp_dir,omitempty"`
	Downloads        StorageDirProbe `json:"downloads"`
	Temp             StorageDirProbe `json:"temp"`
}

// MediaCDNPreset is a tested route. The dns preset clears download.media_cdn_ip.
type MediaCDNPreset struct {
	ValidationMBps []float64 `json:"validation_mbps,omitempty"`
	ID             string    `json:"id"`
	IPs            []string  `json:"ips"`
	Value          string    `json:"value"`
	Recommended    bool      `json:"recommended,omitempty"`
	PoolMBps       float64   `json:"pool_mbps,omitempty"`
	Samples        []float64 `json:"samples_mbps,omitempty"`
	Timeouts       []bool    `json:"sample_timeouts,omitempty"`
	PeakMBps       float64   `json:"peak_mbps,omitempty"`
	AvgMBps        float64   `json:"avg_mbps,omitempty"`
	ColdMBps       float64   `json:"cold_mbps,omitempty"`
	BestMS         int64     `json:"best_ms,omitempty"`
}

// MediaCDNNodeResult is the measured result for one Apple media CDN edge IP.
type MediaCDNNodeResult struct {
	IP          string  `json:"ip"`
	Class       string  `json:"class"`
	Provider    string  `json:"provider,omitempty"`
	PoP         string  `json:"pop,omitempty"`
	Region      string  `json:"region,omitempty"`
	LatencyMS   int64   `json:"latency_ms"`
	SpeedMBps   float64 `json:"speed_mbps,omitempty"`
	HotCache    string  `json:"hot_cache,omitempty"`
	ColdMBps    float64 `json:"cold_mbps,omitempty"`
	ColdCache   string  `json:"cold_cache,omitempty"`
	BytesTested int64   `json:"bytes_tested,omitempty"`
	Configured  bool    `json:"configured,omitempty"`
}

// MediaCDNOptimizeSnapshot is the response of GET/POST
// /api/v1/config/media-cdn/optimize and POST
// /api/v1/config/media-cdn/optimize/cancel.
type MediaCDNOptimizeSnapshot struct {
	CurrentValue     string               `json:"current_value,omitempty"`
	Validation       string               `json:"validation,omitempty"`
	ValidationTracks []string             `json:"validation_tracks,omitempty"`
	ValidationBytes  int64                `json:"validation_bytes,omitempty"`
	State            string               `json:"state"`
	Phase            string               `json:"phase,omitempty"`
	Done             int                  `json:"done,omitempty"`
	Total            int                  `json:"total,omitempty"`
	CurrentIP        string               `json:"current_ip,omitempty"`
	Discovered       int                  `json:"discovered,omitempty"`
	Reachable        int                  `json:"reachable,omitempty"`
	Benchmarked      int                  `json:"benchmarked,omitempty"`
	ThroughputTested bool                 `json:"throughput_tested"`
	ColdTested       bool                 `json:"cold_tested"`
	HotTrack         string               `json:"hot_track,omitempty"`
	ColdTrack        string               `json:"cold_track,omitempty"`
	MeasuredAt       *time.Time           `json:"measured_at,omitempty"`
	Note             string               `json:"note,omitempty"`
	Error            string               `json:"error,omitempty"`
	Presets          []MediaCDNPreset     `json:"presets"`
	Alternatives     []MediaCDNPreset     `json:"alternatives,omitempty"`
	Nodes            []MediaCDNNodeResult `json:"nodes"`
}

// RemoteCapabilities mirrors the optional extended capabilities advertised by
// a remote decryption backend.
type RemoteCapabilities struct {
	Key             bool     `json:"key"`
	KeyFormats      []string `json:"key_formats,omitempty"`
	WebPlayback     bool     `json:"web_playback,omitempty"`
	License         bool     `json:"license,omitempty"`
	LicenseDRMTypes []string `json:"license_drm_types,omitempty"`
	MVFairPlayKey   bool     `json:"mv_fairplay_key,omitempty"`
	Classic         bool     `json:"classic,omitempty"`
}

// RemoteLimits describes server-declared concurrency and rate ceilings
// advertised by a remote decryption backend's /status endpoint.
type RemoteLimits struct {
	MaxConcurrency        int     `json:"max_concurrency,omitempty"`
	MaxRequestsPerSecond  float64 `json:"max_requests_per_second,omitempty"`
	MaxRequestsPerMinute  int     `json:"max_requests_per_minute,omitempty"`
	EdgeRequestsPerSecond float64 `json:"edge_requests_per_second,omitempty"`
	Tier                  string  `json:"tier,omitempty"`
	EffectiveRPS          float64 `json:"effective_requests_per_second,omitempty"`
}

// RemoteWrapperStatus describes the optional remote decryption backend
// (SyngUp/wrapper lite, multi-region Hiro Manager relay, or native-lite).
type RemoteWrapperStatus struct {
	Configured   bool                `json:"configured"`
	Active       bool                `json:"active"`
	Address      string              `json:"address,omitempty"`
	Ready        bool                `json:"ready"`
	Regions      []string            `json:"regions,omitempty"`
	ClientCount  int                 `json:"client_count,omitempty"`
	Degraded     int                 `json:"degraded,omitempty"`
	CompactKey   bool                `json:"compact_key,omitempty"`
	Capabilities *RemoteCapabilities `json:"capabilities,omitempty"`
	Limits       *RemoteLimits       `json:"limits,omitempty"`
	Error        string              `json:"error,omitempty"`
}

// CredentialProtection summarizes how the backend protects local account
// credentials at rest.
type CredentialProtection struct {
	Mode           string `json:"mode"`
	Encrypted      bool   `json:"encrypted"`
	DegradedReason string `json:"degraded_reason,omitempty"`
}

// WrapperStatus is the WrapperStatus schema.
type WrapperStatus struct {
	Ready                bool                  `json:"ready"`
	LoggedIn             bool                  `json:"logged_in"`
	Regions              []string              `json:"regions"`
	LoginSupported       bool                  `json:"login_supported"`
	TokenSet             bool                  `json:"token_set,omitempty"`
	CredentialProtection *CredentialProtection `json:"credential_protection,omitempty"`
	Remote               *RemoteWrapperStatus  `json:"remote,omitempty"`
}

// DownloadList is the DownloadList schema.
type DownloadList struct {
	Downloads    []domain.Job           `json:"downloads"`
	StatusCounts domain.JobStatusCounts `json:"status_counts"`
	Total        int                    `json:"total"`
	Limit        int                    `json:"limit"`
	Offset       int                    `json:"offset"`
	EventCursor  int64                  `json:"event_cursor"`
}

// DownloadDetail is the DownloadDetail schema.
type DownloadDetail struct {
	Job          domain.Job         `json:"job"`
	Items        []domain.JobItem   `json:"items"`
	Hooks        []domain.HookState `json:"hooks"`
	HooksPending bool               `json:"hooks_pending,omitempty"`
	EventCursor  int64              `json:"event_cursor"`
}

// HooksRunning reports whether a post-download hook of the job is still
// queued or running, which can outlast the job's terminal status.
func (d DownloadDetail) HooksRunning() bool {
	if d.HooksPending {
		return true
	}
	for _, h := range d.Hooks {
		if h.Status == "running" {
			return true
		}
	}
	return false
}

// ArtistCredit identifies one artist in a catalog byline.
type ArtistCredit struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Lookup is the LookupResponse schema: a parsed link and its catalog
// metadata, with the Job field names.
type Lookup struct {
	Input               string   `json:"input"`
	Type                string   `json:"type"`
	Storefront          string   `json:"storefront"`
	StorefrontRead      string   `json:"storefront_read,omitempty"`
	ID                  string   `json:"id"`
	TrackID             string   `json:"track_id,omitempty"`
	Title               string   `json:"title"`
	ArtistName          string   `json:"artist_name,omitempty"`
	ArtistID            string   `json:"artist_id,omitempty"`
	ArtistURL           string   `json:"artist_url,omitempty"`
	CuratorName         string   `json:"curator_name,omitempty"`
	AlbumName           string   `json:"album_name,omitempty"`
	AlbumID             string   `json:"album_id,omitempty"`
	ArtworkURL          string   `json:"artwork_url,omitempty"`
	ArtworkBgColor      string   `json:"artwork_bg_color,omitempty"`
	ArtworkTextColor1   string   `json:"artwork_text_color1,omitempty"`
	ArtworkTextColor2   string   `json:"artwork_text_color2,omitempty"`
	ArtworkTextColor3   string   `json:"artwork_text_color3,omitempty"`
	ArtworkTextColor4   string   `json:"artwork_text_color4,omitempty"`
	ReleaseDate         string   `json:"release_date,omitempty"`
	Genre               string   `json:"genre,omitempty"`
	TrackCount          int      `json:"track_count,omitempty"`
	DurationMS          int      `json:"duration_ms,omitempty"`
	ContentRating       string   `json:"content_rating,omitempty"`
	AppleDigitalMaster  bool     `json:"apple_digital_master,omitempty"`
	AudioTraits         []string `json:"audio_traits,omitempty"`
	NeedsMediaUserToken bool     `json:"needs_media_user_token,omitempty"`
	// ArtistCredits are the song or album's named artists in catalog order.
	ArtistCredits []ArtistCredit `json:"artist_credits,omitempty"`
	// Resource is the record holding the link's album, playlist or song;
	// nil when amdl has none.
	Resource *domain.ResourceMark `json:"resource,omitempty"`
}

// ListQuery is the query of GET /api/v1/downloads; zero fields are left out.
type ListQuery struct {
	Limit  int
	Offset int
	Status []domain.JobStatus
	Types  []string
	// NoRecord keeps the runs of no record (resource_kind=none): stations,
	// a library playlist without a catalog id, the 1.x history.
	NoRecord bool
	// Resource keeps the runs of one record, as resource_kind and
	// resource_id.
	Resource domain.ResourceRef
	Search   string
	// Sort is created_at (the backend's default), updated_at or queue_order.
	Sort string
	// Ascending flips the default newest-first order.
	Ascending bool
}

func (q ListQuery) values() url.Values {
	v := url.Values{}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	if len(q.Status) > 0 {
		s := make([]string, len(q.Status))
		for i, st := range q.Status {
			s[i] = string(st)
		}
		v.Set("status", strings.Join(s, ","))
	}
	if len(q.Types) > 0 {
		v.Set("type", strings.Join(q.Types, ","))
	}
	if q.NoRecord {
		v.Set("resource_kind", "none")
	}
	if q.Resource.ID != "" {
		v.Set("resource_kind", string(q.Resource.Kind))
		v.Set("resource_id", q.Resource.ID)
	}
	if q.Search != "" {
		v.Set("q", q.Search)
	}
	if q.Sort != "" {
		v.Set("sort", q.Sort)
	}
	if q.Ascending {
		v.Set("order", "asc")
	}
	return v
}

// Terminal reports whether a job status is final: completed, failed or
// cancelled.
func Terminal(s domain.JobStatus) bool {
	return s == domain.JobCompleted || s == domain.JobFailed || s == domain.JobCancelled
}

// Stats is the Stats schema of GET /api/v1/stats.
type Stats struct {
	GeneratedAt time.Time `json:"generated_at"`
	Days        int       `json:"days"`
	Totals      struct {
		Jobs            int   `json:"jobs"`
		TracksCompleted int   `json:"tracks_completed"`
		TracksSkipped   int   `json:"tracks_skipped"`
		TracksFailed    int   `json:"tracks_failed"`
		BytesWritten    int64 `json:"bytes_written"`
		DurationMS      int64 `json:"duration_ms"`
	} `json:"totals"`
	// Daily has one entry per UTC calendar day, oldest first, ending today.
	Daily []StatsDay `json:"daily"`
	Hooks []struct {
		Name         string     `json:"name"`
		Succeeded    int        `json:"succeeded"`
		Failed       int        `json:"failed"`
		LastFailedAt *time.Time `json:"last_failed_at,omitempty"`
	} `json:"hooks"`
}

// StatsDay is one day of Stats.daily.
type StatsDay struct {
	Date            string `json:"date"`
	TracksCompleted int    `json:"tracks_completed"`
	BytesWritten    int64  `json:"bytes_written"`
	JobsCompleted   int    `json:"jobs_completed"`
	JobsFailed      int    `json:"jobs_failed"`
}

// LibrarySync is the LibrarySyncStatus schema. Enabled is the master switch
// (library_sync.enabled); each account polls when both it and its own
// switch are on.
type LibrarySync struct {
	Enabled         bool                 `json:"enabled"`
	IntervalMinutes int                  `json:"interval_minutes"`
	Accounts        []LibrarySyncAccount `json:"accounts"`
}

// LibrarySyncAccount is the LibrarySyncAccount schema: what the monitor
// observed for one account. Enabled is the account's own switch.
type LibrarySyncAccount struct {
	AccountID      string     `json:"account_id"`
	Name           string     `json:"name"`
	Region         string     `json:"region"`
	Enabled        bool       `json:"enabled"`
	AnchorSize     int        `json:"anchor_size"`
	LastPollAt     *time.Time `json:"last_poll_at,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	LastSubmitted  int        `json:"last_submitted"`
	TotalSubmitted int        `json:"total_submitted"`
}

// Hooks is the HooksResponse schema.
type Hooks struct {
	ActiveRuns []domain.ActiveRun `json:"active_runs,omitempty"`
	Enabled    bool               `json:"enabled"`
	Entries    []HookEntry        `json:"entries"`
}

// HookEntry is the HookEntry schema. Method, Origin, HeaderNames and
// MaxAttempts are a webhook's; a command hook has none.
type HookEntry struct {
	Protocol        string   `json:"protocol,omitempty"`
	Name            string   `json:"name"`
	Enabled         bool     `json:"enabled"`
	Type            string   `json:"type"`
	Events          []string `json:"events"`
	JobTypes        []string `json:"job_types"`
	SkipEmpty       bool     `json:"skip_empty,omitempty"`
	DebounceSeconds int      `json:"debounce_seconds,omitempty"`
	TimeoutSeconds  int      `json:"timeout_seconds,omitempty"`
	HasSecret       bool     `json:"has_secret,omitempty"`
	Preset          string   `json:"preset,omitempty"`
	Method          string   `json:"method,omitempty"`
	Origin          string   `json:"origin,omitempty"`
	HeaderNames     []string `json:"header_names,omitempty"`
	MaxAttempts     int      `json:"max_attempts,omitempty"`
	Revision        string   `json:"revision,omitempty"`
}

// HookWrite is the WebhookWrite schema: a field left nil, or empty where it
// is not a pointer, keeps the entry's value. Preset and Values build the
// request in place of Method, URL, Headers and Body.
type HookWrite struct {
	Preset          string             `json:"preset,omitempty"`
	Values          map[string]string  `json:"values,omitempty"`
	Enabled         *bool              `json:"enabled,omitempty"`
	Events          []string           `json:"events,omitempty"`
	JobTypes        *[]string          `json:"job_types,omitempty"`
	SkipEmpty       *bool              `json:"skip_empty,omitempty"`
	DebounceSeconds *int               `json:"debounce_seconds,omitempty"`
	TimeoutSeconds  *int               `json:"timeout_seconds,omitempty"`
	MaxAttempts     *int               `json:"max_attempts,omitempty"`
	Method          string             `json:"method,omitempty"`
	URL             string             `json:"url,omitempty"`
	Headers         *map[string]string `json:"headers,omitempty"`
	Body            *string            `json:"body,omitempty"`
	Secret          *string            `json:"secret,omitempty"`
}

// HookPreset is the HookPreset schema: a service a webhook can be built for.
type HookPreset struct {
	ID              string      `json:"id"`
	Name            string      `json:"name"`
	Kind            string      `json:"kind"`
	Events          []string    `json:"events"`
	SkipEmpty       bool        `json:"skip_empty,omitempty"`
	DebounceSeconds int         `json:"debounce_seconds,omitempty"`
	Fields          []HookField `json:"fields"`
}

// HookField is the HookPresetField schema.
type HookField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Placeholder string   `json:"placeholder,omitempty"`
	Default     string   `json:"default,omitempty"`
	Secret      bool     `json:"secret,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
	Multiline   bool     `json:"multiline,omitempty"`
	Choices     []string `json:"choices,omitempty"`
}

// HookTest is the HookTestResult schema.
type HookTest struct {
	Succeeded bool   `json:"succeeded"`
	Error     string `json:"error,omitempty"`
}

// HookPayload is the HookPayload schema reconstructed for a terminal job.
type HookPayload struct {
	Event      string               `json:"event"`
	Timestamp  string               `json:"timestamp"`
	Job        HookJobPayload       `json:"job"`
	Resource   *HookResourcePayload `json:"resource,omitempty"`
	OutputDirs []string             `json:"output_dirs,omitempty"`
	Items      []HookItemPayload    `json:"items,omitempty"`
}

// HookResourcePayload is the catalog record summary inside HookPayload.
type HookResourcePayload struct {
	Kind          string `json:"kind"`
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	ArtistName    string `json:"artist_name,omitempty"`
	ArtistID      string `json:"artist_id,omitempty"`
	ReleaseDate   string `json:"release_date,omitempty"`
	Genre         string `json:"genre,omitempty"`
	UPC           string `json:"upc,omitempty"`
	ContentRating string `json:"content_rating,omitempty"`
	ArtworkURL    string `json:"artwork_url,omitempty"`
	State         string `json:"state"`
	TracksDone    int    `json:"tracks_done"`
	TracksWanted  int    `json:"tracks_wanted"`
}

// HookJobPayload is the job summary inside HookPayload.
type HookJobPayload struct {
	ID             string     `json:"id"`
	Input          string     `json:"input"`
	Type           string     `json:"type"`
	Storefront     string     `json:"storefront,omitempty"`
	Title          string     `json:"title,omitempty"`
	ArtistName     string     `json:"artist_name,omitempty"`
	Status         string     `json:"status"`
	TotalItems     int        `json:"total_items"`
	CompletedItems int        `json:"completed_items"`
	SkippedItems   int        `json:"skipped_items"`
	FailedItems    int        `json:"failed_items"`
	CancelledItems int        `json:"cancelled_items"`
	Error          string     `json:"error,omitempty"`
	Trigger        string     `json:"trigger,omitempty"`
	WillRetry      bool       `json:"will_retry"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

// HookItemPayload is one item entry inside HookPayload.
type HookItemPayload struct {
	ID            string                `json:"id"`
	AdamID        string                `json:"adam_id,omitempty"`
	ISRC          string                `json:"isrc,omitempty"`
	DiscNumber    int                   `json:"disc_number,omitempty"`
	TrackNumber   int                   `json:"track_number,omitempty"`
	DurationMS    int                   `json:"duration_ms,omitempty"`
	Title         string                `json:"title,omitempty"`
	Artist        string                `json:"artist,omitempty"`
	Album         string                `json:"album,omitempty"`
	Status        string                `json:"status"`
	Codec         string                `json:"codec,omitempty"`
	BitDepth      int                   `json:"bit_depth,omitempty"`
	SampleRate    int                   `json:"sample_rate,omitempty"`
	Bitrate       int                   `json:"bitrate,omitempty"`
	FileSize      int64                 `json:"file_size,omitempty"`
	LyricsStatus  string                `json:"lyrics_status,omitempty"`
	Slot          string                `json:"slot,omitempty"`
	OutputPath    string                `json:"output_path,omitempty"`
	ALACDamage    *domain.ALACDamage    `json:"alac_damage,omitempty"`
	CodecFallback *domain.CodecFallback `json:"codec_fallback,omitempty"`
	Error         string                `json:"error,omitempty"`
}

// Rules is the RulesResponse schema.
type Rules struct {
	Rules []Rule `json:"rules"`
}

// Rule is the Rule schema: one ordered processing rule.
type Rule = outputrule.Rule

// RuleWrite is the RuleWrite schema for PUT /api/v1/rules/{id}.
type RuleWrite = outputrule.RulePatch

// RuleShowWhen is the RuleShowWhen schema.
type RuleShowWhen = outputrule.ShowWhen

// RuleField is the RuleField schema.
type RuleField struct {
	Key         string        `json:"key"`
	Label       string        `json:"label"`
	Type        string        `json:"type"`
	Placeholder string        `json:"placeholder,omitempty"`
	Default     string        `json:"default,omitempty"`
	Optional    bool          `json:"optional,omitempty"`
	Choices     []string      `json:"choices,omitempty"`
	ShowWhen    *RuleShowWhen `json:"show_when,omitempty"`
}

// RuleCatalogResponse is the picker and editor schema for processing rules.
type RuleCatalogResponse struct {
	Presets             []outputrule.Preset `json:"presets"`
	AIGuide             string              `json:"ai_guide"`
	GuideURL            string              `json:"guide_url"`
	Schema              json.RawMessage     `json:"schema"`
	Processors          []RuleProcessor     `json:"processors"`
	ConditionFields     []string            `json:"condition_fields"`
	ConditionFieldTypes map[string]string   `json:"condition_field_types"`
	ConditionOps        []string            `json:"condition_ops"`
	TemplateFields      []string            `json:"template_fields"`
	OutputFields        []string            `json:"output_fields"`
	TrackFields         []string            `json:"track_fields"`
}

// RuleProcessor is the RuleProcessor schema returned by GET /api/v1/rules/catalog.
type RuleProcessor struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Kind        string      `json:"kind"`
	Stage       string      `json:"stage"`
	HasEntries  bool        `json:"has_entries,omitempty"`
	Fields      []RuleField `json:"fields"`
}

// RuleSample is one labelled catalog track from the server's library.
type RuleSample = outputrule.LibrarySample
type RuleSamplesResponse = outputrule.LibrarySamples
type RuleLibraryPreviewRequest = outputrule.LibraryPreviewRequest
type RuleLibraryPreviewResponse = outputrule.LibraryPreviewResult
type RuleLibraryPreviewItem = outputrule.LibraryPreviewItem

// RulePreviewRequest is the RulePreviewRequest schema for POST /api/v1/rules/preview.
type RulePreviewRequest struct {
	SongID             string   `json:"song_id,omitempty"`
	ArtistID           string   `json:"artist_id,omitempty"`
	SongNumber         int      `json:"song_number,omitempty"`
	TrackNumber        int      `json:"track_number,omitempty"`
	TrackCount         int      `json:"track_count,omitempty"`
	AlbumTrackCount    int      `json:"album_track_count,omitempty"`
	DiscNumber         int      `json:"disc_number,omitempty"`
	DiscCount          int      `json:"disc_count,omitempty"`
	TrackReleaseDate   string   `json:"track_release_date,omitempty"`
	Isolated           bool     `json:"isolated,omitempty"`
	ExactSample        bool     `json:"exact_sample,omitempty"`
	Artists            []string `json:"artists,omitempty"`
	AlbumArtists       []string `json:"album_artists,omitempty"`
	Genres             []string `json:"genres,omitempty"`
	AudioTraits        []string `json:"audio_traits,omitempty"`
	ContentRating      string   `json:"content_rating,omitempty"`
	IsCompilation      bool     `json:"is_compilation,omitempty"`
	AppleDigitalMaster bool     `json:"apple_digital_master,omitempty"`
	HasLyrics          bool     `json:"has_lyrics,omitempty"`
	Composer           string   `json:"composer,omitempty"`
	BitDepth           int      `json:"bit_depth,omitempty"`
	SampleRate         int      `json:"sample_rate,omitempty"`
	Title              string   `json:"title,omitempty"`
	Artist             string   `json:"artist,omitempty"`
	Album              string   `json:"album,omitempty"`
	AlbumArtist        string   `json:"album_artist,omitempty"`
	AlbumID            string   `json:"album_id,omitempty"`
	Genre              string   `json:"genre,omitempty"`
	ReleaseDate        string   `json:"release_date,omitempty"`
	RecordLabel        string   `json:"record_label,omitempty"`
	ISRC               string   `json:"isrc,omitempty"`
	UPC                string   `json:"upc,omitempty"`
	Copyright          string   `json:"copyright,omitempty"`
	Codec              string   `json:"codec,omitempty"`
	Quality            string   `json:"quality,omitempty"`
	ALACBroken         string   `json:"alac_broken,omitempty"`
	DraftRule          *Rule    `json:"draft_rule,omitempty"`
}

// RulePreviewResponse is the RulePreviewResponse schema.
type RulePreviewResponse = outputrule.PreviewResult

// ClearQueueRequest is the ClearQueueRequest schema.
type ClearQueueRequest struct {
	IncludeRunning bool  `json:"include_running,omitempty"`
	IncludePending *bool `json:"include_pending,omitempty"`
}

// ClearQueueResult is the ClearQueueResponse schema.
type ClearQueueResult struct {
	CancelledRuns  int `json:"cancelled_runs"`
	PausedRecords  int `json:"paused_records"`
	RemovedRecords int `json:"removed_records"`
	RemovedPending int `json:"removed_pending"`
	SkippedRunning int `json:"skipped_running"`
}

// ClearDownloadsResult is the ClearDownloadsResponse schema.
type ClearDownloadsResult struct {
	RemovedRecords int `json:"removed_records"`
	RemovedRuns    int `json:"removed_runs"`
	RemovedPending int `json:"removed_pending"`
	SkippedActive  int `json:"skipped_active"`
}

// MediaCDNRouteStatus is the runtime media_cdn_status object returned with
// configuration responses when download.media_cdn_auto is enabled.
type MediaCDNRouteStatus struct {
	State          string `json:"state"`
	EffectiveValue string `json:"effective_value"`
}

// ConfigImportResult is the ConfigImportResponse schema returned by
// POST /api/v1/config/import.
type ConfigImportResult struct {
	Config            map[string]any       `json:"config"`
	Persisted         bool                 `json:"persisted"`
	PendingRestart    []string             `json:"pending_restart"`
	LockedKeys        map[string]string    `json:"locked_keys,omitempty"`
	MediaCDNStatus    *MediaCDNRouteStatus `json:"media_cdn_status,omitempty"`
	AppliedKeys       []string             `json:"applied_keys"`
	SkippedLockedKeys []string             `json:"skipped_locked_keys"`
}
