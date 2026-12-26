package db

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
)

func mainSlot(kind domain.ResourceKind, owner, song string) domain.FileKey {
	return domain.FileKey{OwnerKind: kind, OwnerID: owner, SongID: song, Slot: domain.SlotMain}
}

func albumRead(id string, now time.Time, songs ...string) AlbumRead {
	read := AlbumRead{Album: domain.Album{ID: id, Name: "Album " + id, ArtistName: "Artist", ReleaseTrackCount: len(songs) + 1}, Storefront: "cn", Now: now}
	for i, song := range songs {
		read.Tracks = append(read.Tracks, domain.Track{SongID: song, DiscNumber: 1, TrackNumber: i + 1, SongNumber: i + 1, Name: "Song " + song})
	}
	return read
}

func TestCompletedPathsResolvesOnlyFinishedRenditions(t *testing.T) {
	t.Parallel()
	ctx, store, now := t.Context(), openStore(t), time.Now()
	_, err := store.AddAlbum(ctx, AlbumAdd{ID: "1", SongIDs: []string{"11", "12"}, Source: domain.SourceManual, Now: now})
	must(t, err)
	path := func(name string) string { return domain.ResolveStoredPath(store.DownloadsDir(), name) }
	main := mainSlot(domain.ResourceAlbum, "1", "11")
	must(t, store.MarkFileDone(ctx, main, FileOutcome{Path: path("one.m4a"), Codec: "alac", RunID: "r", Now: now}))
	extra := main
	extra.Slot = "aac-binaural"
	must(t, store.RequestSlot(ctx, extra, now))
	must(t, store.MarkFileDone(ctx, extra, FileOutcome{Path: path("alt.m4a"), Codec: extra.Slot, Bitrate: 256000, RunID: "r", Now: now.Add(time.Second)}))
	must(t, store.ClaimPath(ctx, mainSlot(domain.ResourceAlbum, "1", "12"), path("pending.m4a"), "r", now))
	ids := append(make([]string, 499), "12", "11")
	paths, rates, err := store.CompletedPaths(ctx, ids)
	must(t, err)
	if len(rates) != 1 || rates[path("alt.m4a")] != 256000 {
		t.Fatalf("bitrate must follow the exact copy, not the song: %v", rates)
	}
	if len(paths) != 1 || !slices.Equal(paths["11"], []string{path("one.m4a"), path("alt.m4a")}) {
		t.Fatalf("completed paths across batches: %v", paths)
	}
	_, err = store.MarkFileMissing(ctx, main, now)
	must(t, err)
	paths, _, err = store.CompletedPaths(ctx, []string{"11"})
	must(t, err)
	if !slices.Equal(paths["11"], []string{path("alt.m4a")}) {
		t.Fatalf("after volume went offline: %v", paths)
	}
}

