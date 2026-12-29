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

	"amdl/apps/desktop/locales"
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
func formatUpdateError(err error, stage errStage, current string, channel Channel) string {
	if err == nil {
		return ""
	}

	if isTimeoutError(err) {
		if stage == stageInstall {
			return locales.UpdaterErrDownloadTimeout()
		}
		return locales.UpdaterErrCheckTimeout()
	}

	if errors.Is(err, fs.ErrPermission) || os.IsPermission(err) {
		return locales.UpdaterErrCannotWrite()
	}

	var synErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	var syn2Err *jsontext.SyntacticError
	var sem2Err *jsonv2.SemanticError
	if errors.As(err, &synErr) || errors.As(err, &typeErr) || errors.As(err, &syn2Err) || errors.As(err, &sem2Err) {
		return locales.UpdaterErrInvalidManifest()
	}

	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)

	if errors.Is(err, syscall.ENOSPC) ||
		strings.Contains(lower, "no space left") ||
		strings.Contains(lower, "disk full") ||
		strings.Contains(lower, "not enough space") {
		return locales.UpdaterErrNoDiskSpace()
	}

	switch {
	case hasHTTPStatus(lower, "404"):
		if stage == stageInstall {
			return locales.UpdaterErrPackageNotFound()
		}
		if channel == ChannelMain {
			return locales.UpdaterErrMainNoManifest()
		}
		if isPrerelease(current) && channel == ChannelStable {
			return locales.UpdaterErrNoStableManifest()
		}
		return locales.UpdaterErrNoManifest()

	case hasHTTPStatus(lower, "429") || strings.Contains(lower, "rate limit"):
		if channel == ChannelMain {
			return locales.UpdaterErrServerRateLimit()
		}
		return locales.UpdaterErrRateLimit()

	case hasHTTPStatus(lower, "403"):
		return locales.UpdaterErrRefused()

	case hasHTTPStatus(lower, "500") || hasHTTPStatus(lower, "502") || hasHTTPStatus(lower, "503") || hasHTTPStatus(lower, "504"):
		return locales.UpdaterErrServerUnavailable()

	case strings.Contains(lower, "stalled"):
		return locales.UpdaterErrStalled()

	case strings.Contains(lower, "incomplete manifest") || strings.Contains(lower, "unexpected end of json"):
		return locales.UpdaterErrInvalidManifest()

	case strings.Contains(lower, "signature") ||
		strings.Contains(lower, "public key") ||
		strings.Contains(lower, "checksum") ||
		strings.Contains(lower, "digest") ||
		(strings.Contains(lower, "downloaded ") && strings.Contains(lower, " want ")):
		return locales.UpdaterErrVerifyFailed()

	case strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "read-only file system"):
		return locales.UpdaterErrCannotWrite()

	case strings.Contains(lower, "only app bundles can update themselves") ||
		strings.Contains(lower, "appimages cannot update themselves"):
		return locales.UpdaterErrCannotSelfUpdate()

	case strings.Contains(lower, "updates need https"):
		return locales.UpdaterErrHTTPSRequired()

	case strings.Contains(lower, "tls:") ||
		strings.Contains(lower, "x509:") ||
		strings.Contains(lower, "certificate"):
		if channel == ChannelMain {
			return locales.UpdaterErrServerTLSFailed()
		}
		return locales.UpdaterErrTLSFailed()

	case isNetworkError(err, lower):
		if channel == ChannelMain {
			return locales.UpdaterErrServerNetworkFailed()
		}
		return locales.UpdaterErrNetworkFailed()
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
			return locales.UpdaterErrInstallGeneric()
		}
		return locales.UpdaterErrCheckGeneric()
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
