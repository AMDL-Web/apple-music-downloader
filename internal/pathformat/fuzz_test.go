package pathformat

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func assertSafeSegment(t *testing.T, label, seg string, maxBytes int, inputValidUTF8 bool) {
	t.Helper()
	if seg == "" {
		t.Fatalf("%s returned empty segment", label)
	}
	if seg == "." || seg == ".." {
		t.Fatalf("%s returned traversal segment %q", label, seg)
	}
	if strings.ContainsAny(seg, `/\<>:"|?*`) {
		t.Fatalf("%s returned reserved path char in %q", label, seg)
	}
	if strings.ContainsRune(seg, '\x00') {
		t.Fatalf("%s returned NUL byte in %q", label, seg)
	}
	if strings.ContainsFunc(seg, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		t.Fatalf("%s returned ASCII control character in %q", label, seg)
	}
	if isWindowsReservedName(seg) {
		t.Fatalf("%s returned Windows reserved device name %q", label, seg)
	}
	if maxBytes >= 1 && len(seg) > maxBytes {
		t.Fatalf("%s returned %d bytes > limit %d: %q", label, len(seg), maxBytes, seg)
	}
	if inputValidUTF8 && !utf8.ValidString(seg) {
		t.Fatalf("%s broke UTF-8 validity: %q", label, seg)
	}
}

func FuzzCleanAndCleanCapped(f *testing.F) {
	seeds := []struct {
		v     string
		limit int
	}{
		{"Back in Black", MaxSegmentBytes},
		{"", MaxSegmentBytes},
		{".", MaxSegmentBytes},
		{"..", MaxSegmentBytes},
		{"...", MaxSegmentBytes},
		{".. / ..", MaxSegmentBytes},
		{".hidden", MaxSegmentBytes},
		{"  \tTitle \n", MaxSegmentBytes},
		{`a/b\c<d>e:f"g|h?i*j`, MaxSegmentBytes},
		{"Foo\x00Bar", MaxSegmentBytes},
		{"Track\nOne\r\x1fTwo\x7f", MaxSegmentBytes},
		{strings.Repeat("歌", 100), MaxSegmentBytes},
		{strings.Repeat("a", 300), 10},
		{"Song. Title", 6},
		{"Song. Title", 1},
		{"Song. Title", 0},
		{"Song. Title", -5},
		{"\xff\xfe\x80invalid", 4},
		{"CON", MaxSegmentBytes},
		{"nul.m4a", MaxSegmentBytes},
		{"COM1 .txt", MaxSegmentBytes},
		{"COM¹", MaxSegmentBytes},
		{"COM¹.m4a", MaxSegmentBytes},
		{"LPT².txt", MaxSegmentBytes},
		{"LPT³", 5},
		{"LPT9", 3},
		{"CONSOLE", 3},
	}
	for _, s := range seeds {
		f.Add(s.v, s.limit)
	}

	f.Fuzz(func(t *testing.T, v string, limit int) {
		if len(v) > 8192 {
			v = v[:8192]
		}
		validIn := utf8.ValidString(v)

		cleaned := Clean(v)
		assertSafeSegment(t, "Clean", cleaned, MaxSegmentBytes, validIn)
		if first, _ := utf8.DecodeRuneInString(cleaned); first == '.' || unicode.IsSpace(first) {
			t.Fatalf("Clean(%q) = %q has leading dot/space", v, cleaned)
		}
		if last, _ := utf8.DecodeLastRuneInString(cleaned); last == '.' || unicode.IsSpace(last) {
			t.Fatalf("Clean(%q) = %q has trailing dot/space", v, cleaned)
		}
		if again := Clean(cleaned); again != cleaned {
			t.Fatalf("Clean not idempotent: Clean(%q)=%q, Clean(again)=%q", v, cleaned, again)
		}

		capped := CleanCapped(v, limit)
		effectiveLimit := limit
		if effectiveLimit < 1 {
			effectiveLimit = 1 // fallback "_" is 1 byte
		}
		assertSafeSegment(t, "CleanCapped", capped, effectiveLimit, validIn)

		trimmed := TrimBytes(v, limit)
		if limit <= 0 {
			if trimmed != "" {
				t.Fatalf("TrimBytes(%q, %d) = %q, want empty", v, limit, trimmed)
			}
		} else {
			if len(trimmed) > limit {
				t.Fatalf("TrimBytes(%q, %d) len=%d > limit", v, limit, len(trimmed))
			}
			if validIn && !utf8.ValidString(trimmed) {
				t.Fatalf("TrimBytes(%q, %d) split UTF-8 rune: %q", v, limit, trimmed)
			}
		}
	})
}

