package jobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/logging"
)

// Catalog is the catalog reads the resolver makes to turn a pending add into
// records. Every read is made in the add's storefront, else the default
// account's: a song or an artist that storefront does not have is a
// non-retryable error (IsNonRetryable), and the add fails at once.
type Catalog interface {
	// AccountStorefront is the storefront of the default account: its
	// region, else its media-user-token's, else the wrapper's single region,
	// else catalog.default_storefront.
	AccountStorefront(ctx context.Context) (string, error)
	// SongAlbumID is the catalog id of the album a song is placed in.
	SongAlbumID(ctx context.Context, storefront, songID string) (string, error)
	// ArtistAlbumIDs is the catalog ids of an artist's albums; include is
	// domain.ArtistIncludeAll (every album the artist read returns),
	// domain.ArtistIncludeAlbums (no singles or EPs) or
	// domain.ArtistIncludeSingles (only singles and EPs).
	ArtistAlbumIDs(ctx context.Context, storefront, artistID, include string) ([]string, error)
}

// SongAlbumBatchCatalog is an optional extension of Catalog that resolves
// multiple song IDs to their parent album IDs in batched catalog requests.
type SongAlbumBatchCatalog interface {
	SongAlbumIDs(ctx context.Context, storefront string, songIDs []string) (map[string]string, error)
}

// SetCatalog wires the reads the resolver needs. Without it, adds that need a
// catalog read (songs without their album, artists) stay pending.
func (m *Manager) SetCatalog(c Catalog) {
	m.catalogMu.Lock()
	m.catalog = c
	m.catalogMu.Unlock()
	m.resolveWake.broadcast()
	m.prefetchWake.broadcast()
}

func (m *Manager) catalogReads() Catalog {
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	return m.catalog
}

// resolveInterval is how often the resolver looks at pending adds without
// being woken: a catalog wired late, or rows another process added.
const resolveInterval = 60 * time.Second

// resolveRetryMax bounds the wait between two tries of one pending add.
const resolveRetryMax = 30 * time.Second

// resolver turns pending adds into records on its own goroutine from Start
// until ctx ends, woken by adds and resolveInterval.
func (m *Manager) resolver(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		wake := m.resolveWake.wait()
		if ctx.Err() != nil {
			return
		}
		m.resolvePending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}
}

// resolveLookahead lets the first page start running before later lookups.
// One page of bare songs in a storefront fits a single SongsBatch request.
const resolveLookahead = 64

// resolvePending resolves pending adds oldest first within each priority
// class, batching the lookups within each page by storefront.
func (m *Manager) resolvePending(ctx context.Context) {
	rows, err := m.store.ListPending(ctx, domain.PendingAddPending)
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Error("list pending adds", "error", err)
		}
		return
	}
	for page := range slices.Chunk(rows, resolveLookahead) {
		m.prefetchPendingSongAlbums(ctx, page)
		for _, row := range page {
			if ctx.Err() != nil {
				return
			}
			m.resolveOne(ctx, row)
		}
	}
}

func (m *Manager) prefetchPendingSongAlbums(ctx context.Context, rows []domain.PendingAdd) {
	catalog := m.catalogReads()
	batch, ok := catalog.(SongAlbumBatchCatalog)
	if !ok {
		return
	}
	var defaultSF string
	var defaultLoaded bool
	byStorefront := make(map[string][]int)
	for i, row := range rows {
		if row.Kind != domain.PendingSong || row.AlbumHint != "" || row.CatalogID == "" {
			continue
		}
		sf := row.Storefront
		if sf == "" {
			if !defaultLoaded {
				var err error
				defaultSF, err = catalog.AccountStorefront(ctx)
				defaultLoaded = true
				if err != nil {
					return
				}
			}
			sf = defaultSF
		}
		byStorefront[sf] = append(byStorefront[sf], i)
	}
	for sf, idxs := range byStorefront {
		if len(idxs) <= 1 || ctx.Err() != nil {
			continue
		}
		songIDs := make([]string, 0, len(idxs))
		for _, idx := range idxs {
			songIDs = append(songIDs, rows[idx].CatalogID)
		}
		albumIDs, err := batch.SongAlbumIDs(ctx, sf, songIDs)
		if err != nil || len(albumIDs) == 0 {
			continue
		}
		for _, idx := range idxs {
			if albumID := albumIDs[rows[idx].CatalogID]; albumID != "" {
				rows[idx].AlbumHint = albumID
			}
		}
	}
}

