package format

import (
	"slices"
	"testing"
)

func TestSlotHasExistingFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		slot TrackSlot
		want bool
	}{
		{name: "done without completed_at (fixture)", slot: TrackSlot{AudioState: "done", Path: "/music/1.m4a"}, want: true},
		{name: "done without path (minimal fixture)", slot: TrackSlot{AudioState: "done"}, want: true},
		{name: "missing with completed_at and path", slot: TrackSlot{AudioState: "missing", Path: "/music/1.m4a", HasCompleted: true}, want: false},
		{name: "failed with old completed file", slot: TrackSlot{AudioState: "failed", Path: "/music/2.m4a", HasCompleted: true}, want: true},
		{name: "given_up with old completed file", slot: TrackSlot{AudioState: "given_up", Path: "/music/2.m4a", HasCompleted: true}, want: true},
		{name: "failed never completed with claimed path", slot: TrackSlot{AudioState: "failed", Path: "/music/2.m4a", HasCompleted: false}, want: false},
		{name: "pending never completed", slot: TrackSlot{AudioState: "pending", Path: "", HasCompleted: false}, want: false},
		{name: "empty state with path", slot: TrackSlot{AudioState: "", Path: "/music/1.m4a"}, want: true},
		{name: "empty state without path", slot: TrackSlot{AudioState: ""}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SlotHasExistingFile(tc.slot); got != tc.want {
				t.Fatalf("SlotHasExistingFile(%+v) = %v, want %v", tc.slot, got, tc.want)
			}
		})
	}
}

func TestSlotKeyRoundTrip(t *testing.T) {
	t.Parallel()
	if got := SlotKey("song:1", ""); got != "song:1:main" {
		t.Fatalf("SlotKey default = %q, want song:1:main", got)
	}
	sid, slot, ok := ParseSlotKey("song:1:aac")
	if !ok || sid != "song:1" || slot != "aac" {
		t.Fatalf("ParseSlotKey(song:1:aac) = (%q, %q, %v)", sid, slot, ok)
	}
	for _, bad := range []string{"", "nocolon", ":main", "s1:", " :main"} {
		if _, _, ok := ParseSlotKey(bad); ok {
			t.Fatalf("ParseSlotKey(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestCodecConfigOverridesApply(t *testing.T) {
	t.Parallel()
	base := CodecConfig{
		QualityPriority:   []string{"alac", "aac-lc", "aac"},
		CodecAlternative:  false,
		LosslessFormat:    "alac",
		MusicVideoQuality: "best",
		MusicVideoCodec:   "auto",
	}
	gotBase := (*CodecConfigOverrides)(nil).Apply(base)
	if !slices.Equal(gotBase.QualityPriority, []string{"alac", "aac"}) || gotBase.CodecAlternative {
		t.Fatalf("nil overrides Apply = %+v", gotBase)
	}

	prio := []string{"ec3", "aac-lc", "alac"}
	alt := true
	lf := "flac"
	mvq := "1080p"
	mvc := "hevc"
	ov := &CodecConfigOverrides{
		QualityPriority:   &prio,
		CodecAlternative:  &alt,
		LosslessFormat:    &lf,
		MusicVideoQuality: &mvq,
		MusicVideoCodec:   &mvc,
	}
	got := ov.Apply(base)
	if !slices.Equal(got.QualityPriority, []string{"ec3", "aac", "alac"}) || !got.CodecAlternative ||
		got.LosslessFormat != "flac" || got.MusicVideoQuality != "1080p" || got.MusicVideoCodec != "hevc" {
		t.Fatalf("overrides Apply = %+v", got)
	}
}

func TestPlanTrackResetWithConfig(t *testing.T) {
	t.Parallel()

	t.Run("ignores untouched track with historical conflict", func(t *testing.T) {
		t.Parallel()
		slots := []TrackSlot{
			{Slot: "main", AudioState: "done", Codec: "aac", WillReset: false},
			{Slot: "aac", AudioState: "done", Codec: "aac", WillReset: false},
		}
		_, conflict, _, _ := PlanTrackResetWithConfig(slots, nil, []string{"aac"}, false, true)
		if conflict {
			t.Fatal("untouched track with historical conflict must not block unrelated resets")
		}
	})

	t.Run("allows resetting unrelated secondary slot on track with historical main-sec overlap", func(t *testing.T) {
		t.Parallel()
		slots := []TrackSlot{
			{Slot: "main", AudioState: "done", Codec: "aac", WillReset: false},
			{Slot: "aac", AudioState: "done", Codec: "aac", WillReset: false},
			{Slot: "ec3", AudioState: "missing", Codec: "ec3", WillReset: true},
		}
		skip, conflict, _, _ := PlanTrackResetWithConfig(slots, nil, []string{"aac"}, false, true)
		if conflict || len(skip) != 0 {
			t.Fatalf("resetting non-conflicting secondary ec3 = (skip=%v, conflict=%v)", skip, conflict)
		}
	})

	t.Run("rejects implicit main reset when fallback off leaves sole candidate occupied by secondary", func(t *testing.T) {
		t.Parallel()
		slots := []TrackSlot{
			{Slot: "main", AudioState: "done", Codec: "alac", WillReset: true},
			{Slot: "aac", AudioState: "done", Codec: "aac", WillReset: true},
		}
		_, conflict, target, cSlot := PlanTrackResetWithConfig(slots, nil, []string{"aac", "alac"}, false, true)
		if !conflict || target != "aac" || cSlot != "aac" {
			t.Fatalf("got (conflict=%v, target=%q, slot=%q), want (true, aac, aac)", conflict, target, cSlot)
		}
	})

	t.Run("skips unavailable secondary slot colliding with effective main candidate on joint reset", func(t *testing.T) {
		t.Parallel()
		slots := []TrackSlot{
			{Slot: "main", AudioState: "done", Codec: "alac", WillReset: true},
			{Slot: "aac", AudioState: "unavailable", Codec: "", WillReset: true},
		}
		skip, conflict, _, _ := PlanTrackResetWithConfig(slots, nil, []string{"aac", "alac"}, false, true)
		if conflict || !skip["aac"] {
			t.Fatalf("got (skip=%v, conflict=%v), want skip[aac]=true conflict=false", skip, conflict)
		}
	})

	t.Run("effective Atmos override with secondary alac and fallback off does not conflict", func(t *testing.T) {
		t.Parallel()
		slots := []TrackSlot{
			{Slot: "main", AudioState: "done", Codec: "ec3", WillReset: true},
			{Slot: "alac", AudioState: "done", Codec: "alac", WillReset: true},
		}
		skip, conflict, _, _ := PlanTrackResetWithConfig(slots, nil, []string{"ec3", "alac"}, false, true)
		if conflict || len(skip) != 0 {
			t.Fatalf("got (skip=%v, conflict=%v), want no conflict and no skipped secondary", skip, conflict)
		}
	})
}
