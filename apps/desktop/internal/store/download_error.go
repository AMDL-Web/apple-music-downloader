package store

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

// AccountIssueKind identifies an account-level download failure that requires
// user action in Settings → Account (re-authenticating or unbinding a device).
type AccountIssueKind int

const (
	AccountIssueNone AccountIssueKind = iota
	AccountIssueDeviceLimit
	AccountIssueSessionExpired
)

var (
	rePathTakenHolder      = regexp.MustCompile(`(?i)\bis held by (album|playlist)\s+([^\s]+)`)
	reStorefrontExpired    = regexp.MustCompile(`(?i)storefront "([a-z]{2})" is the region of account ([^,\s]+), whose apple session expired`)
	reStorefrontNotServed  = regexp.MustCompile(`(?i)storefront "([a-z]{2})" is not served by any signed-in apple music account(?:\s*\(available:\s*([^)]*)\))?`)
	reCatalogMissing       = regexp.MustCompile(`(?i)apple music has no [^\n]+?\bin storefront ([a-z]{2})\b`)
	reCatalogNotFound      = regexp.MustCompile(`(?i)\b(?:song|album|playlist|station|artist)\s+\S+\s+not found\b`)
	reCodecNotFound        = regexp.MustCompile(`(?i)\bcodec ([a-z0-9-]+) not found in manifest\b`)
	reTracksFailed         = regexp.MustCompile(`(?i)^(\d+)\s+tracks?\s+failed$`)
	reHookUnexpectedStatus = regexp.MustCompile(`(?i)\bunexpected status (\d{3})\b`)
	reRemoteWrapperStatus  = regexp.MustCompile(`(?i)remote wrapper [^:]+:\s*(?:http|code)\s*(\d{3})\b`)
	reHTTPStatusCode       = regexp.MustCompile(`(?i)(?:\b(?:http|status|code)\s*[=:]?\s*|\bfailed:\s*|\()([45]\d{2})(?:\s+[a-z]|\)|$|[,:;])`)
	reAttemptPrefix        = regexp.MustCompile(`(?i)^(?:[a-z0-9_ -]+?\s+attempt\s+\d+/\d+\s+failed(?:;\s*retrying in [^:]+)?|[a-z0-9_ -]+?\s+failed after \d+ attempt\(s\)):\s*`)
	reWrapperPrefix        = regexp.MustCompile(`(?i)^(?:download failed|select [a-z0-9-]+ media|download encrypted media|decrypt and flatten media|request device m3u8|embedded cover skipped|save (?:album|playlist|artist) cover|save motion cover \([^)]+\)|resolve motion cover|write metadata|finalize output file|read album \S+ to place song \S+|record live radio \S+|store the read of (?:album|playlist) \S+|not offered for this track):\s*`)
	reQuotedHTTPURL        = regexp.MustCompile(`(?i)\b(?:Get|Post|Head|Put|Delete)\s+"https?://([^/"\s]+)[^"]*"\s*:\s*`)
	reBareHTTPURL          = regexp.MustCompile(`https?://([^/\s"']+)[^\s"']*`)
)

const maxSanitizedErrorRunes = 160

// ClassifyDownloadError recognizes Apple's 10-device slot limit (3058) and
// rejected/expired Store session (-1004 / session expired / failureType 2002)
// errors in raw backend error strings, returning the issue kind and any named
// Apple ID(s).
func ClassifyDownloadError(raw string) (AccountIssueKind, string) {
	if strings.TrimSpace(raw) == "" {
		return AccountIssueNone, ""
	}
	lower := strings.ToLower(raw)
	var kind AccountIssueKind
	switch {
	case strings.Contains(lower, "device slot limit") ||
		strings.Contains(lower, "(3058)") ||
		strings.Contains(lower, "device_limit_reached"):
		kind = AccountIssueDeviceLimit
	case strings.Contains(lower, "session expired") ||
		strings.Contains(lower, "store rejected session") ||
		strings.Contains(lower, "status=-1004") ||
		strings.Contains(lower, "session_expired") ||
		strings.Contains(lower, "failuretype 2002") ||
		strings.Contains(lower, "refused the media-user-token"):
		kind = AccountIssueSessionExpired
	default:
		return AccountIssueNone, ""
	}
	acct := extractErrorAccounts(raw)
	if acct == "" {
		if m := reStorefrontExpired.FindStringSubmatch(raw); len(m) == 3 {
			acct = m[2]
		}
	}
	return kind, acct
}

