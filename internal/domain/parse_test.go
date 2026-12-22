package domain

import (
	"slices"
	"testing"
)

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

func TestParseTrackSelection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		spec string
		want []int
	}{
		{"1", []int{1}},
		{"1,3,5-7", []int{1, 3, 5, 6, 7}},
		{" 5 - 7 , 1 , 3 , 5 ", []int{1, 3, 5, 6, 7}},
		{"4-4", []int{4}},
	} {
		got, err := ParseTrackSelection(tc.spec)
		if err != nil {
			t.Errorf("ParseTrackSelection(%q) unexpected error: %v", tc.spec, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("ParseTrackSelection(%q) = %v, want %v", tc.spec, got, tc.want)
		}
	}
	for _, bad := range []string{"", "   ", "0", "-1", "0-3", "5-3", "1,,2", ",1", "1,", "1-2-3", "1-", "-3", "abc", "1-abc"} {
		if got, err := ParseTrackSelection(bad); err == nil {
			t.Errorf("ParseTrackSelection(%q) = %v, want error", bad, got)
		}
	}
}

func TestNormalizeTrackIndices(t *testing.T) {
	t.Parallel()
	if got, err := NormalizeTrackIndices(nil); err != nil || got != nil {
		t.Fatalf("NormalizeTrackIndices(nil) = (%v, %v), want (nil, nil)", got, err)
	}
	got, err := NormalizeTrackIndices([]int{5, 1, 3, 1})
	if err != nil || !slices.Equal(got, []int{1, 3, 5}) {
		t.Fatalf("NormalizeTrackIndices([5 1 3 1]) = (%v, %v), want ([1 3 5], nil)", got, err)
	}
	for _, bad := range [][]int{{0}, {1, -2}} {
		if _, err := NormalizeTrackIndices(bad); err == nil {
			t.Errorf("NormalizeTrackIndices(%v) succeeded, want error", bad)
		}
	}
}
