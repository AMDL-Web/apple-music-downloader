package domain

import "time"

// MaxCloudUploadFileBytes is the multipart audio limit shared by the client
// file pickers and the server. The Wasm client cannot import the DB service.
const MaxCloudUploadFileBytes int64 = 200 << 20

// MaxCloudUploadBatchFiles limits the number of audio files accepted in a
// single multipart batch upload (e.g. a multi-disc album folder).
const MaxCloudUploadBatchFiles = 200

// CloudQualityMode selects the audio acquisition / upload compliance strategy.
type CloudQualityMode string

const (
	CloudQualityStrictAAC    CloudQualityMode = "strict_aac"
	CloudQualityLosslessALAC CloudQualityMode = "lossless_alac"
	CloudQualityVerbatim     CloudQualityMode = "verbatim"
)

// CloudLocalCopyPolicy controls whether cross-region transfer keeps downloaded files
// in AMDL's local library or removes them after uploading.
type CloudLocalCopyPolicy string

const (
	CloudLocalCopyTempOnly  CloudLocalCopyPolicy = "temp_only"
	CloudLocalCopyKeepLocal CloudLocalCopyPolicy = "keep_local"
)

// CloudCatalogPolicy controls whether cross-region transfer adds playable target-region
// catalog songs directly instead of downloading and uploading from the source region.
type CloudCatalogPolicy string

const (
	CloudCatalogPreferTarget CloudCatalogPolicy = "prefer_target_catalog"
	CloudCatalogForceUpload  CloudCatalogPolicy = "force_upload"
)

// CloudJobKind identifies the workflow type of a cloud job.
type CloudJobKind string

const (
	CloudJobKindUploadFiles   CloudJobKind = "upload_files"
	CloudJobKindUploadLibrary CloudJobKind = "upload_library"
	CloudJobKindTransfer      CloudJobKind = "transfer"
)

// CloudJobStatus is the lifecycle state of a cloud job.
type CloudJobStatus string

const (
	CloudJobQueued    CloudJobStatus = "queued"
	CloudJobRunning   CloudJobStatus = "running"
	CloudJobCompleted CloudJobStatus = "completed"
	CloudJobFailed    CloudJobStatus = "failed"
	CloudJobCancelled CloudJobStatus = "cancelled"
)

// CloudItemStatus is the lifecycle state of one track item inside a cloud job.
type CloudItemStatus string

const (
	CloudItemQueued              CloudItemStatus = "queued"
	CloudItemChecking            CloudItemStatus = "checking"
	CloudItemDownloading         CloudItemStatus = "downloading"
	CloudItemUploading           CloudItemStatus = "uploading"
	CloudItemUploadedUnconfirmed CloudItemStatus = "uploaded_unconfirmed"
	CloudItemCleanupFailed       CloudItemStatus = "cleanup_failed"
	CloudItemCompleted           CloudItemStatus = "completed"
	CloudItemSkipped             CloudItemStatus = "skipped"
	CloudItemFailed              CloudItemStatus = "failed"
	CloudItemCancelled           CloudItemStatus = "cancelled"
)

// CloudItemOutcome classifies the terminal effect of one completed or skipped item.
type CloudItemOutcome string

const (
	CloudOutcomeCatalogAdded   CloudItemOutcome = "catalog_added"
	CloudOutcomeUploaded       CloudItemOutcome = "uploaded"
	CloudOutcomeReusedExisting CloudItemOutcome = "reused_existing"
	CloudOutcomeSkipped        CloudItemOutcome = "skipped"
)

