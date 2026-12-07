package media

import (
	"slices"
	"testing"

	"amdl/internal/config"
)

// The codecs a download tries, in order: the explicit quality_priority list
// when codec_alternative is on (never implicitly appending unlisted codecs);
// off, only the first.
func TestConfiguredCodecs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		priority []string
		fallback bool
		want     []string
	}{
		{"fallback walks configured list without implicit aac-lc", []string{"alac", "aac"}, true, []string{"alac", "aac"}},
		{"single alac with fallback on does not append aac-lc", []string{"alac"}, true, []string{"alac"}},
		{"explicit aac-lc in priority is honored in order", []string{"alac", "aac", "aac-lc"}, true, []string{"alac", "aac", "aac-lc"}},
		{"default alac then aac-lc", config.Default().Download.QualityPriority, true, []string{"alac", "aac-lc"}},
		{"no fallback keeps the first", []string{"alac", "aac-lc"}, false, []string{"alac"}},
		{"deduplicates repeated entries", []string{"alac", "aac-lc", "alac"}, true, []string{"alac", "aac-lc"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := configuredCodecs(config.DownloadConfig{QualityPriority: tt.priority, CodecAlternative: tt.fallback})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("configuredCodecs() = %q, want %q", got, tt.want)
			}
		})
	}
}
