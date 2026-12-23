// Package model defines cloud library wire and storage types shared by the
// backend, SQLite store and typed client without importing the engine.
package model

import "time"

// QualityMode selects the audio acquisition / upload compliance strategy.
type QualityMode string

const (
	QualityStrictAAC    QualityMode = "strict_aac"
	QualityLosslessALAC QualityMode = "lossless_alac"
	QualityVerbatim     QualityMode = "verbatim"
)

// LocalCopyPolicy controls whether cross-region transfer keeps downloaded files
// in AMDL's local library or removes them after uploading.
type LocalCopyPolicy string

const (
	LocalCopyTempOnly  LocalCopyPolicy = "temp_only"
	LocalCopyKeepLocal LocalCopyPolicy = "keep_local"
)

// CatalogPolicy controls whether cross-region transfer adds playable target-region
// catalog songs directly instead of downloading and uploading from the source region.
type CatalogPolicy string

const (
	CatalogPreferTarget CatalogPolicy = "prefer_target_catalog"
	CatalogForceUpload  CatalogPolicy = "force_upload"
)

// JobKind identifies the workflow type of a cloud job.
type JobKind string

const (
	JobKindUploadFiles   JobKind = "upload_files"
	JobKindUploadLibrary JobKind = "upload_library"
	JobKindTransfer      JobKind = "transfer"
)

// JobStatus is the lifecycle state of a cloud job.
type JobStatus string

const (
	JobQueued    JobStatus = "queued"
	JobRunning   JobStatus = "running"
	JobCompleted JobStatus = "completed"
	JobFailed    JobStatus = "failed"
	JobCancelled JobStatus = "cancelled"
)

// ItemStatus is the lifecycle state of one track item inside a cloud job.
type ItemStatus string

const (
	ItemQueued              ItemStatus = "queued"
	ItemChecking            ItemStatus = "checking"
	ItemDownloading         ItemStatus = "downloading"
	ItemUploading           ItemStatus = "uploading"
	ItemUploadedUnconfirmed ItemStatus = "uploaded_unconfirmed"
	ItemCleanupFailed       ItemStatus = "cleanup_failed"
	ItemCompleted           ItemStatus = "completed"
	ItemSkipped             ItemStatus = "skipped"
	ItemFailed              ItemStatus = "failed"
	ItemCancelled           ItemStatus = "cancelled"
)

// ItemOutcome classifies the terminal effect of one completed or skipped item.
type ItemOutcome string

const (
	OutcomeCatalogAdded   ItemOutcome = "catalog_added"
	OutcomeUploaded       ItemOutcome = "uploaded"
	OutcomeReusedExisting ItemOutcome = "reused_existing"
	OutcomeSkipped        ItemOutcome = "skipped"
)

// MetadataOverride optionally overrides probed tags on uploaded audio files.
type MetadataOverride struct {
	Title       *string `json:"title,omitempty"`
	Artist      *string `json:"artist,omitempty"`
	Album       *string `json:"album,omitempty"`
	AlbumArtist *string `json:"album_artist,omitempty"`
	Genre       *string `json:"genre,omitempty"`
	Composer    *string `json:"composer,omitempty"`
	Comment     *string `json:"comment,omitempty"`
	Year        *int    `json:"year,omitempty"`
	TrackNumber *int    `json:"track_number,omitempty"`
	TrackCount  *int    `json:"track_count,omitempty"`
	DiscNumber  *int    `json:"disc_number,omitempty"`
	DiscCount   *int    `json:"disc_count,omitempty"`
	Compilation *bool   `json:"compilation,omitempty"`
}

// LibraryUploadSource selects tracks from AMDL's local library database.
type LibraryUploadSource struct {
	Kind    string   `json:"kind"` // "albums" or "playlists"
	ID      string   `json:"id"`
	SongIDs []string `json:"song_ids,omitempty"`
}

// UploadRequest starts an upload job from local files or AMDL's local library.
type UploadRequest struct {
	AccountID             string               `json:"account_id"`
	Paths                 []string             `json:"paths,omitempty"`
	Library               *LibraryUploadSource `json:"library,omitempty"`
	ArtworkPath           string               `json:"artwork_path,omitempty"`
	Quality               QualityMode          `json:"quality,omitempty"`
	StrictMP4Padding      *bool                `json:"strict_mp4_padding,omitempty"`
	AllowDuplicate        bool                 `json:"allow_duplicate,omitempty"`
	Metadata              *MetadataOverride    `json:"metadata,omitempty"`
	CleanupPathsAfterDone bool                 `json:"-"`
}

// TransferRequest previews or starts an A->B cross-region transfer job.
type TransferRequest struct {
	AccountID          string          `json:"account_id"`
	URL                string          `json:"url"`
	Quality            QualityMode     `json:"quality,omitempty"`
	LocalCopy          LocalCopyPolicy `json:"local_copy,omitempty"`
	CatalogPolicy      CatalogPolicy   `json:"catalog_policy,omitempty"`
	TargetPlaylistID   string          `json:"target_playlist_id,omitempty"`
	CreatePlaylistName string          `json:"create_playlist_name,omitempty"`
	AllowDuplicate     bool            `json:"allow_duplicate,omitempty"`
}