func TestAlbumRecordLifecycleKeepsRollupInStep(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-11-01T10:00:00Z")
	step := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		assertRollupsConsistent(t, store)
	}
	album := func() domain.Album {
		t.Helper()
		a, err := store.GetAlbum(ctx, "1")
		must(t, err)
		return a
	}

	// A song add before the album is read: one placeholder track, wanted,
	// with a pending main slot; nothing is done yet, so state none.
	codecAlt := false
	_, err := store.AddAlbum(ctx, AlbumAdd{ID: "1", SongIDs: []string{"12"}, Source: domain.SourceManual,
		Overrides: &config.DownloadOverrides{CodecAlternative: &codecAlt}, Now: now})
	step("add song", err)
	if a := album(); a.ResolvedAt != nil || a.WantedAll || a.State != domain.RecordNone || a.TracksWanted != 1 ||
		a.Priority != domain.PriorityManual || a.Overrides == nil || a.CatalogState != domain.CatalogOK {
		t.Fatalf("after song add: %+v", a)
	}

	// The read lists 11, 12, 13 of 4: 12 stays the only wanted track,
	// one track is withheld.
	step("read", store.ApplyAlbumRead(ctx, albumRead("1", now, "11", "12", "13")))
	tracks, err := store.ListAlbumTracks(ctx, "1")
	must(t, err)
	if len(tracks) != 3 || tracks[1].SongID != "12" || !tracks[1].Wanted || tracks[0].Wanted || tracks[1].ListPosition != 2 || tracks[1].Name != "Song 12" {
		t.Fatalf("tracks = %+v", tracks)
	}
	if a := album(); a.ResolvedAt == nil || a.WithheldCount != 1 || a.StorefrontRead != "cn" || a.TracksWanted != 1 || a.State != domain.RecordNone {
		t.Fatalf("after read: %+v", a)
	}

	// The whole album: every track wanted, each with a main slot.
	_, err = store.AddAlbum(ctx, AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceLibrarySync, Priority: domain.PriorityAuto, Now: now})
	step("add album", err)
	if a := album(); !a.WantedAll || a.TracksWanted != 3 || a.Priority != domain.PriorityManual || a.Overrides == nil {
		t.Fatalf("after album add: %+v (a library add keeps the manual class and overrides)", a)
	}
	if sources, _ := store.RecordSources(ctx, domain.ResourceAlbum, "1"); len(sources) != 2 {
		t.Fatalf("sources = %v", sources)
	}

	// Claim, finish one track: partial.
	k11, k12, k13 := mainSlot(domain.ResourceAlbum, "1", "11"), mainSlot(domain.ResourceAlbum, "1", "12"), mainSlot(domain.ResourceAlbum, "1", "13")
	step("claim 11", store.ClaimPath(ctx, k11, "/music/Artist/Album 1/01 Song 11.m4a", "run-1", now))
	if f, _ := store.GetFile(ctx, k11); f.AudioState != domain.AudioRunning || f.Path != filepath.FromSlash("Artist/Album 1/01 Song 11.m4a") || f.LastRunID != "run-1" {
		t.Fatalf("claimed slot = %+v, want running at the path relative to the downloads dir", f)
	}
	step("done 11", store.MarkFileDone(ctx, k11, FileOutcome{Codec: "alac", QualityLabel: "24-bit/96 kHz", BitDepth: 24, SampleRate: 96000,
		FileSize: 9, LyricsState: domain.LyricsFetched, RunID: "run-1", Now: now}))
	if a := album(); a.State != domain.RecordPartial || a.TracksDone != 1 || a.CompletedAt != nil {
		t.Fatalf("after one done: %+v", a)
	}

	// Another slot cannot claim a held path.
	err = store.ClaimPath(ctx, k12, "/music/Artist/Album 1/01 Song 11.m4a", "run-1", now)
	var taken *PathTakenError
	if !errors.As(err, &taken) || !errors.Is(err, ErrPathTaken) || taken.Owner != k11 {
		t.Fatalf("claim of a held path: err = %v, want path_taken naming %v", err, k11)
	}
	assertRollupsConsistent(t, store)

	// A file already at the target is adopted as done without a claim.
	step("adopt 12", store.MarkFileDone(ctx, k12, FileOutcome{Path: "/music/Artist/Album 1/02 Song 12.m4a", Codec: "alac", RunID: "run-1", Now: now}))

	// A failure backs off 30 min, then 2 h, and gives up at the third.
	failure := FileFailure{Error: "decrypt failed", RunID: "run-1", Now: now, GiveUpAfter: 3}
	state, err := store.MarkFileFailed(ctx, k13, failure)
	step("fail 13", err)
	f13, _ := store.GetFile(ctx, k13)
	if state != domain.AudioFailed || f13.Failures != 1 || f13.NextAttemptAt == nil || !f13.NextAttemptAt.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("first failure: %s %+v", state, f13)
	}
	if a := album(); a.TracksFailed != 1 || a.State != domain.RecordPartial {
		t.Fatalf("after failure: %+v", a)
	}
	if refs, _ := store.ListEligibleRecords(ctx, now); len(refs) != 0 {
		t.Fatalf("eligible before the backoff = %v, want none", refs)
	}
	if refs, _ := store.ListEligibleRecords(ctx, now.Add(30*time.Minute)); len(refs) != 1 || refs[0].ID != "1" {
		t.Fatalf("eligible after the backoff = %v, want album 1", refs)
	}
	_, err = store.MarkFileFailed(ctx, k13, failure)
	step("fail 13 again", err)
	if f, _ := store.GetFile(ctx, k13); !f.NextAttemptAt.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("second failure next attempt = %v, want +2h", f.NextAttemptAt)
	}
	state, err = store.MarkFileFailed(ctx, k13, failure)
	step("give up 13", err)
	if a := album(); state != domain.AudioGivenUp || a.TracksGivenUp != 1 || a.TracksFailed != 0 {
		t.Fatalf("third failure: %s %+v", state, a)
	}

	// A reset re-arms it; done is complete.
	n, err := store.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "1", SongIDs: []string{"13"}, QualityPriority: []string{"aac"}, Now: now})
	step("reset 13", err)
	if f, _ := store.GetFile(ctx, k13); n != 1 || f.AudioState != domain.AudioPending || f.Failures != 0 || len(f.QualityPriority) != 1 {
		t.Fatalf("reset slot = %+v (%d)", f, n)
	}
	step("done 13", store.MarkFileDone(ctx, k13, FileOutcome{Path: "/music/Artist/Album 1/03 Song 13.m4a", Codec: "aac", RunID: "run-2", Now: now}))
	if a := album(); a.State != domain.RecordComplete || a.TracksDone != 3 || a.CompletedAt == nil {
		t.Fatalf("all done: %+v", a)
	}

	// Another quality only after main is done and of another codec.
	if err := store.RequestSlot(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "1", SongID: "11", Slot: "alac"}, now); !errors.Is(err, ErrQualityPresent) {
		t.Fatalf("same codec: err = %v", err)
	}
	extra := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "1", SongID: "11", Slot: "aac-binaural"}
	step("request extra", store.RequestSlot(ctx, extra, now))
	if a := album(); a.State != domain.RecordComplete {
		t.Fatalf("an extra slot changed the state: %+v", a)
	}
	step("extra unavailable", store.MarkFileUnavailable(ctx, extra, "run-3", now))

	// A file gone from disk; Apple drops a track.
	missing, err := store.MarkFileMissing(ctx, k11, now)
	step("missing 11", err)
	if a := album(); !missing || a.TracksMissing != 1 || a.State != domain.RecordPartial || a.CompletedAt != nil {
		t.Fatalf("after missing: %+v", a)
	}
	step("re-read", store.ApplyAlbumRead(ctx, albumRead("1", now, "12", "13")))
	if a := album(); a.TracksWanted != 2 || a.TracksMissing != 0 || a.State != domain.RecordComplete {
		t.Fatalf("after Apple dropped 11: %+v", a)
	}
	if f, _ := store.GetFile(ctx, k11); f.Path == "" {
		t.Fatal("an unavailable track lost its file row")
	}

	// A restart puts running slots back to pending.
	step("reset all", func() error {
		_, err := store.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "1", Slot: domain.SlotMain, Now: now})
		return err
	}())
	step("claim 12 again", store.ClaimPath(ctx, k12, "/music/Artist/Album 1/02 Song 12.m4a", "run-4", now))
	recovered, err := store.RecoverRunningFiles(ctx, now)
	step("recover", err)
	if f, _ := store.GetFile(ctx, k12); recovered != 1 || f.AudioState != domain.AudioPending || f.Failures != 0 {
		t.Fatalf("recovered %d, slot %+v", recovered, f)
	}

	// Pause hides it from the picker; an active run blocks reset and delete.
	step("pause", store.SetPaused(ctx, domain.ResourceAlbum, "1", true, now))
	if refs, _ := store.ListEligibleRecords(ctx, now); len(refs) != 0 {
		t.Fatalf("eligible while paused = %v", refs)
	}
	step("resume", store.SetPaused(ctx, domain.ResourceAlbum, "1", false, now))
	must(t, store.CreateJob(ctx, domain.Job{ID: "run-5", Input: "x", Type: "album", Status: domain.JobQueued, ResourceKind: domain.ResourceAlbum, ResourceID: "1"}))
	if refs, _ := store.ListEligibleRecords(ctx, now); len(refs) != 0 {
		t.Fatalf("eligible with a queued run = %v", refs)
	}
	if _, err := store.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "1", Now: now}); !errors.Is(err, ErrRunActive) {
		t.Fatalf("reset with an active run: err = %v", err)
	}
	if _, err := store.DeleteRecord(ctx, domain.ResourceAlbum, "1", now); !errors.Is(err, ErrRunActive) {
		t.Fatalf("delete with an active run: err = %v", err)
	}
	must(t, store.UpdateJobStatus(ctx, "run-5", domain.JobCompleted, now))

	// Delete takes the record's runs with it and leaves a tombstone that
	// only a manual add clears.
	runs, err := store.RecordRuns(ctx, domain.ResourceAlbum, "1")
	step("runs", err)
	gone, err := store.DeleteRecord(ctx, domain.ResourceAlbum, "1", now)
	step("delete", err)
	if len(gone) != len(runs) || len(runs) == 0 {
		t.Fatalf("delete published %d tombstones for %d runs", len(gone), len(runs))
	}
	for i, ev := range gone {
		if ev.Type != domain.EventJobDeleted || ev.JobID != runs[i].ID {
			t.Fatalf("tombstone %d = %+v, want job_deleted of %s", i, ev, runs[i].ID)
		}
	}
	if _, err := store.GetAlbum(ctx, "1"); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("deleted album: err = %v", err)
	}
	if files, _ := store.ListFiles(ctx, domain.ResourceAlbum, "1"); len(files) != 0 {
		t.Fatalf("files of a deleted album = %v", files)
	}
	if _, err := store.GetJob(ctx, "run-5"); err == nil {
		t.Fatal("a run of the deleted album is still there")
	}
	if dead, _ := store.Tombstoned(ctx, domain.ResourceAlbum, []string{"1", "2"}); !dead["1"] || dead["2"] {
		t.Fatalf("tombstones = %v", dead)
	}
	_, err = store.AddAlbum(ctx, AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceLibrarySync, Now: now})
	step("library re-add", err)
	if dead, _ := store.Tombstoned(ctx, domain.ResourceAlbum, []string{"1"}); !dead["1"] {
		t.Fatal("a library add cleared the tombstone")
	}
	paused := true
	_, err = store.AddAlbum(ctx, AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Paused: &paused, Now: now})
	step("manual re-add", err)
	if dead, _ := store.Tombstoned(ctx, domain.ResourceAlbum, []string{"1"}); dead["1"] {
		t.Fatal("a manual add left the tombstone")
	}
	if a := album(); !a.Paused || a.ResolvedAt != nil {
		t.Fatalf("re-added album = %+v, want paused and unresolved", a)
	}
}

