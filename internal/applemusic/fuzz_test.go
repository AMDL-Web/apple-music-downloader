package applemusic

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

func FuzzParseISRC(f *testing.F) {
	for _, seed := range []string{
		"isrc:USUG11901472",
		"  ISRC:us-ug1-19-01472  ",
		"isrc:JP:JPP302300157",
		"isrc:cn:tw-k97-03-00503",
		"isrc:",
		"isrc:   ",
		"isrc:usa:USUG11901472",
		"isrc:us:jp:USUG11901472",
		"isrc:USUG1190147X",
		"https://music.apple.com/us/song/x/1",
		"",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		parsed, ok, err := ParseISRC(raw)
		if !ok {
			if err != nil {
				t.Fatalf("ParseISRC(%q) returned ok=false with err=%v", raw, err)
			}
			trimmed := strings.TrimSpace(raw)
			if len(trimmed) >= len("isrc:") && strings.EqualFold(trimmed[:len("isrc:")], "isrc:") {
				t.Fatalf("ParseISRC(%q) missed isrc: prefix", raw)
			}
			return
		}
		if err != nil {
			return
		}
		if len(parsed.ISRC) != 12 {
			t.Fatalf("ParseISRC(%q) produced non-12-char ISRC %q", raw, parsed.ISRC)
		}
		if parsed.ISRC != strings.ToUpper(parsed.ISRC) {
			t.Fatalf("ParseISRC(%q) produced non-uppercase ISRC %q", raw, parsed.ISRC)
		}
		if parsed.Storefront != "" && !ValidStorefront(parsed.Storefront) {
			t.Fatalf("ParseISRC(%q) produced invalid storefront %q", raw, parsed.Storefront)
		}
		canon := parsed.Canonical()
		again, ok2, err2 := ParseISRC(canon)
		if !ok2 || err2 != nil {
			t.Fatalf("ParseISRC(Canonical %q) failed: ok=%v err=%v", canon, ok2, err2)
		}
		if again.Storefront != parsed.Storefront || again.ISRC != parsed.ISRC || again.Canonical() != canon {
			t.Fatalf("ParseISRC round-trip mismatch: %+v vs %+v", parsed, again)
		}
	})
}

func FuzzParsePlaylistIDAndURLHelpers(f *testing.F) {
	f.Add("pl.f4d106fed2bd41149aaacabb233eb5eb", "https://music.apple.com/cn/artist/mygo/1653702916", "5000x5000", "jpg")
	f.Add("  pl.u-abcDEF_123.4  ", "https://classical.music.apple.com/de/artist/foo/123456789", "1400x1400", "png")
	f.Add("p.LV0Pv0VIlvKWxPY", "https://music.apple.com/us/album/foo/123456789?i=987654321", "original", "jpg-100")
	f.Add("pl.u-abc/../../x", "https://music.apple.com/WebObjects/MZStore.woa/wa/viewCollaboration?cc=us&ids=1352449404", "600", "jpeg")
	f.Add("pl."+strings.Repeat("a", 250), "", "0x0", "")
	f.Add("pl.", "i.abc123", "999999999999999999999x1", "jpg")
	f.Add("p.", "l.abc123", "300x300", "jpg")

	f.Fuzz(func(t *testing.T, rawID, rawURL, coverSize, coverFmt string) {
		pid := ParsePlaylistID(rawID)
		if pid.String() != strings.TrimSpace(rawID) {
			t.Fatalf("ParsePlaylistID(%q).String() = %q", rawID, pid.String())
		}
		if pid.NeedsLibraryCoverToken() != pid.IsUserShared() {
			t.Fatalf("NeedsLibraryCoverToken != IsUserShared for %q", rawID)
		}
		classes := 0
		if pid.IsCatalog() {
			classes++
		}
		if pid.IsLibrary() {
			classes++
		}
		if pid.Kind() == PlaylistUnknown {
			classes++
		}
		if classes != 1 {
			t.Fatalf("ParsePlaylistID(%q) classification overlap/gap: kind=%v", rawID, pid.Kind())
		}
		if cat, ok := ParseCatalogPlaylistID(rawID); ok {
			if !cat.IsCatalog() || !cat.ValidCatalog() || !strings.HasPrefix(cat.String(), "pl.") {
				t.Fatalf("ParseCatalogPlaylistID(%q) returned invalid %+v", rawID, cat)
			}
			if strings.ContainsAny(cat.String(), `/\?#%`+" \t\r\n\x00") {
				t.Fatalf("ParseCatalogPlaylistID(%q) allowed unsafe URL char: %q", rawID, cat.String())
			}
			if len(cat.String()) > len("pl.")+maxCatalogPlaylistSuffixLen {
				t.Fatalf("ParseCatalogPlaylistID(%q) exceeded max length", rawID)
			}
			if again, ok2 := ParseCatalogPlaylistID(cat.String()); !ok2 || again != cat {
				t.Fatalf("ParseCatalogPlaylistID not idempotent: %q -> %+v vs %+v", rawID, cat, again)
			}
		}

		// ArtistIDFromURL & ID classifier consistency.
		if artistID := ArtistIDFromURL(rawURL); artistID != "" && !IsCatalogID(artistID) {
			t.Fatalf("ArtistIDFromURL(%q) = %q is not a valid catalog ID", rawURL, artistID)
		}
		_ = ValidStorefront(rawID)
		_ = IsLibraryAlbumID(rawID)
		_ = IsLibraryPlaylistID(rawID)
		if IsPlayableSongID(rawID) != (IsCatalogID(rawID) || IsLibrarySongID(rawID)) {
			t.Fatalf("IsPlayableSongID mismatch for %q", rawID)
		}

		// Artwork sizing helpers.
		if w, h, ok := parseCoverDims(coverSize); ok && (w <= 0 || h <= 0) {
			t.Fatalf("parseCoverDims(%q) = (%d, %d, true)", coverSize, w, h)
		}
		fallbacks := coverSizeFallbacks(coverSize)
		if len(fallbacks) == 0 {
			t.Fatalf("coverSizeFallbacks(%q) returned empty slice", coverSize)
		}
		seen := map[string]bool{}
		for _, s := range fallbacks {
			if seen[s] {
				t.Fatalf("coverSizeFallbacks(%q) has duplicate %q in %v", coverSize, s, fallbacks)
			}
			seen[s] = true
		}
		_ = formatArtworkURL(rawURL, coverFmt, fallbacks[0])
	})
}

