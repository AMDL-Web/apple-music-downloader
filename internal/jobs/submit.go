package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/ids"
	"amdl/internal/logging"
	"amdl/internal/wrapper"
)

var ErrQueueFull = errors.New("job queue is full")

// ErrJobNotRetryable is returned by Retry for jobs that are neither failed nor
// cancelled: queued/running jobs are already progressing, and a completed job
// has nothing left to retry.
var ErrJobNotRetryable = errors.New("only failed or cancelled jobs can be retried")

// ErrJobUnreadable refuses a retry of a run whose stored overrides do not
// decode (db.ErrCorruptOverrides): what it would download again is unknown.
var ErrJobUnreadable = errors.New("this download's stored settings cannot be read; remove it and add its link again")

// SubmitBatch validates and adds each url independently. An
// album, an album-track link, a song an album record already lists and a
// playlist (catalog pl. or library p.) become records, and the add queues the
// record's run in the same step when it needs one; any other song without its
// album and an artist become pending adds the resolver reads; a station is a
// one-off run as before. Two URLs of one request that name the same thing are
// refused as duplicate_in_request.
//
// An accepted result carries the record's new run, so a caller can wait for
// it; a record whose run is already active answers duplicate_active with that
// run's id, as before, unless the add wanted more of the album: that is
// accepted, with the run while it is still queued (it takes the new tracks),
// else with none (the picker queues the rest after it). A record with every
// wanted track done answers
// already_downloaded, an add the resolver must read answers pending, and an
// accepted result carries no run when the record waits (a failed slot's
// retry, a full queue the picker drains later).
//
// overrides, when non-nil, becomes the overrides of every record the batch
// adds and of its station runs. Callers validate it
// (DownloadOverrides.ApplyValidated) before submitting.
func (m *Manager) SubmitBatch(ctx context.Context, urls []string, overrides *config.DownloadOverrides) domain.BatchSubmitResponse {
	return m.SubmitBatchWith(ctx, urls, overrides, SubmitOptions{})
}

// SubmitOptions are a batch's choices beyond its overrides.
type SubmitOptions struct {
	// ArtistInclude picks an artist link's albums: domain.ArtistIncludeAll
	// (the default), domain.ArtistIncludeAlbums or
	// domain.ArtistIncludeSingles.
	ArtistInclude string
}

// SubmitBatchWith is SubmitBatch with options.
func (m *Manager) SubmitBatchWith(ctx context.Context, urls []string, overrides *config.DownloadOverrides, opts SubmitOptions) domain.BatchSubmitResponse {
	if opts.ArtistInclude == "" {
		opts.ArtistInclude = domain.ArtistIncludeAll
	}
	results := make([]domain.SubmitResult, len(urls))

	type candidate struct {
		index int
		url   string
		key   string
		valid ValidationResult
	}
	var candidates []candidate
	seenKeys := map[string]bool{}
	validateCtx := wrapper.WithStatusBatch(ctx)
	for i, url := range urls {
		validated, err := m.processor.ValidateRequest(validateCtx, url)
		if err != nil {
			results[i] = validationFailure(url, err)
			continue
		}
		key := canonicalKey(validated.Type, validated.Storefront, validated.ID)
		if seenKeys[key] {
			results[i] = domain.SubmitResult{URL: url, Status: domain.SubmitDuplicateInRequest, Error: &domain.SubmitError{
				Code: domain.SubmitCodeDuplicateInRequest, Message: "an earlier URL in this request names the same download",
			}}
			continue
		}
		seenKeys[key] = true
		if validated.Type == "artist" {
			// Keep URL deduplication on the original link. Resolve the shelf
			// region before taking submitMu, then use the normal pin policy.
			validated.Storefront = m.artistReadStorefront(validateCtx, validated.Storefront)
		}
		candidates = append(candidates, candidate{index: i, url: url, key: key, valid: validated})
	}

	// Serialize adds with Retry and other submits. Each admission below also
	// holds coordMu, so a worker cannot claim a run before its job_queued
	// event and hook.
	m.submitMu.Lock()
	defer m.submitMu.Unlock()

	now := time.Now().UTC()
	queueFull := false
	for _, c := range candidates {
		result := m.submitOne(ctx, c.url, c.key, c.valid, overrides, opts, now, queueFull)
		if result.Status == domain.SubmitQueueFull {
			queueFull = true
		}
		results[c.index] = result
		if result.Status == domain.SubmitAccepted && result.Job != nil {
			logging.FromContext(ctx, m.logger).Info("job queued", "job_id", result.Job.ID, "job_type", result.Job.Type,
				"resource_id", result.Job.ResourceID, "storefront", result.Job.Storefront)
		}
	}

	resp := domain.BatchSubmitResponse{Results: results}
	for _, r := range results {
		if r.Taken() {
			resp.Accepted++
		} else {
			resp.Rejected++
		}
	}
	return resp
}