func TestPlaylistAddKeepsOverridesUntilReplacementEnds(t *testing.T) {
	t.Parallel()
	ctx, store, now := t.Context(), openStore(t), time.Now()
	key := mainSlot(domain.ResourcePlaylist, "pl.1", "101")
	add := func(request, want string) {
		t.Helper()
		priority := []string{request}
		p, err := store.AddPlaylist(ctx, PlaylistAdd{ID: key.OwnerID, Source: domain.SourceManual,
			Overrides: &config.DownloadOverrides{QualityPriority: &priority}, Now: now})
		must(t, err)
		if got := p.Overrides.Apply(config.Default()).Download.QualityPriority; !slices.Equal(got, []string{want}) {
			t.Fatalf("add %s: got %v, want %s", request, got, want)
		}
	}
	add("aac", "aac")
	must(t, store.ApplyPlaylistRead(ctx, PlaylistRead{Playlist: domain.Playlist{ID: key.OwnerID},
		Tracks: []domain.PlaylistTrack{{SongID: key.SongID}}, Now: now}))
	add("alac", "alac")
	must(t, store.MarkFileDone(ctx, key, FileOutcome{Path: "101.m4a", Codec: "alac", Now: now}))
	add("aac", "alac")
	confirmed := []string{"101:main"}
	_, err := store.ResetFiles(ctx, FileReset{Kind: key.OwnerKind, ID: key.OwnerID, AllowReplace: true, ReplaceSlots: &confirmed, Now: now})
	must(t, err)
	must(t, store.ClaimPath(ctx, key, "101.m4a", "run", now))
	add("aac", "alac")
	// Failure clears the permission even though the old path remains.
	_, err = store.MarkFileFailed(ctx, key, FileFailure{Error: "timeout", Now: now})
	must(t, err)
	add("aac", "aac")
}

