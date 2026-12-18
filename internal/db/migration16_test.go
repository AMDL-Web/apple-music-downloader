package db

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/domain"
	"amdl/internal/pathformat"
)

func TestMigration16MusicVideoRecordLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	downloads := filepath.Join(t.TempDir(), "downloads")
	st, err := OpenWith(filepath.Join(t.TempDir(), "amdl.db"), Options{DownloadsDir: downloads})
	if err != nil {
		t.Fatalf("OpenWith: %v", err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	mv, err := st.AddMusicVideo(ctx, MusicVideoAdd{
		ID:         "1558533900",
		Source:     domain.SourceManual,
		Storefront: "jp",
		Now:        now,
	})
	if err != nil {
		t.Fatalf("AddMusicVideo: %v", err)
	}
	if mv.State != domain.RecordNone || mv.TracksWanted != 1 || mv.TracksDone != 0 || mv.ResolvedAt != nil {
		t.Fatalf("unexpected initial music video record: %+v", mv)
	}

	// Unresolved music-video should be eligible and listed in ResumeOwners.
	eligible, err := st.ListEligibleRecords(ctx, now)
	if err != nil {
		t.Fatalf("ListEligibleRecords: %v", err)
	}
	if len(eligible) != 1 || eligible[0].Kind != domain.ResourceMusicVideo || eligible[0].ID != "1558533900" {
		t.Fatalf("ListEligibleRecords = %+v, want [music-video/1558533900]", eligible)
	}
	owners, err := st.ResumeOwners(ctx)
	if err != nil {
		t.Fatalf("ResumeOwners: %v", err)
	}
	if len(owners) != 1 || owners[0] != "music-video:1558533900" {
		t.Fatalf("ResumeOwners = %+v, want [music-video:1558533900]", owners)
	}

	// Preview metadata applies while unresolved and unnamed.
	applied, err := st.SetRecordPreviewMetadata(ctx, domain.ResourceMusicVideo, "1558533900", JobPreviewMetadata{
		Title:      "Never Gonna Give You Up",
		ArtistName: "Rick Astley",
		AlbumName:  "Whenever You Need Somebody",
		DurationMS: 213000,
	})
	if err != nil || !applied {
		t.Fatalf("SetRecordPreviewMetadata = (%v, %v), want (true, nil)", applied, err)
	}

	// Resolve via catalog read.
	err = st.ApplyMusicVideoRead(ctx, MusicVideoRead{
		MusicVideo: domain.MusicVideo{
			ID:          "1558533900",
			Name:        "Never Gonna Give You Up",
			ArtistName:  "Rick Astley",
			ArtistID:    "669771",
			AlbumName:   "Whenever You Need Somebody",
			AlbumID:     "1440890980",
			ReleaseDate: "1987-07-27",
			Genre:       "Pop",
			DurationMS:  213000,
			ISRC:        "GBARL9300135",
		},
		Storefront: "jp",
		Now:        now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("ApplyMusicVideoRead: %v", err)
	}

	slots, err := st.DueSlots(ctx, domain.ResourceMusicVideo, "1558533900", now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("DueSlots: %v", err)
	}
	if len(slots) != 1 || slots[0].Kind != "music-video" || slots[0].File.SongID != "1558533900" || slots[0].Name != "Never Gonna Give You Up" {
		t.Fatalf("DueSlots = %+v, want 1 music-video slot", slots)
	}

	// Complete the main slot and confirm rollup transitions to complete.
	outPath := filepath.Join(downloads, "music-videos", "Rick Astley", "Never Gonna Give You Up.m4v")
	key := domain.FileKey{
		OwnerKind: domain.ResourceMusicVideo,
		OwnerID:   "1558533900",
		SongID:    "1558533900",
		Slot:      domain.SlotMain,
	}
	if err := st.MarkFileDone(ctx, key, FileOutcome{
		RunID:        "video-run",
		Path:         outPath,
		Codec:        "h264",
		QualityLabel: "1080p",
		Bitrate:      5400,
		FileSize:     123456,
		Now:          now.Add(3 * time.Second),
	}); err != nil {
		t.Fatalf("MarkFileDone: %v", err)
	}

	mv, err = st.GetMusicVideo(ctx, "1558533900")
	if err != nil {
		t.Fatalf("GetMusicVideo: %v", err)
	}
	if mv.State != domain.RecordComplete || mv.TracksDone != 1 || mv.TracksWanted != 1 || mv.CompletedAt == nil {
		t.Fatalf("expected complete music video, got %+v", mv)
	}

	// Completed MV is no longer a resume owner, appears in RecordMarks and ListMusicVideos.
	owners, err = st.ResumeOwners(ctx)
	if err != nil {
		t.Fatalf("ResumeOwners after done: %v", err)
	}
	if len(owners) != 0 {
		t.Fatalf("ResumeOwners after done = %+v, want empty", owners)
	}
	marks, err := st.RecordMarks(ctx, domain.ResourceMusicVideo, []string{"1558533900"})
	if err != nil {
		t.Fatalf("RecordMarks: %v", err)
	}
	if m, ok := marks["1558533900"]; !ok || m.Kind != domain.ResourceMusicVideo || m.State != domain.RecordComplete || m.TracksDone != 1 {
		t.Fatalf("RecordMarks = %+v", marks)
	}
	listed, total, err := st.ListMusicVideos(ctx, RecordFilter{Query: "Rick"})
	if err != nil || total != 1 || len(listed) != 1 || listed[0].Record.ID != "1558533900" {
		t.Fatalf("ListMusicVideos = (%+v, %d, %v)", listed, total, err)
	}
	if file, mark := listed[0].Record.File, marks[mv.ID].File; file == nil || mv.File == nil || mark == nil || *file != *mv.File || *file != *mark ||
		file.Codec != "h264" || file.QualityLabel != "1080p" || file.FileSize != 123456 || file.LastJobID != "video-run" {
		t.Fatalf("completed main file: list %+v, detail %+v, mark %+v", file, mv.File, mark)
	}
	counts, err := st.CountRecords(ctx, domain.ResourceMusicVideo, now.Add(4*time.Second))
	if err != nil || counts.Total != 1 || counts.States[domain.RecordComplete] != 1 {
		t.Fatalf("CountRecords = (%+v, %v)", counts, err)
	}

	// Disk check scope tracks music-video:<id>.
	chk, err := st.StartCheckRun(ctx, domain.CheckManual, domain.NewCheckScope(&domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: "1558533900"}), now.Add(5*time.Second))
	if err != nil {
		t.Fatalf("StartCheckRun: %v", err)
	}
	if err := st.FinishCheckRun(ctx, chk.ID, 1, 0, "", now.Add(6*time.Second)); err != nil {
		t.Fatalf("FinishCheckRun: %v", err)
	}
	lastChk, ok, err := st.LastCheckRun(ctx)
	if err != nil || !ok || lastChk.ID != chk.ID {
		t.Fatalf("LastCheckRun = (%+v, %v, %v)", lastChk, ok, err)
	}

	// Reset re-arms slot to pending and restores state to none.
	resetN, err := st.ResetFiles(ctx, FileReset{Kind: domain.ResourceMusicVideo, ID: "1558533900", Now: now.Add(7 * time.Second)})
	if err != nil || resetN != 1 {
		t.Fatalf("ResetFiles = (%d, %v), want (1, nil)", resetN, err)
	}
	mv, err = st.GetMusicVideo(ctx, "1558533900")
	if err != nil || mv.State != domain.RecordNone || mv.TracksDone != 0 || mv.File != nil {
		t.Fatalf("after reset = (%+v, %v)", mv, err)
	}

	// Delete removes record and leaves tombstone.
	if _, err := st.DeleteRecord(ctx, domain.ResourceMusicVideo, "1558533900", now.Add(8*time.Second)); err != nil {
		t.Fatalf("DeleteRecord: %v", err)
	}
	if _, err := st.GetMusicVideo(ctx, "1558533900"); err != ErrRecordNotFound {
		t.Fatalf("GetMusicVideo after delete = %v, want ErrRecordNotFound", err)
	}
	tombs, err := st.Tombstoned(ctx, domain.ResourceMusicVideo, []string{"1558533900"})
	if err != nil || !tombs["1558533900"] {
		t.Fatalf("Tombstoned = (%+v, %v), want true", tombs, err)
	}
}

func TestMigration16EmbeddedTrackKindsAndPathOwnerLookup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	downloads := filepath.Join(t.TempDir(), "downloads")
	st, err := OpenWith(filepath.Join(t.TempDir(), "amdl.db"), Options{DownloadsDir: downloads})
	if err != nil {
		t.Fatalf("OpenWith: %v", err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	// Album with 1 song + 1 embedded music video.
	if _, err := st.AddAlbum(ctx, AlbumAdd{ID: "alb-1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatalf("AddAlbum: %v", err)
	}
	if err := st.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "alb-1", Name: "Mixed Album", ArtistName: "Artist", ReleaseTrackCount: 2},
		Tracks: []domain.Track{
			{SongID: "s-1", Name: "Song 1", ArtistName: "Artist", DiscNumber: 1, TrackNumber: 1, SongNumber: 1},
			{SongID: "mv-1", Kind: "music-video", Name: "Video 1", ArtistName: "Artist", DiscNumber: 1, TrackNumber: 2, SongNumber: 2},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatalf("ApplyAlbumRead: %v", err)
	}
	tracks, err := st.ListAlbumTracks(ctx, "alb-1")
	if err != nil || len(tracks) != 2 {
		t.Fatalf("ListAlbumTracks = (%+v, %v)", tracks, err)
	}
	if tracks[0].MediaKind() != "song" || tracks[1].MediaKind() != "music-video" {
		t.Fatalf("unexpected album track kinds: %+v", tracks)
	}
	slots, err := st.DueSlots(ctx, domain.ResourceAlbum, "alb-1", now)
	if err != nil || len(slots) != 2 || slots[0].Kind != "song" || slots[1].Kind != "music-video" {
		t.Fatalf("album DueSlots = (%+v, %v)", slots, err)
	}

	// Playlist with 1 song + 1 embedded music video.
	if _, err := st.AddPlaylist(ctx, PlaylistAdd{ID: "pl.1", Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatalf("AddPlaylist: %v", err)
	}
	if err := st.ApplyPlaylistRead(ctx, PlaylistRead{
		Playlist: domain.Playlist{ID: "pl.1", Name: "Mixed Playlist"},
		Tracks: []domain.PlaylistTrack{
			{SongID: "s-1", Name: "Song 1", ArtistName: "Artist", Position: 1},
			{SongID: "mv-2", Kind: "music-video", Name: "Video 2", ArtistName: "Artist", Position: 2},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatalf("ApplyPlaylistRead: %v", err)
	}
	plTracks, err := st.ListPlaylistTracks(ctx, "pl.1")
	if err != nil || len(plTracks) != 2 || plTracks[0].MediaKind() != "song" || plTracks[1].MediaKind() != "music-video" {
		t.Fatalf("ListPlaylistTracks = (%+v, %v)", plTracks, err)
	}
	plSlots, err := st.DueSlots(ctx, domain.ResourcePlaylist, "pl.1", now)
	if err != nil || len(plSlots) != 2 || plSlots[0].Kind != "song" || plSlots[1].Kind != "music-video" {
		t.Fatalf("playlist DueSlots = (%+v, %v)", plSlots, err)
	}

	// FindFilePathOwner detects case-insensitive Unicode collision using idx_files_path_fold.
	mvPath := filepath.Join(downloads, "music-videos", "Björk", "Été.m4v")
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO files(owner_kind,owner_id,song_id,slot,audio_state,lyrics_state,path,path_fold,updated_at)
		 VALUES('music-video','mv-a','mv-a','main','done','none',?,?,?)`,
		"music-videos/Björk/Été.m4v", pathformat.FoldPath("music-videos/Björk/Été.m4v"), formatTime(now)); err != nil {
		t.Fatalf("seed mv file: %v", err)
	}
	owner, err := st.FindFilePathOwner(ctx, filepath.Join(downloads, "music-videos", "björk", "été.m4v"), "mv-b")
	if err != nil || owner != "mv-a" {
		t.Fatalf("FindFilePathOwner(mv-b) = (%q, %v), want (mv-a, nil)", owner, err)
	}
	owner, err = st.FindFilePathOwner(ctx, mvPath, "mv-a")
	if err != nil || owner != "" {
		t.Fatalf("FindFilePathOwner(self) = (%q, %v), want ('', nil)", owner, err)
	}

	rows, err := st.readDB.QueryContext(ctx,
		`EXPLAIN QUERY PLAN SELECT song_id FROM files WHERE path_fold <> '' AND path_fold = ? AND song_id <> ? LIMIT 1`,
		pathformat.FoldPath("music-videos/Björk/Été.m4v"), "mv-b")
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail)
		plan.WriteByte('\n')
	}
	if !strings.Contains(plan.String(), "idx_files_path_fold") {
		t.Fatalf("expected FindFilePathOwner to use idx_files_path_fold, got:\n%s", plan.String())
	}

	// Additional audio quality slots (e.g. alac) must never be created for
	// standalone music videos or embedded music-video tracks inside albums.
	if err := st.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "s-1", Slot: domain.SlotMain}, FileOutcome{
		Path: filepath.Join(downloads, "Artist", "Mixed Album", "01 Song 1.m4a"), Codec: "aac", FileSize: 100, Now: now,
	}); err != nil {
		t.Fatalf("MarkFileDone(song): %v", err)
	}
	if err := st.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "mv-1", Slot: domain.SlotMain}, FileOutcome{
		Path: filepath.Join(downloads, "Artist", "Mixed Album", "02 Video 1.m4v"), Codec: "h264", QualityLabel: "1080p", FileSize: 200, Now: now,
	}); err != nil {
		t.Fatalf("MarkFileDone(embedded mv): %v", err)
	}
	if err := st.RequestSlots(ctx, domain.ResourceAlbum, "alb-1", nil, "alac", now.Add(time.Second)); err != nil {
		t.Fatalf("RequestSlots(mixed album, alac): %v", err)
	}
	due, err := st.DueSlots(ctx, domain.ResourceAlbum, "alb-1", now.Add(time.Second))
	if err != nil {
		t.Fatalf("DueSlots after RequestSlots: %v", err)
	}
	if len(due) != 1 || due[0].File.SongID != "s-1" || due[0].File.Slot != "alac" {
		t.Fatalf("mixed album extra audio slot due = %+v, want only song s-1 alac (never embedded mv-1)", due)
	}
	if err := st.RequestSlot(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "mv-1", Slot: "alac"}, now.Add(time.Second)); err != ErrQualityPresent {
		t.Fatalf("RequestSlot(embedded mv, alac) = %v, want ErrQualityPresent", err)
	}
	if err := st.RequestSlot(ctx, domain.FileKey{OwnerKind: domain.ResourceMusicVideo, OwnerID: "mv-a", SongID: "mv-a", Slot: "alac"}, now.Add(time.Second)); err == nil {
		t.Fatalf("RequestSlot(standalone music-video, alac) succeeded, want error")
	}
	if err := st.RequestSlots(ctx, domain.ResourceMusicVideo, "mv-a", nil, "alac", now.Add(time.Second)); err == nil {
		t.Fatalf("RequestSlots(standalone music-video, alac) succeeded, want error")
	}
}
