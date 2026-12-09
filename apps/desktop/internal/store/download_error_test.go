package store

import (
	"encoding/json"
	"strings"
	"testing"

	"amdl/internal/domain"
)

func TestFriendlyDownloadErrorClassifiesDeviceLimitAndSessionExpired(t *testing.T) {
	t.Parallel()

	t.Run("device limit with account name", func(t *testing.T) {
		t.Parallel()
		raw := "request device m3u8: device slot limit reached: account yuriik@126.com: account: device slot limit reached (3058): subPlaybackDispatch returned no items"
		kind, acct := ClassifyDownloadError(raw)
		if kind != AccountIssueDeviceLimit || acct != "yuriik@126.com" {
			t.Fatalf("ClassifyDownloadError = (%v, %q), want (DeviceLimit, yuriik@126.com)", kind, acct)
		}
		got := FriendlyDownloadError(raw)
		if !strings.Contains(got, "yuriik@126.com") || !strings.Contains(got, "3058") || strings.Contains(got, "subPlaybackDispatch") {
			t.Fatalf("FriendlyDownloadError = %q", got)
		}
	})

	t.Run("fps -1004 session rejected without account name", func(t *testing.T) {
		t.Parallel()
		raw := "ALAC failed after 1 attempt(s): decrypt and flatten media: session expired: account: store session expired: /music/fps store rejected session (status=-1004)"
		kind, acct := ClassifyDownloadError(raw)
		if kind != AccountIssueSessionExpired || acct != "" {
			t.Fatalf("ClassifyDownloadError = (%v, %q), want (SessionExpired, \"\")", kind, acct)
		}
		got := FriendlyDownloadError(raw)
		if strings.Contains(got, "/music/fps") || strings.Contains(got, "decrypt and flatten media") {
			t.Fatalf("FriendlyDownloadError leaked raw chain: %q", got)
		}
		if !strings.Contains(got, "Manage Devices") {
			t.Fatalf("FriendlyDownloadError missing Manage Devices guidance: %q", got)
		}
	})

	t.Run("non-account errors pass through unchanged", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{"network timeout", "wrapper /lyrics: context deadline exceeded", "the account storefront: cn"} {
			if kind, _ := ClassifyDownloadError(raw); kind != AccountIssueNone {
				t.Fatalf("ClassifyDownloadError(%q) = %v, want None", raw, kind)
			}
			if got := FriendlyDownloadError(raw); got != raw {
				t.Fatalf("FriendlyDownloadError(%q) = %q, want unchanged", raw, got)
			}
		}
	})

	t.Run("activity log uses friendly error text", func(t *testing.T) {
		t.Parallel()
		raw := "decrypt and flatten media: session expired: account yuriik@126.com: account: store session expired: /music/fps store rejected session (status=-1004)"
		payload, _ := json.Marshal(map[string]any{"index": 1, "error": raw})
		j := &Job{Job: domain.Job{ID: "j1", Error: raw}}
		line, kind, ok := describe(j, domain.Event{ItemID: "i1", Type: domain.EventItemFailed, Payload: payload})
		if !ok || kind != ActivityFailed {
			t.Fatalf("describe = (%q, %v, %v)", line, kind, ok)
		}
		if !strings.Contains(line, "yuriik@126.com") || strings.Contains(line, "/music/fps") {
			t.Fatalf("activity line = %q, want friendly error with account name", line)
		}
	})
}
