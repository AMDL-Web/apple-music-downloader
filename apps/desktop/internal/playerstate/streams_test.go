package playerstate

import (
	"slices"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/playback/stereo"
	"github.com/SyngUp/amcore-hiro-go/player/spatial"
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
	wantUnused := []string{SlotLossless, SlotAtmosEC3, SlotAtmosDownmix, SlotHigh, SlotEfficient}
	if !slices.Equal(unused, wantUnused) {
		t.Fatalf("unused = %v, want %v", unused, wantUnused)
	}
	if !slices.Equal(DefaultQualityMenuSlots, []string{SlotLocal, SlotHiRes, SlotLossless, SlotAtmosEC3, SlotHigh}) {
		t.Fatalf("DefaultQualityMenuSlots = %v", DefaultQualityMenuSlots)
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
		{Status{Codec: "ec3", Signal: Signal{Quality: "atmos-ec3", SampleRate: 48000, Bitrate: 768000}}, SlotAtmosEC3},
		{Status{Codec: "aac", Signal: Signal{Quality: "atmos-downmix", Bitrate: 256000}}, SlotAtmosDownmix},
		{Status{Codec: "aac", Signal: Signal{Bitrate: 64000}}, SlotEfficient},
	}
	for _, tc := range cases {
		if got := SlotOfStatus(tc.st); got != tc.want {
			t.Fatalf("SlotOfStatus(%+v) = %q, want %q", tc.st, got, tc.want)
		}
	}
	if got := stereo.SlotForSignal("atmos-ec3", "ec3", 48000, 768000); got != SlotAtmosEC3 {
		t.Fatalf("SlotForSignal(atmos-ec3, ec3) = %q, want %q", got, SlotAtmosEC3)
	}
}

func TestCorrespondingOnlineSlot(t *testing.T) {
	t.Parallel()
	cases := []struct {
		st   TrackStream
		want string
	}{
		{TrackStream{Slot: SlotLocal, Codec: "alac", BitDepth: 24, SampleRate: 48000, Quality: SlotLocal}, SlotLossless},
		{TrackStream{Slot: SlotLocal, Codec: "alac", BitDepth: 24, SampleRate: 96000, Quality: SlotLocal}, SlotHiRes},
		{TrackStream{Slot: SlotLocal, Codec: "flac", BitDepth: 24, SampleRate: 96000, Quality: SlotLocal}, SlotHiRes},
		{TrackStream{Slot: SlotLocal, Codec: "flac", BitDepth: 16, SampleRate: 44100, Quality: SlotLocal}, SlotLossless},
		{TrackStream{Slot: SlotLocal, Codec: "alac", Quality: SlotLocal}, ""},
		{TrackStream{Slot: SlotLocal, Codec: "ec3", SampleRate: 48000, BitRate: 768000, Quality: SlotLocal}, SlotAtmosEC3},
		{TrackStream{Slot: SlotLocal, Codec: "ac3", SampleRate: 48000, BitRate: 384000, Quality: SlotLocal}, ""},
		{TrackStream{Slot: SlotLocal, Codec: "aac", BitRate: 256000, Quality: SlotLocal}, SlotHigh},
		{TrackStream{Slot: SlotLocal, Codec: "aac", BitRate: 64000, Quality: SlotLocal}, SlotEfficient},
		{TrackStream{Slot: SlotLocal, Codec: "aac", BitRate: 256000, Quality: SlotAtmosBinaural}, SlotAtmosBinaural},
		{TrackStream{Slot: SlotLocal, Codec: "aac", BitRate: 256000, Quality: SlotAtmosDownmix}, SlotAtmosDownmix},
		{TrackStream{Slot: SlotLocal, Codec: "aac", Quality: SlotEfficient}, SlotEfficient},
		{TrackStream{Slot: SlotLocal, Codec: "aac", Quality: SlotLocal}, ""},
		{TrackStream{Slot: SlotLossless, Codec: "alac", BitDepth: 24, SampleRate: 48000, Quality: SlotLossless}, ""},
	}
	for _, tc := range cases {
		if got := CorrespondingOnlineSlot(tc.st); got != tc.want {
			t.Errorf("CorrespondingOnlineSlot(%+v) = %q, want %q", tc.st, got, tc.want)
		}
	}
}

func TestSpatialPreferencesAndEC3Helpers(t *testing.T) {
	t.Parallel()
	def := (SpatialPreferences{}).Normalized()
	if def.Output != "binaural" || def.Head != spatial.DefaultHeadModel || def.Room != "" || def.Dynamics {
		t.Fatalf("default SpatialPreferences = %+v", def)
	}
	if def.Layout() != spatial.Binaural {
		t.Fatalf("default Layout = %q, want %q", def.Layout(), spatial.Binaural)
	}
	bad := (SpatialPreferences{Output: "quad", Head: "Z99", Room: "cave", Dynamics: true}).Normalized()
	if bad.Output != "binaural" || bad.Head != spatial.DefaultHeadModel || bad.Room != "" || !bad.Dynamics {
		t.Fatalf("sanitized SpatialPreferences = %+v", bad)
	}
	valid := (SpatialPreferences{Output: "7.1.4", Head: "ku100", Room: "mid", Dynamics: true}).Normalized()
	if valid.Layout() != spatial.Surround714 || valid.Head != "D1" || valid.Room != "mid" || !valid.Dynamics {
		t.Fatalf("valid SpatialPreferences = %+v", valid)
	}
	bopt := valid.BinauralOptions()
	if bopt.Head != "D1" || bopt.Room != spatial.RoomMid || !bopt.Dynamics {
		t.Fatalf("BinauralOptions = %+v", bopt)
	}
	if got := (Stream{Level: "high", Atmos: "ec3"}).Normalized(); got.Atmos != "ec3" {
		t.Fatalf("Stream.Normalized(ec3) = %+v", got)
	}
	if !IsAtmos(SlotAtmosEC3) || !IsAtmos(SlotAtmosBinaural) || !IsAtmos(SlotAtmosDownmix) || IsAtmos(SlotHiRes) {
		t.Fatal("IsAtmos classification mismatch")
	}
	if !IsSpatialEC3(SlotAtmosEC3, "") || !IsSpatialEC3("", "ec3") || !IsSpatialEC3("", "ec-3") || IsSpatialEC3(SlotAtmosBinaural, "aac") {
		t.Fatal("IsSpatialEC3 classification mismatch")
	}
}
