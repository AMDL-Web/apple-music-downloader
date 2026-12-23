package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"amdl/internal/applelibrary"
	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

type cloudHost struct {
	wrapper *wrapper.Client
	tokens  *usertoken.Provider
	library *applelibrary.Set
	catalog *applemusic.CatalogClient
	store   *db.Store
	manager *jobs.Manager
	logger  *slog.Logger
}

func (h cloudHost) CloudLibrary(id, lib string) (cloudupload.CloudClient, error) {
	c, err := h.wrapper.CloudLibrary(id, lib)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", cloudupload.ErrAccountUnavailable, err)
	}
	return c, nil
}

func (h cloudHost) NativeAccountToken(ctx context.Context, id string) (usertoken.Token, error) {
	if id == "" {
		return usertoken.Token{}, cloudupload.ErrInvalidRequest
	}
	if manual, ok := h.tokens.ManualFor(id); ok && manual.Mode == usertoken.ManualOverride {
		return usertoken.Token{}, cloudupload.ErrManualTokenForbidden
	}
	tok := h.tokens.AccountContext(ctx, config.Config{}, id)
	if tok.Source == usertoken.SourceManual {
		return usertoken.Token{}, cloudupload.ErrManualTokenForbidden
	}
	if tok.Source != usertoken.SourceWrapper || tok.Value == "" || tok.Account != id {
		return usertoken.Token{}, cloudupload.ErrAccountUnavailable
	}
	return tok, nil
}

func (h cloudHost) TriggerIncremental(ctx context.Context, id string) {
	if _, err := h.library.Trigger(ctx, id, "incremental"); err != nil {
		h.logger.Warn("cloud library refresh not started", "account_id", id, "err", err)
	}
}

func fallback(reason string) (cloudupload.LocalSongResult, error) {
	return cloudupload.LocalSongResult{FallbackTempOnly: true, FallbackReason: reason}, nil
}

func (h cloudHost) EnsureLocalSong(ctx context.Context, r cloudupload.LocalSongRequest) (cloudupload.LocalSongResult, error) {
	var empty cloudupload.LocalSongResult
	path, err := cloudupload.LocalSongPath(ctx, h.store, r.Song.ID, r.Codec)
	if err != nil {
		return empty, err
	}
	if path != "" {
		return cloudupload.LocalSongResult{Path: path, ReusedExisting: true}, nil
	}
	album := r.Song.AlbumID
	if album == "" {
		song, err := h.catalog.SongMetadata(ctx, r.Storefront, r.Song.ID)
		if err != nil {
			return empty, err
		}
		album = song.AlbumID
		if album == "" {
			return fallback("fallback_temp_no_album")
		}
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: album, SongID: r.Song.ID, Slot: domain.SlotMain}
	ids := []string{r.Song.ID}
	download := jobs.RecordDownload{Kind: domain.ResourceAlbum, ID: album, SongIDs: ids}
	// The existence test is in AddAlbum's writer transaction. Another add
	// between the initial lookup and creation must keep its own overrides.
	format := config.LosslessFormatALAC
	_, err = h.store.AddAlbum(ctx, db.AlbumAdd{CreateOnly: true, ID: album, SongIDs: ids, Source: domain.SourceManual, Storefront: r.Storefront, Priority: domain.PriorityManual, Now: time.Now().UTC(), Overrides: &config.DownloadOverrides{QualityPriority: &[]string{r.Codec}, LosslessFormat: &format}})
	if errors.Is(err, db.ErrAlbumExists) {
		main, err := h.store.GetFile(ctx, key)
		if errors.Is(err, db.ErrFileNotFound) || err == nil && main.AudioState != domain.AudioDone {
			return fallback("fallback_temp_existing_record_not_ready")
		}
		if err != nil {
			return empty, err
		}
		download.Codec, key.Slot = r.Codec, r.Codec
	} else if err != nil {
		return empty, err
	}
	result, err := h.manager.DownloadRecord(ctx, download)
	if errors.Is(err, db.ErrMainNotDone) || errors.Is(err, db.ErrQualityPresent) {
		return fallback("fallback_temp_slot_unavailable")
	}
	if err != nil {
		return empty, err
	}
	// Never hold a manager lock or download permit while waiting on the slot.
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(30 * time.Minute)
	defer deadline.Stop()
	var finished bool
	for {
		f, err := h.store.GetFile(ctx, key)
		if err != nil {
			return empty, err
		}
		switch f.AudioState {
		case domain.AudioDone:
			path, err := cloudupload.LocalSongPath(ctx, h.store, r.Song.ID, r.Codec)
			if err != nil {
				return empty, err
			}
			if path == "" {
				return fallback("fallback_temp_codec_unavailable")
			}
			return cloudupload.LocalSongResult{Path: path}, nil
		case domain.AudioFailed, domain.AudioGivenUp, domain.AudioMissing, domain.AudioUnavailable:
			return empty, fmt.Errorf("local download %s: %s", f.AudioState, f.LastError)
		}
		// Read the slot once more after the terminal job transition, since the
		// worker may have completed it between the two reads.
		if finished {
			return fallback("fallback_temp_local_incomplete")
		}
		if result.Job != nil {
			status, err := h.store.GetJobStatus(ctx, result.Job.ID)
			if err != nil {
				return empty, err
			}
			if status.IsTerminal() {
				finished = true
				continue
			}
		}
		select {
		case <-ctx.Done():
			return empty, ctx.Err()
		case <-deadline.C:
			return fallback("fallback_temp_local_timeout")
		case <-ticker.C:
		}
	}
}