func TestPlaylistRecordTracksRemovalAndPathClaims(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-11-01T10:00:00Z")
	_, err := store.AddPlaylist(ctx, PlaylistAdd{ID: "pl.1", Source: domain.SourceManual, Now: now})
	must(t, err)
	if refs, _ := store.ListEligibleRecords(ctx, now); len(refs) != 1 || refs[0].Kind != domain.ResourcePlaylist {
		t.Fatalf("an unresolved playlist is eligible: %v", refs)
	}
	read := PlaylistRead{Playlist: domain.Playlist{ID: "pl.1", Name: "Mix"}, Storefront: "cn", Now: now,
		Tracks: []domain.PlaylistTrack{{SongID: "a"}, {SongID: "b"}, {SongID: "c", Availability: domain.Unavailable}}}
	must(t, store.ApplyPlaylistRead(ctx, read))
	assertRollupsConsistent(t, store)
	p, err := store.GetPlaylist(ctx, "pl.1")
	must(t, err)
	if p.TracksWanted != 2 || p.State != domain.RecordNone || p.Name != "Mix" {
		t.Fatalf("after read: %+v", p)
	}
	// A track's position is the one the read gives, else its index.
	positions := PlaylistRead{Playlist: read.Playlist, Storefront: "cn", Now: now,
		Tracks: []domain.PlaylistTrack{{SongID: "a"}, {SongID: "b", Position: 4}, {SongID: "c", Availability: domain.Unavailable}}}
	must(t, store.ApplyPlaylistRead(ctx, positions))
	listed, err := store.ListPlaylistTracks(ctx, "pl.1")
	must(t, err)
	for _, tr := range listed {
		if want := map[string]int{"a": 1, "b": 4, "c": 3}[tr.SongID]; tr.Position != want {
			t.Fatalf("track %s at %d, want %d", tr.SongID, tr.Position, want)
		}
	}

	// The same song in an album and a playlist is two copies; a path is one.
	_, err = store.AddAlbum(ctx, AlbumAdd{ID: "9", SongIDs: []string{"a"}, Source: domain.SourceManual, Now: now})
	must(t, err)
	must(t, store.ClaimPath(ctx, mainSlot(domain.ResourcePlaylist, "pl.1", "a"), "/music/Playlists/Mix/01 a.m4a", "r", now))
	if err := store.ClaimPath(ctx, mainSlot(domain.ResourceAlbum, "9", "a"), "/music/Playlists/Mix/01 a.m4a", "r", now); !errors.Is(err, ErrPathTaken) {
		t.Fatalf("album copy on the playlist's path: err = %v", err)
	}
	// Outside the downloads dir a path is stored absolute.
	outside := filepath.Join(t.TempDir(), "elsewhere", "a.m4a")
	must(t, store.ClaimPath(ctx, mainSlot(domain.ResourceAlbum, "9", "a"), outside, "r", now))
	if f, _ := store.GetFile(ctx, mainSlot(domain.ResourceAlbum, "9", "a")); f.Path != outside {
		t.Fatalf("path outside the downloads dir = %q, want %q", f.Path, outside)
	}
	must(t, store.MarkFileDone(ctx, mainSlot(domain.ResourcePlaylist, "pl.1", "a"), FileOutcome{RunID: "r", Now: now}))
	must(t, store.MarkFileDone(ctx, mainSlot(domain.ResourcePlaylist, "pl.1", "b"), FileOutcome{Path: "/music/Playlists/Mix/02 b.m4a", RunID: "r", Now: now}))
	assertRollupsConsistent(t, store)
	if p, _ := store.GetPlaylist(ctx, "pl.1"); p.State != domain.RecordComplete {
		t.Fatalf("both available tracks done: %+v", p)
	}

	// b leaves the playlist and comes back; its file row stays throughout.
	read.Tracks = []domain.PlaylistTrack{{SongID: "a"}, {SongID: "d"}}
	must(t, store.ApplyPlaylistRead(ctx, read))
	assertRollupsConsistent(t, store)
	tracks, err := store.ListPlaylistTracks(ctx, "pl.1")
	must(t, err)
	removed := map[string]bool{}
	for _, tr := range tracks {
		removed[tr.SongID] = tr.RemovedAt != nil
	}
	if !removed["b"] || !removed["c"] || removed["a"] || removed["d"] {
		t.Fatalf("removed = %v", removed)
	}
	if p, _ := store.GetPlaylist(ctx, "pl.1"); p.State != domain.RecordPartial || p.TracksWanted != 2 {
		t.Fatalf("after b left and d came: %+v", p)
	}
	read.Tracks = []domain.PlaylistTrack{{SongID: "b"}, {SongID: "a"}, {SongID: "d"}}
	must(t, store.ApplyPlaylistRead(ctx, read))
	assertRollupsConsistent(t, store)
	if f, err := store.GetFile(ctx, mainSlot(domain.ResourcePlaylist, "pl.1", "b")); err != nil || f.AudioState != domain.AudioDone {
		t.Fatalf("b's file after it came back = %+v (%v)", f, err)
	}
}

func TestPendingAddsDedupByKindAndID(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-11-01T10:00:00Z")
	first, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "5", Source: domain.SourceImport1x,
		Priority: domain.PriorityAuto, Paused: true, AddedAt: now})
	must(t, err)
	must(t, store.RecordPendingFailure(ctx, first.ID, "404", true))
	second, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "5", AlbumHint: "4", Source: domain.SourceManual,
		Priority: domain.PriorityManual, AddedAt: now.Add(time.Minute)})
	must(t, err)
	if second.ID != first.ID || second.Paused || second.Priority != domain.PriorityManual || second.AlbumHint != "4" ||
		second.State != domain.PendingAddPending || second.Attempts != 0 || !second.AddedAt.Equal(now) {
		t.Fatalf("re-added pending = %+v", second)
	}
	if _, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "5", Source: domain.SourceManual, Include: "all", AddedAt: now}); err != nil {
		t.Fatal(err)
	}
	all, err := store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(all) != 2 {
		t.Fatalf("pending = %+v", all)
	}
	must(t, store.DeletePending(ctx, first.ID))
	if err := store.DeletePending(ctx, first.ID); !errors.Is(err, ErrPendingNotFound) {
		t.Fatalf("second delete: err = %v", err)
	}
}

func TestStoredPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	music := filepath.Join(root, "music")
	musicx := filepath.Join(root, "musicx")
	relWant := filepath.Join("A", "b.m4a")
	for _, c := range []struct{ dir, path, want string }{
		{music, filepath.Join(music, "A", "b.m4a"), relWant},
		{music + string(filepath.Separator), filepath.Join(music, "A", "..", "A", "b.m4a"), relWant},
		{music, filepath.Join(musicx, "b.m4a"), filepath.Join(musicx, "b.m4a")},
		{music, music, music},
		{filepath.Join("data", "downloads"), filepath.Join("data", "downloads", "A", "b.m4a"), relWant},
		{"", filepath.Join(music, "A", "b.m4a"), filepath.Join(music, "A", "b.m4a")},
		{music, "", ""},
	} {
		if got := storedPath(c.dir, c.path); got != c.want {
			t.Errorf("storedPath(%q, %q) = %q, want %q", c.dir, c.path, got, c.want)
		}
		// The migration's frozen copy; it keeps these cases if storedPath changes.
		if got := storedPath1x(c.dir, c.path); got != c.want {
			t.Errorf("storedPath1x(%q, %q) = %q, want %q", c.dir, c.path, got, c.want)
		}
	}
	if got, want := domain.ResolveStoredPath(music, relWant), filepath.Join(music, "A", "b.m4a"); got != want {
		t.Errorf("ResolveStoredPath = %q, want %q", got, want)
	}
}

// The animated covers the backfill stores survive the next track-list read,
// which carries none; cover states and a lyrics refresh touch only their own
// columns.
func TestRecordDisplayAndSubtaskWrites(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-11-01T10:00:00Z")
	_, err := store.AddAlbum(ctx, AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Now: now})
	must(t, err)
	read := albumRead("1", now, "11")
	read.Album.Artwork = domain.Artwork{URL: "still", Colors: domain.ArtworkColors{Bg: "000000"}}
	must(t, store.ApplyAlbumRead(ctx, read))
	motion := domain.Artwork{MotionSquareURL: "square", MotionTallURL: "tall", MotionSquareColors: domain.ArtworkColors{Bg: "111111"}}
	must(t, store.SetAlbumMotionArtwork(ctx, "1", motion, now))
	read.Album.Artwork.URL = "still 2"
	must(t, store.ApplyAlbumRead(ctx, read))
	a, err := store.GetAlbum(ctx, "1")
	must(t, err)
	if a.Artwork.URL != "still 2" || a.Artwork.MotionSquareURL != "square" || a.Artwork.MotionTallURL != "tall" || a.Artwork.MotionSquareColors.Bg != "111111" {
		t.Fatalf("artwork = %+v, want the new still cover and the stored motion", a.Artwork)
	}
	if err := store.SetAlbumMotionArtwork(ctx, "gone", motion, now); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("motion for a missing album = %v, want ErrRecordNotFound", err)
	}

	must(t, store.SetCoverStates(ctx, domain.ResourceAlbum, "1", domain.CoverDone, "", now))
	must(t, store.SetCoverStates(ctx, domain.ResourceAlbum, "1", "", domain.CoverOff, now))
	if a, err = store.GetAlbum(ctx, "1"); err != nil || a.CoverState != domain.CoverDone || a.ArtistCoverState != domain.CoverOff {
		t.Fatalf("cover states = %q/%q (err %v), want done/off", a.CoverState, a.ArtistCoverState, err)
	}

	key := mainSlot(domain.ResourceAlbum, "1", "11")
	must(t, store.ClaimPath(ctx, key, "/music/a/01.m4a", "run-1", now))
	must(t, store.MarkFileDone(ctx, key, FileOutcome{Codec: "alac", QualityLabel: "24-bit/96 kHz", FileSize: 9, LyricsState: domain.LyricsFailed, RunID: "run-1", Now: now}))
	must(t, store.SetFileLyricsState(ctx, key, domain.LyricsFetched, now))
	f, err := store.GetFile(ctx, key)
	must(t, err)
	if f.LyricsState != domain.LyricsFetched || f.AudioState != domain.AudioDone || f.Codec != "alac" || f.FileSize != 9 || f.Path != filepath.FromSlash("a/01.m4a") {
		t.Fatalf("file after a lyrics refresh = %+v, want only lyrics_state changed", f)
	}
	assertRollupsConsistent(t, store)
}

// A file adopted at a track's path has no codec: asking for a quality must
// not add a second slot, which would download a byte-identical copy under a
// quality-suffixed name next to it.
func TestRequestSlotTreatsUnknownCodecAsPresent(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-11-04T10:00:00Z")
	_, err := store.AddAlbum(ctx, AlbumAdd{ID: "1", SongIDs: []string{"12"}, Source: domain.SourceManual, Now: now})
	must(t, err)
	must(t, store.ApplyAlbumRead(ctx, albumRead("1", now, "11", "12")))
	k12 := mainSlot(domain.ResourceAlbum, "1", "12")
	must(t, store.MarkFileDone(ctx, k12, FileOutcome{Path: "/music/Artist/Album 1/02 Song 12.m4a", RunID: "run-1", Now: now}))

	alac := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "1", SongID: "12", Slot: "alac"}
	if err := store.RequestSlot(ctx, alac, now); !errors.Is(err, ErrQualityPresent) {
		t.Fatalf("a quality of an adopted file: err = %v, want quality_present", err)
	}
	if _, err := store.GetFile(ctx, alac); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("the asked-for slot was added: err = %v", err)
	}
}

