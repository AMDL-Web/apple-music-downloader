package media

import (
	"context"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
)

func TestTrackMetadataResolverReusesResolvedSingleSong(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	catalog := fakeDownloaderCatalog{
		calls: calls,
	}
	downloader := newTestDownloader(&Downloader{cfg: config.Default(), catalog: catalog})
	initial := applemusic.Song{
		ID: "song-1", Name: "Song", AlbumID: "album-1", AlbumArtist: "Album Artist",
		TrackCount: 10, DiscCount: 2, HasLyrics: true,
	}

	got, err := newTrackMetadataResolver(downloader, "cn").song(context.Background(), initial, applemusic.TypeSong)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != initial.ID || got.Name != initial.Name || got.AlbumID != initial.AlbumID || got.TrackCount != initial.TrackCount || got.DiscCount != initial.DiscCount || got.HasLyrics != initial.HasLyrics {
		t.Fatalf("song = %+v, want resolved value %+v", got, initial)
	}
	metadataCalls, albumCalls := idCounts(calls)
	if len(metadataCalls) != 0 || len(albumCalls) != 0 {
		t.Fatalf("metadata calls = %v, album calls = %v, want no duplicate reads", metadataCalls, albumCalls)
	}
}

func TestTrackMetadataResolverMergesResolvedAlbumWithoutRefetch(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	catalog := fakeDownloaderCatalog{
		calls: calls,
		songs: map[string]applemusic.Song{
			"song-1": {ID: "song-1", Name: "Fresh Song", AlbumID: "album-1", HasLyrics: false},
		},
	}
	downloader := newTestDownloader(&Downloader{cfg: config.Default(), catalog: catalog})
	initial := applemusic.Song{
		ID: "song-1", Name: "Old Song", Artists: []string{"Artist A", "Artist B"}, AlbumID: "album-1", AlbumName: "Album",
		AlbumArtist: "Album Artist", AlbumArtists: []string{"Album Artist", "Guest Album Artist"}, AlbumArtistID: "artist-1", AlbumArtworkURL: "album-art",
		AlbumArtistArtworkURL: "artist-art", AlbumRelease: "2026-01-01", Copyright: "Copyright",
		RecordLabel: "Label", UPC: "123456", TrackCount: 10, DiscCount: 2, HasLyrics: true,
	}

	got, err := newTrackMetadataResolver(downloader, "cn").song(context.Background(), initial, applemusic.TypeAlbum)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Fresh Song" || got.HasLyrics {
		t.Fatalf("refreshed fields = %q/hasLyrics=%v, want Fresh Song/false", got.Name, got.HasLyrics)
	}
	if got.AlbumArtist != "Album Artist" || len(got.AlbumArtists) != 2 || len(got.Artists) != 2 || got.AlbumArtistID != "artist-1" || got.AlbumArtworkURL != "album-art" || got.TrackCount != 10 || got.DiscCount != 2 || got.UPC != "123456" {
		t.Fatalf("album fields were not preserved: %+v", got)
	}
	metadataCalls, albumCalls := idCounts(calls)
	if metadataCalls["song-1"] != 1 || len(albumCalls) != 0 {
		t.Fatalf("metadata calls = %v, album calls = %v, want one lightweight song read and no album read", metadataCalls, albumCalls)
	}
}

func TestTrackMetadataResolverPreservesArtistAlbumPlacement(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	catalog := fakeDownloaderCatalog{
		calls: calls,
		songs: map[string]applemusic.Song{
			"song-1": {
				ID: "song-1", Name: "Fresh Song", AlbumID: "default-album", AlbumName: "Default Album",
				ArtworkURL: "default-art", TrackNumber: 1, DiscNumber: 1,
			},
		},
	}
	downloader := newTestDownloader(&Downloader{cfg: config.Default(), catalog: catalog})
	initial := applemusic.Song{
		ID: "song-1", Name: "Song", AlbumID: "second-album", AlbumName: "Second Album",
		ArtworkURL: "second-art", TrackNumber: 7, DiscNumber: 2,
	}

	got, err := newTrackMetadataResolver(downloader, "cn").song(context.Background(), initial, applemusic.TypeArtist)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Fresh Song" {
		t.Fatalf("song name = %q, want refreshed name Fresh Song", got.Name)
	}
	if got.AlbumID != "second-album" || got.AlbumName != "Second Album" || got.ArtworkURL != "second-art" || got.TrackNumber != 7 || got.DiscNumber != 2 {
		t.Fatalf("artist album placement was not preserved: %+v", got)
	}
}

