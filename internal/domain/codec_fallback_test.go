package domain

import (
	"reflect"
	"strings"
	"testing"
)

func TestIsCodecDowngrade(t *testing.T) {
	t.Parallel()
	tests := []struct {
		req, act string
		want     bool
	}{
		{"alac", "aac-lc", true},
		{"alac", "aac", true},
		{"alac", "aac-classic", true},
		{"alac", "aac-binaural", true},
		{"alac", "aac-downmix", true},
		{"alac", "ec3", true},
		{"ec3", "aac-lc", true},
		{"ec3", "aac", true},
		{"ec3", "aac-classic", true},
		{"ac3", "aac-lc", true},
		{"aac", "aac-classic", false},
		{"aac-classic", "aac", false},
		{"aac-classic", "he", true},
		{"aac", "aac-lc", true},
		{"aac-binaural", "aac-lc", true},
		{"ec3", "alac", false},
		{"ac3", "alac", false},
		{"ec3", "ac3", false},
		{"aac-binaural", "aac", false},
		{"alac", "alac", false},
		{"", "aac-lc", false},
		{"alac", "", false},
	}
	for _, tt := range tests {
		if got := IsCodecDowngrade(tt.req, tt.act); got != tt.want {
			t.Errorf("IsCodecDowngrade(%q, %q) = %v, want %v", tt.req, tt.act, got, tt.want)
		}
	}
}

func TestCodecFallbackRoundTripAndSummary(t *testing.T) {
	t.Parallel()
	fb := NewCodecFallback("ALAC", "aac-lc", "codec alac not found in manifest\nextra detail")
	if fb == nil || !fb.HasFallback() || !fb.IsLossyDowngrade() {
		t.Fatalf("NewCodecFallback = %+v, want lossy downgrade", fb)
	}
	if fb.RequestedCodec != "alac" || fb.ActualCodec != "aac-lc" || fb.Reason != "codec alac not found in manifest" {
		t.Fatalf("normalized fields = %+v", fb)
	}
	raw := fb.MarshalColumn()
	if raw == "" {
		t.Fatal("MarshalColumn returned empty")
	}
	parsed := ParseCodecFallback(raw)
	if !reflect.DeepEqual(parsed, fb) {
		t.Fatalf("ParseCodecFallback round-trip = %+v, want %+v", parsed, fb)
	}
	if s := fb.Summary(); s != "Downgraded from ALAC to AAC-LC: codec alac not found in manifest" {
		t.Fatalf("downgrade Summary = %q", s)
	}

	lateral := NewCodecFallback("ec3", "alac", "codec ec3 not found in manifest")
	if lateral == nil || !lateral.HasFallback() || lateral.IsLossyDowngrade() {
		t.Fatalf("lateral fallback = %+v, want non-downgrade", lateral)
	}
	if s := lateral.Summary(); s != "Fell back from Dolby Atmos to ALAC: codec ec3 not found in manifest" {
		t.Fatalf("lateral Summary = %q", s)
	}

	if NewCodecFallback("alac", "alac", "same") != nil {
		t.Fatal("same codec should return nil")
	}
	if ParseCodecFallback("") != nil || ParseCodecFallback("{bad") != nil || ParseCodecFallback(`{"requested_codec":"alac","actual_codec":"alac"}`) != nil {
		t.Fatal("ParseCodecFallback should return nil for empty/invalid/non-fallback JSON")
	}
	long := NewCodecFallback("alac", "aac-lc", strings.Repeat("x", 400))
	if len(long.Reason) > maxCodecFallbackReasonBytes+3 {
		t.Fatalf("long reason was not capped: len=%d", len(long.Reason))
	}
}