// extractErrorAccounts pulls the Apple ID label(s) emitted by wrapper.Client's
// "account <label>: <err>" wrapping while ignoring generic "account: ..."
// prefixes from lower-level package errors.
func extractErrorAccounts(raw string) string {
	const prefix = "account "
	search := raw
	for {
		idx := strings.Index(strings.ToLower(search), prefix)
		if idx < 0 {
			return ""
		}
		rest := search[idx+len(prefix):]
		colon := strings.IndexByte(rest, ':')
		if colon > 0 {
			cand := strings.TrimSpace(rest[:colon])
			if isAccountCandidateList(cand) {
				return cand
			}
		}
		search = rest
	}
}

func isAccountCandidateList(cand string) bool {
	if cand == "" {
		return false
	}
	for part := range strings.SplitSeq(cand, ",") {
		p := strings.TrimSpace(part)
		if p == "" || strings.ContainsAny(p, " \t\r\n") {
			return false
		}
		if strings.Contains(p, "@") {
			continue
		}
		if len(p) < 16 || len(p) > 36 || !isHexOrHyphen(p) {
			return false
		}
	}
	return true
}

func isHexOrHyphen(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == '-' {
			continue
		}
		return false
	}
	return true
}

// IsRightsUnavailable reports whether a backend status message, event phase,
// or error indicates Apple Music rights or regional streaming unavailability.
func IsRightsUnavailable(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return false
	}
	return lower == domain.EventPhaseRightsUnavailable ||
		lower == strings.ToLower(domain.RightsUnavailableMessage) ||
		strings.Contains(lower, "unavailable for streaming") ||
		strings.Contains(lower, "track unavailable in region") ||
		strings.Contains(lower, "track unavailable in storefront") ||
		strings.Contains(lower, "failuretype 3076") ||
		strings.Contains(lower, "failuretype=3076") ||
		strings.Contains(lower, "failuretype 3077") ||
		strings.Contains(lower, "failuretype=3077") ||
		strings.Contains(lower, "failuretype 3046") ||
		strings.Contains(lower, "failuretype=3046")
}