func TestTrackMetadataResolverDoesNotLeakIsCompilationAcrossAlbums(t *testing.T) {
	t.Parallel()
	// Direction 1: song refresh switches from compilation album A to standard album B (playlist/single song).
	initialComp := applemusic.Song{ID: "song-1", AlbumID: "album-comp", AlbumName: "Comp A", IsCompilation: true}
	freshStd := applemusic.Song{ID: "song-1", AlbumID: "album-std", AlbumName: "Album B", IsCompilation: false}
	merged := mergeResolvedSong(freshStd, initialComp)
	if merged.IsCompilation {
		t.Fatalf("cross-album merge leaked IsCompilation=true from %s onto %s", initialComp.AlbumID, freshStd.AlbumID)
	}

	// AppleDigitalMaster from initial metadata must not be dropped when a refresh omits it.
	admMerged := mergeResolvedSong(
		applemusic.Song{ID: "song-2", Name: "Track"},
		applemusic.Song{ID: "song-2", AppleDigitalMaster: true, ContentRating: "explicit"},
	)
	if !admMerged.AppleDigitalMaster || admMerged.ContentRating != "explicit" {
		t.Fatalf("mergeResolvedSong dropped ADM/rating: adm=%v rating=%q", admMerged.AppleDigitalMaster, admMerged.ContentRating)
	}

	// Direction 2: album download of standard album B where SongMetadata returned compilation A.
	catalog := fakeDownloaderCatalog{
		calls: &callLog{},
		songs: map[string]applemusic.Song{
			"song-1": {ID: "song-1", Name: "Track", AlbumID: "album-comp", AlbumName: "Comp A", IsCompilation: true},
		},
	}
	downloader := newTestDownloader(&Downloader{cfg: config.Default(), catalog: catalog})
	initialStd := applemusic.Song{ID: "song-1", Name: "Track", AlbumID: "album-std", AlbumName: "Album B", IsCompilation: false}
	got, err := newTrackMetadataResolver(downloader, "cn").song(context.Background(), initialStd, applemusic.TypeAlbum)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlbumID != "album-std" || got.IsCompilation {
		t.Fatalf("album B download inherited compilation flag from default album: album=%q comp=%v", got.AlbumID, got.IsCompilation)
	}
}

func TestTrackMetadataResolverCompilationClearsDefaultAlbumArtists(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	catalog := fakeDownloaderCatalog{
		calls: calls,
		songs: map[string]applemusic.Song{
			"song-1": {
				ID:           "song-1",
				Name:         "Collab Track",
				ArtistName:   "Artist A & Artist B",
				Artists:      []string{"Artist A", "Artist B"},
				AlbumID:      "collab-album",
				AlbumName:    "Collab Album",
				AlbumArtist:  "Artist A & Artist B",
				AlbumArtists: []string{"Artist A", "Artist B"},
			},
		},
	}
	downloader := newTestDownloader(&Downloader{cfg: config.Default(), catalog: catalog})
	// Compilation album intentionally carries empty AlbumArtists so "Various Artists"
	// stays intact; SongMetadata's default non-compilation album must not leak
	// multi-artist AlbumArtists onto this compilation track.
	initial := applemusic.Song{
		ID:           "song-1",
		Name:         "Collab Track",
		AlbumID:      "compilation-album",
		AlbumName:    "80's Pop Classics",
		AlbumArtist:  "Various Artists",
		AlbumArtists: nil,
		TrackNumber:  3,
		DiscNumber:   1,
	}

	got, err := newTrackMetadataResolver(downloader, "us").song(context.Background(), initial, applemusic.TypeAlbum)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlbumID != "compilation-album" || got.AlbumArtist != "Various Artists" {
		t.Fatalf("compilation album fields = %q / %q, want compilation-album / Various Artists", got.AlbumID, got.AlbumArtist)
	}
	if len(got.AlbumArtists) != 0 {
		t.Fatalf("compilation AlbumArtists = %v, want empty (must not inherit default album's AlbumArtists)", got.AlbumArtists)
	}
	if len(got.Artists) != 2 {
		t.Fatalf("track Artists = %v, want refreshed track artists preserved", got.Artists)
	}
}

