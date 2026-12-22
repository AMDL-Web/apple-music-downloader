package pathformat

import "testing"

func TestFormatTagAndLookup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		adm    bool
		rating string
		want   string
	}{
		{name: "none", want: ""},
		{name: "apple digital master", adm: true, want: "[M]"},
		{name: "explicit", rating: "explicit", want: "[E]"},
		{name: "clean", rating: "clean", want: "[C]"},
		{name: "master and explicit", adm: true, rating: "explicit", want: "[M] [E]"},
		{name: "master and clean", adm: true, rating: "clean", want: "[M] [C]"},
		{name: "case insensitive rating", adm: true, rating: " Explicit ", want: "[M] [E]"},
		{name: "unknown rating ignored", rating: "unknown", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := FormatTag(tt.adm, tt.rating); got != tt.want {
				t.Fatalf("FormatTag(%v, %q) = %q, want %q", tt.adm, tt.rating, got, tt.want)
			}
			v := Values{AppleDigitalMaster: tt.adm, ContentRating: tt.rating}
			got, ok := v.Lookup("Tag")
			if !ok || got != tt.want {
				t.Fatalf("Values.Lookup(\"Tag\") = (%q, %v), want (%q, true)", got, ok, tt.want)
			}
		})
	}

	v := Values{ArtistName: "Frank Ocean"}
	if got, ok := v.Lookup("UrlArtistName"); ok || got != "" {
		t.Fatalf("Values.Lookup(\"UrlArtistName\") = (%q, %v), want (\"\", false)", got, ok)
	}
}
