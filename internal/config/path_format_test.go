package config

import (
	"strings"
	"testing"
)

// Absolute templates, ".." segments and unsupported "{Var:spec}" forms are
// rejected on every *_path_format key. They could never escape downloads_dir —
// expansion sanitizes each segment to "_" — but they silently wrote folders
// and literals the user did not mean. Unknown "{Variable}" names without a
// spec stay allowed (they are preserved literally on purpose).
func TestValidateRejectsUnsafePathFormats(t *testing.T) {
	t.Parallel()
	rejected := []string{
		"/etc/{SongName}",                                   // POSIX absolute
		"/",                                                 // POSIX root
		`\etc\{SongName}`,                                   // Windows rooted path
		`C:\music\{SongName}`,                               // Windows drive-letter absolute
		"C:/music/{SongName}",                               // Windows drive-letter with forward slashes
		`\\server\share\{SongName}`,                         // Windows UNC path
		"../../{SongName}",                                  // parent segments
		"lists/../{SongName}",                               // inner parent segment
		"lists/{PlaylistName}/..",                           // trailing parent segment
		"{SongNumber:xx}. {SongName}",                       // spec the builder cannot apply
		"{TrackNumber:03d}. {SongName}",                     // only :02d pads
		"{SongNumber:}",                                     // empty spec
		"{ArtistName:02d:x}/{SongName}",                     // compound spec
		"{SongName:YYYY.MM.DD}",                             // date layout only applies to {ReleaseDate}
		"{ReleaseDate:}",                                    // empty date layout
		"{ReleaseDate:02d}",                                 // numeric pad does not apply to {ReleaseDate}
		"{ReleaseDate:YYYY/MM/DD}",                          // path separator forbidden
		"{ReleaseDate:YYYY:MM:DD}",                          // colon forbidden
		"{ReleaseDate:.YYYY.MM.DD}",                         // leading separator forbidden
		"{ReleaseDate:YYYY.MM.DD.}",                         // trailing separator forbidden
		"{ReleaseDate:...}",                                 // separator without tokens
		"{ReleaseDate:YYY.MM.DD}",                           // unknown token
		"{ReleaseDate:YYYY.M.D}",                            // unknown token
		"{ReleaseDate:YYYYYY}",                              // duplicate year token
		"{ReleaseDate:YYYY.YY}",                             // duplicate year token
		"{ReleaseDate:YYYY.MM.MM}",                          // duplicate month token
		"{ReleaseDate:YYYY\tMM}",                            // non-space whitespace forbidden
		"{ReleaseDate:" + strings.Repeat("-", 30) + "YYYY}", // exceeds max length
	}
	for _, format := range rejected {
		cfg := Default()
		cfg.Download.PlaylistPathFormat = format
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "download.playlist_path_format") {
			t.Errorf("Validate() with playlist_path_format %q error = %v, want a download.playlist_path_format rejection", format, err)
		}
	}
	for _, format := range []string{
		"playlists/{PlaylistName}/{SongNumber:02d}. {SongName}", // the default
		"{SongName}",                                    // a single segment
		"flat/{UnknownVar} - {SongName}",                // unknown variables stay literal
		"{Foo:02d} - {SongName}",                        // unknown variable with the one applied spec
		"a/./b/{SongName}",                              // "." is not a parent reference
		"~/{SongName}",                                  // tilde is an ordinary folder name
		"best {of} {ArtistName}/{SongName}",             // braces without a spec stay literal
		"lists/{SongName} [{Quality}]",                  // playlists may name the codec's quality
		"lists/{ReleaseDate:YYYY.MM.DD} - {SongName}",   // dot-delimited date layout
		"lists/{ReleaseDate:YYYYMMDD}/{SongName}",       // compact date layout
		"lists/{ReleaseDate:YYMMDD}/{SongName}",         // 2-digit year compact layout
		"lists/{ReleaseDate:YYYY_MM_DD}/{SongName}",     // underscore date layout
		"lists/{ReleaseDate:YYYY.MM}/{SongName}",        // year-month layout
		"lists/{ReleaseDate:DD.MM.YYYY}/{SongName}",     // day-first layout
		"lists/{ReleaseDate:YYYY - MM - DD}/{SongName}", // spaced separator layout
	} {
		cfg := Default()
		cfg.Download.PlaylistPathFormat = format
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() with playlist_path_format %q error = %v, want nil", format, err)
		}
	}
	// Every path-format key is checked, not just playlist_path_format.
	for _, key := range []string{"library_path_format", "playlist_path_format", "station_path_format"} {
		cfg := Default()
		switch key {
		case "library_path_format":
			cfg.Download.LibraryPathFormat = "../{AlbumName}/{SongNumber}"
		case "playlist_path_format":
			cfg.Download.PlaylistPathFormat = "../{SongName}"
		case "station_path_format":
			cfg.Download.StationPathFormat = "../{SongName}"
		}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "download."+key) {
			t.Errorf("Validate() with a .. segment in %s error = %v, want a download.%s rejection", key, err, key)
		}
	}
	// The file path reaches the same validation at startup, including empty path formats.
	path := writeConfig(t, "download:\n  playlist_path_format: \"../{SongName}\"\n")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "download.playlist_path_format") {
		t.Fatalf("Load() error = %v, want download.playlist_path_format validation error", err)
	}
	if _, err := Load(writeConfig(t, "download:\n  library_path_format: \"\"\n")); err == nil || !strings.Contains(err.Error(), "library_path_format") {
		t.Fatalf("Load() empty library_path_format error = %v, want library_path_format validation error", err)
	}
}

