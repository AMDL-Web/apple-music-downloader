package jobs

import (
	"context"
	"strings"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/limits"
)

// JobMetadata is the display metadata prefetched for a queued run before a
// worker claims it.
type JobMetadata = db.JobPreviewMetadata

// JobMetadataTarget names the Apple Music resource a queued job will download.
type JobMetadataTarget struct {
	Kind       string
	ID         string
	Storefront string
}

// JobMetadataCatalog is an optional extension of Catalog that fetches basic
// display metadata (title, artist/curator, artwork, palette) for queued jobs
// before a worker claims them.
type JobMetadataCatalog interface {
	JobMetadata(ctx context.Context, target JobMetadataTarget) (JobMetadata, error)
}

// JobMetadataBatchCatalog is an optional extension of JobMetadataCatalog that
// fetches display metadata for multiple queued albums in one storefront in
// batched catalog requests.
type JobMetadataBatchCatalog interface {
	AlbumMetadataBatch(ctx context.Context, storefront string, albumIDs []string) (map[string]JobMetadata, error)
}

// CachedJobMetadataCatalog is an optional extension of Catalog that returns
// already-warm in-memory display metadata without performing network I/O.
type CachedJobMetadataCatalog interface {
	CachedJobMetadata(target JobMetadataTarget) (JobMetadata, bool)
}

func (m *Manager) cachedJobMetadata(target JobMetadataTarget) (JobMetadata, bool) {
	if target.ID == "" || target.Kind == "" {
		return JobMetadata{}, false
	}
	target.Storefront = strings.ToLower(strings.TrimSpace(target.Storefront))
	var (
		out JobMetadata
		hit bool
	)
	if meta, ok := m.previewCache.get(target, time.Now().UTC()); ok {
		out, hit = meta, true
	}
	if catalog := m.catalogReads(); catalog != nil {
		if cc, ok := catalog.(CachedJobMetadataCatalog); ok {
			if meta, ok := cc.CachedJobMetadata(target); ok && previewMetadataUseful(meta) {
				if !hit {
					out, hit = meta, true
				} else {
					mergeJobMetadata(&out, meta)
				}
			}
		}
	}
	return out, hit && previewMetadataUseful(out)
}

// initialJobMetadata resolves zero-network display metadata for a brand-new job
// from the three authoritative local sources in order:
//  1. Existing record metadata (albums / playlists / music_videos)
//  2. In-process browse & catalog preview cache (search, album/artist/playlist
//     views, link lookup, recognition, warm catalog cache)
//  3. Persisted SQLite Apple Music library cache (apple_library_items)
func (m *Manager) initialJobMetadata(ctx context.Context, recPreview *JobMetadata, target JobMetadataTarget) (JobMetadata, bool) {
	var (
		out JobMetadata
		hit bool
	)
	if recPreview != nil && previewMetadataUseful(*recPreview) {
		out, hit = *recPreview, true
	}
	if !hit || out.Title == "" || out.ArtworkURL == "" || (recPreview == nil && out.ArtworkColors.Bg == "") {
		if meta, ok := m.cachedJobMetadata(target); ok {
			if !hit {
				out, hit = meta, true
			} else {
				mergeJobMetadata(&out, meta)
			}
		}
	}
	if (!hit || out.Title == "" || out.ArtworkURL == "") && m.store != nil && target.ID != "" {
		if meta, ok, err := m.store.AppleLibraryPreviewMetadata(ctx, domain.ResourceKind(target.Kind), target.ID, target.Storefront); err == nil && ok {
			if !hit {
				out, hit = meta, true
			} else {
				mergeJobMetadata(&out, meta)
			}
		}
	}
	return out, hit && previewMetadataUseful(out)
}

const (
	prefetchBatchLimit   = 24
	prefetchItemTimeout  = 15 * time.Second
	prefetchBatchTimeout = 20 * time.Second
)

func applyPreviewToJob(job *domain.Job, meta db.JobPreviewMetadata) {
	if job.Storefront == "" && meta.Storefront != "" {
		job.Storefront = meta.Storefront
	}
	if meta.Title != "" {
		job.Title = meta.Title
	}
	if meta.ArtworkURL != "" {
		job.ArtworkURL = meta.ArtworkURL
	}
	if meta.ArtistName != "" {
		job.ArtistName = meta.ArtistName
	}
	if meta.ArtistURL != "" {
		job.ArtistURL = meta.ArtistURL
	}
	if meta.CuratorName != "" {
		job.CuratorName = meta.CuratorName
	}
	if meta.ReleaseDate != "" {
		job.ReleaseDate = meta.ReleaseDate
	}
	if meta.Genre != "" {
		job.Genre = meta.Genre
	}
	if meta.ArtworkColors.Bg != "" {
		job.ArtworkBgColor = meta.ArtworkColors.Bg
	}
	if meta.ArtworkColors.Text1 != "" {
		job.ArtworkTextColor1 = meta.ArtworkColors.Text1
	}
	if meta.ArtworkColors.Text2 != "" {
		job.ArtworkTextColor2 = meta.ArtworkColors.Text2
	}
	if meta.ArtworkColors.Text3 != "" {
		job.ArtworkTextColor3 = meta.ArtworkColors.Text3
	}
	if meta.ArtworkColors.Text4 != "" {
		job.ArtworkTextColor4 = meta.ArtworkColors.Text4
	}
}