// FriendlyDownloadError turns raw backend, wrapper, network, filesystem, and
// catalog error chains into concise localized guidance for the activity log,
// track subtitle, and queue rows. Unrecognized errors are cleaned of redundant
// wrapper prefixes, embedded JSON bodies, and verbose CDN URLs.
func FriendlyDownloadError(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)

	// 1. Account, session, subscription & storefront routing.
	if m := reStorefrontExpired.FindStringSubmatch(trimmed); len(m) == 3 {
		return locales.DownloadErrStorefrontExpired(strings.ToUpper(m[1]), m[2])
	}
	// A WebPlayback refusal alone doesn't establish a full device roster (3058).
	const licenseRefusal = "acquirewebplaybacklicense rejected request (failuretype 3062"
	if strings.Contains(lower, licenseRefusal+":") || strings.Contains(lower, licenseRefusal+")") {
		return locales.DownloadErrPlaybackLicenseRejected()
	}
	if kind, account := ClassifyDownloadError(trimmed); kind != AccountIssueNone {
		switch kind {
		case AccountIssueDeviceLimit:
			return locales.DownloadErrDeviceLimit(account)
		case AccountIssueSessionExpired:
			return locales.DownloadErrSessionExpired(account)
		}
	}
	if strings.Contains(lower, "subscription inactive") {
		return locales.DownloadErrSubscriptionInactive(extractErrorAccounts(trimmed))
	}
	if m := reStorefrontNotServed.FindStringSubmatch(trimmed); len(m) >= 2 {
		avail := formatStorefrontList(m[2])
		return locales.DownloadErrStorefrontNotServed(strings.ToUpper(m[1]), avail)
	}
	if strings.Contains(lower, "no account storefront") {
		return locales.DownloadErrNoStorefront()
	}
	if strings.Contains(lower, "no logged-in account") ||
		strings.Contains(lower, "the apple music engine is not ready") ||
		strings.Contains(lower, "native apple music engine unavailable") ||
		strings.Contains(lower, "requires a media-user-token") ||
		strings.Contains(lower, "live radio requires a logged-in") {
		return locales.DownloadErrNoAccount()
	}
	if strings.Contains(lower, "the apple music catalog did not answer within") {
		return locales.ErrCatalogTimeout()
	}

	// 2. Output path collision (path_taken).
	if strings.Contains(lower, "path_taken") {
		var kind, id string
		if m := rePathTakenHolder.FindStringSubmatch(trimmed); len(m) == 3 {
			kind = strings.ToLower(m[1])
			id = m[2]
		}
		return locales.DownloadErrPathTaken(kind, id)
	}

	// 3. Filesystem, disk space, permissions & local database.
	if strings.Contains(lower, "no space left on device") ||
		strings.Contains(lower, "disk full") ||
		strings.Contains(lower, "not enough space on the disk") ||
		strings.Contains(lower, "enospc") {
		return locales.DownloadErrDiskFull()
	}
	if strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "access is denied") ||
		strings.Contains(lower, "read-only file system") ||
		strings.Contains(lower, "operation not permitted") {
		return locales.DownloadErrPermissionDenied()
	}
	if strings.Contains(lower, "file name too long") ||
		strings.Contains(lower, "filename or extension is too long") ||
		strings.Contains(lower, "path too long") ||
		strings.Contains(lower, "enametoolong") {
		return locales.DownloadErrPathTooLong()
	}
	if strings.Contains(lower, "downloads_dir is missing") ||
		strings.Contains(lower, "create downloads dir") ||
		strings.Contains(lower, "create temp dir") ||
		strings.Contains(lower, "cannot find the path specified") ||
		strings.Contains(lower, "not a directory") {
		return locales.DownloadErrFolderUnavailable()
	}
	if strings.Contains(lower, "database is locked") || strings.Contains(lower, "sqlite_busy") {
		return locales.DownloadErrDBBusy()
	}

	// 4. Region restriction, catalog availability, unsupported links & codecs.
	if IsRightsUnavailable(trimmed) {
		return locales.DownloadErrUnavailableInRegion()
	}
	if m := reCodecNotFound.FindStringSubmatch(trimmed); len(m) == 2 {
		return locales.DownloadErrCodecNotOffered(locales.CodecName(m[1]))
	}
	if strings.Contains(lower, "no enhanced hls manifest") {
		return locales.DownloadErrNoEnhancedHLS()
	}
	if strings.Contains(lower, "no configured codec succeeded") {
		return locales.DownloadErrNoCodecSucceeded()
	}
	if strings.Contains(lower, "is not a track-based station") {
		return locales.DownloadErrLiveStationUnsupported()
	}
	if strings.Contains(lower, "download is not implemented") ||
		strings.Contains(lower, "unsupported apple music") ||
		strings.Contains(lower, "invalid apple music url") ||
		strings.Contains(lower, "not an http(s) url") ||
		strings.Contains(lower, "unsupported host ") {
		return locales.DownloadErrUnsupportedLink()
	}
	if strings.Contains(lower, "no downloadable songs found") {
		return locales.DownloadErrNoDownloadableSongs()
	}
	if m := reCatalogMissing.FindStringSubmatch(trimmed); len(m) == 2 {
		return locales.DownloadErrNotFound(strings.ToUpper(m[1]))
	}
	if strings.Contains(lower, "catalog request failed: 404") ||
		reCatalogNotFound.MatchString(trimmed) {
		return locales.DownloadErrNotFound("")
	}

	// 5. Cover, lyrics & hook specific errors.
	if strings.Contains(lower, "standalone cover background timeout") {
		return locales.DownloadErrCoverBgTimeout()
	}
	if strings.Contains(lower, "no artwork url") ||
		strings.Contains(lower, "empty artwork") ||
		strings.Contains(lower, "no playable video rendition") {
		return locales.DownloadErrCoverNotProvided()
	}
	if strings.Contains(lower, "returned no lyrics") ||
		strings.Contains(lower, "no synchronised lyrics") ||
		strings.Contains(lower, "lyrics: empty document") ||
		strings.Contains(lower, "no lyrics available") {
		return locales.DownloadErrNoLyrics()
	}
	if strings.Contains(lower, "not run: the backend shut down first") {
		return locales.DownloadErrHookShutdown()
	}
	if m := reHookUnexpectedStatus.FindStringSubmatch(trimmed); len(m) == 2 {
		if code, err := strconv.Atoi(m[1]); err == nil {
			return locales.DownloadErrHookHTTP(code)
		}
	}

	// 6. Remote wrapper & engine connectivity.
	if strings.Contains(lower, "no playback slot became free") {
		return locales.DownloadErrRemoteWrapperBusy()
	}
	if strings.Contains(lower, "cannot reach the apple music engine") {
		return locales.DownloadErrEngineUnreachable()
	}
	if strings.Contains(lower, "remote wrapper") {
		if m := reRemoteWrapperStatus.FindStringSubmatch(trimmed); len(m) == 2 {
			if code, err := strconv.Atoi(m[1]); err == nil {
				return locales.DownloadErrRemoteWrapperHTTP(code)
			}
		}
		if strings.Contains(lower, "unexpected response") || strings.Contains(lower, "malformed") || strings.Contains(lower, "non-json") {
			return locales.DownloadErrRemoteWrapperHTTP(0)
		}
		return locales.DownloadErrRemoteWrapperUnreachable()
	}

	// 7. Rate limit & upstream HTTP status codes.
	if strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "rate limiter cannot admit") ||
		extractHTTPStatus(trimmed) == 429 {
		return locales.DownloadErrRateLimited()
	}
	if code := extractHTTPStatus(trimmed); code >= 500 && code <= 599 {
		return locales.DownloadErrUpstreamServer(code)
	} else if code == 401 || code == 403 {
		return locales.DownloadErrAccessDenied(code)
	} else if code == 404 {
		return locales.DownloadErrNotFound("")
	}
	if strings.Contains(lower, "bad gateway") ||
		strings.Contains(lower, "service unavailable") ||
		strings.Contains(lower, "gateway timeout") ||
		strings.Contains(lower, "internal server error") {
		return locales.DownloadErrUpstreamServer(0)
	}

	// 8. Network, transfer stall, proxy, DNS, TLS & timeouts.
	if strings.Contains(lower, "transfer stalled") ||
		strings.Contains(lower, "stalled: no data for") ||
		strings.Contains(lower, "stalled (no bytes for") {
		return locales.DownloadErrTransferStalled()
	}
	if strings.Contains(lower, "proxyconnect") {
		return locales.DownloadErrProxyFailed()
	}
	if strings.Contains(lower, "no such host") {
		return locales.DownloadErrDNSFailed()
	}
	if strings.Contains(lower, "x509:") ||
		strings.Contains(lower, "tls:") ||
		strings.Contains(lower, "certificate signed by unknown") ||
		strings.Contains(lower, "certificate has expired") ||
		strings.Contains(lower, "handshake failure") {
		return locales.DownloadErrTLSFailed()
	}
	if strings.Contains(lower, "context deadline exceeded") ||
		strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "client.timeout") ||
		strings.Contains(lower, "timed out") ||
		strings.Contains(lower, "network timeout") {
		return locales.DownloadErrNetworkTimeout()
	}
	if isConnectionDropError(lower) {
		return locales.DownloadErrConnectionDropped()
	}
	if strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "network is unreachable") ||
		strings.Contains(lower, "no route to host") ||
		strings.Contains(lower, "connectex:") {
		return locales.DownloadErrConnectFailed()
	}

	// 9. Integrity verification, mux/tagging & DRM decryption.
	if strings.Contains(lower, "integrity check failed") ||
		strings.Contains(lower, "alac repair") ||
		strings.Contains(lower, "lies outside the media data") ||
		strings.Contains(lower, "crc1 mismatch") ||
		strings.Contains(lower, "crc2 mismatch") ||
		strings.Contains(lower, "missing 0x0b77 syncword") ||
		strings.Contains(lower, "truncated syncframe") ||
		strings.Contains(lower, "sample table has no samples") ||
		strings.Contains(lower, "alac packet ") {
		return locales.DownloadErrIntegrityFailed()
	}
	if strings.Contains(lower, "write metadata") ||
		strings.Contains(lower, "progressive mux:") ||
		strings.Contains(lower, "mp4 box layout") ||
		strings.Contains(lower, "invalid top-level mp4") ||
		strings.Contains(lower, "go-mp4tag") ||
		strings.Contains(lower, "cnid injection") {
		return locales.DownloadErrMuxTagFailed()
	}
	if strings.Contains(lower, "decrypt and flatten media") ||
		strings.Contains(lower, "fairplay:") ||
		strings.Contains(lower, "kotone:") ||
		strings.Contains(lower, "fetch remote key") ||
		strings.Contains(lower, "fragment has no key uri") {
		return locales.DownloadErrDecryptFailed()
	}

	// 10. Job summary & internal errors.
	if m := reTracksFailed.FindStringSubmatch(trimmed); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return locales.DownloadErrTracksFailedCount(n)
		}
	}
	if strings.Contains(lower, "stored settings cannot be read") {
		return locales.DownloadErrStoredSettingsUnreadable()
	}
	if strings.Contains(lower, "panicked:") || strings.Contains(lower, "internal error: panic") {
		return locales.DownloadErrInternalPanic()
	}
	if strings.Contains(lower, "the run ended without finishing") ||
		strings.Contains(lower, "the run ended without planning") ||
		strings.Contains(lower, "the track ended without a file") {
		return locales.DownloadErrRunIncomplete()
	}

	// 11. Fallback sanitizer: keep clean unknown errors short and readable.
	return sanitizeFallbackError(trimmed)
}