// A record keeps the pin it was added with; a later add does not move it.
func TestRecordPinIsSetOnceAtAdd(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "9", WantedAll: true, Source: domain.SourceLibrarySync, Storefront: "JP", Now: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "9", WantedAll: true, Source: domain.SourceManual, Storefront: "us", Now: now}); err != nil {
		t.Fatal(err)
	}
	album, err := store.GetAlbum(ctx, "9")
	if err != nil || album.PinnedStorefront != "jp" {
		t.Fatalf("pin = %q (%v), want jp", album.PinnedStorefront, err)
	}
	if _, err := store.AddPlaylist(ctx, PlaylistAdd{ID: "pl.1", Source: domain.SourceManual, Storefront: "kr", Now: now}); err != nil {
		t.Fatal(err)
	}
	if pl, err := store.GetPlaylist(ctx, "pl.1"); err != nil || pl.PinnedStorefront != "kr" {
		t.Fatalf("playlist pin = %q (%v)", pl.PinnedStorefront, err)
	}
	p, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "5", Source: domain.SourceManual, Storefront: "jp", AddedAt: now})
	if err != nil || p.Storefront != "jp" {
		t.Fatalf("pending = %+v, %v", p, err)
	}
	p, err = store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingSong, CatalogID: "5", Source: domain.SourceManual, Storefront: "us", AddedAt: now})
	if err != nil || p.Storefront != "jp" {
		t.Fatalf("re-added pending = %+v, %v, want the first storefront kept", p, err)
	}
}

func TestAddPendingMergesArtistIncludeAndCompletePreservesInFlightUpdate(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-11-01T10:00:00Z")

	// Submitting albums then singles takes the exact shelf-set union (albums,singles).
	a1, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "9", Source: domain.SourceManual, Include: domain.ArtistIncludeAlbums, AddedAt: now})
	must(t, err)
	if a1.Include != domain.ArtistIncludeAlbums {
		t.Fatalf("first include = %q, want albums", a1.Include)
	}
	merged, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "9", Source: domain.SourceManual, Include: domain.ArtistIncludeSingles, AddedAt: now.Add(time.Second)})
	must(t, err)
	if merged.Include != "albums,singles" {
		t.Fatalf("albums + singles = %q, want albums,singles", merged.Include)
	}
	// Re-adding an already-included shelf keeps the exact set intact.
	kept, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "9", Source: domain.SourceManual, Include: domain.ArtistIncludeAlbums, AddedAt: now.Add(2 * time.Second)})
	must(t, err)
	if kept.Include != "albums,singles" {
		t.Fatalf("albums,singles + albums = %q, want albums,singles", kept.Include)
	}
	// Completing the earlier albums snapshot while the row now holds
	// albums,singles leaves only the unresolved singles shelf pending.
	remaining, err := store.CompletePending(ctx, a1)
	must(t, err)
	if !remaining {
		t.Fatalf("CompletePending(albums) remaining = false, want true")
	}
	rows, err := store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != domain.ArtistIncludeSingles {
		t.Fatalf("after completing albums, pending = %+v, want one singles row", rows)
	}
	// Completing singles removes the row.
	remaining, err = store.CompletePending(ctx, rows[0])
	must(t, err)
	if remaining {
		t.Fatalf("CompletePending(singles) remaining = true, want false")
	}
	rows, err = store.ListPending(ctx, "")
	must(t, err)
	if len(rows) != 0 {
		t.Fatalf("pending after final complete = %+v, want empty", rows)
	}

	// Overrides changed mid-flight also keep the row pending with the full union
	// so the new overrides take effect on every wanted shelf.
	alac := []string{"alac"}
	aac := []string{"aac"}
	b1, err := store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "10", Source: domain.SourceManual, Include: domain.ArtistIncludeAlbums, Overrides: &config.DownloadOverrides{QualityPriority: &alac}, AddedAt: now})
	must(t, err)
	_, err = store.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "10", Source: domain.SourceManual, Include: domain.ArtistIncludeSingles, Overrides: &config.DownloadOverrides{QualityPriority: &aac}, AddedAt: now.Add(time.Second)})
	must(t, err)
	remaining, err = store.CompletePending(ctx, b1)
	must(t, err)
	if !remaining {
		t.Fatalf("CompletePending with changed overrides remaining = false, want true")
	}
	rows, err = store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != "albums,singles" {
		t.Fatalf("after override change, pending = %+v, want albums,singles", rows)
	}
}

