package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// FailureSummary is a non-secret structured classification of a hook failure
// message suitable for diagnostic bundles, logs, and API summaries. It never
// retains raw exec stderr output, command lines, URLs, or credentials.
type FailureSummary struct {
	Category   string `json:"category"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	StatusCode *int   `json:"status_code,omitempty"`
}

var (
	execExitStatusRe    = regexp.MustCompile(`(?i)\bexit status\s+(\d+)\b`)
	webhookHTTPStatusRe = regexp.MustCompile(`(?i)\bunexpected status\s+(\d{3})\b`)
	safeHookSlugRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// SanitizeHookName returns a safe, path-free, secret-free identifier for a
// hook name suitable for diagnostic bundles, structured server logs, and
// readiness warnings.
//
// Plain identifier slugs (such as "broken-webhook" or "missing-bin") are kept
// verbatim. Any name containing directory separators, whitespace/arguments,
// flag prefixes, URL/key-value punctuation, JWT structure, or exceeding 64
// bytes is collapsed to a deterministic opaque label ("hook#<8-hex>") so
// filesystem paths, command lines, and credentials can never leak.
func SanitizeHookName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if safeHookSlugRe.MatchString(s) && !strings.Contains(s, "..") && !(strings.HasPrefix(s, "eyJ") && strings.Count(s, ".") == 2) {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return "hook#" + hex.EncodeToString(sum[:4])
}

// ClassifyFailure parses a stored hook_failed error string into a strictly
// bounded, secret-free structured FailureSummary. Raw stderr tails and
// arbitrary error strings are discarded.
func ClassifyFailure(raw string) FailureSummary {
	s := strings.TrimSpace(raw)
	if s == "" {
		return FailureSummary{Category: "unknown"}
	}
	lower := strings.ToLower(s)
	switch {
	case strings.Contains(lower, "hook queue saturated"):
		return FailureSummary{Category: "queue_saturated"}
	case strings.Contains(lower, "context deadline exceeded"), strings.Contains(lower, "timed out"):
		return FailureSummary{Category: "timeout"}
	case strings.Contains(lower, "context canceled"), strings.Contains(lower, "backend is shutting down"):
		return FailureSummary{Category: "cancelled"}
	}
	if m := webhookHTTPStatusRe.FindStringSubmatch(s); len(m) == 2 {
		if code, err := strconv.Atoi(m[1]); err == nil {
			return FailureSummary{Category: "http_status", StatusCode: &code}
		}
	}
	if strings.HasPrefix(lower, "subsonic ") || strings.Contains(lower, "not a subsonic json reply") || strings.Contains(lower, "read navidrome response") {
		return FailureSummary{Category: "subsonic_error"}
	}
	if m := execExitStatusRe.FindStringSubmatch(s); len(m) == 2 {
		if code, err := strconv.Atoi(m[1]); err == nil {
			return FailureSummary{Category: "exit_error", ExitCode: &code}
		}
	}
	switch {
	case strings.HasPrefix(lower, "signal:"):
		return FailureSummary{Category: "signal_terminated"}
	case strings.HasPrefix(lower, "request:"), strings.HasPrefix(lower, "build request:"):
		return FailureSummary{Category: "http_transport"}
	case strings.HasPrefix(lower, "build header"), strings.HasPrefix(lower, "build body:"), strings.HasPrefix(lower, "build template data:"):
		return FailureSummary{Category: "template_error"}
	case strings.Contains(lower, "jsonl"):
		return FailureSummary{Category: "protocol_error"}
	case strings.HasPrefix(lower, "fork/exec"), strings.Contains(lower, "executable file not found"),
		strings.Contains(lower, "no such file or directory"), strings.Contains(lower, "permission denied"):
		return FailureSummary{Category: "start_failed"}
	default:
		return FailureSummary{Category: "execution_failed"}
	}
}

// FormatDiagnostic renders a concise, secret-free summary line fragment for
// diagnostic exports (never echoing raw stderr or unredacted messages).
func (f FailureSummary) FormatDiagnostic() string {
	cat := f.Category
	if cat == "" {
		cat = "unknown"
	}
	var b strings.Builder
	b.WriteString("category=")
	b.WriteString(cat)
	if f.ExitCode != nil {
		fmt.Fprintf(&b, " exit_code=%d", *f.ExitCode)
	}
	if f.StatusCode != nil {
		fmt.Fprintf(&b, " status_code=%d", *f.StatusCode)
	}
	return b.String()
}
