package domain

import (
	"encoding/json"
	"fmt"
	"strings"
)

// maxCodecFallbackReasonBytes caps CodecFallback.Reason so a verbose upstream
// error string cannot bloat SQLite rows or SSE payloads.
const maxCodecFallbackReasonBytes = 240

// CodecFallback records when a downloaded track did not land in the first
// (preferred) codec of its quality_priority chain and instead fell back to a
// later configured codec.
type CodecFallback struct {
	// RequestedCodec is the first (preferred) codec in quality_priority that
	// was unavailable or failed.
	RequestedCodec string `json:"requested_codec"`
	// ActualCodec is the fallback codec that actually succeeded and was saved.
	ActualCodec string `json:"actual_codec"`
	// Reason is a concise single-line explanation of why the fallback happened.
	Reason string `json:"reason,omitempty"`
	// IsDowngrade reports whether moving from RequestedCodec to ActualCodec is
	// a lossy quality downgrade (for example alac or ec3 to aac or aac-lc, or
	// any fallback to web aac-lc), as opposed to a lateral / non-lossy fallback
	// such as ec3 to alac.
	IsDowngrade bool `json:"is_downgrade"`
}

// IsCodecDowngrade reports whether falling back from requested to actual is a
// lossy quality downgrade.
//
// Lossless (alac) -> any other codec is a downgrade.
// Dolby Atmos / Digital (ec3, ac3) -> lossy stereo/web AAC is a downgrade, while
// ec3 -> alac or ec3 -> ac3 is a non-lossy / lateral fallback.
// Any higher codec -> web fallback aac-lc is always a downgrade.
func IsCodecDowngrade(requested, actual string) bool {
	req := strings.ToLower(strings.TrimSpace(requested))
	act := strings.ToLower(strings.TrimSpace(actual))
	if req == "" || act == "" || req == act {
		return false
	}
	if act == "aac-lc" {
		return true
	}
	switch req {
	case "alac":
		return act != "flac"
	case "flac":
		return act != "alac"
	case "ec3", "ac3":
		return act == "aac" || act == "he" || act == "xhe" || act == "aac-binaural" || act == "aac-downmix" || act == "he-binaural" || act == "he-downmix"
	case "aac":
		return act == "he" || act == "xhe" || act == "he-binaural" || act == "he-downmix"
	default:
		return false
	}
}

// NewCodecFallback constructs a normalized CodecFallback, returning nil when
// requested or actual is empty or identical.
func NewCodecFallback(requested, actual, reason string) *CodecFallback {
	req := strings.ToLower(strings.TrimSpace(requested))
	act := strings.ToLower(strings.TrimSpace(actual))
	if req == "" || act == "" || req == act {
		return nil
	}
	return &CodecFallback{
		RequestedCodec: req,
		ActualCodec:    act,
		Reason:         normalizeFallbackReason(reason),
		IsDowngrade:    IsCodecDowngrade(req, act),
	}
}

func normalizeFallbackReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	if i := strings.IndexAny(reason, "\r\n"); i >= 0 {
		reason = strings.TrimSpace(reason[:i])
	}
	if len(reason) <= maxCodecFallbackReasonBytes {
		return reason
	}
	// Trim cleanly on UTF-8 rune boundaries.
	out := reason[:maxCodecFallbackReasonBytes-1]
	for len(out) > 0 && (out[len(out)-1]&0xc0) == 0x80 {
		out = out[:len(out)-1]
	}
	if len(out) > 0 && out[len(out)-1] >= 0x80 {
		out = out[:len(out)-1]
	}
	return strings.TrimSpace(out) + "…"
}

// HasFallback reports whether f records a real fallback to a different codec.
func (f *CodecFallback) HasFallback() bool {
	return f != nil && f.RequestedCodec != "" && f.ActualCodec != "" && f.RequestedCodec != f.ActualCodec
}

// IsLossyDowngrade reports whether f represents a lossy quality downgrade.
func (f *CodecFallback) IsLossyDowngrade() bool {
	return f.HasFallback() && (f.IsDowngrade || IsCodecDowngrade(f.RequestedCodec, f.ActualCodec))
}

// Clone returns a copy of f, or nil when f is nil.
func (f *CodecFallback) Clone() *CodecFallback {
	if f == nil {
		return nil
	}
	cp := *f
	return &cp
}

// MarshalColumn encodes f as a compact JSON string for SQLite storage, or ""
// when f records no fallback.
func (f *CodecFallback) MarshalColumn() string {
	if !f.HasFallback() {
		return ""
	}
	cp := *f
	cp.RequestedCodec = strings.ToLower(strings.TrimSpace(cp.RequestedCodec))
	cp.ActualCodec = strings.ToLower(strings.TrimSpace(cp.ActualCodec))
	cp.Reason = normalizeFallbackReason(cp.Reason)
	cp.IsDowngrade = IsCodecDowngrade(cp.RequestedCodec, cp.ActualCodec)
	raw, err := json.Marshal(cp)
	if err != nil {
		return ""
	}
	return string(raw)
}

// ParseCodecFallback decodes a SQLite JSON column produced by MarshalColumn,
// returning nil for empty, malformed, or non-fallback values.
func ParseCodecFallback(raw string) *CodecFallback {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var f CodecFallback
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return nil
	}
	f.RequestedCodec = strings.ToLower(strings.TrimSpace(f.RequestedCodec))
	f.ActualCodec = strings.ToLower(strings.TrimSpace(f.ActualCodec))
	f.Reason = normalizeFallbackReason(f.Reason)
	if !f.HasFallback() {
		return nil
	}
	f.IsDowngrade = IsCodecDowngrade(f.RequestedCodec, f.ActualCodec)
	return &f
}

// CodecDisplayName formats a canonical codec id for concise English messages.
func CodecDisplayName(codec string) string {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "alac":
		return "ALAC"
	case "flac":
		return "FLAC"
	case "ec3":
		return "Dolby Atmos"
	case "ac3":
		return "Dolby Digital"
	case "aac":
		return "AAC"
	case "he":
		return "HE-AAC"
	case "xhe":
		return "xHE-AAC"
	case "aac-binaural":
		return "AAC Binaural"
	case "aac-downmix":
		return "AAC Downmix"
	case "he-binaural":
		return "HE-AAC Binaural"
	case "he-downmix":
		return "HE-AAC Downmix"
	case "aac-lc":
		return "AAC-LC"
	default:
		return strings.ToUpper(strings.TrimSpace(codec))
	}
}

// Summary returns a concise, human-readable English description of the codec
// fallback suitable for CLI output, MCP summaries, and logs.
func (f *CodecFallback) Summary() string {
	if !f.HasFallback() {
		return ""
	}
	req := CodecDisplayName(f.RequestedCodec)
	act := CodecDisplayName(f.ActualCodec)
	verb := "Fell back"
	if f.IsLossyDowngrade() {
		verb = "Downgraded"
	}
	if f.Reason != "" {
		return fmt.Sprintf("%s from %s to %s: %s", verb, req, act, f.Reason)
	}
	return fmt.Sprintf("%s from %s to %s", verb, req, act)
}
