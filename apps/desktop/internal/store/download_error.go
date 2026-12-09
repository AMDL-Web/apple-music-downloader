package store

import (
	"strings"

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

// ClassifyDownloadError recognizes Apple's 10-device slot limit (3058) and
// rejected/expired Store session (-1004 / session expired) errors in raw
// backend error strings, returning the issue kind and any named Apple ID(s).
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
		strings.Contains(lower, "session_expired"):
		kind = AccountIssueSessionExpired
	default:
		return AccountIssueNone, ""
	}
	return kind, extractErrorAccounts(raw)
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

// FriendlyDownloadError turns raw account-level backend error chains (3058
// device limit or -1004 expired/rejected session) into concise localized
// guidance naming the affected account when known. All other errors stay as-is.
func FriendlyDownloadError(raw string) string {
	kind, account := ClassifyDownloadError(raw)
	switch kind {
	case AccountIssueDeviceLimit:
		return locales.DownloadErrDeviceLimit(account)
	case AccountIssueSessionExpired:
		return locales.DownloadErrSessionExpired(account)
	default:
		return raw
	}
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
