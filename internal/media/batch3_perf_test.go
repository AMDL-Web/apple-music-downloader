package media

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"

	"github.com/Eyevinn/mp4ff/mp4"
)

type batchFakeCatalog struct {
	fakeDownloaderCatalog
	songBatchCalls  int
	albumBatchCalls int
	omitAlbums      map[string]bool
}

func (b *batchFakeCatalog) SongsBatch(_ context.Context, _ string, ids []string) (map[string]applemusic.Song, error) {
	b.songBatchCalls++
	out := make(map[string]applemusic.Song, len(ids))
	for _, id := range ids {
		if s, ok := b.songs[id]; ok {
			out[id] = s
		}
	}
	return out, nil
}

func (b *batchFakeCatalog) AlbumsBatch(_ context.Context, _ string, ids []string) (map[string]applemusic.Collection, error) {
	b.albumBatchCalls++
	out := make(map[string]applemusic.Collection, len(ids))
	for _, id := range ids {
		if b.omitAlbums[id] {
			continue
		}
		if a, ok := b.albums[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

func writeMinimalALACFile(t *testing.T, path string, bitDepth uint8, sampleRate uint32) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	init := mp4.CreateEmptyInit()
	init.AddEmptyTrack(sampleRate, "audio", "und")
	trak := init.Moov.Trak
	stsd := trak.Mdia.Minf.Stbl.Stsd
	entry := mp4.CreateAudioSampleEntryBox("alac", 2, uint16(bitDepth), uint16(min(sampleRate, 65535)), nil)
	cookie := &mp4.AlacBox{
		FrameLength: 4096,
		BitDepth:    bitDepth,
		Pb:          40,
		Mb:          10,
		Kb:          14,
		NumChannels: 2,
		MaxRun:      255,
		SampleRate:  sampleRate,
	}
	entry.AddChild(cookie)
	stsd.AddChild(entry)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := init.Encode(f); err != nil {
		t.Fatal(err)
	}
}

func TestEarlySkipExistingSkipsMetadataAndManifestAndReadsALACQuality(t *testing.T) {
	t.Parallel()
	cfg := aacLCRunConfig(t)
	cfg.Download.QualityPriority = []string{"alac"}
	cfg.Download.EmbedCover = true
	cfg.Download.EmbedLyrics = true

	album := applemusic.Collection{
		ID: "alb-1", Name: "Album", Artist: "Artist",
		Tracks: []applemusic.Song{
			{ID: "song-1", Name: "One", ArtistName: "Artist", AlbumName: "Album", AlbumID: "alb-1", TrackNumber: 1, DiscNumber: 1, HasLyrics: true, HiResLossless: true},
		},
	}
	placement := albumPlacements(album)[0]
	target := trackTarget{
		storefront: "cn", collectionType: applemusic.TypeAlbum, collectionName: "Album", collectionID: "alb-1",
		collectionIndex: placement.Number, placement: &placement,
	}
	outPath := target.outputPath(cfg, album.Tracks[0], "", "")
	writeMinimalALACFile(t, outPath, 24, 96000)

	calls := &callLog{}
	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeDownloaderCatalog{calls: calls, songErr: errors.New("SongMetadata must not be called")},
		wrapper: fakeDownloaderWrapper{calls: calls, m3u8Err: errors.New("M3U8 must not be called")},
	})
	reporter := &recordingReporter{}
	item := domain.JobItem{ID: "item-1", JobID: "job-1", AdamID: "song-1"}
	run := d.newTrackRun(domain.Job{ID: "job-1", Storefront: "cn"}, item, album.Tracks[0], target, newTrackMetadataResolver(d, "cn"), reporter)
	if err := run.run(context.Background()); err != nil {
		t.Fatalf("early skip run failed: %v", err)
	}
	last := reporter.items[len(reporter.items)-1]
	if last.Status != domain.ItemSkipped {
		t.Fatalf("status = %q, want skipped_existing", last.Status)
	}
	if last.Codec != "alac" || last.BitDepth != 24 || last.SampleRate != 96000 || run.quality != "24-bit/96 kHz" {
		t.Fatalf("adopted quality = codec=%q depth=%d rate=%d label=%q, want alac 24-bit/96 kHz", last.Codec, last.BitDepth, last.SampleRate, run.quality)
	}
	if got := calls.list(); len(got) != 0 {
		t.Fatalf("unexpected upstream calls during early skip: %v", got)
	}
}

