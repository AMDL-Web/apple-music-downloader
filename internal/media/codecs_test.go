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
		{"fallback walks configured list without implicit codecs", []string{"alac", "aac"}, true, []string{"alac", "aac"}},
		{"single alac with fallback on does not append unlisted codecs", []string{"alac"}, true, []string{"alac"}},
		{"explicit he in priority is honored in order", []string{"alac", "aac", "he"}, true, []string{"alac", "aac", "he"}},
		{"default alac then aac then aac-classic", config.Default().Download.QualityPriority, true, []string{"alac", "aac", "aac-classic"}},
		{"no fallback keeps the first", []string{"alac", "aac"}, false, []string{"alac"}},
		{"deduplicates repeated entries", []string{"alac", "aac", "alac"}, true, []string{"alac", "aac"}},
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
