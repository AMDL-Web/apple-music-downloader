package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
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
	// a lossy quality downgrade (for example alac to aac or aac-classic),
	// as opposed to a lateral / non-lossy fallback
	// such as ec3 to alac.
	IsDowngrade bool `json:"is_downgrade"`
}

// IsCodecDowngrade reports whether falling back from requested to actual is a
// quality downgrade (lossy audio downgrade or lower video quality tier).
func IsCodecDowngrade(requested, actual string) bool {
	if reqRank, ok := videoQualityRank(requested); ok {
		if actRank, ok := videoQualityRank(actual); ok {
			return reqRank > actRank
		}
	}
	return isCodecDowngrade(requested, actual)
}

func videoQualityRank(q string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "4k", "2160p":
		return 5, true
	case "1080p", "classic-1080p":
		return 4, true
	case "720p", "hdmv", "classic-hdmv":
		return 3, true
	case "480p", "classic-480p":
		return 2, true
	case "sd", "sdmv", "classic-sdmv":
		return 1, true
	default:
		return 0, false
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
	// Trim cleanly on UTF-8 rune boundaries so the final string including the
	// 3-byte ellipsis stays within maxCodecFallbackReasonBytes.
	const ellipsis = "…"
	limit := maxCodecFallbackReasonBytes - len(ellipsis)
	for limit > 0 && !utf8.RuneStart(reason[limit]) {
		limit--
	}
	return strings.TrimSpace(reason[:limit]) + ellipsis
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
	return codecDisplayName(codec)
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