// errNoCatalog is why an add that needs a catalog read waits.
var errNoCatalog = errors.New("no catalog reader")

// resolveOne tries one pending add up to download.max_attempts times, a
// non-retryable error once. Success
// turns it into records and deletes it; the last failure moves it to failed,
// where it waits for the user to retry or remove it.
func (m *Manager) resolveOne(ctx context.Context, row domain.PendingAdd) {
	logger := m.logger.With("pending_id", row.ID, "kind", row.Kind, "catalog_id", row.CatalogID)
	attempts := max(m.config().Download.MaxAttempts, 1)
	var backoff time.Duration
	for attempt := 1; ; attempt++ {
		res, err := m.resolveRow(ctx, row)
		if errors.Is(err, errPendingRemoved) {
			return
		}
		if err == nil {
			m.coordMu.Lock()
			if m.pendingTrack.isRemoved(row.ID) {
				m.coordMu.Unlock()
				return
			}
			remaining, cerr := m.store.CompletePending(ctx, row)
			if cerr != nil {
				logger.Error("complete a resolved pending add", "error", cerr)
			}
			m.pendingTrack.finishResolve(row, res, remaining)
			m.coordMu.Unlock()
			if remaining {
				m.resolveWake.broadcast()
			}
			m.pickWake.broadcast()
			return
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errNoCatalog) {
			logger.Debug("pending add waits for a catalog reader")
			return
		}
		giveUp := IsNonRetryable(err) || attempt >= attempts
		m.coordMu.Lock()
		if m.pendingTrack.isRemoved(row.ID) {
			m.coordMu.Unlock()
			return
		}
		recordErr := m.store.RecordPendingFailure(ctx, row.ID, err.Error(), giveUp)
		if recordErr == nil && giveUp {
			m.pendingTrack.markFailed(row, err.Error())
		}
		m.coordMu.Unlock()
		if recordErr != nil {
			if !errors.Is(recordErr, db.ErrPendingNotFound) {
				logger.Error("record a failed resolve", "error", recordErr)
			}
			return
		}
		if giveUp {
			logger.Warn("pending add could not be resolved", "attempts", attempt, "error", err)
			return
		}
		backoff = min(max(2*backoff, time.Second), resolveRetryMax)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// resolveRow makes the records of one pending add and queues their runs. An
// album or playlist row (the 1.x import's stopped jobs) needs no read.
func (m *Manager) resolveRow(ctx context.Context, row domain.PendingAdd) (res pendingResolveResult, retErr error) {
	span := logging.BeginPerfSpan(ctx, m.logger, "pending_resolve", "detail", string(row.Kind))
	var resolvedJobID string
	defer func() {
		var extra []any
		if resolvedJobID != "" {
			extra = append(extra, "job_id", resolvedJobID)
		}
		if row.Kind == domain.PendingSong && row.CatalogID != "" {
			extra = append(extra, "adam_id", row.CatalogID)
		}
		if !row.AddedAt.IsZero() {
			extra = append(extra, "added_ns", row.AddedAt.UnixNano())
		}
		if retErr != nil {
			extra = append(extra, "err", retErr.Error())
		}
		span.End(extra...)
	}()
	now := time.Now().UTC()
	trigger := triggerFor(row.Source)
	// A paused row (the 1.x import) makes paused records. A manual add of one
	// song or playlist resumes its record, so the add downloads; an artist's
	// albums keep a pause the user set on one of them.
	var paused *bool
	switch {
	case row.Paused:
		paused = &row.Paused
	case row.Source == domain.SourceManual && row.Kind != domain.PendingArtist:
		resume := false
		paused = &resume
	}
	// An add whose tracks are all downloaded queues no run, and the pending
	// row is deleted once it resolves: the log says what became of it.
	album := func(id string, wantedAll bool, songIDs []string, source domain.RecordSource) error {
		watchSongID := ""
		if len(songIDs) == 1 {
			watchSongID = songIDs[0]
		}
		outcome, job, err := m.addAlbumTracked(ctx, db.AlbumAdd{
			ID: id, WantedAll: wantedAll, SongIDs: songIDs, Source: source, Priority: row.Priority,
			Overrides: row.Overrides, Paused: paused, Storefront: row.Storefront, Now: now,
		}, triggerFor(source), row.ID, watchSongID)
		if err != nil {
			return err
		}
		res.addResource(domain.ResourceAlbum, id)
		if job.ID != "" {
			res.addJob(job.ID)
			if resolvedJobID == "" {
				resolvedJobID = job.ID
			}
		}
		switch outcome {
		case AddAlreadyDone:
			res.alreadyCount++
			m.logger.Info("pending add already downloaded", "pending_id", row.ID, "kind", row.Kind, "catalog_id", row.CatalogID, "album_id", id)
		case AddRecorded:
			if paused != nil && *paused {
				res.pausedCount++
			} else if rec, rerr := m.recordStatus(ctx, domain.ResourceAlbum, id); rerr == nil && rec.paused {
				res.pausedCount++
			}
		}
		return nil
	}
	storefront := func(catalog Catalog) (string, error) {
		if row.Storefront != "" {
			return row.Storefront, nil
		}
		sf, err := catalog.AccountStorefront(ctx)
		if err != nil {
			return "", fmt.Errorf("read the account storefront: %w", err)
		}
		return sf, nil
	}
	switch row.Kind {
	case domain.PendingAlbum:
		return res, album(row.CatalogID, true, nil, row.Source)
	case domain.PendingPlaylist:
		m.coordMu.Lock()
		defer m.coordMu.Unlock()
		if active, aerr := m.pendingStillActiveLocked(ctx, row.ID); aerr != nil {
			return res, aerr
		} else if !active {
			return res, errPendingRemoved
		}
		if _, err := m.store.AddPlaylist(ctx, db.PlaylistAdd{
			ID: row.CatalogID, Source: row.Source, Priority: row.Priority, Overrides: row.Overrides, Paused: paused,
			Storefront: row.Storefront, Now: now,
		}); err != nil {
			return res, err
		}
		outcome, job, err := m.afterAddLocked(ctx, domain.ResourcePlaylist, row.CatalogID, trigger, now)
		if err != nil {
			return res, err
		}
		res.addResource(domain.ResourcePlaylist, row.CatalogID)
		if outcome == AddActive && !isAudioDownloadRun(job) {
			m.pendingTrack.watchRecord(row.ID, recordKey{domain.ResourcePlaylist, row.CatalogID}, job.ID, "")
			return res, nil
		}
		if job.ID != "" {
			res.addJob(job.ID)
			resolvedJobID = job.ID
		}
		switch outcome {
		case AddAlreadyDone:
			res.alreadyCount++
		case AddRecorded:
			if rec, rerr := m.recordStatus(ctx, domain.ResourcePlaylist, row.CatalogID); rerr == nil && !rec.paused && rec.catalog == domain.CatalogOK {
				m.pendingTrack.watchRecord(row.ID, recordKey{domain.ResourcePlaylist, row.CatalogID}, "", "")
			} else {
				res.pausedCount++
			}
		}
		return res, nil
	case domain.PendingSong:
		albumID := row.AlbumHint
		if albumID == "" {
			catalog := m.catalogReads()
			if catalog == nil {
				return res, errNoCatalog
			}
			sf, err := storefront(catalog)
			if err != nil {
				return res, err
			}
			if albumID, err = catalog.SongAlbumID(ctx, sf, row.CatalogID); err != nil {
				return res, fmt.Errorf("read song %s in storefront %s: %w", row.CatalogID, sf, err)
			}
		}
		return res, album(albumID, false, []string{row.CatalogID}, row.Source)
	case domain.PendingArtist:
		catalog := m.catalogReads()
		if catalog == nil {
			return res, errNoCatalog
		}
		sf, err := storefront(catalog)
		if err != nil {
			return res, err
		}
		include, ok := domain.ParseArtistInclude(row.Include)
		if !ok {
			include = domain.ArtistIncludeAll
		}
		source := row.Source
		if source == domain.SourceManual {
			source = domain.SourceArtist
		}
		albumShelves, wantMV := domain.SplitArtistInclude(include)
		if len(albumShelves) > 0 {
			albumInclude := strings.Join(albumShelves, ",")
			albumIDs, err := catalog.ArtistAlbumIDs(ctx, sf, row.CatalogID, albumInclude)
			if err != nil {
				return res, fmt.Errorf("read the albums of artist %s in storefront %s: %w", row.CatalogID, sf, err)
			}
			for _, id := range albumIDs {
				if err := album(id, true, nil, source); err != nil {
					return res, err
				}
			}
		}
		if wantMV {
			type artistMusicVideosCatalog interface {
				ArtistMusicVideoIDs(ctx context.Context, storefront, artistID string) ([]string, error)
			}
			mvCat, ok := catalog.(artistMusicVideosCatalog)
			if !ok {
				return res, nil
			}
			mvIDs, err := mvCat.ArtistMusicVideoIDs(ctx, sf, row.CatalogID)
			if err != nil {
				return res, fmt.Errorf("read the music videos of artist %s in storefront %s: %w", row.CatalogID, sf, err)
			}
			for _, id := range mvIDs {
				m.coordMu.Lock()
				active, aerr := m.pendingStillActiveLocked(ctx, row.ID)
				if aerr != nil {
					m.coordMu.Unlock()
					return res, aerr
				}
				if !active {
					m.coordMu.Unlock()
					return res, errPendingRemoved
				}
				_, addErr := m.store.AddMusicVideo(ctx, db.MusicVideoAdd{
					ID: id, Source: source, Priority: row.Priority, Overrides: row.Overrides, Paused: paused,
					Storefront: row.Storefront, Now: now,
				})
				var outcome AddOutcome
				var job domain.Job
				if addErr == nil {
					outcome, job, addErr = m.afterAddLocked(ctx, domain.ResourceMusicVideo, id, triggerFor(source), now)
					if addErr == nil && outcome == AddActive && !isAudioDownloadRun(job) {
						m.pendingTrack.watchRecord(row.ID, recordKey{domain.ResourceMusicVideo, id}, job.ID, "")
						job = domain.Job{}
						outcome = AddRecorded
					} else if addErr == nil && outcome == AddRecorded {
						if rec, rerr := m.recordStatus(ctx, domain.ResourceMusicVideo, id); rerr == nil && !rec.paused && rec.catalog == domain.CatalogOK {
							m.pendingTrack.watchRecord(row.ID, recordKey{domain.ResourceMusicVideo, id}, "", "")
						} else {
							res.pausedCount++
						}
					}
				}
				m.coordMu.Unlock()
				if addErr != nil {
					return res, addErr
				}
				res.addResource(domain.ResourceMusicVideo, id)
				if job.ID != "" {
					res.addJob(job.ID)
					if resolvedJobID == "" {
						resolvedJobID = job.ID
					}
				}
				if outcome == AddAlreadyDone {
					res.alreadyCount++
				}
			}
		}
		return res, nil
	}
	return res, fmt.Errorf("unknown pending add kind %q", row.Kind)
}

// AddPending stores an add that needs a catalog read and wakes the resolver.
func (m *Manager) AddPending(ctx context.Context, p domain.PendingAdd) (domain.PendingAdd, error) {
	if p.AddedAt.IsZero() {
		p.AddedAt = time.Now().UTC()
	}
	m.coordMu.Lock()
	stored, err := m.store.AddPending(ctx, p)
	if err != nil {
		m.coordMu.Unlock()
		return stored, err
	}
	m.pendingTrack.markPending(stored)
	m.coordMu.Unlock()
	m.resolveWake.broadcast()
	return stored, nil
}

// AddPendingBatch stores all adds in one transaction and wakes the resolver once.
func (m *Manager) AddPendingBatch(ctx context.Context, adds []domain.PendingAdd) error {
	if len(adds) == 0 {
		return nil
	}
	now := time.Now().UTC()
	for i := range adds {
		if adds[i].AddedAt.IsZero() {
			adds[i].AddedAt = now
		}
	}
	m.coordMu.Lock()
	err := m.store.AddPendingBatch(ctx, adds)
	m.coordMu.Unlock()
	if err != nil {
		return err
	}
	m.resolveWake.broadcast()
	return nil
}

// RetryPending re-arms a failed pending add and wakes the resolver.
func (m *Manager) RetryPending(ctx context.Context, id int64) error {
	m.coordMu.Lock()
	if err := m.store.RetryPending(ctx, id); err != nil {
		m.coordMu.Unlock()
		return err
	}
	var p *domain.PendingAdd
	if row, err := m.store.GetPending(ctx, id); err == nil {
		p = &row
	}
	m.pendingTrack.markRetry(id, p)
	m.coordMu.Unlock()
	m.resolveWake.broadcast()
	return nil
}
