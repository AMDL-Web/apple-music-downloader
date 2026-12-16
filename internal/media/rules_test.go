package media

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/outputrule"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func TestOutputRulesEndToEndMP4AndFLACTags(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	pipeline, err := outputrule.Compile([]outputrule.Rule{
		{
			ID:        "strip-suffix",
			Enabled:   true,
			Processor: outputrule.ProcessorStripAlbumSuffix,
			Params:    map[string]string{"suffixes": "single,ep", "apply_to": outputrule.ApplyBoth},
		},
		{
			ID:        "clean-title",
			Enabled:   true,
			Processor: outputrule.ProcessorTextReplace,
			Params:    map[string]string{"field": "title", "apply_to": outputrule.ApplyTags, "match_mode": "suffix", "pattern": " (Single Version)", "replacement": ""},
		},
		{
			ID:        "date-year",
			Enabled:   true,
			Processor: outputrule.ProcessorFormatDateTag,
			Params:    map[string]string{"format": "YYYY"},
		},
		{
			ID:        "roon-alac",
			Enabled:   true,
			Processor: outputrule.ProcessorTagOnALACDamage,
			Params:    map[string]string{"tag_key": "ROONTRACKTAG", "value": "ALAC Broken ({format})", "mode": "set"},
		},
		{
			ID:        "keep-raw-album",
			Enabled:   true,
			Processor: outputrule.ProcessorMapTag,
			Params:    map[string]string{"source": "album_raw", "target_key": "ORIGALBUM", "overwrite": "always"},
		},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	song := applemusic.Song{
		ID: "1001", ArtistID: "2001", AlbumID: "3001",
		Name: "Midnight (Single Version)", ArtistName: "Ado", AlbumName: "Midnight - Single",
		AlbumArtist: "Ado", GenreNames: []string{"J-Pop"},
		TrackNumber: 1, TrackCount: 1, DiscNumber: 1, DiscCount: 1,
		AlbumRelease: "2026-04-12", ReleaseDate: "2026-04-12", RecordLabel: "Universal",
		ISRC: "JPPO02600001", UPC: "00602465000001",
	}
	rt := tagRuleRuntime{
		codec:      "alac",
		quality:    "24-bit/96 kHz",
		alacBroken: "result=damaged; noEnd=1; frames=2108; format=24/96000; bad=#10@0.427:noEnd; by=amdl",
		alacDamage: &domain.ALACDamage{TotalFrames: 2108, PatchedPackets: 1},
		bitDepth:   24,
		sampleRate: 96000,
	}

	path := filepath.Join(t.TempDir(), "track.m4a")
	if err := os.WriteFile(path, metadataTestMP4(bytes.Repeat([]byte("audio"), 128), false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := newMP4ProcessorWithRules(cfg, pipeline).writeMetadataWithRules(t.Context(), path, song, "", nil, replayGainTags{}, rt); err != nil {
		t.Fatalf("writeMetadataWithRules: %v", err)
	}
	m4aTags, _, _, err := readMP4MetadataAsFLAC(path)
	if err != nil {
		t.Fatalf("readMP4MetadataAsFLAC: %v", err)
	}
	flacTags := buildFLACTagsWithRules(cfg.Download, pipeline, song, "", rt)

	toMap := func(tags []flacTag) map[string]string {
		m := map[string]string{}
		for _, tg := range tags {
			m[tg.Key] = tg.Value
		}
		return m
	}
	for kind, got := range map[string]map[string]string{"M4A": toMap(m4aTags), "FLAC": toMap(flacTags)} {
		checks := map[string]string{
			"ALBUM":        "Midnight",
			"ALBUMSORT":    "Midnight",
			"TITLE":        "Midnight",
			"TITLESORT":    "Midnight",
			"DATE":         "2026",
			"RELEASETIME":  "2026-04-12",
			"ROONTRACKTAG": "ALAC Broken (24/96000)",
			"ORIGALBUM":    "Midnight - Single",
			"ALACBROKEN":   rt.alacBroken,
		}
		for k, want := range checks {
			if got[k] != want {
				t.Errorf("%s %s = %q, want %q", kind, k, got[k], want)
			}
		}
	}

	// Verify disabled_tags still removes ALACBROKEN while preserving ROONTRACKTAG
	// written by tag_on_alac_damage.
	cfg.Download.DisabledTags = []string{"ALACBROKEN"}
	if err := newMP4ProcessorWithRules(cfg, pipeline).writeMetadataWithRules(t.Context(), path, song, "", nil, replayGainTags{}, rt); err != nil {
		t.Fatalf("writeMetadataWithRules disabled: %v", err)
	}
	m4aTags, _, _, err = readMP4MetadataAsFLAC(path)
	if err != nil {
		t.Fatalf("readMP4MetadataAsFLAC disabled: %v", err)
	}
	m4aMap := toMap(m4aTags)
	if m4aMap["ALACBROKEN"] != "" {
		t.Errorf("disabled ALACBROKEN still written: %q", m4aMap["ALACBROKEN"])
	}
	if m4aMap["ROONTRACKTAG"] != "ALAC Broken (24/96000)" {
		t.Errorf("ROONTRACKTAG missing when ALACBROKEN disabled: %q", m4aMap["ROONTRACKTAG"])
	}
}

func TestAlbumFolderCollisionAutoDisambiguation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	downloads := filepath.Join(t.TempDir(), "downloads")
	st, err := db.OpenWith(filepath.Join(t.TempDir(), "amdl.db"), db.Options{DownloadsDir: downloads})
	if err != nil {
		t.Fatalf("db.OpenWith: %v", err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Download.DownloadsDir = downloads
	cfg.Download.LibraryPathFormat = "library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}"

	mgr, err := outputrule.NewManager(nil, []outputrule.Rule{{
		ID:        "strip",
		Enabled:   true,
		Processor: outputrule.ProcessorStripAlbumSuffix,
		Params:    map[string]string{"suffixes": "single,ep", "apply_to": outputrule.ApplyBoth},
	}})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	d := NewDownloaderFrom(config.NewStore(cfg), nil, nil, nil, nil)
	d.SetRules(mgr)
	d.SetAlbumDirChecker(st)

	fullAlbum := applemusic.Collection{
		ID: "111", Name: "Midnight", Artist: "Ado",
		Tracks: []applemusic.Song{{ID: "s1", Name: "Intro", ArtistName: "Ado", AlbumName: "Midnight", AlbumArtist: "Ado", AlbumID: "111", TrackNumber: 1}},
	}
	leadSingle := applemusic.Collection{
		ID: "222", Name: "Midnight - Single", Artist: "Ado",
		Tracks: []applemusic.Song{{ID: "s2", Name: "Midnight", ArtistName: "Ado", AlbumName: "Midnight - Single", AlbumArtist: "Ado", AlbumID: "222", TrackNumber: 1}},
	}

	seedAlbumFile := func(col applemusic.Collection, trackPath string) {
		t.Helper()
		now := time.Now().UTC()
		if _, err := st.AddAlbum(ctx, db.AlbumAdd{
			ID: col.ID, WantedAll: true, Source: domain.SourceManual, Storefront: "us", Now: now,
		}); err != nil {
			t.Fatalf("AddAlbum %s: %v", col.ID, err)
		}
		if err := st.ApplyAlbumRead(ctx, albumRead(col, "us")); err != nil {
			t.Fatalf("ApplyAlbumRead %s: %v", col.ID, err)
		}
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: col.ID, SongID: col.Tracks[0].ID, Slot: domain.SlotMain}
		if err := st.ClaimPath(ctx, key, trackPath, "run_"+col.ID, now); err != nil {
			t.Fatalf("ClaimPath %s: %v", col.ID, err)
		}
	}

	// 1. Single lands first (no collision): library/Ado/Midnight/
	job1 := d.withConfig(cfg)
	resSingle := resolvedCollection{Placements: albumPlacements(leadSingle)}
	rel1 := job1.preparePlacements(ctx, &resSingle)
	pSingle := libraryTrackPathFor(cfg, resSingle.Placements[0], "alac", "")
	coverSingle, _ := libraryPlacementCoverDirs(cfg, resSingle.Placements[0])
	wantDir1 := filepath.Join(downloads, "library", "Ado", "Midnight")
	if filepath.Dir(pSingle) != wantDir1 || coverSingle != wantDir1 {
		t.Fatalf("single first: track=%q cover=%q, want dir %q", pSingle, coverSingle, wantDir1)
	}
	// Simulate persisted file row for single 222.
	seedAlbumFile(leadSingle, pSingle)
	rel1()

	// 2. Full album 111 arrives later: detects collision with 222 and auto-appends [111]!
	job2 := d.withConfig(cfg)
	resAlbum := resolvedCollection{Placements: albumPlacements(fullAlbum)}
	rel2 := job2.preparePlacements(ctx, &resAlbum)
	pAlbum := libraryTrackPathFor(cfg, resAlbum.Placements[0], "alac", "")
	coverAlbum, _ := libraryPlacementCoverDirs(cfg, resAlbum.Placements[0])
	wantDir2 := filepath.Join(downloads, "library", "Ado", "Midnight [111]")
	if filepath.Dir(pAlbum) != wantDir2 || coverAlbum != wantDir2 {
		t.Fatalf("album collision: track=%q cover=%q, want dir %q", pAlbum, coverAlbum, wantDir2)
	}
	seedAlbumFile(fullAlbum, pAlbum)
	rel2()

	// 3. Even if single 222 is deleted from DB, album 111 stays sticky in Midnight [111]!
	if _, err := st.DeleteRecord(ctx, domain.ResourceAlbum, "222", time.Now().UTC()); err != nil {
		t.Fatalf("DeleteRecord 222: %v", err)
	}
	job3 := d.withConfig(cfg)
	resAlbumAgain := resolvedCollection{Placements: albumPlacements(fullAlbum)}
	rel3 := job3.preparePlacements(ctx, &resAlbumAgain)
	pAlbumAgain := libraryTrackPathFor(cfg, resAlbumAgain.Placements[0], "alac", "")
	if filepath.Dir(pAlbumAgain) != wantDir2 {
		t.Fatalf("sticky folder: got %q, want %q", filepath.Dir(pAlbumAgain), wantDir2)
	}
	rel3()

	// 4. Concurrent jobs (album 333 + single 444) overlapping in-flight before DB writes must never land in the same folder.
	alb3 := applemusic.Collection{ID: "333", Name: "Dawn", Artist: "Yoasobi", Tracks: []applemusic.Song{{ID: "t3", Name: "Dawn", TrackNumber: 1}}}
	alb4 := applemusic.Collection{ID: "444", Name: "Dawn - Single", Artist: "Yoasobi", Tracks: []applemusic.Song{{ID: "t4", Name: "Dawn", TrackNumber: 1}}}
	var wg sync.WaitGroup
	var prepared sync.WaitGroup
	prepared.Add(2)
	dirs := make([]string, 2)
	start := make(chan struct{})
	releaseGate := make(chan struct{})
	for idx, col := range []applemusic.Collection{alb3, alb4} {
		wg.Add(1)
		go func(i int, c applemusic.Collection) {
			defer wg.Done()
			<-start
			jd := d.withConfig(cfg)
			rc := resolvedCollection{Placements: albumPlacements(c)}
			rel := jd.preparePlacements(ctx, &rc)
			defer rel()
			dirs[i] = filepath.Dir(libraryTrackPathFor(cfg, rc.Placements[0], "alac", ""))
			prepared.Done()
			<-releaseGate
		}(idx, col)
	}
	close(start)
	prepared.Wait()
	close(releaseGate)
	wg.Wait()
	if dirs[0] == dirs[1] {
		t.Fatalf("concurrent same-name albums collided on %q", dirs[0])
	}
	if !strings.Contains(dirs[0], "[") && !strings.Contains(dirs[1], "[") {
		t.Fatalf("expected one concurrent album to append [AlbumId], got %v", dirs)
	}

	// 5. Template already containing {AlbumId} must NOT double-append [AlbumId].
	cfgWithID := cfg
	cfgWithID.Download.LibraryPathFormat = "library/{AlbumArtist}/{AlbumName} [{AlbumId}]/{SongNumber:02d}. {SongName}"
	jdID := d.withConfig(cfgWithID)
	rcID := resolvedCollection{Placements: albumPlacements(leadSingle)}
	relID := jdID.preparePlacements(ctx, &rcID)
	defer relID()
	pWithID := libraryTrackPathFor(cfgWithID, rcID.Placements[0], "alac", "")
	if strings.Count(pWithID, "[222]") != 1 {
		t.Fatalf("expected single [222] in %q", pWithID)
	}
}

func TestThirdPartyOutputRulesInterop(t *testing.T) {
	t.Parallel()
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	flacBin, err := exec.LookPath("flac")
	if err != nil {
		t.Skip("flac not installed")
	}
	metaflacBin, err := exec.LookPath("metaflac")
	if err != nil {
		t.Skip("metaflac not installed")
	}

	dir := t.TempDir()
	wavPath := filepath.Join(dir, "tone.wav")
	m4aPath := filepath.Join(dir, "track.m4a")
	pcm := synthFLACTestPCM(8192, 2, 16)
	if err := writeFLACTestWAV(wavPath, 44100, 2, 16, pcm); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(ffmpegBin, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", m4aPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg alac: %v (%s)", err, out)
	}

	pipeline, err := outputrule.Compile([]outputrule.Rule{
		{ID: "strip", Enabled: true, Processor: outputrule.ProcessorStripAlbumSuffix, Params: map[string]string{"suffixes": "single,ep", "apply_to": outputrule.ApplyBoth}},
		{ID: "year", Enabled: true, Processor: outputrule.ProcessorFormatDateTag, Params: map[string]string{"format": "YYYY"}},
		{ID: "roon", Enabled: true, Processor: outputrule.ProcessorTagOnALACDamage, Params: map[string]string{"tag_key": "ROONTRACKTAG", "value": "ALAC Broken", "mode": "set"}},
		{ID: "orig", Enabled: true, Processor: outputrule.ProcessorMapTag, Params: map[string]string{"source": "album_raw", "target_key": "ORIGALBUM", "overwrite": "always"}},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	cfg := config.Default()
	cfg.Download.EmbedCover = false
	song := applemusic.Song{
		ID: "77", AlbumID: "88", Name: "Midnight", ArtistName: "Ado",
		AlbumName: "Midnight - Single", AlbumArtist: "Ado",
		AlbumRelease: "2026-04-12", ReleaseDate: "2026-04-12",
	}
	rt := tagRuleRuntime{
		codec:      "alac",
		quality:    "16-bit/44 kHz",
		alacBroken: "result=damaged; noEnd=1; frames=2; format=16/44100; by=amdl",
		alacDamage: &domain.ALACDamage{TotalFrames: 2, PatchedPackets: 1},
		bitDepth:   16,
		sampleRate: 44100,
	}
	if err := newMP4ProcessorWithRules(cfg, pipeline).writeMetadataWithRules(context.Background(), m4aPath, song, "[00:00.00]Init", nil, replayGainTags{}, rt); err != nil {
		t.Fatalf("writeMetadataWithRules: %v", err)
	}

	// 1. ffprobe visibility + ffmpeg clean decode on M4A.
	probeOut, err := exec.Command(ffprobeBin, "-v", "error", "-show_entries", "format_tags", "-of", "default=noprint_wrappers=1", m4aPath).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe m4a: %v (%s)", err, probeOut)
	}
	probeStr := string(probeOut)
	for _, want := range []string{"TAG:album=Midnight\n", "TAG:date=2026\n", "ALAC Broken", "Midnight - Single"} {
		if !strings.Contains(probeStr, want) {
			t.Fatalf("ffprobe m4a missing %q:\n%s", want, probeStr)
		}
	}
	if out, err := exec.Command(ffmpegBin, "-v", "error", "-i", m4aPath, "-f", "null", "-").CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg decode m4a: %v (%s)", err, out)
	}

	// 2. Zero mdat shift on in-place rewrite & preservation of custom rule tags.
	mdatOff := func(p string) int64 {
		f, size := mustOpenTestFile(t, p)
		defer func() { _ = f.Close() }()
		layout, err := ammp4.InspectMP4Layout(f, size)
		if err != nil || len(layout.Mdats) == 0 {
			t.Fatalf("InspectMP4Layout: %v", err)
		}
		return layout.Mdats[0].Start
	}
	mdat0 := mdatOff(m4aPath)
	if err := writeMP4LyricsWithLimit(context.Background(), m4aPath, "[00:00.00]Updated", nil); err != nil {
		t.Fatalf("writeMP4LyricsWithLimit: %v", err)
	}
	if mdat1 := mdatOff(m4aPath); mdat1 != mdat0 {
		t.Fatalf("in-place lyrics update shifted mdat: %d -> %d", mdat0, mdat1)
	}

	// 3. Migrate M4A -> FLAC and verify with flac -t + metaflac + bidirectional edit.
	res, err := MigrateALACToFLAC(context.Background(), m4aPath, ALACToFLACMigrateOptions{
		CompressionLevel: 5,
		CoverMode:        FLACCoverModeAllJPEG,
	})
	if err != nil || !res.Migrated {
		t.Fatalf("MigrateALACToFLAC = (%+v, %v)", res, err)
	}
	flacPath := filepath.Join(dir, "track.flac")
	if out, err := exec.Command(flacBin, "-t", "--silent", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("flac -t: %v (%s)", err, out)
	}
	metaOut, err := exec.Command(metaflacBin, "--export-tags-to=-", flacPath).CombinedOutput()
	if err != nil {
		t.Fatalf("metaflac export: %v (%s)", err, metaOut)
	}
	metaStr := string(metaOut)
	for _, want := range []string{"ALBUM=Midnight\n", "ALBUMSORT=Midnight\n", "DATE=2026\n", "RELEASETIME=2026-04-12\n", "ROONTRACKTAG=ALAC Broken\n", "ORIGALBUM=Midnight - Single\n"} {
		if !strings.Contains(metaStr, want) {
			t.Fatalf("metaflac tags missing %q:\n%s", want, metaStr)
		}
	}
	if out, err := exec.Command(metaflacBin, "--set-tag=THIRD_PARTY=ok", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("metaflac set-tag: %v (%s)", err, out)
	}
	if out, err := exec.Command(flacBin, "-t", "--silent", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("flac -t after metaflac edit: %v (%s)", err, out)
	}
}