// submitOne adds one validated URL. Caller holds submitMu.
//
// A record or pending add is pinned to the link's storefront when an account
// serves it, else to none (the default account's); a record added before
// keeps its pin.
func (m *Manager) submitOne(ctx context.Context, url, key string, valid ValidationResult, overrides *config.DownloadOverrides, opts SubmitOptions, now time.Time, queueFull bool) domain.SubmitResult {
	return m.submitOneWithFront(ctx, url, key, valid, overrides, opts, now, queueFull, false)
}

func (m *Manager) submitOneWithFront(ctx context.Context, url, key string, valid ValidationResult, overrides *config.DownloadOverrides, opts SubmitOptions, now time.Time, queueFull, front bool) domain.SubmitResult {
	// A manual add resumes a paused record: the user asked for the download.
	resume := false
	pin := m.pinFor(valid.Storefront)
	addAlb := m.addAlbum
	if front {
		addAlb = m.addAlbumFront
	}
	switch valid.Type {
	case string(domain.ResourceAlbum):
		return addResult(url, domain.ResourceAlbum, valid.ID)(addAlb(ctx, db.AlbumAdd{
			ID: valid.ID, WantedAll: true, Source: domain.SourceManual, Overrides: overrides, Paused: &resume, Storefront: pin, Now: now,
		}, domain.TriggerManual))
	case "song":
		albumID := valid.AlbumID
		if albumID == "" {
			// A song an album record already lists needs no catalog read
			// for its album: it is added there, as an album-track link
			// is, and answers at once.
			held, err := m.store.SongMarks(ctx, []string{valid.ID})
			if err != nil {
				return storeFailure(url, "look up the song's album record", err)
			}
			albumID = held[valid.ID].ID
		}
		if albumID != "" {
			return addResult(url, domain.ResourceAlbum, albumID)(addAlb(ctx, db.AlbumAdd{
				ID: albumID, SongIDs: []string{valid.ID}, Source: domain.SourceManual, Overrides: overrides, Paused: &resume, Storefront: pin, Now: now,
			}, domain.TriggerManual))
		}
		return m.pendingResult(ctx, url, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: valid.ID, Source: domain.SourceManual, Overrides: overrides, Storefront: pin, AddedAt: now})
	case "artist":
		return m.pendingResult(ctx, url, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: valid.ID, Source: domain.SourceManual, Include: opts.ArtistInclude, Overrides: overrides, Storefront: pin, AddedAt: now})
	case string(domain.ResourcePlaylist):
		if pid := applemusic.ParsePlaylistID(valid.ID); pid.IsCatalog() || pid.IsLibrary() {
			return addResult(url, domain.ResourcePlaylist, valid.ID)(m.addPlaylistWithFront(ctx, db.PlaylistAdd{
				ID: valid.ID, Source: domain.SourceManual, Overrides: overrides, Paused: &resume, Storefront: pin, Now: now,
			}, front))
		}
	case string(domain.ResourceMusicVideo):
		return addResult(url, domain.ResourceMusicVideo, valid.ID)(m.addMusicVideoWithFront(ctx, db.MusicVideoAdd{
			ID: valid.ID, Source: domain.SourceManual, Overrides: overrides, Paused: &resume, Storefront: pin, Now: now,
		}, front))
	}
	if queueFull {
		return m.duplicateOrFull(ctx, url, key)
	}
	return m.submitOneOff(ctx, url, key, valid, overrides, now, front)
}

// addResult turns an add's outcome into the URL's submit result.
func addResult(url string, kind domain.ResourceKind, id string) func(AddOutcome, domain.Job, error) domain.SubmitResult {
	return func(outcome AddOutcome, job domain.Job, err error) domain.SubmitResult {
		ref := &domain.ResourceRef{Kind: kind, ID: id}
		var result domain.SubmitResult
		switch {
		case err != nil:
			return storeFailure(url, "add record", err)
		case outcome == AddActive:
			result = duplicateActiveResult(url, job.ID)
		case outcome == AddQueued:
			accepted := job
			result = domain.SubmitResult{URL: url, Status: domain.SubmitAccepted, Job: &accepted}
		case outcome == AddAlreadyDone:
			result = domain.SubmitResult{URL: url, Status: domain.SubmitAlreadyDownloaded}
		default:
			result = domain.SubmitResult{URL: url, Status: domain.SubmitAccepted}
		}
		result.Resource = ref
		return result
	}
}

