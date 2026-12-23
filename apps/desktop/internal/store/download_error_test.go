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

	t.Run("failureType 2002 classified as session expired", func(t *testing.T) {
		t.Parallel()
		raw := "Apple Music webPlayback refused the media-user-token (failureType 2002)"
		if kind, _ := ClassifyDownloadError(raw); kind != AccountIssueSessionExpired {
			t.Fatalf("ClassifyDownloadError = %v, want SessionExpired", kind)
		}
	})

	t.Run("storefront expired account extracts account for classification", func(t *testing.T) {
		t.Parallel()
		raw := `the account storefront "jp" is the region of account user@example.com, whose Apple session expired; log it in again (available: cn)`
		kind, acct := ClassifyDownloadError(raw)
		if kind != AccountIssueSessionExpired || acct != "user@example.com" {
			t.Fatalf("ClassifyDownloadError = (%v, %q), want (SessionExpired, user@example.com)", kind, acct)
		}
		got := FriendlyDownloadError(raw)
		if !strings.Contains(got, "user@example.com") || !strings.Contains(got, "JP") {
			t.Fatalf("FriendlyDownloadError = %q", got)
		}
	})

	t.Run("non-account errors do not classify as account issues", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{
			"path_taken: library\\MyGO!!!!!\\迷星叫 - Single\\01. 迷星叫.m4a is held by album 1768009408 song 1768009413 slot main",
			"network timeout",
			"wrapper /lyrics: context deadline exceeded",
			"custom plain error",
		} {
			if kind, _ := ClassifyDownloadError(raw); kind != AccountIssueNone {
				t.Fatalf("ClassifyDownloadError(%q) = %v, want None", raw, kind)
			}
		}
		if got := FriendlyDownloadError("custom plain error"); got != "custom plain error" {
			t.Fatalf("FriendlyDownloadError(custom plain error) = %q, want unchanged", got)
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

func TestFriendlyDownloadErrorCoversAllErrorCategories(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		raw    string
		want   []string
		forbid []string
	}{
		{
			name:   "path_taken with album holder",
			raw:    `path_taken: library\MyGO!!!!!\迷星叫 - Single\01. 迷星叫.m4a is held by album 1768009408 song 1768009413 slot main`,
			want:   []string{"1768009408", "{AlbumId}", "Settings"},
			forbid: []string{"path_taken", "slot main", "1768009413"},
		},
		{
			name:   "path_taken generic",
			raw:    "path_taken",
			want:   []string{"{AlbumId}", "Settings"},
			forbid: []string{"path_taken"},
		},
		{
			name:   "subscription inactive",
			raw:    "request device m3u8: account user@example.com: account: Apple Music subscription inactive",
			want:   []string{"user@example.com", "subscription"},
			forbid: []string{"request device m3u8"},
		},
		{
			name:   "storefront not served",
			raw:    `the link's storefront "jp" is not served by any signed-in Apple Music account (available: cn, us)`,
			want:   []string{"JP", "CN, US", "Settings"},
			forbid: []string{"the link's storefront"},
		},
		{
			name:   "no logged-in account",
			raw:    "request device m3u8: no logged-in account",
			want:   []string{"Apple ID", "Settings"},
			forbid: []string{"request device m3u8"},
		},
		{
			name:   "region restricted track 3077",
			raw:    "Apple Music play track unavailable in region (failureType 3077: not available)",
			want:   []string{"Rights", "regional"},
			forbid: []string{"failureType 3077"},
		},
		{
			name:   "catalog 404 with storefront",
			raw:    "Apple Music has no album 1783599654 in storefront jp (404)",
			want:   []string{"JP", "Not found"},
			forbid: []string{"1783599654"},
		},
		{
			name:   "codec not found in manifest",
			raw:    "select ec3 media: codec ec3 not found in manifest; amdl quality <url> lists the codecs a track has",
			want:   []string{"Atmos", "not offered"},
			forbid: []string{"amdl quality", "manifest"},
		},
		{
			name:   "no enhanced hls manifest",
			raw:    "song 1783599667: no enhanced hls manifest",
			want:   []string{"lossless", "spatial"},
			forbid: []string{"enhanced hls"},
		},
		{
			name:   "rate limited 429",
			raw:    "Apple Music request failed: 429 Too Many Requests",
			want:   []string{"429", "Rate limited"},
			forbid: []string{"Apple Music request failed"},
		},
		{
			name:   "upstream 503",
			raw:    "Apple Music catalog albums request in storefront jp failed: 503 Service Unavailable",
			want:   []string{"503", "server"},
			forbid: []string{"catalog albums request"},
		},
		{
			name:   "remote wrapper playback slot busy",
			raw:    "remote wrapper /m3u8: no playback slot became free within 30s",
			want:   []string{"Remote decryption backend", "busy"},
			forbid: []string{"/m3u8"},
		},
		{
			name:   "remote wrapper HTTP 502",
			raw:    "remote wrapper /key: HTTP 502: bad gateway",
			want:   []string{"Remote decryption backend", "502"},
			forbid: []string{"/key"},
		},
		{
			name:   "transfer stalled with CDN URL",
			raw:    `download encrypted media: download https://aod.itunes.apple.com/itunes-assets/HLSMusic211/v4/foo.m4a stalled: no data for 30s: transfer stalled`,
			want:   []string{"stalled"},
			forbid: []string{"aod.itunes.apple.com", "HLSMusic211"},
		},
		{
			name:   "timeout with wrapper lyrics URL",
			raw:    `lyrics attempt 1/3 failed: wrapper /lyrics: Get "http://127.0.0.1:12340/lyrics?adamId=1858184007&storefront=cn": context deadline exceeded`,
			want:   []string{"timed out"},
			forbid: []string{"127.0.0.1", "adamId", "context deadline exceeded"},
		},
		{
			name:   "EOF with long HLS URL",
			raw:    `download attempt 1/3 failed: select alac media: Get "https://aod.itunes.apple.com/itunes-assets/HLSMusic211/v4/9d/b3/5a/P1480208326_lossless.m3u8": EOF`,
			want:   []string{"Connection dropped"},
			forbid: []string{"aod.itunes.apple.com", "P1480208326"},
		},
		{
			name:   "truncated transfer bytes",
			raw:    `download encrypted media: download https://aod.itunes.apple.com/x.m4a segment 0-100 truncated at 40 of 100 bytes`,
			want:   []string{"Connection dropped"},
			forbid: []string{"aod.itunes.apple.com", "segment 0-100"},
		},
		{
			name:   "proxy connection error",
			raw:    `Get "https://amp-api.music.apple.com/v1/catalog/jp/albums/1": proxyconnect tcp: dial tcp 127.0.0.1:7890: connect: connection refused`,
			want:   []string{"proxy"},
			forbid: []string{"proxyconnect", "amp-api"},
		},
		{
			name:   "DNS failure",
			raw:    `Get "https://amp-api.music.apple.com/v1/catalog/jp/albums/1": dial tcp: lookup amp-api.music.apple.com: no such host`,
			want:   []string{"DNS"},
			forbid: []string{"dial tcp"},
		},
		{
			name:   "TLS certificate failure",
			raw:    `Get "https://amp-api.music.apple.com/v1/catalog/jp/albums/1": tls: failed to verify certificate: x509: certificate signed by unknown authority`,
			want:   []string{"TLS"},
			forbid: []string{"x509:"},
		},
		{
			name:   "disk full nested inside finalize",
			raw:    `finalize output file: write /music/01.m4a: no space left on device`,
			want:   []string{"Disk full"},
			forbid: []string{"finalize output file"},
		},
		{
			name:   "permission denied",
			raw:    `create output directory: mkdir /mnt/music: permission denied`,
			want:   []string{"Permission denied"},
			forbid: []string{"mkdir"},
		},
		{
			name:   "path too long",
			raw:    `finalize output file: open /very/long/path.m4a: file name too long`,
			want:   []string{"too long", "Settings"},
			forbid: []string{"/very/long/path.m4a"},
		},
		{
			name:   "integrity check failed",
			raw:    `integrity check failed: mp4: ALAC packet 42 of 1000 does not parse`,
			want:   []string{"integrity"},
			forbid: []string{"packet 42"},
		},
		{
			name:   "mux/tag failed",
			raw:    `write metadata: MP4 box layout is unsupported by metadata writer: top-level mdat uses a non-32-bit size`,
			want:   []string{"metadata"},
			forbid: []string{"non-32-bit"},
		},
		{
			name:   "decrypt failed",
			raw:    `decrypt and flatten media: fairplay: AES-128-CBC key extraction failed`,
			want:   []string{"decryption", "FairPlay"},
			forbid: []string{"AES-128-CBC"},
		},
		{
			name:   "cover missing",
			raw:    `Embedded cover skipped: no artwork url available`,
			want:   []string{"No artwork"},
			forbid: []string{"Embedded cover skipped"},
		},
		{
			name:   "tracks failed summary",
			raw:    "3 tracks failed",
			want:   []string{"3 tracks failed"},
			forbid: nil,
		},
		{
			name:   "panic",
			raw:    "internal error: panic: runtime error: index out of range [5] with length 2",
			want:   []string{"Internal processing error"},
			forbid: []string{"index out of range"},
		},
		{
			name:   "numeric ID containing 503 must not false-positive as HTTP 503",
			raw:    "custom problem on item 1785039999",
			want:   []string{"custom problem on item 1785039999"},
			forbid: []string{"HTTP 503"},
		},
		{
			name:   "subPlaybackDispatch 3076 with equals sign maps to rights/streaming message",
			raw:    "request device m3u8: amcore: subPlaybackDispatch rejected (failureType=3076, m-allowed=false, customerMessage=This song is currently unavailable.)",
			want:   []string{"Rights or regional restriction"},
			forbid: []string{"subPlaybackDispatch", "3076"},
		},
		{
			name:   "unknown error strips wrapper prefixes, JSON, and long URL path",
			raw:    `Download failed: select alac media: Get "https://aod.itunes.apple.com/itunes-assets/HLSMusic211/v4/secret/path.m3u8?token=abc": unusual upstream response {"errors":[{"detail":"x"}]}`,
			want:   []string{"aod.itunes.apple.com", "unusual upstream response"},
			forbid: []string{"Download failed:", "select alac media:", "HLSMusic211", "token=abc", `"errors"`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := FriendlyDownloadError(tc.raw)
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("FriendlyDownloadError(%q) = %q, missing %q", tc.raw, got, w)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(got, f) {
					t.Errorf("FriendlyDownloadError(%q) = %q, must not contain %q", tc.raw, got, f)
				}
			}
		})
	}
}

func TestRightsUnavailableActivityIsInformational(t *testing.T) {
	t.Parallel()
	payload, _ := json.Marshal(map[string]any{"index": 15, "message": domain.RightsUnavailableMessage, "reason": domain.EventPhaseRightsUnavailable})
	j := &Job{Job: domain.Job{ID: "j1"}}
	line, kind, ok := describe(j, domain.Event{
		ItemID:  "i15",
		Type:    domain.EventItemUnavailable,
		Phase:   domain.EventPhaseRightsUnavailable,
		Message: domain.RightsUnavailableMessage,
		Payload: payload,
	})
	if !ok || kind != ActivityInfo {
		t.Fatalf("describe = (%q, %v, %v), want ActivityInfo", line, kind, ok)
	}
	if !strings.Contains(line, "rights restricted") {
		t.Fatalf("activity line = %q, want rights-restricted copy", line)
	}
}