func TestTrackMetadataResolverCoalescesPlaylistAlbumReads(t *testing.T) {
	t.Parallel()
	albumWait := make(chan struct{})
	albumStarted := make(chan struct{}, 1)
	calls := &callLog{}
	catalog := fakeDownloaderCatalog{
		calls: calls,
		songs: map[string]applemusic.Song{
			"song-1": {ID: "song-1", Name: "One", AlbumID: "album-1"},
			"song-2": {ID: "song-2", Name: "Two", AlbumID: "album-1"},
		},
		albums: map[string]applemusic.Collection{
			"album-1": {
				ID: "album-1", Artist: "Album Artist", ArtworkURL: "album-art", ArtistID: "artist-1", ArtistArtworkURL: "artist-art",
				ArtworkColors: applemusic.ArtworkColors{BgColor: "102030"},
				ArtistURL:     "https://music.apple.com/cn/artist/album-artist/artist-1",
				Tracks: []applemusic.Song{
					{ID: "song-1", TrackCount: 2, DiscNumber: 1, DiscCount: 1},
					{ID: "song-2", TrackCount: 2, DiscNumber: 1, DiscCount: 1},
				},
			},
		},
		albumHook: func(ctx context.Context, _ string) error {
			select {
			case albumStarted <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-albumWait:
				return nil
			}
		},
	}
	downloader := newTestDownloader(&Downloader{cfg: config.Default(), catalog: catalog})
	resolver := newTrackMetadataResolver(downloader, "cn")
	results := make(chan applemusic.Song, 2)
	errs := make(chan error, 2)

	go func() {
		song, err := resolver.song(context.Background(), applemusic.Song{ID: "song-1"}, applemusic.TypePlaylist)
		results <- song
		errs <- err
	}()
	<-albumStarted
	go func() {
		song, err := resolver.song(context.Background(), applemusic.Song{ID: "song-2"}, applemusic.TypePlaylist)
		results <- song
		errs <- err
	}()
	close(albumWait)

	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		song := <-results
		if song.AlbumArtist != "Album Artist" || song.AlbumArtworkURL != "album-art" || song.TrackCount != 2 || song.DiscCount != 1 {
			t.Fatalf("playlist song was not enriched: %+v", song)
		}
		// Playlist tracks get the same album palette and artist page as a
		// single-song job, so tags and covers do not depend on how the song
		// was submitted.
		if song.AlbumArtworkColors.BgColor != "102030" || song.ArtistURL != "https://music.apple.com/cn/artist/album-artist/artist-1" {
			t.Fatalf("playlist song missed album palette or artist URL: colors=%+v artist_url=%q", song.AlbumArtworkColors, song.ArtistURL)
		}
	}
	metadataCalls, albumCalls := idCounts(calls)
	if metadataCalls["song-1"] != 1 || metadataCalls["song-2"] != 1 || albumCalls["album-1"] != 1 {
		t.Fatalf("metadata calls = %v, album calls = %v, want one song read each and one shared album read", metadataCalls, albumCalls)
	}
}