func TestPostMetadataSkipExistingSkipsSelectEnhancedMedia(t *testing.T) {
	t.Parallel()
	cfg := aacLCRunConfig(t)
	cfg.Download.QualityPriority = []string{"alac"}
	song := applemusic.Song{
		ID: "song-1", Name: "One", ArtistName: "Artist", AlbumName: "Album",
		TrackNumber: 1, DiscNumber: 1, HiResLossless: true, EnhancedHLS: "https://example.invalid/master.m3u8",
	}
	target := trackTarget{
		storefront: "cn", collectionType: applemusic.TypePlaylist, collectionName: "Mix", collectionID: "pl.1", collectionIndex: 1,
	}
	outPath := target.outputPath(cfg, song, "alac", "")
	writeMinimalALACFile(t, outPath, 16, 44100)

	calls := &callLog{}
	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeDownloaderCatalog{calls: calls, song: song},
		wrapper: fakeDownloaderWrapper{calls: calls, m3u8Err: errors.New("M3U8 must not be called when output exists")},
	})
	reporter := &recordingReporter{}
	item := domain.JobItem{ID: "item-1", JobID: "job-1", AdamID: "song-1"}
	run := d.newTrackRun(domain.Job{ID: "job-1", Storefront: "cn"}, item, applemusic.Song{ID: "song-1"}, target, newTrackMetadataResolver(d, "cn"), reporter)
	if err := run.run(context.Background()); err != nil {
		t.Fatalf("playlist skip run failed: %v", err)
	}
	last := reporter.items[len(reporter.items)-1]
	if last.Status != domain.ItemSkipped || last.Codec != "alac" || last.BitDepth != 16 || last.SampleRate != 44100 {
		t.Fatalf("adopted playlist track = %+v, want skipped alac 16/44100", last)
	}
	if len(calls.with("wrapper m3u8")) != 0 {
		t.Fatalf("wrapper m3u8 was called despite existing output: %v", calls.list())
	}
}

func TestTrackMetadataResolverPrefetchSongsAndAlbums(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	cat := &batchFakeCatalog{
		fakeDownloaderCatalog: fakeDownloaderCatalog{
			calls: calls,
			songs: map[string]applemusic.Song{
				"s1": {ID: "s1", Name: "One", AlbumID: "a1"},
				"s2": {ID: "s2", Name: "Two", AlbumID: "a1"},
				"s3": {ID: "s3", Name: "Three", AlbumID: "a2"},
			},
			albums: map[string]applemusic.Collection{
				"a1": {ID: "a1", Artist: "Artist 1", Tracks: []applemusic.Song{{ID: "s1", TrackCount: 2, DiscCount: 1}, {ID: "s2", TrackCount: 2, DiscCount: 1}}},
				"a2": {ID: "a2", Artist: "Artist 2", Tracks: []applemusic.Song{{ID: "s3", TrackCount: 1, DiscCount: 1}}},
			},
		},
	}
	d := newTestDownloader(&Downloader{cfg: config.Default(), catalog: cat})
	res := newTrackMetadataResolver(d, "us")
	tracks := []applemusic.Song{{ID: "s1"}, {ID: "s2"}, {ID: "s3"}}
	prefetched := res.prefetchSongs(context.Background(), tracks, applemusic.TypePlaylist)
	res.prefetchAlbums(context.Background(), prefetched)

	for _, tr := range tracks {
		got, err := res.song(context.Background(), tr, applemusic.TypePlaylist)
		if err != nil {
			t.Fatal(err)
		}
		if got.AlbumArtist == "" || got.TrackCount == 0 {
			t.Fatalf("track %s not enriched from prefetched batch: %+v", tr.ID, got)
		}
	}
	if cat.songBatchCalls != 1 || cat.albumBatchCalls != 1 {
		t.Fatalf("batch calls = songs:%d albums:%d, want 1/1", cat.songBatchCalls, cat.albumBatchCalls)
	}
	metaCalls, albumCalls := idCounts(calls)
	if len(metaCalls) != 0 || len(albumCalls) != 0 {
		t.Fatalf("unexpected per-item fallback calls: songs=%v albums=%v", metaCalls, albumCalls)
	}
}