func FuzzExpandAndLibraryFolders(f *testing.F) {
	f.Add("library/{AlbumArtist}/{AlbumName}", " [1440857781]", "AC/DC", "Back in Black", "2024-05-17", 1)
	f.Add("{AlbumArtist}/{ReleaseDate:YYYY.MM.DD} - {AlbumName}", "", "../evil", "../../etc", "2024-05-17T00:00:00Z", 12)
	f.Add("{PrimaryAlbumArtist}/{AlbumName} {Tag}", " ["+strings.Repeat("9", 250)+"]", "Artist", strings.Repeat("歌", 90), "2024", 0)
	f.Add("{AlbumArtist}/{AlbumName}", " "+strings.Repeat("a", 240), "A", "B", "bad-date", -3)
	f.Add("{AlbumArtist}/{AlbumName}", "N", "CON", "CO", "2024-05-17", 1)
	f.Add("{ReleaseDate:bad}/{Unknown}/{SongNumber:02d}", "   ", "A\x00B", "...", "", 999)

	f.Fuzz(func(t *testing.T, dirPattern, suffix, artist, album, releaseDate string, songNum int) {
		if len(dirPattern) > 2048 {
			dirPattern = dirPattern[:2048]
		}
		if len(suffix) > 1024 {
			suffix = suffix[:1024]
		}
		if len(artist) > 1024 {
			artist = artist[:1024]
		}
		if len(album) > 1024 {
			album = album[:1024]
		}

		vals := Values{
			ID:                 "123",
			Name:               album,
			ArtistName:         artist,
			AlbumName:          album,
			AlbumID:            "456",
			AlbumArtist:        artist,
			AlbumArtists:       []string{artist},
			ReleaseDate:        releaseDate,
			SongNumber:         songNum,
			DiscNumber:         songNum,
			DiscCount:          songNum,
			TrackNumber:        songNum,
			TrackCount:         songNum,
			PlaylistName:       album,
			PlaylistID:         "pl.1",
			Quality:            "24-bit/96 kHz",
			Codec:              "alac",
			AppleDigitalMaster: songNum%2 == 0,
			ContentRating:      "explicit",
		}

		segments := strings.Split(dirPattern, "/")
		if len(segments) > 32 {
			segments = segments[:32]
		}
		validIn := utf8.ValidString(dirPattern) && utf8.ValidString(suffix) &&
			utf8.ValidString(artist) && utf8.ValidString(album) && utf8.ValidString(releaseDate)

		folders := LibraryFolders(segments, suffix, vals.Lookup)
		if len(folders) != len(segments) {
			t.Fatalf("LibraryFolders len=%d, want %d", len(folders), len(segments))
		}
		for i, seg := range folders {
			assertSafeSegment(t, "LibraryFolders", seg, MaxSegmentBytes, validIn)
			_ = References(segments[i], "AlbumName", "AlbumId", "ReleaseDate")
		}

		expanded := Expand(dirPattern, vals.Lookup)
		_ = Clean(expanded)

		folded := FoldPath(dirPattern)
		if strings.Contains(folded, `\`) {
			t.Fatalf("FoldPath(%q) = %q contains backslash", dirPattern, folded)
		}
		if folded == "." {
			t.Fatalf("FoldPath(%q) returned '.'", dirPattern)
		}
		if strings.HasSuffix(folded, "/") {
			t.Fatalf("FoldPath(%q) = %q has trailing slash", dirPattern, folded)
		}
		if again := FoldPath(folded); again != folded {
			t.Fatalf("FoldPath not idempotent: %q -> %q -> %q", dirPattern, folded, again)
		}
	})
}

func TestCleanControlCharsReservedNamesAndLongSuffix(t *testing.T) {
	t.Parallel()

	// Control characters inside segments must be replaced while surrounding
	// whitespace is still trimmed identically to existing path contracts.
	cases := []struct {
		in, want string
	}{
		{"  \tTitle \n", "Title"},
		{"Foo\x00Bar", "Foo_Bar"},
		{"Mix\n--delete", "Mix_--delete"},
		{"Song\x1b[31m", "Song_[31m"},
		{"\x00", "_"},
		{"CON", "_CON"},
		{"nul", "_nul"},
		{"PRN.m4a", "_PRN.m4a"},
		{"COM1 .txt", "_COM1 .txt"},
		{"LPT9", "_LPT9"},
		{"COM¹", "_COM¹"},
		{"COM²", "_COM²"},
		{"COM³", "_COM³"},
		{"com¹", "_com¹"},
		{"LPT¹", "_LPT¹"},
		{"LPT²", "_LPT²"},
		{"LPT³", "_LPT³"},
		{"lpt³", "_lpt³"},
		{"COM¹.m4a", "_COM¹.m4a"},
		{"LPT².txt", "_LPT².txt"},
		{"COM³ .flac", "_COM³ .flac"},
		{"COM⁰", "COM⁰"},
		{"COM⁴", "COM⁴"},
		{"COM¹2", "COM¹2"},
		{"CONSOLE", "CONSOLE"},
		{"NULL", "NULL"},
		{"COM0", "COM0"},
		{"01. NUL", "01. NUL"},
	}
	for _, tc := range cases {
		if got := Clean(tc.in); got != tc.want {
			t.Errorf("Clean(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Truncation creating a reserved name must also be escaped within limit.
	if got := CleanCapped("CONSOLE", 3); got != "_CO" || len(got) > 3 {
		t.Fatalf("CleanCapped(CONSOLE, 3) = %q, want _CO", got)
	}
	if got := CleanCapped("CON", 3); got != "_CO" || len(got) > 3 {
		t.Fatalf("CleanCapped(CON, 3) = %q, want _CO", got)
	}
	if got := CleanCapped("COM¹", 5); got != "_COM" || len(got) > 5 || isWindowsReservedName(got) {
		t.Fatalf("CleanCapped(COM¹, 5) = %q, want _COM", got)
	}

	// Long suffixes and suffix concatenations must stay <= MaxSegmentBytes and non-reserved.
	v := Values{AlbumArtist: "Artist", AlbumName: "CO"}
	longFolders := LibraryFolders([]string{"{AlbumArtist}", "{AlbumName}"}, " ["+strings.Repeat("9", 250)+"]", v.Lookup)
	if len(longFolders[1]) > MaxSegmentBytes {
		t.Fatalf("LibraryFolders long suffix produced %d bytes > %d", len(longFolders[1]), MaxSegmentBytes)
	}
	reservedJoin := LibraryFolders([]string{"{AlbumName}"}, "N", v.Lookup)
	if isWindowsReservedName(reservedJoin[0]) {
		t.Fatalf("LibraryFolders produced reserved name %q", reservedJoin[0])
	}
}