func TestAddPendingExactMultiShelfUnionAndSubtractInSQLite(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-11-01T10:00:00Z")

	// 1. albums,music_videos + live -> albums,live,music_videos; completing
	// albums,music_videos leaves ONLY live (never degrades to all or singles).
	p1, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "101", Source: domain.SourceManual,
		Include: "albums,music_videos", AddedAt: now,
	})
	must(t, err)
	if p1.Include != "albums,music_videos" {
		t.Fatalf("p1.Include = %q, want albums,music_videos", p1.Include)
	}
	p2, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "101", Source: domain.SourceManual,
		Include: domain.ArtistIncludeLive, AddedAt: now.Add(time.Second),
	})
	must(t, err)
	if p2.Include != "albums,live,music_videos" {
		t.Fatalf("albums,music_videos + live = %q, want albums,live,music_videos", p2.Include)
	}
	rem, err := store.CompletePending(ctx, p1)
	must(t, err)
	if !rem {
		t.Fatal("CompletePending(albums,music_videos) remaining = false, want true")
	}
	rows, err := store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != domain.ArtistIncludeLive {
		t.Fatalf("after completing albums,music_videos, rows = %+v, want live", rows)
	}
	rem, err = store.CompletePending(ctx, rows[0])
	must(t, err)
	if rem {
		t.Fatal("CompletePending(live) remaining = true, want false")
	}

	// 2. albums + music_videos -> albums,music_videos; completing albums leaves music_videos.
	m1, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "102", Source: domain.SourceManual,
		Include: domain.ArtistIncludeAlbums, AddedAt: now,
	})
	must(t, err)
	m2, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "102", Source: domain.SourceManual,
		Include: domain.ArtistIncludeMusicVideos, AddedAt: now.Add(time.Second),
	})
	must(t, err)
	if m2.Include != "albums,music_videos" {
		t.Fatalf("albums + music_videos = %q, want albums,music_videos", m2.Include)
	}
	rem, err = store.CompletePending(ctx, m1)
	must(t, err)
	if !rem {
		t.Fatal("CompletePending(albums) remaining = false, want true")
	}
	rows, err = store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != domain.ArtistIncludeMusicVideos {
		t.Fatalf("after completing albums, rows = %+v, want music_videos", rows)
	}
	must(t, store.DeletePending(ctx, rows[0].ID))

	// 3. albums + live -> albums,live; completing albums leaves live (not singles).
	l1, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "103", Source: domain.SourceManual,
		Include: domain.ArtistIncludeAlbums, AddedAt: now,
	})
	must(t, err)
	l2, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "103", Source: domain.SourceManual,
		Include: domain.ArtistIncludeLive, AddedAt: now.Add(time.Second),
	})
	must(t, err)
	if l2.Include != "albums,live" {
		t.Fatalf("albums + live = %q, want albums,live", l2.Include)
	}
	rem, err = store.CompletePending(ctx, l1)
	must(t, err)
	if !rem {
		t.Fatal("CompletePending(albums) remaining = false, want true")
	}
	rows, err = store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != domain.ArtistIncludeLive {
		t.Fatalf("after completing albums, rows = %+v, want live", rows)
	}
	must(t, store.DeletePending(ctx, rows[0].ID))

	// 4. Default "" (all) + music_videos expands all to the 4 primary shelves
	// plus music_videos, and completing all leaves only music_videos.
	d1, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "104", Source: domain.SourceManual,
		Include: "", AddedAt: now,
	})
	must(t, err)
	d2, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "104", Source: domain.SourceManual,
		Include: domain.ArtistIncludeMusicVideos, AddedAt: now.Add(time.Second),
	})
	must(t, err)
	if d2.Include != "albums,singles,live,compilations,music_videos" {
		t.Fatalf("empty(all) + music_videos = %q, want albums,singles,live,compilations,music_videos", d2.Include)
	}
	rem, err = store.CompletePending(ctx, d1)
	must(t, err)
	if !rem {
		t.Fatal("CompletePending(all) remaining = false, want true")
	}
	rows, err = store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != domain.ArtistIncludeMusicVideos {
		t.Fatalf("after completing all, rows = %+v, want music_videos", rows)
	}
	must(t, store.DeletePending(ctx, rows[0].ID))

	// 5. AddPendingBatch merges multiple artist rows in one transaction cleanly.
	must(t, store.AddPendingBatch(ctx, []domain.PendingAdd{
		{Kind: domain.PendingArtist, CatalogID: "105", Source: domain.SourceManual, Include: domain.ArtistIncludeAlbums, AddedAt: now},
		{Kind: domain.PendingArtist, CatalogID: "105", Source: domain.SourceManual, Include: domain.ArtistIncludeLive, AddedAt: now},
		{Kind: domain.PendingArtist, CatalogID: "105", Source: domain.SourceManual, Include: domain.ArtistIncludeMusicVideos, AddedAt: now},
	}))
	rows, err = store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != "albums,live,music_videos" {
		t.Fatalf("AddPendingBatch merged rows = %+v, want albums,live,music_videos", rows)
	}
	must(t, store.DeletePending(ctx, rows[0].ID))

	// 6. raw + albums,music_videos (both orders) preserves music_videos as
	// raw,music_videos and subtracts cleanly when either side completes first.
	r1, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "106", Source: domain.SourceManual,
		Include: domain.ArtistIncludeRaw, AddedAt: now,
	})
	must(t, err)
	r2, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "106", Source: domain.SourceManual,
		Include: "albums,music_videos", AddedAt: now.Add(time.Second),
	})
	must(t, err)
	if r2.Include != "raw,music_videos" {
		t.Fatalf("raw + albums,music_videos = %q, want raw,music_videos", r2.Include)
	}
	rem, err = store.CompletePending(ctx, r1)
	must(t, err)
	if !rem {
		t.Fatal("CompletePending(raw) remaining = false, want true (music_videos)")
	}
	rows, err = store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != domain.ArtistIncludeMusicVideos {
		t.Fatalf("after completing raw, rows = %+v, want music_videos", rows)
	}
	rem, err = store.CompletePending(ctx, rows[0])
	must(t, err)
	if rem {
		t.Fatal("CompletePending(music_videos) remaining = true, want false")
	}

	s1, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "107", Source: domain.SourceManual,
		Include: "albums,music_videos", AddedAt: now,
	})
	must(t, err)
	s2, err := store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingArtist, CatalogID: "107", Source: domain.SourceManual,
		Include: domain.ArtistIncludeRaw, AddedAt: now.Add(time.Second),
	})
	must(t, err)
	if s2.Include != "raw,music_videos" {
		t.Fatalf("albums,music_videos + raw = %q, want raw,music_videos", s2.Include)
	}
	rem, err = store.CompletePending(ctx, s1)
	must(t, err)
	if !rem {
		t.Fatal("CompletePending(albums,music_videos) remaining = false, want true (raw)")
	}
	rows, err = store.ListPending(ctx, domain.PendingAddPending)
	must(t, err)
	if len(rows) != 1 || rows[0].Include != domain.ArtistIncludeRaw {
		t.Fatalf("after completing albums,music_videos, rows = %+v, want raw", rows)
	}
	rem, err = store.CompletePending(ctx, rows[0])
	must(t, err)
	if rem {
		t.Fatal("CompletePending(raw) remaining = true, want false")
	}
}

