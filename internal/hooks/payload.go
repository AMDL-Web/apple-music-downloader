package hooks

import (
	"path/filepath"
	"sort"
	"time"

	"amdl/internal/domain"
)

// System operational hook event names (emitted outside download jobs with
// Payload.System populated and empty job_id on hook_* audit rows).
const (
	EventAccountAuthFailed = "account_auth_failed"
	EventLibrarySyncFailed = "library_sync_failed"
	EventDiskCheckIssues   = "disk_check_issues"
)

// IsSystemEvent reports whether event is a non-job operational alert event.
func IsSystemEvent(event string) bool {
	switch event {
	case EventAccountAuthFailed, EventLibrarySyncFailed, EventDiskCheckIssues:
		return true
	default:
		return false
	}
}

type Payload struct {
	Event     string     `json:"event"`
	Timestamp string     `json:"timestamp"`
	Job       JobPayload `json:"job"`
	// Resource is the record the run downloads for; absent for a station
	// run and for imported 1.x history without a record.
	Resource *ResourcePayload `json:"resource,omitempty"`
	// OutputDirs lists the unique, sorted absolute parent directories of
	// completed items that have an output path. Absent when no item completed
	// with a path (including job_queued).
	OutputDirs []string      `json:"output_dirs,omitempty"`
	Items      []ItemPayload `json:"items,omitempty"`
	// CoalescedCount is set on debounced library-refresh batches to indicate
	// how many finished jobs were merged into this single delivery.
	CoalescedCount int `json:"coalesced_count,omitempty"`
	// System carries structured details for non-job operational events
	// (account_auth_failed, library_sync_failed, disk_check_issues).
	System *SystemPayload `json:"system,omitempty"`
}

// SystemPayload holds details for one non-job operational hook event.
type SystemPayload struct {
	Account     *AccountAlertPayload     `json:"account,omitempty"`
	LibrarySync *LibrarySyncAlertPayload `json:"library_sync,omitempty"`
	DiskCheck   *DiskCheckAlertPayload   `json:"disk_check,omitempty"`
}

// AccountAlertPayload describes an account session expiry or 10-device limit.
type AccountAlertPayload struct {
	AccountID          string `json:"account_id"`
	AccountName        string `json:"account_name,omitempty"`
	Region             string `json:"region,omitempty"`
	Reason             string `json:"reason"`
	NeedsLogin         bool   `json:"needs_login,omitempty"`
	DeviceLimitReached bool   `json:"device_limit_reached,omitempty"`
}

// LibrarySyncAlertPayload describes a failed library sync pass for one account.
type LibrarySyncAlertPayload struct {
	AccountID   string `json:"account_id"`
	AccountName string `json:"account_name,omitempty"`
	Region      string `json:"region,omitempty"`
	Error       string `json:"error"`
}