func TestArtistTracksBatchesAlbumsAndPreservesOrder(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	cat := &batchFakeCatalog{
		fakeDownloaderCatalog: fakeDownloaderCatalog{
			calls: calls,
			albums: map[string]applemusic.Collection{
				"a1": {ID: "a1", Name: "First", Tracks: []applemusic.Song{{ID: "s1"}}},
				"a2": {ID: "a2", Name: "Second", Tracks: []applemusic.Song{{ID: "s2"}}},
				"a3": {ID: "a3", Name: "Third", Tracks: []applemusic.Song{{ID: "s3"}}},
			},
		},
		omitAlbums: map[string]bool{"a2": true},
	}
	d := newTestDownloader(&Downloader{cfg: config.Default(), catalog: cat})
	tracks, _, err := d.artistTracks(context.Background(), "us", []applemusic.Collection{{ID: "a1"}, {ID: "a2"}, {ID: "a3"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := trackIDsForTest(tracks); !slices.Equal(got, []string{"s1", "s2", "s3"}) {
		t.Fatalf("tracks = %v, want [s1 s2 s3]", got)
	}
	if cat.albumBatchCalls != 1 {
		t.Fatalf("albumBatchCalls = %d, want 1", cat.albumBatchCalls)
	}
	if got := calls.with("album "); !slices.Equal(got, []string{"us/a2"}) {
		t.Fatalf("single fallback album calls = %v, want only omitted [us/a2]", got)
	}
}

type hintedPlaybackStub struct {
	recordingPlayback
	plainCalls int
	nextErr    error
	nextDoc    string
}

func (h *hintedPlaybackStub) SongLyrics(ctx context.Context, token, sf, id, lang string) (string, error) {
	h.record("lyrics", token)
	return h.nextDoc, h.nextErr
}

func (h *hintedPlaybackStub) SongLyricsWithHint(_ context.Context, token, _, _, _ string, plainOnly bool) (string, error) {
	if plainOnly {
		h.plainCalls++
		h.record("lyrics-plain", token)
	} else {
		h.record("lyrics", token)
	}
	return h.nextDoc, h.nextErr
}

func TestLyricsTokenStateSkipsWrapperFallbackAfterSuccessAndProbesOnConsecutiveMisses(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	pb := &hintedPlaybackStub{
		recordingPlayback: recordingPlayback{calls: calls, storefront: "cn"},
		nextDoc:           "<tt/>",
	}
	d := inProcessDownloader(inProcessTestToken, pb, calls)
	d.lyricsTokens = newLyricsTokenState()
	m := realMedia{d: d}

	// First call succeeds -> marks token as recently accepted on lyrics.
	if doc, err := m.lyrics(context.Background(), "1", lyricsRequest(d.cfg, true)); err != nil || doc != "<tt/>" {
		t.Fatalf("first lyrics = (%q, %v)", doc, err)
	}

	// Subsequent 404s (up to maxConsecutiveLyrics404-1) skip wrapper fallback.
	pb.nextDoc = ""
	pb.nextErr = notFound{}
	for i := range maxConsecutiveLyrics404 - 1 {
		_, err := m.lyrics(context.Background(), "missing", lyricsRequest(d.cfg, true))
		if !errors.As(err, new(lyricsNotFoundError)) {
			t.Fatalf("miss %d err = %v, want lyricsNotFoundError without wrapper fallback", i+1, err)
		}
	}
	if calls.count("wrapper lyrics") != 0 {
		t.Fatalf("wrapper lyrics calls = %d, want 0 while token is freshly trusted", calls.count("wrapper lyrics"))
	}

	// On the Nth consecutive miss, re-probe the wrapper in case token was revoked.
	doc, err := m.lyrics(context.Background(), "missing-n", lyricsRequest(d.cfg, true))
	if err != nil || doc != "wrapper lyrics doc" {
		t.Fatalf("Nth miss = (%q, %v), want wrapper fallback probe", doc, err)
	}
	if calls.count("wrapper lyrics") != 1 {
		t.Fatalf("wrapper lyrics calls = %d, want 1 probe", calls.count("wrapper lyrics"))
	}

	// Plain-only hint routes straight to SongLyricsWithHint(..., plainOnly=true).
	pb.nextDoc = "plain text"
	pb.nextErr = nil
	doc, err = fetchLyricsDocument(context.Background(), m, "plain-1", d.cfg, true)
	if err != nil || doc != "plain text" || pb.plainCalls != 1 {
		t.Fatalf("plain-only fetch = (%q, %v) plainCalls=%d", doc, err, pb.plainCalls)
	}
}

func TestRefreshLyricsSkipsRedundantMetadataRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := aacLCRunConfig(t)
		cfg.Download.EmbedLyrics = true
		cfg.Download.LyricsFiles = []string{"lrc"}
		outPath := filepath.Join(cfg.Download.DownloadsDir, "track.m4a")
		writeMinimalALACFile(t, outPath, 16, 44100)

		calls := &callLog{}
		d := newTestDownloader(&Downloader{
			cfg:     cfg,
			catalog: fakeDownloaderCatalog{calls: calls, songErr: errors.New("SongMetadata must not be called when initial is populated")},
			wrapper: fakeDownloaderWrapper{calls: calls, lyrics: `<tt><body><div><p begin="00:01.000">hello</p></div></body></tt>`},
		})
		reporter := &recordingReporter{}
		initial := applemusic.Song{ID: "song-1", Name: "One", ArtistName: "Artist", AlbumName: "Album", HasLyrics: true}
		target := trackTarget{storefront: "cn", collectionType: applemusic.TypeAlbum, fixedPath: outPath}
		run := d.newTrackRun(domain.Job{ID: "job-1", Storefront: "cn"}, domain.JobItem{ID: "item-1", JobID: "job-1", AdamID: "song-1"}, initial, target, newTrackMetadataResolver(d, "cn"), reporter)
		run.lyricsOnly = true
		// Override media backend to simulatedMedia so rewriteLyrics doesn't require
		// an ilst-bearing MP4 while still exercising refreshLyrics's metadata bypass.
		run.media = simulatedMedia{cfg: cfg, outputs: newOutputSet()}

		if err := run.run(context.Background()); err != nil {
			t.Fatalf("refreshLyrics failed: %v", err)
		}
		metaCalls, _ := idCounts(calls)
		if len(metaCalls) != 0 {
			t.Fatalf("unexpected SongMetadata calls during refreshLyrics: %v", metaCalls)
		}
		if last := reporter.items[len(reporter.items)-1]; last.Status != domain.ItemCompleted || last.LyricsStatus != domain.LyricsFetched {
			t.Fatalf("refreshLyrics item = %+v, want completed + fetched", last)
		}
	})
}

