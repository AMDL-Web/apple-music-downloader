package server

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/jobs"
)

func TestCloudLocalBridgeDoesNotRewritePendingMainSlot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := cloudHost{store: dbtest.Open(t)}
	r := cloudupload.LocalSongRequest{Storefront: "jp", Song: applemusic.Song{ID: "2", AlbumID: "1"}, Codec: "aac"}
	orig, err := h.store.AddAlbum(ctx, db.AlbumAdd{ID: "1", Storefront: "us", SongIDs: []string{"2"}, Source: domain.SourceManual, Now: time.Now(), Overrides: &config.DownloadOverrides{QualityPriority: &[]string{"alac"}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := h.EnsureLocalSong(ctx, r)
	if err != nil || !got.FallbackTempOnly {
		t.Fatalf("pending main: %+v %v", got, err)
	}
	after, err := h.store.GetAlbum(ctx, "1")
	if err != nil || !reflect.DeepEqual(orig, after) {
		t.Fatalf("record changed: %+v %v", after, err)
	}
	path := filepath.Join(t.TempDir(), "song.m4a")
	if err := os.WriteFile(path, []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = h.store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "1", SongID: "2", Slot: domain.SlotMain}, db.FileOutcome{Path: path, Codec: "aac", Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got, err = h.EnsureLocalSong(ctx, r)
	if err != nil || got.Path != path || !got.ReusedExisting {
		t.Fatalf("completed main: %+v %v", got, err)
	}
}

func TestCloudLocalBridgeQueuesOneSongOrExtraCodec(t *testing.T) {
	t.Parallel()
	for _, slot := range []string{domain.SlotMain, "aac"} {
		t.Run(slot, func(t *testing.T) {
			t.Parallel()
			store := dbtest.Open(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			h := cloudHost{store: store, manager: jobs.NewManager(store, events.NewHub(), nil, 1, slog.Default())}
			key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "10", SongID: "11", Slot: domain.SlotMain}
			if slot != domain.SlotMain {
				_, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "10", SongIDs: []string{"11"}, Source: domain.SourceManual, Storefront: "jp", Now: time.Now(), Overrides: &config.DownloadOverrides{QualityPriority: &[]string{"alac"}}})
				if err != nil {
					t.Fatal(err)
				}
				if err = store.MarkFileDone(ctx, key, db.FileOutcome{Codec: "alac", Path: "other.m4a", Now: time.Now()}); err != nil {
					t.Fatal(err)
				}
				key.Slot = slot
			}
			path := filepath.Join(t.TempDir(), "saved.m4a")
			if err := os.WriteFile(path, []byte("audio"), 0600); err != nil {
				t.Fatal(err)
			}
			// Stand in for the media worker only after the manager has queued the run.
			done := make(chan error, 1)
			go func() {
				for {
					_, active, err := store.ActiveRunID(ctx, key.OwnerKind, key.OwnerID)
					if err != nil {
						done <- err
						return
					}
					if active {
						done <- store.MarkFileDone(ctx, key, db.FileOutcome{Codec: "aac", Path: path, Now: time.Now()})
						return
					}
					select {
					case <-ctx.Done():
						done <- ctx.Err()
						return
					case <-time.After(10 * time.Millisecond):
					}
				}
			}()
			got, err := h.EnsureLocalSong(ctx, cloudupload.LocalSongRequest{Storefront: "jp", Song: applemusic.Song{ID: "11", AlbumID: "10"}, Codec: "aac"})
			if err != nil {
				cancel()
			}
			if workerErr := <-done; workerErr != nil || err != nil || got.Path != path || got.ReusedExisting {
				t.Fatalf("result %+v, ensure %v, worker %v", got, err, workerErr)
			}
			album, err := store.GetAlbum(ctx, "10")
			if err != nil {
				t.Fatal(err)
			}
			expected := "aac"
			if slot != domain.SlotMain {
				expected = "alac"
			}
			if album.Overrides == nil || album.Overrides.QualityPriority == nil || !reflect.DeepEqual(*album.Overrides.QualityPriority, []string{expected}) {
				t.Fatalf("lost quality override: %+v", album.Overrides)
			}
		})
	}
}
