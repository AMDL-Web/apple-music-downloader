package librarysync

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

type uploadSyncLibrary struct {
	catalog map[string]string
}

func (uploadSyncLibrary) LibrarySongsNewestFirst(context.Context, string, int, int) ([]applemusic.LibrarySong, bool, error) {
	return nil, false, nil
}
func (u uploadSyncLibrary) LibraryAlbumCatalogURL(_ context.Context, _, id string) (string, bool, error) {
	url, ok := u.catalog[id]
	return url, ok && url != "", nil
}

type uploadSyncBatch struct {
	storefront string
	ids        []string
}

type uploadSyncJobs struct {
	batches []uploadSyncBatch
}

func (j *uploadSyncJobs) AddAlbums(_ context.Context, _ domain.RecordSource, storefront string, catalogIDs []string) (map[string]jobs.AddOutcome, error) {
	j.batches = append(j.batches, uploadSyncBatch{storefront: storefront, ids: slices.Clone(catalogIDs)})
	out := make(map[string]jobs.AddOutcome, len(catalogIDs))
	for _, id := range catalogIDs {
		out[id] = jobs.AddQueued
	}
	return out, nil
}

func TestSubmitAlbumsEnqueuesUploadedLibraryAlbumsSeparatelyAndSkipsWithdrawn(t *testing.T) {
	t.Parallel()
	jb := &uploadSyncJobs{}
	w := &Watcher{
		library: uploadSyncLibrary{catalog: map[string]string{
			"l.usCat":   "https://music.apple.com/us/album/x/123",
			"l.goneCat": "https://music.apple.com/jp/album/x/999",
		}},
		jobs: jb,
	}
	st := &accountState{logger: slog.Default()}

	queued, pending, err := w.submitAlbums(t.Context(), st, "tok", "jp", []applemusic.LibrarySong{
		{ID: "i.up1", Name: "Uploaded", LibraryAlbumID: "l.upAlb", AlbumName: "Uploads", Uploaded: true},
		{ID: "i.us1", CatalogID: "12301", Name: "US Catalog", LibraryAlbumID: "l.usCat", AlbumName: "US Album"},
		{ID: "i.gone1", Name: "Withdrawn Personal", LibraryAlbumID: "l.goneAlb", AlbumName: "Gone", Uploaded: false},
		{ID: "i.gone2", Name: "Withdrawn On Catalog", LibraryAlbumID: "l.goneCat", AlbumName: "Gone Cat", Uploaded: false},
	})
	if err != nil || len(pending) != 0 || queued != 2 {
		t.Fatalf("queued=%d pending=%v err=%v", queued, pending, err)
	}
	if len(jb.batches) != 2 {
		t.Fatalf("batches = %+v, want 2 separate batches (jp uploaded, us catalog)", jb.batches)
	}
	if jb.batches[0].storefront != "jp" || !slices.Equal(jb.batches[0].ids, []string{"l.upAlb"}) {
		t.Fatalf("batch[0] = %+v, want jp [l.upAlb]", jb.batches[0])
	}
	if jb.batches[1].storefront != "us" || !slices.Equal(jb.batches[1].ids, []string{"123"}) {
		t.Fatalf("batch[1] = %+v, want us [123]", jb.batches[1])
	}
}