// One album is exactly one library folder, named by values an album summary
// carries, and a file name is unique within its album and independent of the
// collection the track was downloaded as. The file name may name the quality,
// but {Quality} only next to {Codec}: aac and aac-binaural share 256Kbps.
func TestValidateLibraryPathFormat(t *testing.T) {
	t.Parallel()
	accepted := []string{
		"library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}", // the default
		"{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}",
		"{PrimaryAlbumArtist}/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}",
		"{AlbumArtist}/{ReleaseYear} - {AlbumName} [{AlbumId}]/{SongNumber:02d}. {ArtistName} - {SongName}",
		"music/{AlbumId}/{DiscNumber}-{TrackNumber:02d} {SongName} {ISRC}",
		"{AlbumArtist} ({ReleaseDate})/{AlbumName}/{SongNumber} {UPC} {Copyright} {RecordLabel}",
		"{AlbumArtist}/{ReleaseDate:YYYY.MM.DD} - {AlbumName}/{SongNumber:02d}. {SongName}",
		"{AlbumArtist}/{ReleaseDate:YYMMDD} {AlbumName}/{SongNumber:02d}. {SongName}",
		"{AlbumName} {Unknown}/{SongNumber}", // unknown variables stay literal
		"{AlbumArtist}/{AlbumName}/{SongNumber}. {SongName} {Codec}",
		"{AlbumArtist}/{AlbumName}/{SongNumber}. {SongName} [{Codec} {Quality}]",
		"{AlbumArtist}/{AlbumName} {Tag}/{SongNumber:02d}. {SongName} {Tag}",
		"{AlbumArtist}/{AlbumName} {Tag}/{SongNumber:02d}. {SongName}",
		"{UrlArtistName}/{AlbumName}/{SongNumber:02d}. {SongName}", // retired variable stays literal
	}
	for _, format := range accepted {
		cfg := Default()
		cfg.Download.LibraryPathFormat = format
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() with library_path_format %q error = %v, want nil", format, err)
		}
	}
	rejected := map[string]string{
		"{SongNumber:02d}. {SongName}":                             "at least one folder",
		"{AlbumArtist}/{SongNumber:02d}. {SongName}":               "{AlbumName} or {AlbumId}",
		"{ArtistName}/{AlbumName}/{SongNumber:02d}. {SongName}":    "use {AlbumArtist}",
		"{AlbumArtist}/{AlbumName} [{ArtistId}]/{SongNumber}":      "use {AlbumArtist}",
		"{AlbumArtist}/{AlbumName}/Disc {DiscNumber}/{SongNumber}": "{DiscNumber}",
		"{AlbumArtist}/{AlbumName} [{Quality}]/{SongNumber}":       "{Quality}",
		"{AlbumArtist}/{AlbumName} [{Codec}]/{SongNumber}":         "{Codec}",
		"{AlbumArtist}/{AlbumName}/{SongNumber} [{Quality}]":       "{Quality} without {Codec}",
		"{AlbumArtist}/{AlbumName}/{SongNumber} {PlaylistName}":    "{PlaylistName}",
		"{AlbumArtist}/{AlbumName}/{SongNumber} {StationId}":       "{StationId}",
		"{AlbumArtist}/{AlbumName}/{TrackNumber:02d}. {SongName}":  "{SongNumber}, or both",
		"{AlbumArtist}/{AlbumName}/{DiscNumber}. {SongName}":       "{SongNumber}, or both",
	}
	for format, want := range rejected {
		cfg := Default()
		cfg.Download.LibraryPathFormat = format
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "download.library_path_format") || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() with library_path_format %q error = %v, want a rejection mentioning %q", format, err, want)
		}
	}
}