func FuzzSearchAndChartResourceMapping(f *testing.F) {
	f.Add([]byte(`{"id":"123","type":"songs","attributes":{"name":"Track","artistName":"Artist","albumName":"Album","genreNames":["Music","Pop"],"durationInMillis":180000,"hasLyrics":true,"hasTimeSyncedLyrics":false,"audioTraits":["hi-res-lossless"],"artwork":{"url":"https://is1-ssl.mzstatic.com/{w}x{h}bb.{f}","bgColor":"ffffff"},"extendedAssetUrls":{"enhancedHls":"https://cdn.example/master.m3u8"}}}`))
	f.Add([]byte(`{"id":"456","type":"albums","attributes":{"name":"Album","artistName":"Artist","isCompilation":false,"isSingle":true,"trackCount":10,"genreNames":["Rock"]}}`))
	f.Add([]byte(`{"id":"pl.1","type":"playlists","attributes":{"name":"Mix","curatorName":"Curator"}}`))
	f.Add([]byte(`{"id":"789","type":"artists","attributes":{"name":"Band","url":"https://music.apple.com/us/artist/band/789"}}`))
	f.Add([]byte(`{"id":"","type":"songs","attributes":null,"relationships":null}`))
	f.Add([]byte(`{}`))
	for _, name := range []string{"isrc-usum71703861-us.json", "artist-albums-us.json"} {
		if raw, err := os.ReadFile(filepath.Join("testdata", name)); err == nil {
			var wrap struct {
				Data []json.RawMessage `json:"data"`
			}
			if json.Unmarshal(raw, &wrap) == nil && len(wrap.Data) > 0 {
				f.Add([]byte(wrap.Data[0]))
			}
		}
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 64<<10 {
			raw = raw[:64<<10]
		}
		var res ampapi.Resource
		if err := json.Unmarshal(raw, &res); err != nil {
			return
		}
		song := mapSearchSong(nil, &res)
		album := mapSearchAlbum(nil, &res)
		playlist := mapSearchPlaylist(&res)
		artist := mapSearchArtist(&res)

		// Cache byte estimators must always return positive sizes.
		if songCacheBytes(song) <= 0 || collectionCacheBytes(album) <= 0 || collectionCacheBytes(playlist) <= 0 || artistCacheBytes(artist) <= 0 {
			t.Fatalf("cache byte estimator returned non-positive size")
		}

		// Deep clone isolation on slices.
		songCopy := cloneSong(song)
		if len(songCopy.GenreNames) > 0 {
			orig := song.GenreNames[0]
			songCopy.GenreNames[0] = orig + "_mutated"
			if song.GenreNames[0] != orig {
				t.Fatalf("cloneSong aliased GenreNames backing array")
			}
		}
		album.Tracks = []Song{song}
		enriched := EnrichWithAlbum(song, album)
		_ = DiscTrackCount(album.Tracks, song.DiscNumber)
		_ = cloneCollection(album)
		_ = cloneArtist(artist)

		// PrimaryGenre invariant: never return the generic "Music" umbrella genre
		// (matching ampapi.PrimaryGenre's exact "Music" filter) or empty when a
		// specific genre exists.
		if pg := PrimaryGenre(enriched.GenreNames); pg == "Music" {
			t.Fatalf("PrimaryGenre(%v) returned %q", enriched.GenreNames, pg)
		} else if pg == "" {
			hasSpecific := slices.ContainsFunc(enriched.GenreNames, func(g string) bool {
				return g != "" && g != "Music"
			})
			if hasSpecific {
				t.Fatalf("PrimaryGenre(%v) returned empty despite specific genre", enriched.GenreNames)
			}
		}
	})
}