// prefetcher fills basic display metadata (title, artist/curator, artwork and
// palette) on queued jobs so the queue does not sit showing raw Apple Music
// URLs while workers are busy. It runs on its own goroutine from Start until
// ctx ends, woken by new queued jobs, recovery and SetCatalog.
func (m *Manager) prefetcher(ctx context.Context) {
	for {
		wake := m.prefetchWake.wait()
		if ctx.Err() != nil {
			return
		}
		if m.prefetchQueued(ctx) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

type prefetchEntry struct {
	job    domain.Job
	target JobMetadataTarget
}

// prefetchQueued prefetches display metadata for up to prefetchBatchLimit
// untried queued jobs in claim order. It reports true when more untried queued
// jobs remain and the caller should immediately run another pass.
func (m *Manager) prefetchQueued(ctx context.Context) bool {
	// Untagged requests outrank every download. Queue previews are
	// speculative; a run joining a shared catalog read promotes it.
	ctx = limits.WithPriority(ctx, limits.BackgroundPriority)
	catalog := m.catalogReads()
	metaCatalog, ok := catalog.(JobMetadataCatalog)
	if !ok {
		return false
	}
	// Read after any in-flight SubmitBatch/Retry/RecoverUnfinished finishes
	// inserting its batch so multi-album submissions are seen together and
	// fetched in one AlbumMetadataBatch request.
	m.submitMu.Lock()
	queued, err := m.store.ListQueuedJobsWithoutTitle(ctx, 0)
	m.submitMu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Debug("list queued jobs for metadata prefetch", "error", err)
		}
		return false
	}
	todo, more := m.selectPrefetchCandidates(queued)
	if len(todo) == 0 {
		return false
	}

	entries := make([]prefetchEntry, 0, len(todo))
	for _, job := range todo {
		if ctx.Err() != nil {
			return false
		}
		target, ok := m.prefetchTarget(ctx, job)
		if !ok {
			m.markPrefetchTried(job.ID)
			continue
		}
		entries = append(entries, prefetchEntry{job: job, target: target})
	}
	if len(entries) == 0 {
		return more
	}

	resolved := m.prefetchAlbumBatches(ctx, catalog, entries)
	for i, entry := range entries {
		if ctx.Err() != nil {
			return false
		}
		if resolved[i] {
			continue
		}
		// Skip the network read if a worker already claimed or cancelled the
		// job while earlier entries in this pass were fetching.
		if status, err := m.store.GetJobStatus(ctx, entry.job.ID); err != nil || status != domain.JobQueued {
			m.markPrefetchTried(entry.job.ID)
			continue
		}
		m.markPrefetchTried(entry.job.ID)
		itemCtx, cancel := context.WithTimeout(ctx, prefetchItemTimeout)
		meta, err := metaCatalog.JobMetadata(itemCtx, entry.target)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				m.logger.Debug("prefetch queued job metadata skipped",
					"job_id", entry.job.ID, "kind", entry.target.Kind, "id", entry.target.ID, "error", err)
			}
			continue
		}
		m.applyPrefetchedMetadata(ctx, entry.job, meta)
	}
	return more
}

func (m *Manager) selectPrefetchCandidates(queued []domain.Job) (todo []domain.Job, more bool) {
	live := make(map[string]struct{}, len(queued))
	for _, j := range queued {
		live[j.ID] = struct{}{}
	}
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	for id := range m.prefetchTried {
		if _, inQueued := live[id]; inQueued {
			continue
		}
		if _, inWait := m.waiting.ids[id]; !inWait {
			delete(m.prefetchTried, id)
		}
	}
	for _, j := range queued {
		if m.prefetchTried[j.ID] {
			continue
		}
		if len(todo) >= prefetchBatchLimit {
			more = true
			break
		}
		todo = append(todo, j)
	}
	return todo, more
}

func (m *Manager) markPrefetchTried(jobID string) {
	m.stateMu.Lock()
	if m.prefetchTried == nil {
		m.prefetchTried = map[string]bool{}
	}
	m.prefetchTried[jobID] = true
	m.stateMu.Unlock()
}

