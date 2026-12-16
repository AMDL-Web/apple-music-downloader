package db

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigration15OutputRulesTable(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "amdl.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	if err := st.UpsertOutputRule(ctx, "strip-suffix", []byte(`{"id":"strip-suffix","enabled":true,"processor":"strip_album_suffix"}`)); err != nil {
		t.Fatalf("UpsertOutputRule 1: %v", err)
	}
	if err := st.UpsertOutputRule(ctx, "year-only", []byte(`{"id":"year-only","enabled":true,"processor":"format_date_tag"}`)); err != nil {
		t.Fatalf("UpsertOutputRule 2: %v", err)
	}
	rows, err := st.LoadOutputRules(ctx)
	if err != nil {
		t.Fatalf("LoadOutputRules: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != "strip-suffix" || rows[1].ID != "year-only" {
		t.Fatalf("unexpected rows: %+v", rows)
	}

	if err := st.ReorderOutputRules(ctx, []string{"year-only", "strip-suffix"}); err != nil {
		t.Fatalf("ReorderOutputRules: %v", err)
	}
	rows, err = st.LoadOutputRules(ctx)
	if err != nil {
		t.Fatalf("LoadOutputRules after reorder: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != "year-only" || rows[1].ID != "strip-suffix" {
		t.Fatalf("unexpected reordered rows: %+v", rows)
	}

	deleted, err := st.DeleteOutputRule(ctx, "year-only")
	if err != nil || !deleted {
		t.Fatalf("DeleteOutputRule = (%v, %v), want (true, nil)", deleted, err)
	}
	deleted, err = st.DeleteOutputRule(ctx, "missing")
	if err != nil || deleted {
		t.Fatalf("DeleteOutputRule missing = (%v, %v), want (false, nil)", deleted, err)
	}
}

func TestAlbumDirCollisionQueries(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	downloads := filepath.Join(t.TempDir(), "downloads")
	st, err := OpenWith(filepath.Join(t.TempDir(), "amdl.db"), Options{DownloadsDir: downloads})
	if err != nil {
		t.Fatalf("OpenWith: %v", err)
	}
	defer st.Close()

	// Seed two albums: album-1 owns library/Artist/Midnight/Disc 1/01. Track.m4a,
	// album-2 owns library/Artist/Midnight Express/01. Other.m4a (prefix boundary test).
	if _, err := st.db.ExecContext(ctx, `INSERT INTO files(owner_kind,owner_id,song_id,slot,audio_state,lyrics_state,path,updated_at) VALUES
		('album','album-1','s1','main','done','none','library/Artist/Midnight/Disc 1/01. Track.m4a','2026-01-01T00:00:00Z'),
		('album','album-2','s2','main','done','none','library\Artist\Midnight Express\01. Other.m4a','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed files: %v", err)
	}

	target := filepath.Join(downloads, "library", "Artist", "Midnight")
	// Another album querying Midnight must detect album-1.
	owner, err := st.FindAlbumDirOwner(ctx, target, "album-3")
	if err != nil || owner != "album-1" {
		t.Fatalf("FindAlbumDirOwner(album-3) = (%q, %v), want (album-1, nil)", owner, err)
	}
	// Case-insensitive match must also detect album-1.
	owner, err = st.FindAlbumDirOwner(ctx, filepath.Join(downloads, "library", "artist", "midnight"), "album-3")
	if err != nil || owner != "album-1" {
		t.Fatalf("FindAlbumDirOwner case-insensitive = (%q, %v), want (album-1, nil)", owner, err)
	}
	// album-1 itself does not collide with itself, nor with Midnight Express.
	owner, err = st.FindAlbumDirOwner(ctx, target, "album-1")
	if err != nil || owner != "" {
		t.Fatalf("FindAlbumDirOwner(album-1) = (%q, %v), want ('', nil)", owner, err)
	}
	// Windows backslash stored path for album-2 must be detected cleanly.
	owner, err = st.FindAlbumDirOwner(ctx, filepath.Join(downloads, "library", "Artist", "Midnight Express"), "album-3")
	if err != nil || owner != "album-2" {
		t.Fatalf("FindAlbumDirOwner(Midnight Express) = (%q, %v), want (album-2, nil)", owner, err)
	}
	has, err := st.HasAlbumFilesInDir(ctx, "album-1", target)
	if err != nil || !has {
		t.Fatalf("HasAlbumFilesInDir(album-1) = (%v, %v), want (true, nil)", has, err)
	}
	has, err = st.HasAlbumFilesInDir(ctx, "album-3", target)
	if err != nil || has {
		t.Fatalf("HasAlbumFilesInDir(album-3) = (%v, %v), want (false, nil)", has, err)
	}
}
