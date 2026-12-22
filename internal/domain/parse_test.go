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

	if pref, ok := ParseContentRatingPreference(""); !ok || pref != ContentRatingBoth {
		t.Fatalf("ParseContentRatingPreference(empty) = (%q, %v), want both", pref, ok)
	}
	for _, tc := range []struct {
		in, want string
	}{
		{"both", ContentRatingBoth},
		{"explicit", ContentRatingExplicit},
		{"clean", ContentRatingClean},
		{"  EXPLICIT ", ContentRatingExplicit},
		{"Clean", ContentRatingClean},
	} {
		if got, ok := ParseContentRatingPreference(tc.in); !ok || got != tc.want {
			t.Fatalf("ParseContentRatingPreference(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}
	if _, ok := ParseContentRatingPreference("pg"); ok {
		t.Fatal("ParseContentRatingPreference accepted pg")
	}
}

func TestFilterByContentRating(t *testing.T) {
	t.Parallel()
	type release struct {
		id     string
		title  string
		artist string
		rating string
	}
	items := []release{
		{id: "dup-exp", title: "Midnight  City", artist: "Artist A", rating: "explicit"},
		{id: "dup-clean", title: "midnight city", artist: "artist  a", rating: "clean"},
		{id: "only-exp", title: "Raw Only", artist: "Artist A", rating: "explicit"},
		{id: "only-clean", title: "Clean Only", artist: "Artist A", rating: "clean"},
		{id: "unrated", title: "Acoustic", artist: "Artist A", rating: ""},
	}
	meta := func(r release) (string, string, string) { return r.title, r.artist, r.rating }
	ids := func(rs []release) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			out[i] = r.id
		}
		return out
	}

	tests := []struct {
		pref string
		want []string
	}{
		{ContentRatingBoth, []string{"dup-exp", "dup-clean", "only-exp", "only-clean", "unrated"}},
		{"", []string{"dup-exp", "dup-clean", "only-exp", "only-clean", "unrated"}},
		{ContentRatingExplicit, []string{"dup-exp", "only-exp", "only-clean", "unrated"}},
		{ContentRatingClean, []string{"dup-clean", "only-exp", "only-clean", "unrated"}},
	}
	for _, tt := range tests {
		got := ids(FilterByContentRating(items, tt.pref, meta))
		if len(got) != len(tt.want) {
			t.Fatalf("FilterByContentRating(%q) = %v, want %v", tt.pref, got, tt.want)
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Fatalf("FilterByContentRating(%q) = %v, want %v", tt.pref, got, tt.want)
			}
		}
	}
}
