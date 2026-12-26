package media

import (
	"errors"
	"slices"
	"testing"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/format"
	"amdl/internal/jobs"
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

func TestTrackRunSlotCodecsMatchesSharedFormatPlanner(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		slot         string
		slotPrio     []string
		globalPrio   []string
		codecAlt     bool
		excluded     []string
		want         []string
		wantConflict bool
	}{
		{
			name:       "R1 aac-classic distinct from secondary aac with fallback on",
			slot:       domain.SlotMain,
			globalPrio: []string{"aac-classic", "alac", "aac"},
			codecAlt:   true,
			excluded:   []string{"aac"},
			want:       []string{"aac-classic", "alac"},
		},
		{
			name:       "R1 aac-classic with codec_alternative=false trims fallback",
			slot:       domain.SlotMain,
			globalPrio: []string{"aac-classic", "alac", "aac"},
			codecAlt:   false,
			excluded:   []string{"aac"},
			want:       []string{"aac-classic"},
		},
		{
			name:         "R1 codec_alternative=false conflicts when sole candidate held by secondary",
			slot:         domain.SlotMain,
			globalPrio:   []string{"aac", "alac"},
			codecAlt:     false,
			excluded:     []string{"aac"},
			wantConflict: true,
		},
		{
			name:       "R1 codec_alternative=true falls through to alac when aac held by secondary",
			slot:       domain.SlotMain,
			globalPrio: []string{"aac", "alac"},
			codecAlt:   true,
			excluded:   []string{"aac"},
			want:       []string{"alac"},
		},
		{
			name:       "secondary slot always targets its own codec",
			slot:       "aac",
			globalPrio: []string{"alac", "aac-classic"},
			codecAlt:   false,
			want:       []string{"aac"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := config.Default()
			cfg.Download.QualityPriority = tc.globalPrio
			cfg.Download.CodecAlternative = tc.codecAlt
			run := &trackRun{
				d: &Downloader{cfg: cfg},
				slot: &jobs.PlannedSlot{
					Slot:            tc.slot,
					QualityPriority: tc.slotPrio,
					ExcludedCodecs:  tc.excluded,
				},
			}
			got, err := run.slotCodecs()
			planned, planErr := format.PlanSlotCodecs(tc.slot, tc.slotPrio, tc.globalPrio, tc.codecAlt, tc.excluded)
			if tc.wantConflict {
				if !errors.Is(err, db.ErrQualityPresent) {
					t.Fatalf("trackRun.slotCodecs() err = %v, want db.ErrQualityPresent", err)
				}
				if !errors.Is(planErr, format.ErrSlotQualityConflict) {
					t.Fatalf("format.PlanSlotCodecs() err = %v, want ErrSlotQualityConflict", planErr)
				}
				return
			}
			if err != nil || planErr != nil {
				t.Fatalf("unexpected error: slotCodecs=%v plan=%v", err, planErr)
			}
			if !slices.Equal(got, tc.want) || !slices.Equal(got, planned) {
				t.Fatalf("slotCodecs()=%v format.PlanSlotCodecs()=%v want=%v", got, planned, tc.want)
			}
		})
	}
}
