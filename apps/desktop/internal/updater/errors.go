package updater

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"unicode"
)

type errStage int

const (
	stageCheck errStage = iota
	stageInstall
)

// isPrerelease reports whether v is a tagged semver prerelease (such as
// "v2.2.0-rc.2"), excluding dev/dirty/git-describe builds.
func isPrerelease(v string) bool {
	if IsDevVersion(v) {
		return false
	}
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v, _, _ = strings.Cut(v, "+")
	_, pre, hasPre := strings.Cut(v, "-")
	return hasPre && pre != ""
}

// formatUpdateError maps raw updater and HTTP errors into concise,
// user-friendly messages without internal prefixes or raw feed URLs.
func formatUpdateError(err error, stage errStage, current string, prereleases bool) string {
	if err == nil {
		return ""
	}

	if isTimeoutError(err) {
		if stage == stageInstall {
			return "Update download timed out. Check your connection and try again."
		}
		return "Update check timed out. Check your connection and try again."
	}

	if errors.Is(err, fs.ErrPermission) || os.IsPermission(err) {
		return "Cannot write to the app folder. Move AMDL to a writable folder or download from Releases."
	}

	var synErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	var syn2Err *jsontext.SyntacticError
	var sem2Err *jsonv2.SemanticError
	if errors.As(err, &synErr) || errors.As(err, &typeErr) || errors.As(err, &syn2Err) || errors.As(err, &sem2Err) {
		return "Received an invalid update manifest. Try again later or open Releases."
	}

	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)

	if errors.Is(err, syscall.ENOSPC) ||
		strings.Contains(lower, "no space left") ||
		strings.Contains(lower, "disk full") ||
		strings.Contains(lower, "not enough space") {
		return "Not enough free disk space to install the update. Free some space and try again."
	}

	switch {
	case hasHTTPStatus(lower, "404"):
		if stage == stageInstall {
			return "Update package was not found (HTTP 404). Open Releases to download manually."
		}
		if isPrerelease(current) && !prereleases {
			return "The latest stable release has no auto-update manifest. Enable Include prereleases or open Releases."
		}
		return "No auto-update manifest found for this release (HTTP 404). Open Releases to check manually."

	case hasHTTPStatus(lower, "429") || strings.Contains(lower, "rate limit"):
		return "GitHub rate limit reached (HTTP 429). Try again later or open Releases."

	case hasHTTPStatus(lower, "403"):
		return "Update request was refused by GitHub (HTTP 403). Try again later or open Releases."

	case hasHTTPStatus(lower, "500") || hasHTTPStatus(lower, "502") || hasHTTPStatus(lower, "503") || hasHTTPStatus(lower, "504"):
		return "Update server is temporarily unavailable. Try again later."

	case strings.Contains(lower, "stalled"):
		return "Download stalled because the connection stopped sending data. Try again."

	case strings.Contains(lower, "incomplete manifest") || strings.Contains(lower, "unexpected end of json"):
		return "Received an invalid update manifest. Try again later or open Releases."

	case strings.Contains(lower, "signature") ||
		strings.Contains(lower, "public key") ||
		strings.Contains(lower, "checksum") ||
		strings.Contains(lower, "digest") ||
		(strings.Contains(lower, "downloaded ") && strings.Contains(lower, " want ")):
		return "Update package verification failed. Open Releases to download manually."

	case strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "read-only file system"):
		return "Cannot write to the app folder. Move AMDL to a writable folder or download from Releases."

	case strings.Contains(lower, "only app bundles can update themselves") ||
		strings.Contains(lower, "appimages cannot update themselves"):
		return "This installation cannot update itself. Download the new version from Releases."

	case strings.Contains(lower, "updates need https"):
		return "Update feed must use HTTPS."

	case strings.Contains(lower, "tls:") ||
		strings.Contains(lower, "x509:") ||
		strings.Contains(lower, "certificate"):
		return "Secure connection to GitHub failed. Check your system clock or proxy."

	case isNetworkError(err, lower):
		return "Could not reach GitHub. Check your internet connection or proxy and try again."
	}

	return sanitizeUpdateError(raw, stage)
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "context deadline exceeded") ||
		strings.Contains(lower, "client.timeout") ||
		strings.Contains(lower, "i/o timeout")
}

func isNetworkError(err error, lower string) bool {
	var urlErr *url.Error
	var netErr net.Error
	if errors.As(err, &urlErr) || errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	return strings.Contains(lower, "no such host") ||
		strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "network is unreachable")
}

func hasHTTPStatus(lower, code string) bool {
	return strings.Contains(lower, ": "+code) ||
		strings.Contains(lower, " "+code+" ") ||
		strings.Contains(lower, "status "+code) ||
		strings.HasSuffix(lower, " "+code)
}

func sanitizeUpdateError(raw string, stage errStage) string {
	s := raw
	for _, prefix := range []string{
		"mygo: checking for updates: ",
		"mygo: installing the update: ",
		"mygo: ",
	} {
		s = strings.TrimPrefix(s, prefix)
	}
	s = stripLeadingURL(s)
	s = strings.TrimSpace(s)
	if s == "" {
		if stage == stageInstall {
			return "Could not install the update."
		}
		return "Could not check for updates."
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func stripLeadingURL(s string) string {
	for _, prefix := range []string{"GET https://", "GET http://", `Get "https://`, `Get "http://`} {
		if strings.HasPrefix(s, prefix) {
			if idx := strings.Index(s[len(prefix):], ": "); idx >= 0 {
				return strings.TrimSpace(s[len(prefix)+idx+2:])
			}
		}
	}
	return s
}