func TestResumeOwnersExcludesCompletedAndInactiveRecords(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	// Album 1: completed (all done) -> excluded.
	_, err := store.AddAlbum(ctx, AlbumAdd{ID: "1", WantedAll: true, Source: domain.SourceManual, Now: now})
	must(t, err)
	must(t, store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "1", Name: "Done Album", ReleaseTrackCount: 1},
		Tracks: []domain.Track{
			{AlbumID: "1", SongID: "s1", TrackNumber: 1, SongNumber: 1, Name: "T1"},
		},
		Storefront: "us", Now: now,
	}))
	must(t, store.MarkFileDone(ctx, mainSlot(domain.ResourceAlbum, "1", "s1"), FileOutcome{Codec: "alac", Path: "/music/1.m4a", Now: now}))

	// Album 2: pending slot -> included.
	_, err = store.AddAlbum(ctx, AlbumAdd{ID: "2", WantedAll: true, Source: domain.SourceManual, Now: now})
	must(t, err)
	must(t, store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "2", Name: "Pending Album", ReleaseTrackCount: 1},
		Tracks: []domain.Track{
			{AlbumID: "2", SongID: "s2", TrackNumber: 1, SongNumber: 1, Name: "T2"},
		},
		Storefront: "us", Now: now,
	}))

	// Album 3: running slot -> included.
	_, err = store.AddAlbum(ctx, AlbumAdd{ID: "3", WantedAll: true, Source: domain.SourceManual, Now: now})
	must(t, err)
	must(t, store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "3", Name: "Running Album", ReleaseTrackCount: 1},
		Tracks: []domain.Track{
			{AlbumID: "3", SongID: "s3", TrackNumber: 1, SongNumber: 1, Name: "T3"},
		},
		Storefront: "us", Now: now,
	}))
	must(t, store.ClaimPath(ctx, mainSlot(domain.ResourceAlbum, "3", "s3"), "/music/3.m4a", "run-3", now))

	// Album 4: failed slot whose track later became unavailable -> excluded.
	_, err = store.AddAlbum(ctx, AlbumAdd{ID: "4", WantedAll: true, Source: domain.SourceManual, Now: now})
	must(t, err)
	must(t, store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "4", Name: "Gone Track Album", ReleaseTrackCount: 1},
		Tracks: []domain.Track{
			{AlbumID: "4", SongID: "s4", TrackNumber: 1, SongNumber: 1, Name: "T4"},
		},
		Storefront: "us", Now: now,
	}))
	_, err = store.MarkFileFailed(ctx, mainSlot(domain.ResourceAlbum, "4", "s4"), FileFailure{Error: "boom", RunID: "r4", Now: now, GiveUpAfter: 3})
	must(t, err)
	must(t, store.ApplyAlbumRead(ctx, AlbumRead{
		Album:      domain.Album{ID: "4", Name: "Gone Track Album", ReleaseTrackCount: 1},
		Tracks:     nil,
		Storefront: "us", Now: now.Add(time.Minute),
	}))

	// Playlist pl.1: active failed slot -> included.
	_, err = store.AddPlaylist(ctx, PlaylistAdd{ID: "pl.1", Source: domain.SourceManual, Now: now})
	must(t, err)
	must(t, store.ApplyPlaylistRead(ctx, PlaylistRead{
		Playlist:   domain.Playlist{ID: "pl.1", Name: "Failed Playlist"},
		Tracks:     []domain.PlaylistTrack{{PlaylistID: "pl.1", SongID: "p1", Position: 1, Name: "P1"}},
		Storefront: "us", Now: now,
	}))
	_, err = store.MarkFileFailed(ctx, mainSlot(domain.ResourcePlaylist, "pl.1", "p1"), FileFailure{Error: "boom", RunID: "rp1", Now: now, GiveUpAfter: 3})
	must(t, err)

	// Playlist pl.2: completed -> excluded.
	_, err = store.AddPlaylist(ctx, PlaylistAdd{ID: "pl.2", Source: domain.SourceManual, Now: now})
	must(t, err)
	must(t, store.ApplyPlaylistRead(ctx, PlaylistRead{
		Playlist:   domain.Playlist{ID: "pl.2", Name: "Done Playlist"},
		Tracks:     []domain.PlaylistTrack{{PlaylistID: "pl.2", SongID: "p2", Position: 1, Name: "P2"}},
		Storefront: "us", Now: now,
	}))
	must(t, store.MarkFileDone(ctx, mainSlot(domain.ResourcePlaylist, "pl.2", "p2"), FileOutcome{Codec: "alac", Path: "/music/p2.m4a", Now: now}))

	// One-off runs: queued stays, completed excluded.
	must(t, store.CreateJob(ctx, domain.Job{ID: "job-live", Input: "station", Type: "station", Storefront: "us", Status: domain.JobQueued, CreatedAt: now, UpdatedAt: now}))
	must(t, store.CreateJob(ctx, domain.Job{ID: "job-done", Input: "station", Type: "station", Storefront: "us", Status: domain.JobCompleted, CreatedAt: now, UpdatedAt: now}))

	got, err := store.ResumeOwners(ctx)
	must(t, err)
	slices.Sort(got)
	want := []string{"album:2", "album:3", "job-live", "playlist:pl.1"}
	if !slices.Equal(got, want) {
		t.Fatalf("ResumeOwners = %v, want %v", got, want)
	}

	// Removing the failed track from pl.1 drops it from both HasResumableSlots and ResumeOwners.
	if has, err := store.HasResumableSlots(ctx, domain.ResourcePlaylist, "pl.1"); err != nil || !has {
		t.Fatalf("HasResumableSlots(pl.1 before removal) = %v, %v; want true", has, err)
	}
	must(t, store.ApplyPlaylistRead(ctx, PlaylistRead{
		Playlist:   domain.Playlist{ID: "pl.1", Name: "Failed Playlist"},
		Tracks:     nil,
		Storefront: "us", Now: now.Add(time.Minute),
	}))
	if has, err := store.HasResumableSlots(ctx, domain.ResourcePlaylist, "pl.1"); err != nil || has {
		t.Fatalf("HasResumableSlots(pl.1 after removal) = %v, %v; want false", has, err)
	}
	if has, err := store.HasResumableSlots(ctx, domain.ResourceAlbum, "4"); err != nil || has {
		t.Fatalf("HasResumableSlots(album 4 unlisted failed) = %v, %v; want false", has, err)
	}
}
