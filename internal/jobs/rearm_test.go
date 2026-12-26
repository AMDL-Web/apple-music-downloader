package jobs

import (
	"errors"
	"strings"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

// The main slot landed ALAC before the AAC secondary was requested. A later
// policy change leaves AAC as the only candidate for the missing main slot.
func seedRearmConflict(t *testing.T, store *db.Store, key domain.FileKey) {
	t.Helper()
	ctx, now := t.Context(), time.Now().UTC()
	secondary := key
	secondary.Slot = "aac"
	if err := store.RequestSlot(ctx, secondary, now); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, secondary, db.FileOutcome{Path: "secondary.m4a", Codec: "aac", Now: now}); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.MarkFileMissing(ctx, key, now); err != nil || !ok {
		t.Fatalf("mark main missing = %v, %v", ok, err)
	}
}

func TestRearmRejectsImplicitConflictBeforeResume(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"submit", "download", "retry", "retry-unavailable"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, now := t.Context(), time.Now().UTC()
			cfg := config.Default()
			cfg.Download.QualityPriority = []string{"alac", "aac"}
			m, store := newRecordManager(t, keyedProcessor{}, cfg)
			key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "100", SongID: "102", Slot: domain.SlotMain}
			priority, fallback := []string{"aac", "alac"}, false
			saved := &config.DownloadOverrides{QualityPriority: &priority, CodecAlternative: &fallback}
			if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: key.OwnerID, Source: domain.SourceManual, Overrides: saved, Now: now}); err != nil {
				t.Fatal(err)
			}
			// Track 103 keeps the saved overrides in force on a manual add.
			seedPendingAlbum(t, store, key.OwnerID, domain.AudioMissing, domain.AudioDone, domain.AudioDone)
			seedRearmConflict(t, store, key)
			want := domain.AudioMissing
			if mode == "retry-unavailable" {
				want = domain.AudioUnavailable
				if err := store.MarkFileUnavailable(ctx, key, "prev", now); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Pause(ctx, key.OwnerKind, key.OwnerID); err != nil {
				t.Fatal(err)
			}
			if mode == "download" {
				res, err := m.DownloadRecord(ctx, RecordDownload{Kind: key.OwnerKind, ID: key.OwnerID})
				if !errors.Is(err, db.ErrQualityPresent) || res.Job != nil {
					t.Errorf("download = %+v, %v, want quality conflict", res, err)
				}
			} else if mode == "submit" {
				resp := m.SubmitBatch(ctx, []string{"album|us|100"}, nil)
				if resp.Rejected != 1 || resp.Results[0].Error == nil || !strings.Contains(resp.Results[0].Error.Message, db.ErrQualityPresent.Error()) {
					t.Errorf("submit = %+v, want quality conflict", resp)
				}
			} else {
				if err := store.CreateJob(ctx, domain.Job{ID: "prev", Type: "album", Input: "album|us|100", Status: domain.JobFailed,
					ResourceKind: key.OwnerKind, ResourceID: key.OwnerID, CreatedAt: now, UpdatedAt: now}); err != nil {
					t.Fatal(err)
				}
				if res, err := m.RetryRun(ctx, "prev"); !errors.Is(err, db.ErrQualityPresent) || res.Job != nil {
					t.Errorf("retry = %+v, %v, want quality conflict", res, err)
				}
			}
			if a, err := store.GetAlbum(ctx, key.OwnerID); err != nil || !a.Paused {
				t.Errorf("paused = %v, %v, want still paused", a.Paused, err)
			}
			if id, active, err := store.ActiveRunID(ctx, key.OwnerKind, key.OwnerID); err != nil || active {
				t.Errorf("unexpected active run %q, %v", id, err)
			}
			for songID, state := range map[string]domain.AudioState{"101": domain.AudioMissing, "102": want} {
				if f := fileState(t, store, key.OwnerID, songID, domain.SlotMain); f.AudioState != state {
					t.Errorf("track %s = %s, want %s", songID, f.AudioState, state)
				}
			}
		})
	}
}

func TestRearmIgnoresExcludedConflict(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"song", "unlisted"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			cfg := config.Default()
			cfg.Download.QualityPriority = []string{"aac"}
			m, store := newRecordManager(t, keyedProcessor{}, cfg)
			seedPendingAlbum(t, store, "100", domain.AudioMissing, domain.AudioDone)
			seedRearmConflict(t, store, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "100", SongID: "102", Slot: domain.SlotMain})
			url := "song|us|101|100"
			if mode == "unlisted" {
				url = "album|us|100"
				if err := store.ApplyAlbumRead(ctx, db.AlbumRead{Album: domain.Album{ID: "100"}, Tracks: []domain.Track{{SongID: "101"}}, Now: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
			}
			resp := m.SubmitBatch(ctx, []string{url}, nil)
			job := resp.Results[0].Job
			if job == nil || job.Priority != domain.PriorityManual {
				t.Fatalf("submit = %+v, want manual job", resp)
			}
			if f := fileState(t, store, "100", "102", domain.SlotMain); f.AudioState != domain.AudioMissing {
				t.Errorf("excluded track was rearmed: %s", f.AudioState)
			}
			plan, err := m.PlanRun(ctx, *job)
			if err != nil || len(plan.Slots) != 1 || plan.Slots[0].SongID != "101" {
				t.Fatalf("plan = %+v, %v, want only 101", plan.Slots, err)
			}
		})
	}
}

// With no completed main left, the next manual add would replace the saved
// policy. Validate that incoming policy before changing the playlist.
func TestRearmPlaylistChecksIncomingOverrides(t *testing.T) {
	t.Parallel()
	ctx, now := t.Context(), time.Now().UTC()
	cfg := config.Default()
	cfg.Download.QualityPriority = []string{"alac"}
	m, store := newRecordManager(t, keyedProcessor{}, cfg)
	key := domain.FileKey{OwnerKind: domain.ResourcePlaylist, OwnerID: "p.mix1", SongID: "101", Slot: domain.SlotMain}
	paused := true
	if _, err := store.AddPlaylist(ctx, db.PlaylistAdd{ID: key.OwnerID, Source: domain.SourceManual, Paused: &paused, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyPlaylistRead(ctx, db.PlaylistRead{Playlist: domain.Playlist{ID: key.OwnerID}, Tracks: []domain.PlaylistTrack{{SongID: key.SongID}}, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, key, db.FileOutcome{Path: "main.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}
	seedRearmConflict(t, store, key)
	urls := []string{"playlist|us|p.mix1"}
	priority := []string{"aac"}
	if resp := m.SubmitBatch(ctx, urls, &config.DownloadOverrides{QualityPriority: &priority}); resp.Rejected != 1 {
		t.Fatalf("submit with AAC = %+v, want rejection", resp)
	}
	if p, err := store.GetPlaylist(ctx, key.OwnerID); err != nil || !p.Paused || p.Overrides != nil || p.TracksMissing != 1 {
		t.Fatalf("playlist changed after rejection: %+v, %v", p, err)
	}
	if resp := m.SubmitBatch(ctx, urls, nil); resp.Results[0].Job == nil {
		t.Fatalf("submit with ALAC = %+v, want queued job", resp)
	}
}
