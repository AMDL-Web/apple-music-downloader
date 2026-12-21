package ui

import (
	"fmt"
	"testing"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/domain"
)

func TestDetailQualityKeepsQueueBitrate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ codec, label string }{
		{"aac", "AAC"}, {"aac-classic", "AAC Classic"}, {"he", "HE-AAC"}, {"xhe", "xHE-AAC"},
	} {
		for _, bitrate := range []int{0, 64000, 224000, 256000, 320000} {
			it := domain.JobItem{Codec: tc.codec, SampleRate: 44100, Bitrate: bitrate}
			j := &store.Job{Items: []domain.JobItem{it}}
			head := (&App{}).pageHead(heroLayout{}, &store.AlbumPage{}, j, Palette{}, heroColors{}, nil)
			wantQueue, wantDetail := tc.label, tc.label
			if bitrate > 0 {
				wantQueue += fmt.Sprintf(" %d", bitrate/1000)
				wantDetail = wantQueue + " kbps"
			}
			if compact := jobQuality(j); compact != wantQueue || head.quality != wantDetail || head.hi {
				t.Errorf("%s at %d: queue %q, detail %q, hi-res %v, want %q and %q without hi-res", tc.codec, bitrate, compact, head.quality, head.hi, wantQueue, wantDetail)
			}
		}
	}
}

// A run's first ALAC track learns its codec before its depth and rate; until
// it has all three, neither the page's head nor the queue's hero says a bare
// "ALAC" in place of the album's own hint.
func TestAQualityTagWaitsForTheWholeSpec(t *testing.T) {
	t.Parallel()
	j := &store.Job{}
	for _, partial := range []domain.JobItem{
		{Codec: "alac"}, {Codec: "alac", BitDepth: 24}, {Codec: "alac", SampleRate: 96000},
	} {
		j.Items = []domain.JobItem{partial}
		if it, q := firstWithSpec(j), jobQuality(j); it != nil || q != "" {
			t.Errorf("incomplete spec %+v produced item %+v and tag %q", partial, it, q)
		}
	}
	j.Items[0].BitDepth, j.Items[0].SampleRate = 24, 96000
	if firstWithSpec(j) == nil || jobQuality(j) != "ALAC 24/96" {
		t.Errorf("the whole spec is not told: %q", jobQuality(j))
	}
	j.Items = []domain.JobItem{{Codec: "aac"}}
	if firstWithSpec(j) == nil {
		t.Error("an AAC track, whose codec is its spec, does not count as known")
	}
}
