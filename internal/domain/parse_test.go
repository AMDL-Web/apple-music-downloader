package domain

import "testing"

func TestParseResourceKindPlural(t *testing.T) {
	t.Parallel()
	if kind, ok := ParseResourceKindPlural("albums"); !ok || kind != ResourceAlbum {
		t.Fatalf("ParseResourceKindPlural(albums) = (%q, %v)", kind, ok)
	}
	if kind, ok := ParseResourceKindPlural("playlists"); !ok || kind != ResourcePlaylist {
		t.Fatalf("ParseResourceKindPlural(playlists) = (%q, %v)", kind, ok)
	}
	for _, bad := range []string{"", "album", "playlist", "songs", "ALBUMS"} {
		if kind, ok := ParseResourceKindPlural(bad); ok {
			t.Fatalf("ParseResourceKindPlural(%q) = (%q, true), want false", bad, kind)
		}
	}
}

func TestCheckScopeAndResourceRefKey(t *testing.T) {
	t.Parallel()
	if got := NewCheckScope(nil); got != CheckScopeAll || !got.IsAll() {
		t.Fatalf("NewCheckScope(nil) = %q, IsAll=%v", got, got.IsAll())
	}
	if _, ok := CheckScopeAll.Resource(); ok {
		t.Fatal("CheckScopeAll.Resource() unexpectedly returned true")
	}

	ref := ResourceRef{Kind: ResourceAlbum, ID: "123456"}
	if !ref.Valid() || ref.Key() != "album:123456" {
		t.Fatalf("ResourceRef = valid:%v key:%q", ref.Valid(), ref.Key())
	}
	scope := NewCheckScope(&ref)
	if scope != "album:123456" || scope.IsAll() {
		t.Fatalf("NewCheckScope(album) = %q", scope)
	}
	parsedScope, ok := ParseCheckScope(string(scope))
	if !ok || parsedScope != scope {
		t.Fatalf("ParseCheckScope(%q) = (%q, %v)", scope, parsedScope, ok)
	}
	gotRef, ok := parsedScope.Resource()
	if !ok || gotRef != ref {
		t.Fatalf("Resource() = (%+v, %v), want %+v", gotRef, ok, ref)
	}

	plRef := ResourceRef{Kind: ResourcePlaylist, ID: "pl.u-abc:1"}
	plScope := NewCheckScope(&plRef)
	if got, ok := plScope.Resource(); !ok || got != plRef {
		t.Fatalf("playlist Resource() = (%+v, %v), want %+v", got, ok, plRef)
	}

	if all, ok := ParseCheckScope("all"); !ok || all != CheckScopeAll {
		t.Fatalf("ParseCheckScope(all) = (%q, %v)", all, ok)
	}
	for _, bad := range []string{"", "song:1", "album:", "playlist:", "unknown"} {
		if s, ok := ParseCheckScope(bad); ok {
			t.Fatalf("ParseCheckScope(%q) = (%q, true), want false", bad, s)
		}
	}
}

func TestParseDomainEnums(t *testing.T) {
	t.Parallel()
	for _, s := range []JobStatus{JobQueued, JobRunning, JobCompleted, JobFailed, JobCancelled} {
		if got, ok := ParseJobStatus(string(s)); !ok || got != s {
			t.Fatalf("ParseJobStatus(%q) = (%q, %v)", s, got, ok)
		}
	}
	if _, ok := ParseJobStatus("nope"); ok {
		t.Fatal("ParseJobStatus accepted nope")
	}

	for _, tr := range []RunTrigger{TriggerManual, TriggerLibrarySync, TriggerArtist, TriggerRetry, TriggerReset, TriggerImport1x} {
		if got, ok := ParseRunTrigger(string(tr)); !ok || got != tr {
			t.Fatalf("ParseRunTrigger(%q) = (%q, %v)", tr, got, ok)
		}
	}
	if _, ok := ParseRunTrigger("nope"); ok {
		t.Fatal("ParseRunTrigger accepted nope")
	}

	for _, st := range []RecordState{RecordNone, RecordPartial, RecordComplete} {
		if got, ok := ParseRecordState(string(st)); !ok || got != st {
			t.Fatalf("ParseRecordState(%q) = (%q, %v)", st, got, ok)
		}
	}
	if _, ok := ParseRecordState("nope"); ok {
		t.Fatal("ParseRecordState accepted nope")
	}

	for _, src := range []RecordSource{SourceManual, SourceLibrarySync, SourceArtist, SourceImport1x} {
		if got, ok := ParseRecordSource(string(src)); !ok || got != src {
			t.Fatalf("ParseRecordSource(%q) = (%q, %v)", src, got, ok)
		}
	}
	if _, ok := ParseRecordSource("nope"); ok {
		t.Fatal("ParseRecordSource accepted nope")
	}

	if inc, ok := ParseArtistInclude(""); !ok || inc != ArtistIncludeAll {
		t.Fatalf("ParseArtistInclude(empty) = (%q, %v), want all", inc, ok)
	}
	if inc, ok := ParseArtistInclude("albums"); !ok || inc != ArtistIncludeAlbums {
		t.Fatalf("ParseArtistInclude(albums) = (%q, %v)", inc, ok)
	}
	if _, ok := ParseArtistInclude("bogus"); ok {
		t.Fatal("ParseArtistInclude accepted bogus")
	}
}