func TestRefreshLyricsRechecksSongMetadataWhenHasLyricsFalseEvenIfExtendedAssetURLsResolved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := aacLCRunConfig(t)
		cfg.Download.EmbedLyrics = true
		cfg.Download.LyricsFiles = []string{"lrc"}
		outPath := filepath.Join(cfg.Download.DownloadsDir, "track.m4a")
		writeMinimalALACFile(t, outPath, 16, 44100)

		calls := &callLog{}
		d := newTestDownloader(&Downloader{
			cfg: cfg,
			catalog: fakeDownloaderCatalog{
				calls: calls,
				songs: map[string]applemusic.Song{
					"song-1": {ID: "song-1", Name: "One", ArtistName: "Artist", AlbumName: "Album", HasLyrics: true},
				},
			},
			wrapper: fakeDownloaderWrapper{calls: calls, lyrics: `<tt><body><div><p begin="00:01.000">hello</p></div></body></tt>`},
		})
		reporter := &recordingReporter{}
		initial := applemusic.Song{
			ID: "song-1", Name: "One", ArtistName: "Artist", AlbumName: "Album",
			HasLyrics: false, ExtendedAssetURLsResolved: true,
		}
		target := trackTarget{storefront: "cn", collectionType: applemusic.TypeAlbum, fixedPath: outPath}
		run := d.newTrackRun(domain.Job{ID: "job-1", Storefront: "cn"}, domain.JobItem{ID: "item-1", JobID: "job-1", AdamID: "song-1"}, initial, target, newTrackMetadataResolver(d, "cn"), reporter)
		run.lyricsOnly = true
		run.media = simulatedMedia{cfg: cfg, outputs: newOutputSet()}

		if err := run.run(context.Background()); err != nil {
			t.Fatalf("refreshLyrics failed: %v", err)
		}
		metaCalls, _ := idCounts(calls)
		if metaCalls["song-1"] != 1 {
			t.Fatalf("SongMetadata calls = %v, want 1 re-check for HasLyrics=false", metaCalls)
		}
		if last := reporter.items[len(reporter.items)-1]; last.Status != domain.ItemCompleted || last.LyricsStatus != domain.LyricsFetched {
			t.Fatalf("refreshLyrics item = %+v, want completed + fetched", last)
		}
	})
}