// pendingResult stores a pending add for the resolver.
func (m *Manager) pendingResult(ctx context.Context, url string, p domain.PendingAdd) domain.SubmitResult {
	stored, err := m.AddPending(ctx, p)
	if err != nil {
		if errors.Is(err, db.ErrPendingStorefrontConflict) {
			return domain.SubmitResult{
				URL:    url,
				Status: domain.SubmitInvalid,
				Error: &domain.SubmitError{
					Code:    domain.SubmitCodePendingStorefrontConflict,
					Message: err.Error(),
				},
			}
		}
		return storeFailure(url, "add pending", err)
	}
	return domain.SubmitResult{URL: url, Status: domain.SubmitPending, PendingID: stored.ID}
}

// addPlaylistWithFront stores a catalog playlist add and queues its run when
// needed; front places the queued run ahead of existing pending jobs.
func (m *Manager) addPlaylistWithFront(ctx context.Context, add db.PlaylistAdd, front bool) (AddOutcome, domain.Job, error) {
	changed := false
	defer func() {
		if changed {
			m.recordChanged(ctx, domain.ResourcePlaylist, add.ID)
		}
	}()
	m.coordMu.Lock()
	defer m.coordMu.Unlock()
	before, err := m.store.GetPlaylist(ctx, add.ID)
	if err != nil && !errors.Is(err, db.ErrRecordNotFound) {
		return "", domain.Job{}, err
	}
	if err == nil {
		reset := db.FileReset{Kind: domain.ResourcePlaylist, ID: add.ID, Now: add.Now}
		if err := m.rearmForAddLocked(ctx, reset, before.Overrides, add.Overrides); err != nil {
			return "", domain.Job{}, err
		}
	}
	if _, err := m.store.AddPlaylist(ctx, add); err != nil {
		return "", domain.Job{}, err
	}
	changed = true
	return m.afterAddWithFrontLocked(ctx, domain.ResourcePlaylist, add.ID, domain.TriggerManual, add.Now, front)
}

// addMusicVideoWithFront stores a catalog music-video add and queues its run
// when needed; front places the queued run ahead of existing pending jobs.
func (m *Manager) addMusicVideoWithFront(ctx context.Context, add db.MusicVideoAdd, front bool) (AddOutcome, domain.Job, error) {
	changed := false
	defer func() {
		if changed {
			m.recordChanged(ctx, domain.ResourceMusicVideo, add.ID)
		}
	}()
	m.coordMu.Lock()
	defer m.coordMu.Unlock()
	if _, err := m.store.AddMusicVideo(ctx, add); err != nil {
		return "", domain.Job{}, err
	}
	changed = true
	if err := m.rearmLocked(ctx, domain.ResourceMusicVideo, add.ID, nil, add.Now); err != nil {
		return "", domain.Job{}, err
	}
	return m.afterAddWithFrontLocked(ctx, domain.ResourceMusicVideo, add.ID, domain.TriggerManual, add.Now, front)
}

// Keep duplicate_active ahead of queue_full, including later batch entries.
// Capacity is exhausted, so only the active ID is needed. Never try a write.
func (m *Manager) duplicateOrFull(ctx context.Context, url, key string) domain.SubmitResult {
	existing, err := m.store.ActiveJobID(ctx, key)
	if err != nil {
		return storeFailure(url, "look up active jobs", err)
	}
	if existing != "" {
		return duplicateActiveResult(url, existing)
	}
	return queueFullResult(url)
}