func isConnectionDropError(lower string) bool {
	if strings.Contains(lower, "unexpected eof") ||
		strings.HasSuffix(lower, ": eof") ||
		lower == "eof" ||
		strings.Contains(lower, "connection reset by peer") ||
		strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "client connection lost") ||
		strings.Contains(lower, "closed network connection") ||
		strings.Contains(lower, "connection aborted") ||
		strings.Contains(lower, "forcibly closed") ||
		strings.Contains(lower, "stream broke at") {
		return true
	}
	if (strings.Contains(lower, "ended at ") || strings.Contains(lower, "truncated at ")) &&
		strings.Contains(lower, " of ") && strings.Contains(lower, " bytes") {
		return true
	}
	return false
}

func extractHTTPStatus(raw string) int {
	m := reHTTPStatusCode.FindStringSubmatch(raw)
	if len(m) < 2 {
		return 0
	}
	code, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return code
}

func formatStorefrontList(raw string) string {
	var parts []string
	for p := range strings.SplitSeq(raw, ",") {
		p = strings.ToUpper(strings.TrimSpace(p))
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ", ")
}

// stripAttemptPrefix removes leading "<op> attempt N/M failed: " or
// "<op> failed after N attempt(s): " framing emitted by retry loops.
func stripAttemptPrefix(s string) string {
	s = strings.TrimSpace(s)
	for {
		next := reAttemptPrefix.ReplaceAllString(s, "")
		if next == s {
			return s
		}
		s = strings.TrimSpace(next)
	}
}