// DiskCheckAlertPayload describes missing files or an aborted disk check.
type DiskCheckAlertPayload struct {
	CheckID       string `json:"check_id,omitempty"`
	Trigger       string `json:"trigger,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Checked       int    `json:"checked"`
	Missing       int    `json:"missing"`
	AbortedReason string `json:"aborted_reason,omitempty"`
}

// ResourcePayload is the run's record as hooks see it, read when the hook
// is dispatched. Authoritative catalog fields come from the stored album or
// playlist record; fields unavailable for a record kind are omitted.
type ResourcePayload struct {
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

// TrackMeta carries authoritative album-track metadata from the stored tracks
// table for one song_id. Only populated for album runs where tracks exist in
// SQLite; playlist and station runs omit these fields.
type TrackMeta struct {
	ISRC        string
	DiscNumber  int
	TrackNumber int
}

// RunContext is what a dispatch knows of a run beyond its row.
type RunContext struct {
	Resource *ResourcePayload
	// TrackMeta maps a track's Apple Music song_id (JobItem.AdamID) to its
	// authoritative album-track metadata (ISRC, disc/track numbers).
	TrackMeta map[string]TrackMeta
	// WantedAll is false for an album record whose tracks were added one by
	// one; such runs also match the job type song.
	WantedAll bool
	// WillRetry is set on a failed run whose every failed slot waits for an
	// automatic retry. Notification presets skip such a job_failed.
	WillRetry bool
}

// JobPayload is the job as hooks see it. The counters have the meaning of the
// API's job counters (docs/architecture.md section 3.2): disjoint, and always
// present.
type JobPayload struct {
	ID         string `json:"id"`
	Input      string `json:"input"`
	Type       string `json:"type"`
	Storefront string `json:"storefront,omitempty"`
	// Title and ArtistName are the job's name and artist as the queue shows
	// them, absent until its link resolves (always for job_queued).
	Title          string `json:"title,omitempty"`
	ArtistName     string `json:"artist_name,omitempty"`
	Status         string `json:"status"`
	TotalItems     int    `json:"total_items"`
	CompletedItems int    `json:"completed_items"`
	SkippedItems   int    `json:"skipped_items"`
	FailedItems    int    `json:"failed_items"`
	CancelledItems int    `json:"cancelled_items"`
	Error          string `json:"error,omitempty"`
	// Trigger is what started the run: manual, library_sync, artist, retry,
	// reset or import_1x.
	Trigger string `json:"trigger,omitempty"`
	// WillRetry is RunContext.WillRetry.
	WillRetry  bool       `json:"will_retry"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// ItemPayload is one track as hooks see it. OutputPath is absolute.
type ItemPayload struct {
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

func jobPayload(job domain.Job) JobPayload {
	return JobPayload{
		ID: job.ID, Input: job.Input, Type: job.Type, Storefront: job.Storefront,
		Title: job.Title, ArtistName: job.ArtistName,
		Status: string(job.Status), TotalItems: job.TotalItems,
		CompletedItems: job.CompletedItems, SkippedItems: job.SkippedItems,
		FailedItems: job.FailedItems, CancelledItems: job.CancelledItems,
		Error: job.Error, Trigger: string(job.Trigger), StartedAt: job.StartedAt, FinishedAt: job.FinishedAt,
	}
}

func cloneCodecFallback(cf *domain.CodecFallback) *domain.CodecFallback {
	if cf == nil {
		return nil
	}
	cp := *cf
	return &cp
}

// BuildPayload constructs a job hook Payload from a job, its items, and its
// run context. Shared by live dispatch and reconstructed payload inspection /
// webhook replay.
func BuildPayload(event string, job domain.Job, items []domain.JobItem, run RunContext) Payload {
	itemList, outputDirs := itemPayloads(items, run.TrackMeta)
	p := Payload{
		Event:      event,
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Job:        jobPayload(job),
		Resource:   run.Resource,
		OutputDirs: outputDirs,
		Items:      itemList,
	}
	p.Job.WillRetry = run.WillRetry && event == string(domain.EventJobFailed)
	return p
}

func itemPayloads(items []domain.JobItem, trackMeta map[string]TrackMeta) ([]ItemPayload, []string) {
	out := make([]ItemPayload, 0, len(items))
	dirSet := map[string]struct{}{}
	for _, item := range items {
		absPath := domain.AbsolutePath(item.OutputPath)
		p := ItemPayload{
			ID:            item.ID,
			AdamID:        item.AdamID,
			DurationMS:    item.DurationMS,
			Title:         item.Title,
			Artist:        item.Artist,
			Album:         item.Album,
			Status:        string(item.Status),
			Codec:         item.Codec,
			BitDepth:      item.BitDepth,
			SampleRate:    item.SampleRate,
			Bitrate:       item.Bitrate,
			FileSize:      item.FileSize,
			LyricsStatus:  string(item.LyricsStatus),
			Slot:          item.Slot,
			OutputPath:    absPath,
			ALACDamage:    item.ALACDamage.Clone(),
			CodecFallback: cloneCodecFallback(item.CodecFallback),
			Error:         item.Error,
		}
		if item.AdamID != "" && len(trackMeta) > 0 {
			if tm, ok := trackMeta[item.AdamID]; ok {
				p.ISRC = tm.ISRC
				p.DiscNumber = tm.DiscNumber
				p.TrackNumber = tm.TrackNumber
			}
		}
		out = append(out, p)
		if item.Status == domain.ItemCompleted && absPath != "" {
			dir := filepath.Dir(absPath)
			if dir != "" && dir != "." {
				dirSet[dir] = struct{}{}
			}
		}
	}
	var dirs []string
	if len(dirSet) > 0 {
		dirs = make([]string, 0, len(dirSet))
		for d := range dirSet {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
	}
	return out, dirs
}
