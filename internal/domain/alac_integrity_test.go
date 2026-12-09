package domain

import (
	"reflect"
	"strings"
	"testing"
)

func TestALACDamageTimestampsAndSummary(t *testing.T) {
	t.Parallel()
	d := &ALACDamage{
		PatchedPackets:         3,
		DamagedEscapeFrames:    3,
		InvisibleDamagedFrames: 1,
		FrameIndices:           []int{1831, 1858, 1977},
		SamplesPerFrame:        4096,
	}
	if !d.HasDamage() || d.AffectedFrames() != 3 {
		t.Fatalf("HasDamage/AffectedFrames unexpected: %+v", d)
	}
	wantTS := []string{"2:36.2", "2:38.5", "2:48.7"}
	if got := d.Timestamps(48000, 5); !reflect.DeepEqual(got, wantTS) {
		t.Fatalf("Timestamps = %v, want %v", got, wantTS)
	}
	summary := d.Summary(48000)
	for _, want := range []string{"3 ALAC escape frames damaged upstream", "1 invisible to FFmpeg", "2:36.2, 2:38.5, 2:48.7", "not bit-perfect lossless"} {
		if !strings.Contains(summary, want) {
			t.Errorf("Summary = %q, missing %q", summary, want)
		}
	}

	raw := d.MarshalColumn()
	parsed := ParseALACDamage(raw)
	if !reflect.DeepEqual(parsed, d) {
		t.Fatalf("round-trip ParseALACDamage = %+v, want %+v", parsed, d)
	}
	if ParseALACDamage("") != nil || ParseALACDamage("{bad") != nil || ParseALACDamage(`{"patched_packets":0}`) != nil {
		t.Fatal("ParseALACDamage should return nil for empty/invalid/zero damage")
	}

	// Patched-only (legacy migrated or compressed-packet END repair) must not
	// claim confirmed escape-frame sample loss.
	patchedOnly := &ALACDamage{PatchedPackets: 2}
	if !patchedOnly.HasDamage() || patchedOnly.HasEscapeDamage() {
		t.Fatalf("patchedOnly flags unexpected: hasDamage=%v hasEscape=%v", patchedOnly.HasDamage(), patchedOnly.HasEscapeDamage())
	}
	pSummary := patchedOnly.Summary(48000)
	if !strings.Contains(pSummary, "2 ALAC packets patched") || !strings.Contains(pSummary, "source escape-frame damage unconfirmed") {
		t.Errorf("patchedOnly Summary = %q, want terminator-repair wording", pSummary)
	}
	if strings.Contains(pSummary, "not bit-perfect") || strings.Contains(pSummary, "tail samples lost") {
		t.Errorf("patchedOnly Summary = %q, must not claim sample loss", pSummary)
	}

	// Concealed escape-frame damage keeps sample-loss honesty while noting AR24
	// click suppression, and round-trips through SQLite JSON cleanly.
	concealed := d.Clone()
	concealed.Concealed = true
	cSummary := concealed.Summary(48000)
	for _, want := range []string{"AR24 interpolation", "not bit-perfect lossless"} {
		if !strings.Contains(cSummary, want) {
			t.Errorf("concealed Summary = %q, missing %q", cSummary, want)
		}
	}
	if parsedC := ParseALACDamage(concealed.MarshalColumn()); !reflect.DeepEqual(parsedC, concealed) {
		t.Fatalf("concealed round-trip = %+v, want %+v", parsedC, concealed)
	}

	// Untouched escape-frame damage (alac_escape_repair=none: PatchedPackets=0)
	// must report untouched status rather than claiming END tags were patched.
	untouched := d.Clone()
	untouched.PatchedPackets = 0
	if !untouched.Untouched() {
		t.Fatalf("untouched.Untouched() = false, want true")
	}
	uSummary := untouched.Summary(48000)
	for _, want := range []string{"3 ALAC escape frames damaged upstream", "kept untouched", "not bit-perfect lossless"} {
		if !strings.Contains(uSummary, want) {
			t.Errorf("untouched Summary = %q, missing %q", uSummary, want)
		}
	}
	if strings.Contains(uSummary, "patched") || strings.Contains(uSummary, "AR24") {
		t.Errorf("untouched Summary = %q, must not claim patching or concealment", uSummary)
	}
	if parsedU := ParseALACDamage(untouched.MarshalColumn()); !reflect.DeepEqual(parsedU, untouched) {
		t.Fatalf("untouched round-trip = %+v, want %+v", parsedU, untouched)
	}
}