// submitOneOff queues a station or a library playlist without a record.
// The partial unique index arbitrates duplicates before any events fire.
func (m *Manager) submitOneOff(ctx context.Context, url, key string, valid ValidationResult, overrides *config.DownloadOverrides, now time.Time, front bool) domain.SubmitResult {
	m.coordMu.Lock()
	defer m.coordMu.Unlock()
	if !front {
		m.fillFrontLocked(ctx)
	}
	m.stateMu.Lock()
	full := m.waiting.admitted() >= m.capacity
	m.stateMu.Unlock()
	if full {
		return m.duplicateOrFull(ctx, url, key)
	}
	priority := domain.PriorityManual
	var frontOrder *int64
	if front {
		priority = domain.PriorityNow
		ord, oerr := m.frontOrderLocked(ctx)
		if oerr != nil {
			return storeFailure(url, "compute front queue order", oerr)
		}
		frontOrder = &ord
	}
	job := domain.Job{
		ID: ids.NewID("job"), Input: url, Type: valid.Type, Storefront: valid.Storefront, CanonicalKey: key,
		Overrides: overrides, Status: domain.JobQueued, QueueOrder: frontOrder, CreatedAt: now, UpdatedAt: now,
		Trigger: domain.TriggerManual, Priority: priority,
	}
	if meta, ok := m.initialJobMetadata(ctx, nil, JobMetadataTarget{
		Kind:       valid.Type,
		ID:         valid.ID,
		Storefront: valid.Storefront,
	}); ok {
		applyPreviewToJob(&job, meta)
	}
	order, existing, err := m.store.QueueOneOff(ctx, job)
	if err != nil {
		return storeFailure(url, "create job", err)
	}
	if existing != "" {
		return duplicateActiveResult(url, existing)
	}
	job.QueueOrder = &order
	m.admittedLocked(ctx, job)
	return domain.SubmitResult{URL: url, Status: domain.SubmitAccepted, Job: &job}
}

// Retry is RetryRun without the new run.
func (m *Manager) Retry(ctx context.Context, jobID string) error {
	_, err := m.RetryRun(ctx, jobID)
	return err
}

// RetryRun starts a failed or cancelled run's download again as a new run
// and returns it in Job. For a record run it resumes the record, re-arms its
// failed, given-up and missing slots and queues a run with trigger reset,
// like DownloadRecord: with every wanted track done it queues nothing and
// sets AlreadyDownloaded; with slots left that no run takes now (a full
// queue, which the scheduler fills later, or a catalog miss) it returns
// neither. A run of no record is retried as an add of its link with its
// overrides (submitOne): an album, song or catalog playlist link becomes a
// record or joins its record, a station queues a new one-off run; a full
// queue fails with ErrQueueFull.
// ErrJobNotRetryable refuses a queued, running or completed run,
// ErrJobUnreadable one whose stored overrides do not decode;
// db.ErrDuplicateActive a record or input with an active run.
func (m *Manager) RetryRun(ctx context.Context, jobID string) (RecordDownloadResult, error) {
	m.submitMu.Lock()
	defer m.submitMu.Unlock()

	job, err := m.store.GetJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RecordDownloadResult{}, db.ErrJobNotFound
		}
		if errors.Is(err, db.ErrCorruptOverrides) {
			return RecordDownloadResult{}, ErrJobUnreadable
		}
		return RecordDownloadResult{}, err
	}
	if job.Status != domain.JobFailed && job.Status != domain.JobCancelled {
		return RecordDownloadResult{}, ErrJobNotRetryable
	}
	now := time.Now().UTC()
	if job.ResourceID != "" {
		m.coordMu.Lock()
		defer m.coordMu.Unlock()
		if _, found, err := m.store.ActiveRunID(ctx, job.ResourceKind, job.ResourceID); err != nil {
			return RecordDownloadResult{}, err
		} else if found {
			return RecordDownloadResult{}, db.ErrDuplicateActive
		}
		rec, err := m.recordStatus(ctx, job.ResourceKind, job.ResourceID)
		if err != nil {
			return RecordDownloadResult{}, err
		}
		reset := db.FileReset{Kind: job.ResourceKind, ID: job.ResourceID, Now: now}
		if err := m.rearmFilesLocked(ctx, reset, rec.overrides, rec.resolved && rec.catalog == domain.CatalogOK); err != nil {
			return RecordDownloadResult{}, err
		}
		if err := m.store.SetPaused(ctx, job.ResourceKind, job.ResourceID, false, now); err != nil {
			return RecordDownloadResult{}, err
		}
		outcome, run, err := m.afterAddWithFrontLocked(ctx, job.ResourceKind, job.ResourceID, domain.TriggerReset, now, true)
		switch {
		case err != nil:
			return RecordDownloadResult{}, err
		case outcome == AddAlreadyDone:
			return RecordDownloadResult{AlreadyDownloaded: true}, nil
		case outcome != AddQueued:
			return RecordDownloadResult{}, nil
		}
		logging.FromContext(ctx, m.logger).Info("job retry queued", "job_id", run.ID, "retried_job_id", jobID)
		return RecordDownloadResult{Job: &run}, nil
	}
	if id, err := m.store.ActiveJobID(ctx, job.CanonicalKey); err != nil {
		return RecordDownloadResult{}, err
	} else if id != "" {
		return RecordDownloadResult{}, db.ErrDuplicateActive
	}
	// A run of no record (a 1.x import, a station) is retried as its link
	// would be added now: an album, a song or a catalog playlist becomes a
	// record, or joins the one it has, so what it downloads counts as
	// downloaded; a station is a one-off run again.
	var valid ValidationResult
	key := job.CanonicalKey
	if t, sf, id, ok := ParseCanonicalKey(job.CanonicalKey); ok {
		valid = ValidationResult{Type: t, Storefront: sf, ID: id}
	} else {
		v, err := m.processor.ValidateRequest(ctx, job.Input)
		if err != nil {
			return RecordDownloadResult{}, err
		}
		valid, key = v, canonicalKey(v.Type, v.Storefront, v.ID)
	}
	if job.Title != "" || job.ArtworkURL != "" {
		m.RememberPreview(JobMetadataTarget{
			Kind:       valid.Type,
			ID:         valid.ID,
			Storefront: valid.Storefront,
		}, JobMetadata{
			Storefront:  job.Storefront,
			Title:       job.Title,
			ArtworkURL:  job.ArtworkURL,
			ArtistName:  job.ArtistName,
			ArtistURL:   job.ArtistURL,
			CuratorName: job.CuratorName,
			ReleaseDate: job.ReleaseDate,
			Genre:       job.Genre,
			ArtworkColors: domain.ArtworkColors{
				Bg:    job.ArtworkBgColor,
				Text1: job.ArtworkTextColor1,
				Text2: job.ArtworkTextColor2,
				Text3: job.ArtworkTextColor3,
				Text4: job.ArtworkTextColor4,
			},
		})
	}
	result := m.submitOneWithFront(ctx, job.Input, key, valid, job.Overrides, SubmitOptions{ArtistInclude: domain.ArtistIncludeAll}, now, false, true)
	switch result.Status {
	case domain.SubmitAccepted:
		if result.Job == nil {
			return RecordDownloadResult{}, nil
		}
		logging.FromContext(ctx, m.logger).Info("job retry queued", "job_id", result.Job.ID, "retried_job_id", jobID)
		return RecordDownloadResult{Job: result.Job}, nil
	case domain.SubmitPending:
		return RecordDownloadResult{}, nil
	case domain.SubmitAlreadyDownloaded:
		return RecordDownloadResult{AlreadyDownloaded: true}, nil
	case domain.SubmitQueueFull:
		return RecordDownloadResult{}, ErrQueueFull
	case domain.SubmitDuplicateActive:
		return RecordDownloadResult{}, db.ErrDuplicateActive
	}
	if result.Error != nil {
		return RecordDownloadResult{}, errors.New(result.Error.Message)
	}
	return RecordDownloadResult{}, fmt.Errorf("retry %s: %s", jobID, result.Status)
}