// CloudMetadataOverride optionally overrides probed tags on uploaded audio files.
type CloudMetadataOverride struct {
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

// CloudLibraryUploadSource selects tracks from AMDL's local library database.
type CloudLibraryUploadSource struct {
	Kind    string   `json:"kind"` // "albums" or "playlists"
	ID      string   `json:"id"`
	SongIDs []string `json:"song_ids,omitempty"`
}

// CloudUploadRequest starts an upload job from local files or AMDL's local library.
type CloudUploadRequest struct {
	AccountID             string                    `json:"account_id"`
	Paths                 []string                  `json:"paths,omitempty"`
	Library               *CloudLibraryUploadSource `json:"library,omitempty"`
	ArtworkPath           string                    `json:"artwork_path,omitempty"`
	Quality               CloudQualityMode          `json:"quality,omitempty"`
	StrictMP4Padding      *bool                     `json:"strict_mp4_padding,omitempty"`
	AllowDuplicate        bool                      `json:"allow_duplicate,omitempty"`
	Metadata              *CloudMetadataOverride    `json:"metadata,omitempty"`
	DisplayName           string                    `json:"-"`
	DisplayNames          []string                  `json:"-"`
	JobTitle              string                    `json:"-"`
	ItemMetadata          []*CloudMetadataOverride  `json:"-"`
	ArtworkFallback       bool                      `json:"-"`
	CleanupPathsAfterDone bool                      `json:"-"`
}

// CloudUploadCheckRequest checks whether local files (by SHA-256 hex digest)
// or a local library record already exist in an account's cloud upload ledger.
type CloudUploadCheckRequest struct {
	AccountID  string                    `json:"account_id"`
	FileSHA256 []string                  `json:"file_sha256,omitempty"`
	Library    *CloudLibraryUploadSource `json:"library,omitempty"`
}

// CloudUploadDuplicate identifies one file or song already present in the cloud ledger.
type CloudUploadDuplicate struct {
	Key         string `json:"key"`
	CloudID     uint32 `json:"cloud_id"`
	UniversalID string `json:"universal_id,omitempty"`
	Title       string `json:"title,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
}

// CloudUploadCheckResponse reports how many items were inspected and which ones
// already exist in the target account's cloud upload ledger.
type CloudUploadCheckResponse struct {
	AccountID  string                 `json:"account_id"`
	Total      int                    `json:"total"`
	Duplicates []CloudUploadDuplicate `json:"duplicates"`
}

// CloudTransferRequest previews or starts an A->B cross-region transfer job.
type CloudTransferRequest struct {
	AccountID          string               `json:"account_id"`
	URL                string               `json:"url"`
	Quality            CloudQualityMode     `json:"quality,omitempty"`
	LocalCopy          CloudLocalCopyPolicy `json:"local_copy,omitempty"`
	CatalogPolicy      CloudCatalogPolicy   `json:"catalog_policy,omitempty"`
	TargetPlaylistID   string               `json:"target_playlist_id,omitempty"`
	CreatePlaylistName string               `json:"create_playlist_name,omitempty"`
	AllowDuplicate     bool                 `json:"allow_duplicate,omitempty"`
}

// CloudTransferPreviewSummary counts planned actions across all tracks in a preview.
type CloudTransferPreviewSummary struct {
	Total         int `json:"total"`
	CatalogAdd    int `json:"catalog_add"`
	Upload        int `json:"upload"`
	ReuseExisting int `json:"reuse_existing"`
	LocalReuse    int `json:"local_reuse"`
	Unavailable   int `json:"unavailable"`
}

// CloudTransferPreviewItem describes the dry-run plan for one source track.
type CloudTransferPreviewItem struct {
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

// CloudTransferPreview is the read-only dry-run plan returned by PreviewTransfer.
type CloudTransferPreview struct {
	AccountID        string                      `json:"account_id"`
	TargetStorefront string                      `json:"target_storefront"`
	SourceURL        string                      `json:"source_url"`
	SourceStorefront string                      `json:"source_storefront"`
	SourceAccountID  string                      `json:"source_account_id,omitempty"`
	Title            string                      `json:"title"`
	ArtistName       string                      `json:"artist_name,omitempty"`
	ArtworkURL       string                      `json:"artwork_url,omitempty"`
	Quality          CloudQualityMode            `json:"quality"`
	LocalCopy        CloudLocalCopyPolicy        `json:"local_copy"`
	CatalogPolicy    CloudCatalogPolicy          `json:"catalog_policy"`
	Warnings         []string                    `json:"warnings"`
	Summary          CloudTransferPreviewSummary `json:"summary"`
	Items            []CloudTransferPreviewItem  `json:"items"`
}

// CloudJobOptions stores the normalized options for a cloud job.
type CloudJobOptions struct {
	Quality            CloudQualityMode     `json:"quality,omitempty"`
	LocalCopy          CloudLocalCopyPolicy `json:"local_copy,omitempty"`
	CatalogPolicy      CloudCatalogPolicy   `json:"catalog_policy,omitempty"`
	StrictMP4Padding   *bool                `json:"strict_mp4_padding,omitempty"`
	AllowDuplicate     bool                 `json:"allow_duplicate,omitempty"`
	TargetPlaylistID   string               `json:"target_playlist_id,omitempty"`
	CreatePlaylistName string               `json:"create_playlist_name,omitempty"`
}

// CloudJobSummary is one cloud job without its per-item list.
type CloudJobSummary struct {
	ID                 string          `json:"id"`
	Kind               CloudJobKind    `json:"kind"`
	AccountID          string          `json:"account_id"`
	TargetStorefront   string          `json:"target_storefront"`
	SourceURL          string          `json:"source_url,omitempty"`
	SourceStorefront   string          `json:"source_storefront,omitempty"`
	Title              string          `json:"title"`
	ArtistName         string          `json:"artist_name,omitempty"`
	ArtworkURL         string          `json:"artwork_url,omitempty"`
	Options            CloudJobOptions `json:"options"`
	ResolvedPlaylistID string          `json:"resolved_playlist_id,omitempty"`
	Status             CloudJobStatus  `json:"status"`
	TotalItems         int             `json:"total_items"`
	CompletedItems     int             `json:"completed_items"`
	UploadedItems      int             `json:"uploaded_items"`
	CatalogAddedItems  int             `json:"catalog_added_items"`
	ReusedItems        int             `json:"reused_items"`
	SkippedItems       int             `json:"skipped_items"`
	FailedItems        int             `json:"failed_items"`
	Error              string          `json:"error,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
	StartedAt          *time.Time      `json:"started_at,omitempty"`
	FinishedAt         *time.Time      `json:"finished_at,omitempty"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

// CloudJobItem is one track inside a cloud upload or transfer job.
type CloudJobItem struct {
	DedupeKey        string           `json:"-"`
	ID               string           `json:"id"`
	JobID            string           `json:"job_id"`
	Position         int              `json:"position"`
	SourceKind       string           `json:"source_kind"` // "local_file", "library_song", "catalog_song"
	SourceRef        string           `json:"source_ref"`
	SourceStorefront string           `json:"source_storefront,omitempty"`
	ISRC             string           `json:"isrc,omitempty"`
	Title            string           `json:"title"`
	ArtistName       string           `json:"artist_name,omitempty"`
	AlbumName        string           `json:"album_name,omitempty"`
	DurationMS       int              `json:"duration_ms,omitempty"`
	Status           CloudItemStatus  `json:"status"`
	Outcome          CloudItemOutcome `json:"outcome,omitempty"`
	Reason           string           `json:"reason,omitempty"`
	CloudID          uint32           `json:"cloud_id,omitempty"`
	UniversalID      string           `json:"universal_id,omitempty"`
	TargetCatalogID  string           `json:"target_catalog_id,omitempty"`
	LocalPath        string           `json:"local_path,omitempty"`
	UploadedBytes    int              `json:"uploaded_bytes,omitempty"`
	Format           string           `json:"format,omitempty"`
	Codec            string           `json:"codec,omitempty"`
	PlaylistAppended bool             `json:"playlist_appended,omitempty"`
	Error            string           `json:"error,omitempty"`
	UpdatedAt        time.Time        `json:"updated_at"`
}

// JobSummary preserves the embedded field name of cloudupload.JobDetail.
type JobSummary = CloudJobSummary

// CloudJobDetail is a cloud job together with all of its ordered items.
type CloudJobDetail struct {
	JobSummary
	Items []CloudJobItem `json:"items"`
}

// CloudJobListFilter filters ListJobs queries.
type CloudJobListFilter struct {
	AccountID string
	Status    CloudJobStatus
	Kind      CloudJobKind
	Limit     int
	Offset    int
}

// CloudJobListPage is a paginated list of cloud jobs.
type CloudJobListPage struct {
	Jobs   []CloudJobSummary `json:"jobs"`
	Total  int               `json:"total"`
	Limit  int               `json:"limit"`
	Offset int               `json:"offset"`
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
	Composer     string `json:"composer,omitempty"`
	Comment      string `json:"comment,omitempty"`
	Year         uint16 `json:"year,omitempty"`
	TrackNumber  uint16 `json:"track_number,omitempty"`
	TrackCount   uint16 `json:"track_count,omitempty"`
	DiscNumber   uint16 `json:"disc_number,omitempty"`
	DiscCount    uint16 `json:"disc_count,omitempty"`
	Compilation  bool   `json:"compilation,omitempty"`
	Rating       uint8  `json:"rating,omitempty"`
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

// CloudTracksResponse is returned by ListTracks.
type CloudTracksResponse struct {
	AccountID string       `json:"account_id"`
	Revision  uint32       `json:"revision"`
	Tracks    []CloudTrack `json:"tracks"`
}

// CloudTrackEdit is one partial PATCH update sent to EditTracks.
type CloudTrackEdit struct {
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

// CloudEditTracksRequest applies partial metadata edits on a target account.
type CloudEditTracksRequest struct {
	AccountID string           `json:"account_id"`
	Edits     []CloudTrackEdit `json:"edits"`
}

// CloudEditTracksResponse reports the resulting DAAP revision and count of updated tracks.
type CloudEditTracksResponse struct {
	AccountID string `json:"account_id"`
	Revision  uint32 `json:"revision"`
	Updated   int    `json:"updated"`
}

// CloudDeleteTracksRequest deletes tracks from a target account's cloud library.
type CloudDeleteTracksRequest struct {
	AccountID string   `json:"account_id"`
	CloudIDs  []uint32 `json:"cloud_ids"`
	Mode      string   `json:"mode"` // "everywhere" or "honor_user_setting"
}

// CloudDeleteTracksResponse reports the resulting DAAP revision and deleted count.
type CloudDeleteTracksResponse struct {
	AccountID string `json:"account_id"`
	Revision  uint32 `json:"revision"`
	Deleted   int    `json:"deleted"`
}
