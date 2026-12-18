package playeripc

import (
	"slices"
	"testing"
)

func TestQualityMenuNormalizationAndUnused(t *testing.T) {
	t.Parallel()
	if got := NormalizeQualityMenu(""); !slices.Equal(got, DefaultQualityMenuSlots) {
		t.Fatalf("empty = %v, want default %v", got, DefaultQualityMenuSlots)
	}
	if got := NormalizeQualityMenu("bogus,ec3"); !slices.Equal(got, DefaultQualityMenuSlots) {
		t.Fatalf("invalid = %v, want default %v", got, DefaultQualityMenuSlots)
	}
	got := NormalizeQualityMenu("atmos-binaural, hires, hires, local, ec3")
	want := []string{SlotAtmosBinaural, SlotHiRes, SlotLocal}
	if !slices.Equal(got, want) {
		t.Fatalf("normalized = %v, want %v", got, want)
	}
	if enc := EncodeQualityMenu(got); enc != "atmos-binaural,hires,local" {
		t.Fatalf("encoded = %q", enc)
	}
	unused := UnusedQualitySlots(got)
	wantUnused := []string{SlotLossless, SlotAtmosDownmix, SlotHigh, SlotEfficient}
	if !slices.Equal(unused, wantUnused) {
		t.Fatalf("unused = %v, want %v", unused, wantUnused)
	}
}

func TestSlotOfStatus(t *testing.T) {
	t.Parallel()
	cases := []struct {
		st   Status
		want string
	}{
		{Status{Local: true, Codec: "flac", Signal: Signal{BitDepth: 24, SampleRate: 96000}}, SlotLocal},
		{Status{Codec: "alac", Signal: Signal{BitDepth: 24, SampleRate: 96000, Quality: "hires"}}, SlotHiRes},
		{Status{Codec: "alac", Signal: Signal{BitDepth: 24, SampleRate: 48000, Quality: "lossless"}}, SlotLossless},
		{Status{Codec: "aac", Signal: Signal{Quality: "atmos-binaural", Bitrate: 256000}}, SlotAtmosBinaural},
		{Status{Codec: "aac", Signal: Signal{Quality: "atmos-downmix", Bitrate: 256000}}, SlotAtmosDownmix},
		{Status{Codec: "aac", Signal: Signal{Quality: "high", Bitrate: 256000}}, SlotHigh},
		{Status{Codec: "aac", Signal: Signal{Quality: "efficient", Bitrate: 64000}}, SlotEfficient},
		{Status{}, ""},
	}
	for _, tc := range cases {
		if got := SlotOfStatus(tc.st); got != tc.want {
			t.Fatalf("SlotOfStatus(%+v) = %q, want %q", tc.st, got, tc.want)
		}
	}
}