func TestTrackMetadataResolverEnrichesStationTracksWithAlbum(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	catalog := fakeDownloaderCatalog{
		calls: calls,
		songs: map[string]applemusic.Song{
			"song-1": {ID: "song-1", Name: "One", AlbumID: "album-1", AlbumArtist: "Album Artist"},
			"song-2": {ID: "song-2", Name: "Two", AlbumID: "album-1", AlbumArtist: "Album Artist"},
		},
		albums: map[string]applemusic.Collection{
			"album-1": {
				ID: "album-1", Artist: "Album Artist", ArtworkURL: "album-art", ArtistID: "artist-1", ArtistArtworkURL: "artist-art",
				Tracks: []applemusic.Song{
					{ID: "song-1", TrackCount: 2, DiscNumber: 2, DiscCount: 2},
					{ID: "song-2", TrackCount: 2, DiscNumber: 1, DiscCount: 2},
				},
			},
		},
	}
	downloader := newTestDownloader(&Downloader{cfg: config.Default(), catalog: catalog})
	resolver := newTrackMetadataResolver(downloader, "cn")

	// Station tracks come from the next-tracks feed: their album relationship
	// carries name/artist but no per-track disc totals or album artist id, so
	// they need the same shared album enrichment as playlist tracks.
	for _, id := range []string{"song-1", "song-2"} {
		song, err := resolver.song(context.Background(), applemusic.Song{ID: id}, applemusic.TypeStation)
		if err != nil {
			t.Fatal(err)
		}
		if song.DiscCount != 2 || song.AlbumArtistID != "artist-1" || song.AlbumArtworkURL != "album-art" {
			t.Fatalf("station song %s was not album-enriched: %+v", id, song)
		}
	}
	metadataCalls, albumCalls := idCounts(calls)
	if metadataCalls["song-1"] != 1 || metadataCalls["song-2"] != 1 || albumCalls["album-1"] != 1 {
		t.Fatalf("metadata calls = %v, album calls = %v, want one song read each and one shared album read", metadataCalls, albumCalls)
	}
}

func TestTrackMetadataResolverReusesResolvedAlbumAndArtistTracksWithoutRefetch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		collectionType applemusic.URLType
		enhancedHLS    string
	}{
		{name: "album track with enhanced hls", collectionType: applemusic.TypeAlbum, enhancedHLS: "https://example.test/master.m3u8"},
		{name: "album track without enhanced hls still skips refetch", collectionType: applemusic.TypeAlbum, enhancedHLS: ""},
		{name: "artist track with enhanced hls", collectionType: applemusic.TypeArtist, enhancedHLS: "https://example.test/artist.m3u8"},
		{name: "artist track without enhanced hls still skips refetch", collectionType: applemusic.TypeArtist, enhancedHLS: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := &callLog{}
			cat := &batchFakeCatalog{
				fakeDownloaderCatalog: fakeDownloaderCatalog{calls: calls},
			}
			downloader := newTestDownloader(&Downloader{cfg: config.Default(), catalog: cat})
			initial := applemusic.Song{
				ID: "song-1", Name: "Track", ArtistName: "Artist", AlbumID: "album-1", AlbumName: "Album",
				AlbumArtist: "Album Artist", AlbumArtworkURL: "album-art", TrackNumber: 1, TrackCount: 8,
				DiscNumber: 1, DiscCount: 1, EnhancedHLS: tc.enhancedHLS, ExtendedAssetURLsResolved: true,
			}
			second := initial
			second.ID = "song-2"
			second.Name = "Track 2"

			resolver := newTrackMetadataResolver(downloader, "jp")
			if prefetched := resolver.prefetchSongs(context.Background(), []applemusic.Song{initial, second}, tc.collectionType); len(prefetched) != 0 {
				t.Fatalf("prefetchSongs returned %d tracks, want 0", len(prefetched))
			}
			got, err := resolver.song(context.Background(), initial, tc.collectionType)
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != initial.ID || got.EnhancedHLS != tc.enhancedHLS || !got.ExtendedAssetURLsResolved {
				t.Fatalf("song = %+v, want reused initial %+v", got, initial)
			}
			metadataCalls, albumCalls := idCounts(calls)
			if cat.songBatchCalls != 0 || len(metadataCalls) != 0 || len(albumCalls) != 0 {
				t.Fatalf("batch=%d metadata=%v album=%v, want zero catalog refetches", cat.songBatchCalls, metadataCalls, albumCalls)
			}
		})
	}
}