// validationFailure is the result for a URL the processor refused. A
// RequestError is a verdict on the URL (status invalid); any other error is a
// failure of the validator itself (status error), which a retry may not hit.
func validationFailure(url string, err error) domain.SubmitResult {
	var reqErr *RequestError
	if errors.As(err, &reqErr) {
		return domain.SubmitResult{URL: url, Status: domain.SubmitInvalid, Error: reqErr.SubmitError()}
	}
	return domain.SubmitResult{URL: url, Status: domain.SubmitServerError, Error: &domain.SubmitError{
		Code: domain.SubmitCodeInternalError, Message: "validate url: " + err.Error(),
	}}
}

// storeFailure is the result for a URL whose submit failed in the job store:
// status error with store_error, so a client retries instead of dropping it.
func storeFailure(url, op string, err error) domain.SubmitResult {
	return domain.SubmitResult{URL: url, Status: domain.SubmitServerError, Error: &domain.SubmitError{
		Code: domain.SubmitCodeStoreError, Message: op + ": " + err.Error(),
	}}
}

func queueFullResult(url string) domain.SubmitResult {
	return domain.SubmitResult{URL: url, Status: domain.SubmitQueueFull, Error: &domain.SubmitError{
		Code: domain.SubmitCodeQueueFull, Message: ErrQueueFull.Error(),
	}}
}

// duplicateActiveResult is the result for a URL whose download already runs
// in a queued or running job.
func duplicateActiveResult(url, existingJobID string) domain.SubmitResult {
	return domain.SubmitResult{URL: url, Status: domain.SubmitDuplicateActive, ExistingJobID: existingJobID, Error: &domain.SubmitError{
		Code: domain.SubmitCodeDuplicateActive, Message: "an active job already downloads this input",
	}}
}
