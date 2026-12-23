// Package cloudupload manages Apple Music iCloud Music Library uploads,
// cross-region A->B transfer workflows, durable dedupe ledgers, and
// per-account cloud library track management.
package cloudupload

import (
	"amdl/internal/cloudupload/model"
	"context"
	"errors"
	"log/slog"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/usertoken"

	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

// MaxUploadFileBytes is the streaming upload limit enforced for HTTP multipart
// uploads (matching Apple's 200 MiB per-song limit).
const MaxUploadFileBytes int64 = 200 << 20

// MaxArtworkDimension is the maximum width/height for normalized PNG artwork.
const MaxArtworkDimension = 1200

// Re-export the wire contract for service consumers.
type (
	QualityMode            = model.QualityMode
	LocalCopyPolicy        = model.LocalCopyPolicy
	CatalogPolicy          = model.CatalogPolicy
	JobKind                = model.JobKind
	JobStatus              = model.JobStatus
	ItemStatus             = model.ItemStatus
	ItemOutcome            = model.ItemOutcome
	MetadataOverride       = model.MetadataOverride
	LibraryUploadSource    = model.LibraryUploadSource
	UploadRequest          = model.UploadRequest
	TransferRequest        = model.TransferRequest
	TransferPreviewSummary = model.TransferPreviewSummary
	TransferPreviewItem    = model.TransferPreviewItem
	TransferPreview        = model.TransferPreview
	JobOptions             = model.JobOptions
	JobSummary             = model.JobSummary
	JobItem                = model.JobItem
	JobDetail              = model.JobDetail
	JobListFilter          = model.JobListFilter
	JobListPage            = model.JobListPage
	CloudTrack             = model.CloudTrack
	TracksResponse         = model.TracksResponse
	TrackEdit              = model.TrackEdit
	EditTracksRequest      = model.EditTracksRequest
	EditTracksResponse     = model.EditTracksResponse
	DeleteTracksRequest    = model.DeleteTracksRequest
	DeleteTracksResponse   = model.DeleteTracksResponse
)

const (
	QualityStrictAAC        = model.QualityStrictAAC
	QualityLosslessALAC     = model.QualityLosslessALAC
	QualityVerbatim         = model.QualityVerbatim
	LocalCopyTempOnly       = model.LocalCopyTempOnly
	LocalCopyKeepLocal      = model.LocalCopyKeepLocal
	CatalogPreferTarget     = model.CatalogPreferTarget
	CatalogForceUpload      = model.CatalogForceUpload
	JobKindUploadFiles      = model.JobKindUploadFiles
	JobKindUploadLibrary    = model.JobKindUploadLibrary
	JobKindTransfer         = model.JobKindTransfer
	JobQueued               = model.JobQueued
	JobRunning              = model.JobRunning
	JobCompleted            = model.JobCompleted
	JobFailed               = model.JobFailed
	JobCancelled            = model.JobCancelled
	ItemQueued              = model.ItemQueued
	ItemChecking            = model.ItemChecking
	ItemDownloading         = model.ItemDownloading
	ItemUploading           = model.ItemUploading
	ItemUploadedUnconfirmed = model.ItemUploadedUnconfirmed
	ItemCleanupFailed       = model.ItemCleanupFailed
	ItemCompleted           = model.ItemCompleted
	ItemSkipped             = model.ItemSkipped
	ItemFailed              = model.ItemFailed
	ItemCancelled           = model.ItemCancelled
	OutcomeCatalogAdded     = model.OutcomeCatalogAdded
	OutcomeUploaded         = model.OutcomeUploaded
	OutcomeReusedExisting   = model.OutcomeReusedExisting
	OutcomeSkipped          = model.OutcomeSkipped
)

// Sentinel errors returned by Service and mapped by the HTTP API layer.
var (
	ErrNotImplemented       = errors.New("cloudupload: not implemented")
	ErrInvalidRequest       = errors.New("cloudupload: invalid request")
	ErrAccountNotFound      = errors.New("cloudupload: account not found")
	ErrAccountUnavailable   = errors.New("cloudupload: account unavailable for cloud library")
	ErrManualTokenForbidden = errors.New("cloudupload: manual media-user-token cannot be used for cloud library writes")
	ErrJobNotFound          = errors.New("cloudupload: job not found")
	ErrJobNotCancellable    = errors.New("cloudupload: job is not queued or running")
	ErrJobNotRetryable      = errors.New("cloudupload: job has no retryable items")
	ErrJobActive            = errors.New("cloudupload: job is still active")
	ErrFileTooLarge         = errors.New("cloudupload: upload exceeds 200 MiB limit")
	ErrUnsupportedFormat    = errors.New("cloudupload: unsupported audio format or codec")
	ErrNoSourceAccount      = errors.New("cloudupload: no active account serves source storefront")
)

// CloudClient is the subset of *cloudlibrary.Client used by Service.
type CloudClient interface {
	Upload(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error)
	ListTracks(ctx context.Context) ([]cloudlibrary.TrackItem, uint32, error)
	ListTracksDelta(ctx context.Context, sinceRevision uint32) (cloudlibrary.TrackDelta, error)
	EditTracks(ctx context.Context, edits []cloudlibrary.TrackEdit) (uint32, error)
	DeleteTracks(ctx context.Context, cloudIDs []uint32, mode cloudlibrary.DeleteMode) (uint32, error)
}

// CloudClientProvider resolves a native CloudClient for an exact account ID
// pinned to a persisted 16-char uppercase hex persistentLibraryID.
type CloudClientProvider interface {
	CloudLibrary(accountID, persistentLibraryID string) (CloudClient, error)
}

// AccountResolver lists AMDL's configured Apple Music accounts.
type AccountResolver interface {
	List(ctx context.Context) ([]domain.Account, error)
}

// NativeTokenResolver returns a native (SourceWrapper) media-user-token for an
// exact account ID, rejecting manual token overrides to prevent split-brain writes.
type NativeTokenResolver interface {
	NativeAccountToken(ctx context.Context, accountID string) (usertoken.Token, error)
}

// CatalogClient covers catalog lookups, cover fetches, and authenticated AMP
// library / playlist mutations.
type CatalogClient interface {
	SongMetadata(ctx context.Context, storefront, songID string) (applemusic.Song, error)
	SongsByISRC(ctx context.Context, storefront, isrc string) ([]applemusic.Song, error)
	Album(ctx context.Context, storefront, albumID string) (applemusic.Collection, error)
	Playlist(ctx context.Context, storefront, playlistID, mediaUserToken string) (applemusic.Collection, error)
	FetchCover(ctx context.Context, artworkURLs []string, format, size string) ([]byte, error)
	AddToLibrary(ctx context.Context, mediaUserToken, resourceType, catalogID string) (string, error)
	CreatePlaylist(ctx context.Context, mediaUserToken, name, description string) (library.Item, error)
	AddPlaylistTracks(ctx context.Context, mediaUserToken, playlistID string, trackIDs []string) error
	AllPlaylistTracks(ctx context.Context, mediaUserToken, playlistID string) ([]string, error)
}

// FetchSongRequest configures an isolated temp-dir song download (temp_only)
// without touching local library records, hooks, or DownloadsDir output locks.
type FetchSongRequest struct {
	Storefront string
	Song       applemusic.Song
	Codec      string // "aac" or "alac"
	Dir        string
}

// FetchSongResult reports the temporary file produced by FetchSongToDir.
type FetchSongResult struct {
	Path        string
	Codec       string
	Format      cloudlibrary.AudioFormat
	SampleRate  int
	BitRateKbps int
}

// MediaFetcher downloads a single track into an isolated temporary directory.
type MediaFetcher interface {
	FetchSongToDir(ctx context.Context, req FetchSongRequest) (FetchSongResult, error)
}

// LocalSongRequest asks the local library bridge to ensure a song exists in
// AMDL's local library with the requested codec without clobbering existing
// record overrides.
type LocalSongRequest struct {
	Storefront string
	Song       applemusic.Song
	Codec      string
}

// LocalSongResult reports either a usable local file path or that the caller
// should gracefully fall back to temp_only (for example when an existing album
// record's main slot is not done yet).
type LocalSongResult struct {
	Path             string
	ReusedExisting   bool
	FallbackTempOnly bool
	FallbackReason   string
}

// LocalLibraryBridge integrates keep_local transfers with AMDL's local library.
type LocalLibraryBridge interface {
	EnsureLocalSong(ctx context.Context, req LocalSongRequest) (LocalSongResult, error)
}

// AppleLibraryRefresher triggers a background incremental Apple library sync
// after cloud writes complete.
type AppleLibraryRefresher interface {
	TriggerIncremental(ctx context.Context, accountID string)
}

// Deps supplies all collaborators for Service.
type Deps struct {
	Store        *db.Store
	Hub          *events.Hub
	Accounts     AccountResolver
	CloudClients CloudClientProvider
	Tokens       NativeTokenResolver
	Catalog      CatalogClient
	Media        MediaFetcher
	LocalLibrary LocalLibraryBridge
	AppleLibrary AppleLibraryRefresher
	TempDir      func() string
	Logger       *slog.Logger
}