func (m *Manager) prefetchTarget(ctx context.Context, job domain.Job) (JobMetadataTarget, bool) {
	if job.ResourceID != "" {
		if job.ResourceKind != domain.ResourceAlbum && job.ResourceKind != domain.ResourcePlaylist && job.ResourceKind != domain.ResourceMusicVideo {
			return JobMetadataTarget{}, false
		}
		sf := job.Storefront
		if sf == "" {
			if pin, err := m.RecordPin(ctx, job.ResourceKind, job.ResourceID); err == nil {
				sf = pin
			}
		}
		return JobMetadataTarget{
			Kind:       string(job.ResourceKind),
			ID:         job.ResourceID,
			Storefront: strings.ToLower(strings.TrimSpace(sf)),
		}, true
	}
	key, ok := ParseKey(job.CanonicalKey)
	if !ok {
		return JobMetadataTarget{}, false
	}
	switch key.Type {
	case string(domain.ResourceAlbum), string(domain.ResourcePlaylist), string(domain.ResourceMusicVideo), "station":
		sf := key.Storefront
		if sf == "" {
			sf = job.Storefront
		}
		return JobMetadataTarget{
			Kind:       key.Type,
			ID:         key.ID,
			Storefront: strings.ToLower(strings.TrimSpace(sf)),
		}, true
	default:
		return JobMetadataTarget{}, false
	}
}

func (m *Manager) prefetchAlbumBatches(ctx context.Context, catalog Catalog, entries []prefetchEntry) []bool {
	done := make([]bool, len(entries))
	batch, ok := catalog.(JobMetadataBatchCatalog)
	if !ok {
		return done
	}
	var defaultSF string
	var defaultLoaded bool
	byStorefront := make(map[string][]int)
	for i, entry := range entries {
		if entry.target.Kind != string(domain.ResourceAlbum) || entry.target.ID == "" {
			continue
		}
		sf := entry.target.Storefront
		if sf == "" {
			if !defaultLoaded {
				var err error
				defaultSF, err = catalog.AccountStorefront(ctx)
				defaultLoaded = true
				if err != nil {
					return done
				}
			}
			sf = defaultSF
		}
		if sf == "" {
			continue
		}
		byStorefront[sf] = append(byStorefront[sf], i)
	}
	for sf, idxs := range byStorefront {
		if len(idxs) <= 1 || ctx.Err() != nil {
			continue
		}
		ids := make([]string, 0, len(idxs))
		for _, idx := range idxs {
			ids = append(ids, entries[idx].target.ID)
		}
		batchCtx, cancel := context.WithTimeout(ctx, prefetchBatchTimeout)
		metas, err := batch.AlbumMetadataBatch(batchCtx, sf, ids)
		cancel()
		if err != nil || len(metas) == 0 {
			continue
		}
		for _, idx := range idxs {
			meta, ok := metas[entries[idx].target.ID]
			if !ok || (meta.Title == "" && meta.ArtworkURL == "") {
				continue
			}
			m.markPrefetchTried(entries[idx].job.ID)
			m.applyPrefetchedMetadata(ctx, entries[idx].job, meta)
			done[idx] = true
		}
	}
	return done
}

func (m *Manager) applyPrefetchedMetadata(ctx context.Context, job domain.Job, meta JobMetadata) {
	if meta.Title == "" && meta.ArtworkURL == "" {
		return
	}
	m.coordMu.Lock()
	defer m.coordMu.Unlock()
	applied, err := m.store.SetJobPreviewMetadata(ctx, job.ID, meta)
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Debug("store prefetched job metadata", "job_id", job.ID, "error", err)
		}
		return
	}
	if !applied {
		return
	}
	if job.ResourceID != "" {
		if _, err := m.store.SetRecordPreviewMetadata(ctx, job.ResourceKind, job.ResourceID, meta); err != nil && ctx.Err() == nil {
			m.logger.Debug("store prefetched record metadata", "resource_kind", job.ResourceKind, "resource_id", job.ResourceID, "error", err)
		}
	}
	updated, err := m.store.GetJob(ctx, job.ID)
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Debug("reload prefetched job", "job_id", job.ID, "error", err)
		}
		return
	}
	message := updated.Type
	if err := m.Event(ctx, domain.Event{
		JobID:   updated.ID,
		Type:    domain.EventResolvedInput,
		Message: message,
		Payload: domain.MarshalEventPayload(updated, map[string]any{"message": message}),
	}); err != nil && ctx.Err() == nil {
		m.logger.Debug("record prefetched metadata event", "job_id", updated.ID, "error", err)
	}
}
