package logging

import (
	"os"
	"regexp"
	"strings"
)

var (
	// urlUserInfoRe redacts embedded credentials in URLs like http://user:pass@host
	// or https://token@wrapper.example.com.
	urlUserInfoRe = regexp.MustCompile(`(?i)\b((?:https?|socks5h?|ftp|wss?|amdl)://)([^\s/@"'<>]+@)`)

	// urlQueryRe redacts URL query strings (such as signed parameters or tokens)
	// while keeping the scheme, host, and path readable for diagnostics.
	urlQueryRe = regexp.MustCompile(`(?i)\b((?:https?|socks5h?|ftp|wss?|amdl)://[^\s"'<>?#]+)\?[^\s"'<>#]+`)

	// querySecretParamRe catches secret query parameters (such as connect tokens
	// or tickets) even when an earlier raw newline or quote split a malformed URL.
	querySecretParamRe = regexp.MustCompile(`(?i)([?&](?:token|ticket|access_token|api_key|secret|password|passwd)=)([^&\s"'<>#]+)`)

	// bearerRe redacts Bearer tokens in headers or error text.
	bearerRe = regexp.MustCompile(`(?i)\b(Bearer\s+)([A-Za-z0-9._~+/=-]{8,})`)

	// headerSecretRe redacts inline header-style secrets (Cookie, Authorization, Media-User-Token).
	headerSecretRe = regexp.MustCompile(`(?i)\b(media-user-token|x-apple-music-user-token|authorization|cookie|set-cookie)(\s*[:=]\s*)([^\s,;"]+)`)

	// jwtRe redacts compact JWTs (eyJ...\.eyJ...\.sig).
	jwtRe = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)

	// emailRe masks email addresses / Apple IDs while keeping the first character and domain.
	emailRe = regexp.MustCompile(`\b([A-Za-z0-9._%+-])([A-Za-z0-9._%+-]{0,63})@([A-Za-z0-9.-]+\.[A-Za-z]{2,})\b`)

	// unixHomeRe anonymizes /home/<user>/ and /Users/<user>/ prefixes.
	unixHomeRe = regexp.MustCompile(`(/(?:home|Users)/)([^/\s"'<>]+)(/|$)`)

	// winHomeRe anonymizes C:\Users\<user>\ prefixes (both backslash and forward slash).
	winHomeRe = regexp.MustCompile(`(?i)([A-Z]:[\\/]+Users[\\/]+)([^\\/\s"'<>]+)([\\/]|$)`)
)

// RedactString removes embedded credentials, tokens, cookies, JWTs and email
// addresses from free-form text (such as wrapped error strings or exported logs).
func RedactString(s string) string {
	if s == "" {
		return s
	}
	s = urlUserInfoRe.ReplaceAllString(s, "${1}[REDACTED]@")
	s = urlQueryRe.ReplaceAllString(s, "${1}?[REDACTED]")
	s = querySecretParamRe.ReplaceAllString(s, "${1}[REDACTED]")
	s = bearerRe.ReplaceAllString(s, "${1}[REDACTED]")
	s = headerSecretRe.ReplaceAllString(s, "${1}${2}[REDACTED]")
	s = jwtRe.ReplaceAllString(s, "[REDACTED_JWT]")
	s = emailRe.ReplaceAllString(s, "${1}***@${3}")
	return s
}

// MaskAccount masks an Apple ID or username for diagnostic logs, keeping at
// most the first rune of the local part (and the domain when it looks like a
// plain host/domain) while never exposing the full identifier or any pasted
// credential text.
func MaskAccount(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if at := strings.IndexByte(s, '@'); at >= 0 {
		local, domain := s[:at], s[at+1:]
		prefix := ""
		for _, r := range local {
			prefix = string(r)
			break
		}
		if domain == "" || strings.ContainsAny(domain, " \t\r\n:/?") {
			return prefix + "***"
		}
		return prefix + "***@" + domain
	}
	runes := []rune(s)
	if len(runes) <= 1 {
		return "***"
	}
	return string(runes[0]) + "***"
}

// AnonymizePath replaces the local OS home directory prefix (and common
// /home/<user>/, /Users/<user>/, C:\Users\<user>\ prefixes) with "~" so
// exported diagnostic bundles do not expose the host OS username.
func AnonymizePath(s, homeDir string) string {
	if s == "" {
		return s
	}
	if homeDir != "" {
		clean := strings.TrimRight(homeDir, `/\`)
		if clean != "" {
			s = strings.ReplaceAll(s, clean, "~")
			if slash := strings.ReplaceAll(clean, `\`, `/`); slash != clean {
				s = strings.ReplaceAll(s, slash, "~")
			}
		}
	}
	s = unixHomeRe.ReplaceAllString(s, "~${3}")
	s = winHomeRe.ReplaceAllString(s, "~${3}")
	return s
}

// SanitizeExportText applies both credential redaction and home-directory
// anonymization to text being exported into a diagnostic bundle.
func SanitizeExportText(s, homeDir string) string {
	return AnonymizePath(RedactString(s), homeDir)
}

// SanitizeEntry returns a deep copy of entry with RedactString and
// AnonymizePath applied to its message and every string attribute.
func SanitizeEntry(entry Entry, homeDir string) Entry {
	out := entry
	out.Message = SanitizeExportText(entry.Message, homeDir)
	if len(entry.Attributes) > 0 {
		out.Attributes = sanitizeMapForExport(entry.Attributes, homeDir)
	}
	return out
}

func sanitizeMapForExport(m map[string]any, homeDir string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if sensitiveKey(k) {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = sanitizeAnyForExport(v, homeDir)
	}
	return out
}

func sanitizeAnyForExport(v any, homeDir string) any {
	switch typed := v.(type) {
	case string:
		return SanitizeExportText(typed, homeDir)
	case map[string]any:
		return sanitizeMapForExport(typed, homeDir)
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = sanitizeAnyForExport(typed[i], homeDir)
		}
		return out
	default:
		return v
	}
}

// DefaultHomeDir returns os.UserHomeDir() or "" on failure.
func DefaultHomeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}