func TestValidateArtistSeparator(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{"", "; ", ", ", " & ", " · "} {
		cfg := Default()
		cfg.Download.ArtistSeparator = valid
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() with artist_separator %q error = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{
		"/", ":", "\n",
		strings.Repeat("a", maxArtistSeparatorBytes+1),
	} {
		cfg := Default()
		cfg.Download.ArtistSeparator = invalid
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "download.artist_separator") {
			t.Errorf("Validate() with artist_separator %q error = %v, want download.artist_separator error", invalid, err)
		}
	}
}

func TestValidateDiscFolderFormat(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{
		"",
		"CD{DiscNumber}",
		"CD{DiscNumber:02d}",
		"Disc {DiscNumber}",
		"Disc {DiscNumber:02d}",
		"Disc {DiscNumber} of {DiscCount}",
	} {
		cfg := Default()
		cfg.Download.DiscFolderFormat = valid
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() with disc_folder_format %q error = %v, want nil", valid, err)
		}
	}

	// TrackNumber alone in library_path_format is valid once disc_folder_format
	// separates discs into their own folders.
	cfg := Default()
	cfg.Download.DiscFolderFormat = "CD{DiscNumber}"
	cfg.Download.LibraryPathFormat = "{PrimaryAlbumArtist}/{AlbumName}/{TrackNumber:02d}. {ArtistName} - {SongName}"
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() with disc_folder_format and {TrackNumber} only error = %v, want nil", err)
	}

	rejected := map[string]string{
		"CD1":                                      "{DiscNumber}",
		"Disc {DiscCount}":                         "{DiscNumber}",
		"CD/{DiscNumber}":                          "path separators",
		`CD\{DiscNumber}`:                          "path separators",
		"CD{DiscNumber:03d}":                       ":02d",
		"CD {AlbumName} {DiscNumber}":              "{AlbumName}",
		"CD {Tag} {DiscNumber}":                    "{Tag}",
		"CD {SongNumber} {DiscNumber}":             "{SongNumber}",
		"CD {ReleaseDate:YYYY.MM.DD} {DiscNumber}": ":02d",
		"CD:{DiscNumber}":                          "reserved filename characters",
		"CD\n{DiscNumber}":                         "reserved filename characters",
		strings.Repeat("a", maxDiscFolderFormatBytes) + "{DiscNumber}": "at most",
	}
	for invalid, want := range rejected {
		cfg := Default()
		cfg.Download.DiscFolderFormat = invalid
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "download.disc_folder_format") || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() with disc_folder_format %q error = %v, want download.disc_folder_format error mentioning %q", invalid, err, want)
		}
	}
}

func TestFormatReleaseDate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw, layout, want string
		wantOK            bool
	}{
		{"2024-05-17", "YYYY.MM.DD", "2024.05.17", true},
		{"2024-05-17", "YYYY-MM-DD", "2024-05-17", true},
		{"2024-05-17", "YYYYMMDD", "20240517", true},
		{"2024-05-17", "YYMMDD", "240517", true},
		{"2024-05-17", "YYYY_MM_DD", "2024_05_17", true},
		{"2024-05-17", "YYYY.MM", "2024.05", true},
		{"2024-05-17", "DD.MM.YYYY", "17.05.2024", true},
		{"2024-05-17", "YYYY - MM - DD", "2024 - 05 - 17", true},
		{"2024-05-17T00:00:00Z", "YYYY.MM.DD", "2024.05.17", true},
		{"2024-05-17T07:00:00.000Z", "YYMMDD", "240517", true},
		{"2024-05", "YYYY.MM.DD", "2024.05", true},
		{"2024", "YYYY.MM.DD", "2024", true},
		{"2024", "DD.MM.YYYY", "2024", true},
		{"2024-05", "DD.MM.YYYY", "05.2024", true},
		{"2024", "YYMMDD", "24", true},
		{"2024", "MM-DD", "", true},
		{"", "YYYY.MM.DD", "", true},
		{"unknown", "YYYY.MM.DD", "", true},
		{"2024-05-17", "", "", false},
		{"2024-05-17", "02d", "", false},
		{"2024-05-17", "YYYY/MM/DD", "", false},
		{"2024-05-17", "YYYY.MM.DD.", "", false},
		{"2024-05-17", ".YYYY.MM.DD", "", false},
		{"2024-05-17", "YYYYYY", "", false},
	}
	for _, tt := range tests {
		got, ok := FormatReleaseDate(tt.raw, tt.layout)
		if ok != tt.wantOK || got != tt.want {
			t.Errorf("FormatReleaseDate(%q, %q) = (%q, %v), want (%q, %v)", tt.raw, tt.layout, got, ok, tt.want, tt.wantOK)
		}
	}
}
