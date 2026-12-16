package media

import (
	"bytes"
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

func presetRule(t *testing.T, id string) outputrule.Rule {
	t.Helper()
	for _, p := range outputrule.Presets() {
		if p.ID == id {
			return p.Document.Rule(id, true)
		}
	}
	t.Fatalf("unknown preset %q", id)
	return outputrule.Rule{}
}

func TestOutputRulesEndToEndMP4AndFLACTags(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	pipeline, err := outputrule.Compile([]outputrule.Rule{
		presetRule(t, "strip_album_suffix"),
		{
			ID:      "clean-title",
			Enabled: true,
			Actions: []outputrule.Action{{Processor: outputrule.ProcessorTextReplace, Params: map[string]string{"field": "title", "apply_to": outputrule.ApplyTags, "match_mode": "suffix", "pattern": " (Single Version)", "replacement": ""}}},
		},
		presetRule(t, "format_date_tag"),
		{
			ID:         "roon-alac",
			Enabled:    true,
			Conditions: []outputrule.Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}},
			Actions:    []outputrule.Action{{Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ROONTRACKTAG", "template": "ALAC Broken ({alac_format})", "mode": "set"}}},
		},
		{
			ID:      "keep-raw-album",
			Enabled: true,
			Actions: []outputrule.Action{{Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "tag", "template": "{album_raw}", "tag_key": "ORIGALBUM", "mode": "set"}}},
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
	if err := newMP4ProcessorWithRules(cfg, pipeline).writeMetadataWithOptions(t.Context(), path, song, "", nil, replayGainTags{}, rt, 0); err != nil {
		t.Fatalf("writeMetadataWithOptions: %v", err)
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

	// Disabling ALACBROKEN preserves the separate, user-defined Roon tag.
	cfg.Download.DisabledTags = []string{"ALACBROKEN"}
	if err := newMP4ProcessorWithRules(cfg, pipeline).writeMetadataWithOptions(t.Context(), path, song, "", nil, replayGainTags{}, rt, 0); err != nil {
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
		ID:      "strip",
		Enabled: true,
		Actions: []outputrule.Action{{Processor: outputrule.ProcessorTextReplace, Params: map[string]string{"field": "album", "match_mode": "regex", "pattern": "( - (Single|EP))+$", "apply_to": outputrule.ApplyBoth}}},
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
	rel1, err := job1.preparePlacements(ctx, &resSingle)
	if err != nil {
		t.Fatalf("preparePlacements 1: %v", err)
	}
	pSingle := libraryTrackPathFor(cfg, resSingle.Placements[0], "alac", "")
	coverSingle, _ := libraryPlacementCoverDirs(cfg, resSingle.Placements[0])
	wantDir1 := filepath.Join(downloads, "library", "Ado", "Midnight")
	if filepath.Dir(pSingle) != wantDir1 || coverSingle != wantDir1 {
		t.Fatalf("single first: track=%q cover=%q, want dir %q", pSingle, coverSingle, wantDir1)
	}
	// Simulate persisted file row for single 222.
	seedAlbumFile(leadSingle, pSingle)
	rel1()

	// Turning off the suffix rule cannot free the single's folder. The next
	// album still needs its ID, and missing tracks must stay with the single.
	withoutRules := NewDownloaderFrom(config.NewStore(cfg), nil, nil, nil, nil)
	withoutRules.SetAlbumDirChecker(st)
	partial := leadSingle
	partial.Tracks = append(slices.Clone(leadSingle.Tracks), applemusic.Song{ID: "s3", Name: "Outro", TrackNumber: 2})
	afterToggle := resolvedCollection{Placements: append(albumPlacements(partial), albumPlacements(fullAlbum)...)}
	releaseToggle, err := withoutRules.withConfig(cfg).preparePlacements(ctx, &afterToggle)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{wantDir1, wantDir1, wantDir1 + " [111]"} {
		p := afterToggle.Placements[i]
		cover, _ := libraryPlacementCoverDirs(cfg, p)
		track := libraryTrackPathFor(cfg, p, "alac", "")
		if cover != want || filepath.Dir(track) != want {
			t.Errorf("rules off, album %s track %d: cover=%q track=%q, want directory %q", p.Album.ID, p.Number, cover, track, want)
		}
	}
	releaseToggle()

	// 2. Full album 111 arrives later: detects collision with 222 and auto-appends [111]!
	job2 := d.withConfig(cfg)
	resAlbum := resolvedCollection{Placements: albumPlacements(fullAlbum)}
	rel2, err := job2.preparePlacements(ctx, &resAlbum)
	if err != nil {
		t.Fatalf("preparePlacements 2: %v", err)
	}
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
	rel3, err := job3.preparePlacements(ctx, &resAlbumAgain)
	if err != nil {
		t.Fatalf("preparePlacements 3: %v", err)
	}
	pAlbumAgain := libraryTrackPathFor(cfg, resAlbumAgain.Placements[0], "alac", "")
	coverAlbumAgain, _ := libraryPlacementCoverDirs(cfg, resAlbumAgain.Placements[0])
	if filepath.Dir(pAlbumAgain) != wantDir2 || coverAlbumAgain != wantDir2 {
		t.Fatalf("sticky folder: track=%q cover=%q, want %q", filepath.Dir(pAlbumAgain), coverAlbumAgain, wantDir2)
	}
	rel3()

	// 3b. Disabling rules later must STILL keep album 111's cover & tracks pinned to Midnight [111].
	jobNoRules := withoutRules.withConfig(cfg)
	resStickyOff := resolvedCollection{Placements: albumPlacements(fullAlbum)}
	relStickyOff, err := jobNoRules.preparePlacements(ctx, &resStickyOff)
	if err != nil {
		t.Fatalf("preparePlacements sticky off: %v", err)
	}
	coverStickyOff, _ := libraryPlacementCoverDirs(cfg, resStickyOff.Placements[0])
	if coverStickyOff != wantDir2 {
		t.Fatalf("sticky cover after disabling rules: got %q, want %q", coverStickyOff, wantDir2)
	}
	relStickyOff()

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
			rel, err := jd.preparePlacements(ctx, &rc)
			if err != nil {
				t.Errorf("concurrent preparePlacements %d: %v", i, err)
				prepared.Done()
				return
			}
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

	// 4b. Secondary collision (X, X [3], X - EP all overlapping in-flight) must not collide or leak claims.
	c1 := applemusic.Collection{ID: "1", Name: "X", Artist: "Tri", Tracks: []applemusic.Song{{ID: "x1", Name: "One", TrackNumber: 1}}}
	c2 := applemusic.Collection{ID: "2", Name: "X [3]", Artist: "Tri", Tracks: []applemusic.Song{{ID: "x2", Name: "Two", TrackNumber: 1}}}
	c3 := applemusic.Collection{ID: "3", Name: "X - EP", Artist: "Tri", Tracks: []applemusic.Song{{ID: "x3", Name: "Three", TrackNumber: 1}}}
	r1, r2, r3 := resolvedCollection{Placements: albumPlacements(c1)}, resolvedCollection{Placements: albumPlacements(c2)}, resolvedCollection{Placements: albumPlacements(c3)}
	j1, j2, j3 := d.withConfig(cfg), d.withConfig(cfg), d.withConfig(cfg)
	u1, err := j1.preparePlacements(ctx, &r1)
	if err != nil {
		t.Fatalf("secondary c1: %v", err)
	}
	u2, err := j2.preparePlacements(ctx, &r2)
	if err != nil {
		t.Fatalf("secondary c2: %v", err)
	}
	u3, err := j3.preparePlacements(ctx, &r3)
	if err != nil {
		t.Fatalf("secondary c3: %v", err)
	}
	d1 := filepath.Dir(libraryTrackPathFor(cfg, r1.Placements[0], "alac", ""))
	d2 := filepath.Dir(libraryTrackPathFor(cfg, r2.Placements[0], "alac", ""))
	d3 := filepath.Dir(libraryTrackPathFor(cfg, r3.Placements[0], "alac", ""))
	if d1 == d2 || d2 == d3 || d1 == d3 {
		t.Fatalf("secondary collision failed: d1=%q d2=%q d3=%q", d1, d2, d3)
	}
	u1()
	u2()
	u3()
	d.albumDirClaims.mu.Lock()
	leaked := len(d.albumDirClaims.claims)
	d.albumDirClaims.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("albumDirClaims leaked %d claims after release", leaked)
	}

	// 5. Template with {AlbumId} must NOT double-append on short names,
	//    AND must STILL disambiguate when a very long album name truncates {AlbumId}.
	cfgWithID := cfg
	cfgWithID.Download.LibraryPathFormat = "library/{AlbumArtist}/{AlbumName} [{AlbumId}]/{SongNumber:02d}. {SongName}"
	jdID := d.withConfig(cfgWithID)
	rcID := resolvedCollection{Placements: albumPlacements(leadSingle)}
	relID, err := jdID.preparePlacements(ctx, &rcID)
	if err != nil {
		t.Fatalf("preparePlacements with id: %v", err)
	}
	pWithID := libraryTrackPathFor(cfgWithID, rcID.Placements[0], "alac", "")
	relID()
	if strings.Count(pWithID, "[222]") != 1 {
		t.Fatalf("expected single [222] in %q", pWithID)
	}

	longBase := strings.Repeat("歌", 80)
	longA := applemusic.Collection{ID: "901", Name: longBase, Artist: "LongArtist", Tracks: []applemusic.Song{{ID: "la1", Name: "T1", TrackNumber: 1}}}
	longB := applemusic.Collection{ID: "902", Name: longBase + " - EP", Artist: "LongArtist", Tracks: []applemusic.Song{{ID: "lb1", Name: "T2", TrackNumber: 1}}}
	rlA, rlB := resolvedCollection{Placements: albumPlacements(longA)}, resolvedCollection{Placements: albumPlacements(longB)}
	jlA, jlB := d.withConfig(cfgWithID), d.withConfig(cfgWithID)
	ulA, err := jlA.preparePlacements(ctx, &rlA)
	if err != nil {
		t.Fatalf("longA: %v", err)
	}
	defer ulA()
	ulB, err := jlB.preparePlacements(ctx, &rlB)
	if err != nil {
		t.Fatalf("longB: %v", err)
	}
	defer ulB()
	pLA := libraryTrackPathFor(cfgWithID, rlA.Placements[0], "alac", "")
	pLB := libraryTrackPathFor(cfgWithID, rlB.Placements[0], "alac", "")
	if filepath.Dir(pLA) == filepath.Dir(pLB) {
		t.Fatalf("long album names truncated {AlbumId} and collided on %q", filepath.Dir(pLA))
	}

	// 6. Template with sub-folder after {AlbumName} must still disambiguate shared cover directory.
	cfgNested := cfg
	cfgNested.Download.LibraryPathFormat = "library/{AlbumArtist}/{AlbumName}/{ReleaseYear}/{SongNumber:02d}. {SongName}"
	n1 := applemusic.Collection{ID: "801", Name: "Echo", Artist: "Sub", ReleaseDate: "2022-01-01", Tracks: []applemusic.Song{{ID: "ns1", Name: "T1", TrackNumber: 1}}}
	n2 := applemusic.Collection{ID: "802", Name: "Echo - EP", Artist: "Sub", ReleaseDate: "2023-01-01", Tracks: []applemusic.Song{{ID: "ns2", Name: "T2", TrackNumber: 1}}}
	rn1, rn2 := resolvedCollection{Placements: albumPlacements(n1)}, resolvedCollection{Placements: albumPlacements(n2)}
	jn1, jn2 := d.withConfig(cfgNested), d.withConfig(cfgNested)
	un1, err := jn1.preparePlacements(ctx, &rn1)
	if err != nil {
		t.Fatalf("nested n1: %v", err)
	}
	defer un1()
	un2, err := jn2.preparePlacements(ctx, &rn2)
	if err != nil {
		t.Fatalf("nested n2: %v", err)
	}
	defer un2()
	cov1, _ := libraryPlacementCoverDirs(cfgNested, rn1.Placements[0])
	cov2, _ := libraryPlacementCoverDirs(cfgNested, rn2.Placements[0])
	if cov1 == cov2 {
		t.Fatalf("nested template cover dirs collided on %q", cov1)
	}

	// 7. Non-idempotent text_replace (A -> AA) must run ONCE on filename {AlbumName}, not twice.
	mgrDouble, err := outputrule.NewManager(nil, []outputrule.Rule{
		{
			ID:      "dup",
			Name:    "Double A",
			Enabled: true,
			Actions: []outputrule.Action{{Processor: outputrule.ProcessorTextReplace, Params: map[string]string{"field": "album", "apply_to": "both", "match_mode": "literal", "pattern": "A", "replacement": "AA"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgAlbumInFile := cfg
	cfgAlbumInFile.Download.LibraryPathFormat = "library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {AlbumName}"
	dDup := NewDownloaderFrom(config.NewStore(cfgAlbumInFile), nil, nil, nil, nil)
	dDup.SetRules(mgrDouble)
	colA := applemusic.Collection{ID: "701", Name: "A", Artist: "Art", Tracks: []applemusic.Song{{ID: "ta1", Name: "Song", TrackNumber: 1}}}
	rcA := resolvedCollection{Placements: albumPlacements(colA)}
	jA := dDup.withConfig(cfgAlbumInFile)
	uA, err := jA.preparePlacements(ctx, &rcA)
	if err != nil {
		t.Fatalf("double-apply test: %v", err)
	}
	defer uA()
	gotFile := filepath.Base(libraryTrackPathFor(cfgAlbumInFile, rcA.Placements[0], "alac", ""))
	if gotFile != "01. AA.m4a" {
		t.Fatalf("filename double-applied rule: got %q, want %q", gotFile, "01. AA.m4a")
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
		{
			ID:         "pair",
			Enabled:    true,
			Conditions: []outputrule.Condition{{Field: "album_artist_count", Op: "gt", Value: "1"}},
			Actions:    []outputrule.Action{{Processor: outputrule.ProcessorJoin}, {Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "CREDITS", "template": "{artist} [{release_year}]"}}},
		},
		presetRule(t, "strip_album_suffix"),
		presetRule(t, "format_date_tag"),
		{
			ID:         "roon",
			Enabled:    true,
			Conditions: []outputrule.Condition{{Field: "alac_status", Op: "eq", Value: "damaged"}},
			Actions:    []outputrule.Action{{Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ROONTRACKTAG", "template": "ALAC Broken", "mode": "set"}}},
		},
		{
			ID:      "orig",
			Enabled: true,
			Actions: []outputrule.Action{{Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "tag", "template": "{album_raw}", "tag_key": "ORIGALBUM", "mode": "set"}}},
		},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	cfg := config.Default()
	cfg.Download.EmbedCover = false
	song := applemusic.Song{
		ID: "77", AlbumID: "88", Name: "Midnight", ArtistName: "A & B", Artists: []string{"A", "B"}, AlbumArtists: []string{"A", "B"},
		AlbumName: "Midnight - Single", AlbumArtist: "A & B",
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
	if err := newMP4ProcessorWithRules(cfg, pipeline).writeMetadataWithOptions(context.Background(), m4aPath, song, "[00:00.00]Init", nil, replayGainTags{}, rt, 0); err != nil {
		t.Fatalf("writeMetadataWithOptions: %v", err)
	}

	// 1. ffprobe visibility + ffmpeg clean decode on M4A.
	probeOut, err := exec.Command(ffprobeBin, "-v", "error", "-show_entries", "format_tags", "-of", "default=noprint_wrappers=1", m4aPath).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe m4a: %v (%s)", err, probeOut)
	}
	probeStr := string(probeOut)
	for _, want := range []string{"TAG:artist=A; B\n", "TAG:CREDITS=A; B [2026]\n", "TAG:album=Midnight\n", "TAG:date=2026\n", "ALAC Broken", "Midnight - Single"} {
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
	for _, want := range []string{"ARTIST=A; B\n", "CREDITS=A; B [2026]\n", "ALBUM=Midnight\n", "ALBUMSORT=Midnight\n", "DATE=2026\n", "RELEASETIME=2026-04-12\n", "ROONTRACKTAG=ALAC Broken\n", "ORIGALBUM=Midnight - Single\n"} {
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

func TestSeparatorMigrationPreservesTagsAndPaths(t *testing.T) {
	t.Parallel()
	legacy := config.Default()
	legacy.Download.ArtistSeparator = "; "
	song := applemusic.Song{ID: "101", AlbumID: "202", Name: "How Deep Is Your Love", AlbumName: "How Deep Is Your Love", ArtistName: "Calvin Harris & Disciples", Artists: []string{"Calvin Harris", "Disciples"}, AlbumArtist: "Calvin Harris & Disciples", AlbumArtists: []string{"Calvin Harris", "Disciples"}}
	album := applemusic.Collection{ID: song.AlbumID, Name: song.AlbumName, Artist: song.AlbumArtist, Artists: song.AlbumArtists, Tracks: []applemusic.Song{song}}
	p, err := outputrule.Compile([]outputrule.Rule{{
		ID:      "sep",
		Enabled: true,
		Actions: []outputrule.Action{{Processor: outputrule.ProcessorJoin, Params: map[string]string{"separator": legacy.Download.ArtistSeparator}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"{PrimaryAlbumArtist}", "{AlbumArtist}"} {
		legacy.Download.LibraryPathFormat = "library/" + folder + "/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}"
		migrated := legacy.Clone()
		migrated.Download.ArtistSeparator = ""
		placement := albumPlacements(album)[0]
		before := libraryTrackPath(legacy, placement)
		transformed := applyOutputToAlbumForPaths(p, album)
		placement.PathRules, placement.PathAlbum = p, &transformed
		after := libraryTrackPath(migrated, placement)
		if after != before || !strings.Contains(after, "Calvin Harris; Disciples -") {
			t.Fatalf("path %q -> %q", before, after)
		}
		oldTags := buildFLACTagsWithRules(legacy.Download, nil, song, "", tagRuleRuntime{})
		newTags := buildFLACTagsWithRules(migrated.Download, p, song, "", tagRuleRuntime{})
		if !slices.Equal(oldTags, newTags) {
			t.Fatalf("tags changed on upgrade:\n%v\n%v", oldTags, newTags)
		}
	}

	// When AlbumArtist and AlbumArtists are absent, {AlbumArtist} in the path
	// template must keep falling back to the original display ArtistName rather
	// than inheriting the rewritten {ArtistName}.
	noAlbumArtist := applemusic.Song{
		ID: "102", AlbumID: "203", Name: "Track", AlbumName: "Single",
		ArtistName: "A & B", Artists: []string{"A", "B"},
	}
	legacy.Download.LibraryPathFormat = "library/{AlbumName}/{SongNumber:02d}. {AlbumArtist} - {ArtistName} - {SongName}"
	migrated := legacy.Clone()
	migrated.Download.ArtistSeparator = ""
	albumNoAA := applemusic.Collection{ID: noAlbumArtist.AlbumID, Name: noAlbumArtist.AlbumName, Tracks: []applemusic.Song{noAlbumArtist}}
	pl := albumPlacements(albumNoAA)[0]
	before := libraryTrackPath(legacy, pl)
	transformed := applyOutputToAlbumForPaths(p, albumNoAA)
	pl.PathRules, pl.PathAlbum = p, &transformed
	after := libraryTrackPath(migrated, pl)
	if after != before {
		t.Fatalf("missing AlbumArtist path changed on upgrade:\nbefore=%q\nafter =%q", before, after)
	}
}

func TestRemoveExistingRuleTagsFromStagedMP4(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "track.m4a")
	if err := os.WriteFile(path, metadataTestMP4(bytes.Repeat([]byte("audio"), 128), false), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeMP4Tags(path, ammp4.TrackTags{Genre: "Pop", Custom: map[string]string{"OLDTAG": "old", "KEEP": "keep"}}); err != nil {
		t.Fatal(err)
	}
	p, err := outputrule.Compile([]outputrule.Rule{{
		ID:      "clear",
		Enabled: true,
		Actions: []outputrule.Action{{Processor: outputrule.ProcessorRemoveTag, Params: map[string]string{"tag_key": "genre"}}, {Processor: outputrule.ProcessorRemoveTag, Params: map[string]string{"tag_key": "OLDTAG"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	song := applemusic.Song{Name: "Title", GenreNames: []string{"Rock"}}
	if err := newMP4ProcessorWithRules(config.Default(), p).writeMetadataWithOptions(t.Context(), path, song, "", nil, replayGainTags{}, tagRuleRuntime{}, 0); err != nil {
		t.Fatal(err)
	}
	result, _, _, err := readMP4MetadataAsFLAC(path)
	if err != nil {
		t.Fatal(err)
	}
	keep := false
	for _, tag := range result {
		if tag.Key == "GENRE" || tag.Key == "OLDTAG" {
			t.Errorf("removed tag still present: %+v", tag)
		}
		if tag.Key == "KEEP" {
			keep = true
		}
	}
	if !keep {
		t.Fatal("lost unrelated metadata")
	}
}

func TestAlbumRuleConsistentAcrossFoldersFilenamesAndTags(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.LibraryPathFormat = "{AlbumName}/{SongNumber:02d} {AlbumName} - {SongName}"
	song := applemusic.Song{ID: "1", Name: "Track", AlbumID: "123", AlbumName: "Live", AlbumArtist: "A & B", AlbumArtists: []string{"A", "B"}, AlbumRelease: "2019-10-03", ReleaseDate: "2018-08-02"}
	album := applemusic.Collection{ID: song.AlbumID, Name: song.AlbumName, Artist: song.AlbumArtist, Artists: song.AlbumArtists, ReleaseDate: song.AlbumRelease, Tracks: []applemusic.Song{song}}
	p, err := outputrule.Compile([]outputrule.Rule{{
		ID:         "pair",
		Enabled:    true,
		Conditions: []outputrule.Condition{{Field: "album_artist_count", Op: "gt", Value: "1"}, {Field: "release_year", Op: "eq", Value: "2019"}},
		Actions:    []outputrule.Action{{Processor: outputrule.ProcessorSet, Params: map[string]string{"template": "{album} [{release_year}]"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	resolved := resolvedCollection{Placements: albumPlacements(album)}
	d := Downloader{cfg: cfg, activeRules: p}
	release, err := d.preparePlacements(t.Context(), &resolved)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	path := libraryTrackPath(cfg, resolved.Placements[0])
	tags := applyOutputRulesToTagSet(p, cfg.Download, song, tagRuleRuntime{})
	if tags.Album != "Live [2019]" || filepath.Base(filepath.Dir(path)) != tags.Album || filepath.Base(path) != "01 "+tags.Album+" - Track.m4a" {
		t.Fatalf("inconsistent path %q and ALBUM %q", path, tags.Album)
	}
}

func TestAlbumRuleSkipsMissingAlbumYearEvenWithTrackDate(t *testing.T) {
	t.Parallel()
	song := applemusic.Song{AlbumID: "123", AlbumName: "Live", ReleaseDate: "2018-08-02"}
	album := applemusic.Collection{ID: song.AlbumID, Name: song.AlbumName}
	p, err := outputrule.Compile([]outputrule.Rule{{
		ID:      "years",
		Enabled: true,
		Actions: []outputrule.Action{{Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "album", "template": "{album} [{release_year}]"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	folder := applyOutputToAlbumForPaths(p, album)
	file := applyOutputToSongForPaths(p, song)
	tags := applyOutputRulesToTagSet(p, config.Default().Download, song, tagRuleRuntime{})
	if folder.Name != album.Name || file.AlbumName != folder.Name || tags.Album != folder.Name || tags.Date != song.ReleaseDate {
		t.Fatalf("album year used a track date: %q, %q, %q, DATE %q", folder.Name, file.AlbumName, tags.Album, tags.Date)
	}
}

// Exercise both sides with the same album, including tokens which only the
// downloader used to resolve and a component that must leave room for the ID.
func TestPortableChecksMatchLibraryPathsAndFLACTags(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.DiscFolderFormat = ""
	cfg.Download.LibraryPathFormat = "{PrimaryAlbumArtist}/{AlbumArtist}/{AlbumName} {ReleaseYear}/{SongNumber:02d}. {DiscNumber}-{TrackNumber} {ArtistId} {SongId} {ArtistName} - {SongName} [{Codec}]"
	cfg.Download.DisabledTags = []string{"GENRE"}
	song := applemusic.Song{
		ID: "101", ArtistID: "202", Name: "春 / 夏 (feat. 山)", ArtistName: "A & B", Artists: []string{"A", "B"},
		AlbumID: "303", AlbumName: strings.Repeat("樂隊", 57) + " - EP", AlbumArtist: "甲 & 乙", AlbumArtists: []string{"甲", "乙"},
		AlbumRelease: "2020-12-02", ReleaseDate: "2019-05-03", TrackNumber: 3, TrackCount: 8, DiscNumber: 2, DiscCount: 2,
		GenreNames: []string{"Pop"}, RecordLabel: "Label", ComposerName: "Composer", ISRC: "1234", UPC: "9876", Copyright: "© Company",
	}
	album := applemusic.Collection{ID: song.AlbumID, Name: song.AlbumName, Artist: song.AlbumArtist, Artists: song.AlbumArtists, ReleaseDate: song.AlbumRelease, Tracks: []applemusic.Song{song}}
	in := outputrule.TestInput{LibraryPathFormat: cfg.Download.LibraryPathFormat, DisabledTags: cfg.Download.DisabledTags, Sample: outputrule.Sample{
		SongID: song.ID, ArtistID: song.ArtistID, Title: song.Name, Artist: song.ArtistName, Artists: song.Artists,
		AlbumID: song.AlbumID, Album: song.AlbumName, AlbumArtist: song.AlbumArtist, AlbumArtists: song.AlbumArtists,
		ReleaseDate: song.AlbumRelease, TrackReleaseDate: song.ReleaseDate, SongNumber: 7, TrackNumber: song.TrackNumber, TrackCount: song.TrackCount, DiscNumber: song.DiscNumber, DiscCount: song.DiscCount,
		Genre: "Pop", RecordLabel: song.RecordLabel, Composer: song.ComposerName, ISRC: song.ISRC, UPC: song.UPC, Copyright: song.Copyright, Codec: "flac",
	}}
	doc := outputrule.Document{Version: 1, Conditions: []outputrule.Condition{{Field: "album_artist_count", Op: "gt", Value: "1"}}, Actions: []outputrule.Action{
		presetRule(t, "artist_separator").Actions[0],
		presetRule(t, "strip_album_suffix").Actions[0],
		presetRule(t, "hide_featured_artist").Actions[0],
		{Processor: "set", Params: map[string]string{"template": "[{release_year}] {album}"}},
		{Processor: "set", Params: map[string]string{"field": "tag", "tag_key": "ORIGINAL", "template": "{album_raw}"}},
	}, Tests: []outputrule.TestCase{{Input: &in, Expect: outputrule.Expectation{Matched: new(true), PathChanged: new(true), Tags: map[string]*string{
		"TITLE": new(song.Name), "ALBUMARTIST": new("甲; 乙"), "ARTIST": new("A; B"), "GENRE": nil, "DATE": new(song.AlbumRelease), "RELEASETIME": new(song.ReleaseDate), "ORIGINAL": new(song.AlbumName),
	}}}}}
	report, err := outputrule.CheckDocument(doc.JSON())
	if err != nil || !report.Verified {
		t.Fatalf("check: %v %s", err, report.ErrorText())
	}
	actual := report.Results[0].Actual
	p, err := outputrule.Compile([]outputrule.Rule{report.Document.Rule("draft", true)})
	if err != nil {
		t.Fatal(err)
	}
	placement := albumPlacements(album)[0]
	placement.Number = in.SongNumber
	checkPath := func(dir, file string) {
		t.Helper()
		got := libraryTrackPathFor(cfg, placement, in.Codec, "")
		if want := filepath.Join(cfg.Download.DownloadsDir, dir, file); want != got {
			t.Fatalf("checker %q, downloader %q", want, got)
		}
	}
	checkPath(actual.BeforeAlbumFolder, actual.BeforeTrackFile)
	resolved := resolvedCollection{Placements: []libraryPlacement{placement}}
	d := Downloader{cfg: cfg, activeRules: p}
	release, err := d.preparePlacements(t.Context(), &resolved)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	placement = resolved.Placements[0]
	checkPath(actual.AfterAlbumFolder, actual.AfterTrackFile)
	if !strings.Contains(actual.BeforeTrackFile, "(feat. 山)") || strings.Contains(actual.AfterTrackFile, "(feat.") {
		t.Fatalf("featured credit cleanup: %q -> %q", actual.BeforeTrackFile, actual.AfterTrackFile)
	}
	placement.AlbumFolderSuffix = " [303]"
	checkPath(actual.CollisionFolder, actual.AfterTrackFile)
	if !strings.HasSuffix(actual.CollisionFolder, placement.AlbumFolderSuffix) || !strings.HasPrefix(actual.AfterTrackFile, "07. 2-3 202 101 A; B") {
		t.Fatalf("wrong collision or filename: %q %q", actual.CollisionFolder, actual.AfterTrackFile)
	}
	for _, pair := range []struct {
		pipeline *outputrule.Pipeline
		want     map[string]string
	}{{nil, actual.BeforeTags}, {p, actual.AfterTags}} {
		got := map[string]string{}
		for _, tag := range buildFLACTagsWithRules(cfg.Download, pair.pipeline, song, "", tagRuleRuntime{codec: in.Codec}) {
			switch tag.Key {
			case "TRACKNUMBER", "TRACKTOTAL", "DISCNUMBER", "DISCTOTAL", "ARTISTS", "ALBUMARTISTS", "ITUNESALBUMID", "ITUNESARTISTID", "ITUNESCATALOGID":
				continue // Container-managed fields are outside the text-rule projection.
			}
			got[tag.Key] = tag.Value
		}
		if !maps.Equal(got, pair.want) {
			t.Fatalf("checker: %v\ndownloader: %v", pair.want, got)
		}
	}
}

// The Classic padding limit and rule runtime travel through the same tag
// call. Exercise that adapter with both, including the final disabled tag pass.
func TestClassicTagForwardsRulesAndPaddingTogether(t *testing.T) {
	t.Parallel()
	doc := outputrule.Document{Version: 1,
		Conditions: []outputrule.Condition{{Field: "codec", Op: "eq", Value: "aac-classic"}},
		Actions:    []outputrule.Action{{Processor: "set", Params: map[string]string{"field": "tag", "tag_key": "TITLE", "template": "{title} [{codec}]"}}},
		Tests:      []outputrule.TestCase{{Input: &outputrule.TestInput{Sample: outputrule.Sample{Title: "Intro", Codec: "aac-classic"}}, Expect: outputrule.Expectation{Tags: map[string]*string{"TITLE": new("Intro [aac-classic]")}}}},
	}
	checked, err := outputrule.CheckDocument(doc.JSON())
	if err != nil || !checked.Verified {
		t.Fatalf("%v %s", err, checked.ErrorText())
	}
	p, err := outputrule.Compile([]outputrule.Rule{checked.Document.Rule("classic", true)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Download.DisabledTags = []string{"ALBUM"}
	m := realMedia{d: &Downloader{cfg: cfg, mp4: newMP4ProcessorWithRules(cfg, p)}}
	path := filepath.Join(t.TempDir(), "classic.m4a")
	raw := metadataHeadSlotTestMP4(bytes.Repeat([]byte("audio"), 128), 512<<10)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.tag(t.Context(), stagedFile{path: path, tagCodec: "aac-classic", maxFreePadding: 24 << 10}, applemusic.Song{Name: "Intro", AlbumName: "Hidden"}, "", nil); err != nil {
		t.Fatal(err)
	}
	got := readTestMP4Tags(t, path)
	if got.Title != checked.Results[0].Actual.AfterTags["TITLE"] || got.Album != "" {
		t.Fatalf("title %q, album %q", got.Title, got.Album)
	}
	if st, err := os.Stat(path); err != nil || st.Size() >= int64(len(raw)) {
		t.Fatalf("Classic padding limit lost at tag boundary: %v %v", st, err)
	}
}

// Verify the documented M4A container boundary: standard text tags (such as
// COMPOSER) map to native iTunes atoms and delete cleanly via remove_tag,
// while unmodeled keys (such as ORIGINALALBUM or COMMENT) write iTunes freeform
// atoms rather than 4CC atoms such as ©cmt.
func TestMP4TagContainerMappingContract(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.EmbedCover = false

	pipeline, err := outputrule.Compile([]outputrule.Rule{{
		ID:      "tags",
		Enabled: true,
		Actions: []outputrule.Action{
			{Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "ORIGINALALBUM", "template": "{album_raw}"}},
			{Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "tag", "tag_key": "COMMENT", "template": "custom-note"}},
			{Processor: outputrule.ProcessorRemoveTag, Params: map[string]string{"tag_key": "COMPOSER"}},
		},
	}})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	path := filepath.Join(t.TempDir(), "contract.m4a")
	raw := metadataHeadSlotTestMP4(bytes.Repeat([]byte("audio"), 128), 32<<10)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	song := applemusic.Song{Name: "Track", AlbumName: "Album - EP", ComposerName: "Bach"}
	if err := newMP4ProcessorWithRules(cfg, pipeline).writeMetadataWithOptions(t.Context(), path, song, "", nil, replayGainTags{}, tagRuleRuntime{codec: "alac"}, 0); err != nil {
		t.Fatalf("writeMetadataWithOptions: %v", err)
	}
	got := readTestMP4Tags(t, path)
	if got.Composer != "" {
		t.Fatalf("remove_tag did not omit native COMPOSER atom: %q", got.Composer)
	}
	if got.Custom["ORIGINALALBUM"] != "Album - EP" || got.Custom["COMMENT"] != "custom-note" {
		t.Fatalf("expected freeform atoms in Custom, got %+v", got.Custom)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("\xa9cmt")) {
		t.Fatal("unexpected native ©cmt atom for freeform COMMENT key")
	}
}

func TestTier1And2MediaConsistencyAcrossMultiDiscAndTags(t *testing.T) {
	t.Parallel()
	pipeline, err := outputrule.Compile([]outputrule.Rule{
		{
			ID:         "comp-folder",
			Enabled:    true,
			Conditions: []outputrule.Condition{{Field: "is_compilation", Op: "not_empty"}, {Field: "album_track_count", Op: "ge", Value: "20"}},
			Actions:    []outputrule.Action{{Processor: outputrule.ProcessorSet, Params: map[string]string{"field": "album", "template": "{album} [Comp]", "apply_to": "both"}}},
		},
		{
			ID:      "clean-and-extract",
			Enabled: true,
			Actions: []outputrule.Action{
				{Processor: outputrule.ProcessorNormalize, Params: map[string]string{"field": "title", "ops": "nfc,width,space", "apply_to": "both"}},
				{Processor: outputrule.ProcessorMap, Params: map[string]string{"field": "genre", "apply_to": "tags", "case_sensitive": "false"}, Entries: map[string]string{"J-Pop": "日本流行"}},
				{Processor: outputrule.ProcessorExtract, Params: map[string]string{"field": "tag", "tag_key": "GUEST", "from": "title", "pattern": `(?i)\(feat\. ([^)]+)\)`, "output": "$1"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	album := applemusic.Collection{
		ID: "alb-20", Name: "Best Hits", Artist: "Various Artists", TrackCount: 24,
		Tracks: []applemusic.Song{
			{ID: "s1", AlbumID: "alb-20", Name: "Song　（feat.  Luna）", ArtistName: "A", AlbumName: "Best Hits", AlbumArtist: "Various Artists", GenreNames: []string{"Music", "J-Pop"}, TrackNumber: 1, TrackCount: 12, DiscNumber: 1, DiscCount: 2, IsCompilation: true},
			{ID: "s2", AlbumID: "alb-20", Name: "Plain", ArtistName: "B", AlbumName: "Best Hits", AlbumArtist: "Various Artists", GenreNames: []string{"Jazz"}, TrackNumber: 1, TrackCount: 12, DiscNumber: 2, DiscCount: 2, IsCompilation: true},
		},
	}
	pathAlbum := applyOutputToAlbumForPaths(pipeline, album)
	if pathAlbum.Name != "Best Hits [Comp]" {
		t.Fatalf("album folder projection = %q, want Best Hits [Comp]", pathAlbum.Name)
	}
	cfg := config.Default()
	p1 := libraryPlacement{Album: album, Index: 1, Number: 1, PathAlbum: &pathAlbum, PathRules: pipeline}
	p2 := libraryPlacement{Album: album, Index: 2, Number: 2, PathAlbum: &pathAlbum, PathRules: pipeline}
	f1 := libraryTrackPathFor(cfg, p1, "alac", "")
	f2 := libraryTrackPathFor(cfg, p2, "alac", "")
	if filepath.Dir(f1) != filepath.Dir(f2) || !strings.Contains(f1, "Best Hits [Comp]") || !strings.HasSuffix(f1, "01. Song (feat. Luna).m4a") {
		t.Fatalf("multi-disc paths mismatch: %q vs %q", f1, f2)
	}
	ts1 := applyOutputRulesToTagSet(pipeline, cfg.Download, album.Tracks[0], tagRuleRuntime{codec: "alac", albumTrackCount: album.TrackCount})
	ts2 := applyOutputRulesToTagSet(pipeline, cfg.Download, album.Tracks[1], tagRuleRuntime{codec: "alac", albumTrackCount: album.TrackCount})
	if ts1.Album != "Best Hits [Comp]" || ts1.Genre != "日本流行" || ts1.Get("GUEST") != "Luna" {
		t.Fatalf("track 1 tags = %+v", ts1)
	}
	if ts2.Album != "Best Hits [Comp]" || ts2.Genre != "Jazz" || ts2.Get("GUEST") != "" {
		t.Fatalf("track 2 tags = %+v", ts2)
	}

	// Playlist and station paths must also see cached albumTrackCount when evaluating rules.
	for _, ct := range []applemusic.URLType{applemusic.TypePlaylist, applemusic.TypeStation} {
		target := trackTarget{
			collectionType: ct, collectionName: "Mix", collectionID: "pl-1", collectionIndex: 1,
			pathRules: pipeline, albumTrackCount: album.TrackCount,
		}
		plCfg := cfg.Clone()
		plCfg.Download.PlaylistPathFormat = "playlists/{PlaylistName}/{SongNumber:02d}. {AlbumName} - {SongName}"
		plCfg.Download.StationPathFormat = "stations/{PlaylistName}/{SongNumber:02d}. {AlbumName} - {SongName}"
		gotPath := target.outputPath(plCfg, album.Tracks[0], "alac", "")
		if !strings.Contains(gotPath, "Best Hits [Comp]") {
			t.Fatalf("%s path omitted album_track_count rule: %q", ct, gotPath)
		}
	}
}