func TestParseFormatAndSplitArtistIncludeMultiShelf(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw        string
		want       string
		wantAlbums []string
		wantMV     bool
	}{
		{"singles,albums", "albums,singles", []string{"albums", "singles"}, false},
		{"music_videos,albums,albums", "albums,music_videos", []string{"albums"}, true},
		{"albums,singles,live,compilations", "all", []string{"all"}, false},
		{"albums,singles,live,compilations,music_videos", "albums,singles,live,compilations,music_videos", []string{"all"}, true},
		{"all,music_videos", "albums,singles,live,compilations,music_videos", []string{"all"}, true},
		{"music_videos", "music_videos", nil, true},
		{"raw", "raw", []string{"raw"}, false},
		{"raw,music_videos", "raw,music_videos", []string{"raw"}, true},
		{"music_videos,raw", "raw,music_videos", []string{"raw"}, true},
	}
	for _, tc := range cases {
		got, ok := ParseArtistInclude(tc.raw)
		if !ok || got != tc.want {
			t.Fatalf("ParseArtistInclude(%q) = (%q, %v), want (%q, true)", tc.raw, got, ok, tc.want)
		}
		albums, mv := SplitArtistInclude(got)
		if mv != tc.wantMV || len(albums) != len(tc.wantAlbums) {
			t.Fatalf("SplitArtistInclude(%q) = (%v, %v), want (%v, %v)", got, albums, mv, tc.wantAlbums, tc.wantMV)
		}
		for i := range albums {
			if albums[i] != tc.wantAlbums[i] {
				t.Fatalf("SplitArtistInclude(%q)[%d] = %q, want %q", got, i, albums[i], tc.wantAlbums[i])
			}
		}
	}
	for _, bad := range []string{"raw,albums", "albums,", ",singles", "albums,bogus"} {
		if got, ok := ParseArtistInclude(bad); ok {
			t.Fatalf("ParseArtistInclude(%q) = (%q, true), want false", bad, got)
		}
	}
	if got := FormatArtistInclude(map[string]bool{"music_videos": true, "singles": true, "albums": true}); got != "albums,singles,music_videos" {
		t.Fatalf("FormatArtistInclude = %q, want albums,singles,music_videos", got)
	}
	if got := FormatArtistInclude(map[string]bool{"compilations": true, "live": true, "singles": true, "albums": true}); got != "all" {
		t.Fatalf("FormatArtistInclude(primary4) = %q, want all", got)
	}
	for _, okBrowse := range []string{"", "all", "albums", "singles", "live", "compilations", "appears_on", "music_videos", "raw"} {
		if !ValidArtistBrowseInclude(okBrowse) {
			t.Fatalf("ValidArtistBrowseInclude(%q) = false, want true", okBrowse)
		}
	}
	for _, badBrowse := range []string{"albums,singles", "albums,music_videos", "raw,music_videos", "bogus"} {
		if ValidArtistBrowseInclude(badBrowse) {
			t.Fatalf("ValidArtistBrowseInclude(%q) = true, want false", badBrowse)
		}
		if ValidArtistPageInclude(badBrowse) {
			t.Fatalf("ValidArtistPageInclude(%q) = true, want false", badBrowse)
		}
	}
	if ValidArtistPageInclude("raw") {
		t.Fatal("ValidArtistPageInclude(raw) = true, want false")
	}

	// UnionArtistInclude & SubtractArtistInclude exact set algebra.
	for _, tc := range []struct {
		a, b, want string
	}{
		{"albums,music_videos", "live", "albums,live,music_videos"},
		{"albums", "music_videos", "albums,music_videos"},
		{"albums", "live", "albums,live"},
		{"albums", "singles", "albums,singles"},
		{"all", "albums", "all"},
		{"", "music_videos", "albums,singles,live,compilations,music_videos"},
		{"albums,singles", "live,compilations", "all"},
		{"albums", "appears_on", "albums,appears_on"},
		{"raw", "albums", "raw"},
		{"raw", "albums,music_videos", "raw,music_videos"},
		{"albums,music_videos", "raw", "raw,music_videos"},
		{"raw", "music_videos", "raw,music_videos"},
		{"raw,music_videos", "live", "raw,music_videos"},
	} {
		if got := UnionArtistInclude(tc.a, tc.b); got != tc.want {
			t.Fatalf("UnionArtistInclude(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
	for _, tc := range []struct {
		cur, res, want string
		wantRem        bool
	}{
		{"albums,live,music_videos", "albums,music_videos", "live", true},
		{"albums,music_videos", "albums", "music_videos", true},
		{"albums,live", "albums", "live", true},
		{"albums,singles", "albums", "singles", true},
		{"all", "albums", "singles,live,compilations", true},
		{"albums,singles,live,compilations,music_videos", "all", "music_videos", true},
		{"albums", "all", "", false},
		{"albums,music_videos", "albums,music_videos", "", false},
		{"albums,music_videos", "raw", "music_videos", true},
		{"raw,music_videos", "raw", "music_videos", true},
		{"raw,music_videos", "albums,music_videos", "raw", true},
		{"raw,music_videos", "albums", "raw,music_videos", true},
		{"raw,music_videos", "raw,music_videos", "", false},
	} {
		got, rem := SubtractArtistInclude(tc.cur, tc.res)
		if got != tc.want || rem != tc.wantRem {
			t.Fatalf("SubtractArtistInclude(%q, %q) = (%q, %v), want (%q, %v)", tc.cur, tc.res, got, rem, tc.want, tc.wantRem)
		}
	}
}