// TransferPreviewSummary counts planned actions across all tracks in a preview.
type TransferPreviewSummary struct {
	Total         int `json:"total"`
	CatalogAdd    int `json:"catalog_add"`
	Upload        int `json:"upload"`
	ReuseExisting int `json:"reuse_existing"`
	LocalReuse    int `json:"local_reuse"`
	Unavailable   int `json:"unavailable"`
}

// TransferPreviewItem describes the dry-run plan for one source track.
type TransferPreviewItem struct {
	Position            int    `json:"position"`
	SongID              string `json:"song_id"`
	ISRC                string `json:"isrc,omitempty"`
	Title               string `json:"title"`
	ArtistName          string `json:"artist_name,omitempty"`
	AlbumName           string `json:"album_name,omitempty"`
	DurationMS          int    `json:"duration_ms,omitempty"`
	PlannedAction       string `json:"planned_action"` // "catalog_add", "upload", "reuse_existing", "unavailable"
	Reason              string `json:"reason"`
	TargetCatalogID     string `json:"target_catalog_id,omitempty"`
	ExistingCloudID     uint32 `json:"existing_cloud_id,omitempty"`
	ExistingUniversalID string `json:"existing_universal_id,omitempty"`
	LocalPath           string `json:"local_path,omitempty"`
}

// TransferPreview is the read-only dry-run plan returned by PreviewTransfer.
type TransferPreview struct {
	AccountID        string                 `json:"account_id"`
	TargetStorefront string                 `json:"target_storefront"`
	SourceURL        string                 `json:"source_url"`
	SourceStorefront string                 `json:"source_storefront"`
	SourceAccountID  string                 `json:"source_account_id,omitempty"`
	Title            string                 `json:"title"`
	ArtistName       string                 `json:"artist_name,omitempty"`
	ArtworkURL       string                 `json:"artwork_url,omitempty"`
	Quality          QualityMode            `json:"quality"`
	LocalCopy        LocalCopyPolicy        `json:"local_copy"`
	CatalogPolicy    CatalogPolicy          `json:"catalog_policy"`
	Warnings         []string               `json:"warnings"`
	Summary          TransferPreviewSummary `json:"summary"`
	Items            []TransferPreviewItem  `json:"items"`
}

// JobOptions stores the normalized options for a cloud job.
type JobOptions struct {
	Quality            QualityMode     `json:"quality,omitempty"`
	LocalCopy          LocalCopyPolicy `json:"local_copy,omitempty"`
	CatalogPolicy      CatalogPolicy   `json:"catalog_policy,omitempty"`
	StrictMP4Padding   *bool           `json:"strict_mp4_padding,omitempty"`
	AllowDuplicate     bool            `json:"allow_duplicate,omitempty"`
	TargetPlaylistID   string          `json:"target_playlist_id,omitempty"`
	CreatePlaylistName string          `json:"create_playlist_name,omitempty"`
}