func sanitizeFallbackError(raw string) string {
	line := raw
	if nl := strings.IndexAny(line, "\r\n"); nl >= 0 {
		line = line[:nl]
	}
	if brace := strings.IndexAny(line, "{["); brace > 0 {
		line = line[:brace]
	}
	line = strings.TrimRight(strings.TrimSpace(line), ":;, ")
	line = stripAttemptPrefix(line)
	for {
		next := reWrapperPrefix.ReplaceAllString(line, "")
		if next == line {
			break
		}
		line = strings.TrimSpace(next)
	}
	line = reQuotedHTTPURL.ReplaceAllString(line, "$1: ")
	line = reBareHTTPURL.ReplaceAllString(line, "$1")
	line = strings.TrimSpace(line)
	if line == "" {
		line = raw
	}
	if utf8.RuneCountInString(line) > maxSanitizedErrorRunes {
		r := []rune(line)
		line = strings.TrimSpace(string(r[:maxSanitizedErrorRunes-1])) + "…"
	}
	return line
}

// ClassifyJobAccountIssue inspects a failed job and its items to determine
// whether the failure is an account device-limit or session issue.
func ClassifyJobAccountIssue(j *Job) (AccountIssueKind, string) {
	if j == nil {
		return AccountIssueNone, ""
	}
	bestKind, bestAcct := ClassifyDownloadError(j.Error)
	if bestKind == AccountIssueDeviceLimit && bestAcct != "" {
		return bestKind, bestAcct
	}
	for i := range j.Items {
		it := &j.Items[i]
		if it.Status != domain.ItemFailed && it.Error == "" {
			continue
		}
		for _, text := range []string{it.Error, it.StatusMessage} {
			k, acct := ClassifyDownloadError(text)
			if k == AccountIssueNone {
				continue
			}
			if k == AccountIssueDeviceLimit && bestKind != AccountIssueDeviceLimit {
				bestKind, bestAcct = k, acct
			} else if bestKind == AccountIssueNone {
				bestKind, bestAcct = k, acct
			} else if bestAcct == "" && acct != "" {
				bestAcct = acct
			}
		}
	}
	return bestKind, bestAcct
}