func TestAlbumDownloadSkipsSongsBatchAndSongMetadataWhenExtendedAssetURLsResolved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tracks := []applemusic.Song{
			{
				ID: "song-1", Name: "One", ArtistName: "Artist", AlbumID: "album-1", AlbumName: "Album",
				AlbumArtist: "Album Artist", TrackNumber: 1, TrackCount: 2, DiscNumber: 1, DiscCount: 1,
				DurationInMillis: 1000, EnhancedHLS: "https://example.test/1.m3u8", ExtendedAssetURLsResolved: true,
			},
			{
				ID: "song-2", Name: "Two", ArtistName: "Artist", AlbumID: "album-1", AlbumName: "Album",
				AlbumArtist: "Album Artist", TrackNumber: 2, TrackCount: 2, DiscNumber: 1, DiscCount: 1,
				DurationInMillis: 1000, EnhancedHLS: "", ExtendedAssetURLsResolved: true,
			},
		}
		calls := &callLog{}
		cat := &batchFakeCatalog{
			fakeDownloaderCatalog: fakeDownloaderCatalog{
				calls:   calls,
				songErr: errors.New("SongMetadata must not be called for resolved album tracks"),
				albums: map[string]applemusic.Collection{
					"album-1": {ID: "album-1", Name: "Album", Artist: "Album Artist", Tracks: tracks},
				},
			},
		}
		cfg := simulateConfig(t)
		cfg.Download.MaxParallelDownloads = 1
		cfg.Download.EmbedCover = false
		cfg.Download.EmbedLyrics = false
		cfg.Download.QualityPriority = []string{"alac", "aac"}
		httpClient := &http.Client{Transport: batchHLSStubTransport{}}
		downloader := newTestDownloader(withDecryptLimit(&Downloader{cfg: cfg, catalog: cat, http: httpClient}, 1))
		reporter := &recordingReporter{}
		job := domain.Job{ID: "job-1", Input: "https://music.apple.com/jp/album/album/album-1", CanonicalKey: "album:jp:album-1"}

		if err := downloader.ProcessJob(context.Background(), job, reporter); err != nil {
			t.Fatal(err)
		}
		metadataCalls, albumCalls := idCounts(calls)
		if cat.songBatchCalls != 0 || len(metadataCalls) != 0 || albumCalls["album-1"] != 1 {
			t.Fatalf("songBatch=%d metadata=%v album=%v, want 0 batch, 0 SongMetadata, 1 Album", cat.songBatchCalls, metadataCalls, albumCalls)
		}
	})
}

type batchHLSStubTransport struct{}

func (batchHLSStubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body := "#EXTM3U\n#EXT-X-VERSION:4\n#EXT-X-TARGETDURATION:10\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:10.0,\nseg.mp4\n#EXT-X-ENDLIST\n"
	if strings.HasSuffix(req.URL.Path, "/1.m3u8") {
		body = "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio-alac-stereo-44100-16\",NAME=\"ALAC\",CHANNELS=\"2\",URI=\"alac.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=900000,CODECS=\"alac\",AUDIO=\"audio-alac-stereo-44100-16\"\nalac.m3u8\n"
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/vnd.apple.mpegurl"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}