// JobSummary is one cloud job without its per-item list.
type JobSummary struct {
	ID                 string     `json:"id"`
	Kind               JobKind    `json:"kind"`
	AccountID          string     `json:"account_id"`
	TargetStorefront   string     `json:"target_storefront"`
	SourceURL          string     `json:"source_url,omitempty"`
	SourceStorefront   string     `json:"source_storefront,omitempty"`
	Title              string     `json:"title"`
	ArtistName         string     `json:"artist_name,omitempty"`
	ArtworkURL         string     `json:"artwork_url,omitempty"`
	Options            JobOptions `json:"options"`
	ResolvedPlaylistID string     `json:"resolved_playlist_id,omitempty"`
	Status             JobStatus  `json:"status"`
	TotalItems         int        `json:"total_items"`
	CompletedItems     int        `json:"completed_items"`
	UploadedItems      int        `json:"uploaded_items"`
	CatalogAddedItems  int        `json:"catalog_added_items"`
	ReusedItems        int        `json:"reused_items"`
	SkippedItems       int        `json:"skipped_items"`
	FailedItems        int        `json:"failed_items"`
	Error              string     `json:"error,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	StartedAt          *time.Time `json:"started_at,omitempty"`
	FinishedAt         *time.Time `json:"finished_at,omitempty"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// JobItem is one track inside a cloud upload or transfer job.
type JobItem struct {
	DedupeKey        string      `json:"-"`
	ID               string      `json:"id"`
	JobID            string      `json:"job_id"`
	Position         int         `json:"position"`
	SourceKind       string      `json:"source_kind"` // "local_file", "library_song", "catalog_song"
	SourceRef        string      `json:"source_ref"`
	SourceStorefront string      `json:"source_storefront,omitempty"`
	ISRC             string      `json:"isrc,omitempty"`
	Title            string      `json:"title"`
	ArtistName       string      `json:"artist_name,omitempty"`
	AlbumName        string      `json:"album_name,omitempty"`
	DurationMS       int         `json:"duration_ms,omitempty"`
	Status           ItemStatus  `json:"status"`
	Outcome          ItemOutcome `json:"outcome,omitempty"`
	Reason           string      `json:"reason,omitempty"`
	CloudID          uint32      `json:"cloud_id,omitempty"`
	UniversalID      string      `json:"universal_id,omitempty"`
	TargetCatalogID  string      `json:"target_catalog_id,omitempty"`
	LocalPath        string      `json:"local_path,omitempty"`
	UploadedBytes    int         `json:"uploaded_bytes,omitempty"`
	Format           string      `json:"format,omitempty"`
	Codec            string      `json:"codec,omitempty"`
	PlaylistAppended bool        `json:"playlist_appended,omitempty"`
	Error            string      `json:"error,omitempty"`
	UpdatedAt        time.Time   `json:"updated_at"`
}

// JobDetail is a cloud job together with all of its ordered items.
type JobDetail struct {
	JobSummary
	Items []JobItem `json:"items"`
}

// JobListFilter filters ListJobs queries.
type JobListFilter struct {
	AccountID string
	Status    JobStatus
	Kind      JobKind
	Limit     int
	Offset    int
}

// JobListPage is a paginated list of cloud jobs.
type JobListPage struct {
	Jobs   []JobSummary `json:"jobs"`
	Total  int          `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
}

// CloudTrack is the JSON representation of an MZDaap cloud library track.
type CloudTrack struct {
	CloudID      uint32 `json:"cloud_id"`
	UniversalID  string `json:"universal_id,omitempty"`
	Title        string `json:"title"`
	Artist       string `json:"artist,omitempty"`
	Album        string `json:"album,omitempty"`
	AlbumArtist  string `json:"album_artist,omitempty"`
	Genre        string `json:"genre,omitempty"`
	Year         uint16 `json:"year,omitempty"`
	TrackNumber  uint16 `json:"track_number,omitempty"`
	TrackCount   uint16 `json:"track_count,omitempty"`
	DurationMS   uint32 `json:"duration_ms,omitempty"`
	FileSize     uint32 `json:"file_size,omitempty"`
	Format       string `json:"format,omitempty"`
	SampleRate   uint32 `json:"sample_rate,omitempty"`
	BitRateKbps  uint16 `json:"bit_rate_kbps,omitempty"`
	MatchStatus  uint8  `json:"match_status"`
	Available    uint8  `json:"available"`
	ArtworkToken string `json:"artwork_token,omitempty"`
	AlbumCloudID string `json:"album_cloud_id,omitempty"`
}

// TracksResponse is returned by ListTracks.
type TracksResponse struct {
	AccountID string       `json:"account_id"`
	Revision  uint32       `json:"revision"`
	Tracks    []CloudTrack `json:"tracks"`
}

// TrackEdit is one partial PATCH update sent to EditTracks.
type TrackEdit struct {
	CloudID     uint32  `json:"cloud_id"`
	Title       *string `json:"title,omitempty"`
	Artist      *string `json:"artist,omitempty"`
	Album       *string `json:"album,omitempty"`
	AlbumArtist *string `json:"album_artist,omitempty"`
	Genre       *string `json:"genre,omitempty"`
	Composer    *string `json:"composer,omitempty"`
	Comment     *string `json:"comment,omitempty"`
	Year        *uint16 `json:"year,omitempty"`
	TrackNumber *uint16 `json:"track_number,omitempty"`
	TrackCount  *uint16 `json:"track_count,omitempty"`
	DiscNumber  *uint16 `json:"disc_number,omitempty"`
	DiscCount   *uint16 `json:"disc_count,omitempty"`
	Compilation *bool   `json:"compilation,omitempty"`
	Rating      *uint8  `json:"rating,omitempty"`
}

// EditTracksRequest applies partial metadata edits on a target account.
type EditTracksRequest struct {
	AccountID string      `json:"account_id"`
	Edits     []TrackEdit `json:"edits"`
}

// EditTracksResponse reports the resulting DAAP revision and count of updated tracks.
type EditTracksResponse struct {
	AccountID string `json:"account_id"`
	Revision  uint32 `json:"revision"`
	Updated   int    `json:"updated"`
}

// DeleteTracksRequest deletes tracks from a target account's cloud library.
type DeleteTracksRequest struct {
	AccountID string   `json:"account_id"`
	CloudIDs  []uint32 `json:"cloud_ids"`
	Mode      string   `json:"mode"` // "everywhere" or "honor_user_setting"
}

// DeleteTracksResponse reports the resulting DAAP revision and deleted count.
type DeleteTracksResponse struct {
	AccountID string `json:"account_id"`
	Revision  uint32 `json:"revision"`
	Deleted   int    `json:"deleted"`
}
