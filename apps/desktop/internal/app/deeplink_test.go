package app

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"amdl/apps/desktop/internal/shareext"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

func TestShareExtInitActionRespectsUserChoice(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		initialized  bool
		state        shareext.State
		wantEnable   bool
		wantMarkInit bool
	}{
		{name: "unavailable", initialized: false, state: shareext.StateUnavailable, wantEnable: false, wantMarkInit: false},
		{name: "first run undecided enables once", initialized: false, state: shareext.StateUndecided, wantEnable: true, wantMarkInit: true},
		{name: "first run already enabled marks initialized", initialized: false, state: shareext.StateEnabled, wantEnable: false, wantMarkInit: true},
		{name: "first run manually disabled is respected", initialized: false, state: shareext.StateDisabled, wantEnable: false, wantMarkInit: true},
		{name: "subsequent run undecided does not re-enable", initialized: true, state: shareext.StateUndecided, wantEnable: false, wantMarkInit: false},
		{name: "subsequent run disabled is never overridden", initialized: true, state: shareext.StateDisabled, wantEnable: false, wantMarkInit: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotEnable, gotMark := shareExtInitAction(tc.initialized, shareext.Status{State: tc.state})
			if gotEnable != tc.wantEnable || gotMark != tc.wantMarkInit {
				t.Fatalf("shareExtInitAction(%v, %v) = (%v, %v), want (%v, %v)",
					tc.initialized, tc.state, gotEnable, gotMark, tc.wantEnable, tc.wantMarkInit)
			}
		})
	}
}

func TestParseDownloadDeepLink(t *testing.T) {
	t.Parallel()

	t.Run("single encoded Apple Music album URL", func(t *testing.T) {
		t.Parallel()
		const album = "https://music.apple.com/cn/album/%E5%A4%9C%E3%81%AB%E9%A7%86%E3%81%91%E3%82%8B-single/1490256978"
		raw := "amdl://download?url=" + url.QueryEscape(album)
		urls, matched, err := parseDownloadDeepLink(raw)
		if err != nil || !matched {
			t.Fatalf("parseDownloadDeepLink = (%v, %v, %v), want matched without err", urls, matched, err)
		}
		if !slices.Equal(urls, []string{album}) {
			t.Fatalf("urls = %v, want [%s]", urls, album)
		}
	})

	t.Run("multiple url and text params deduplicated in order", func(t *testing.T) {
		t.Parallel()
		const (
			u1 = "https://music.apple.com/jp/album/a/1"
			u2 = "https://music.apple.com/us/song/b/2"
		)
		raw := "amdl://download/?url=" + url.QueryEscape(u1) +
			"&url=" + url.QueryEscape(u1) +
			"&text=" + url.QueryEscape("Check out "+u2+" and isrc:usug11901472!")
		urls, matched, err := parseDownloadDeepLink(raw)
		if err != nil || !matched {
			t.Fatalf("parseDownloadDeepLink = (%v, %v, %v)", urls, matched, err)
		}
		want := []string{u1, u2, "isrc:USUG11901472"}
		if !slices.Equal(urls, want) {
			t.Fatalf("urls = %v, want %v", urls, want)
		}
	})

	t.Run("download route with no Apple Music link still matches", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{
			"amdl://download",
			"amdl://download?url=https%3A%2F%2Fexample.com%2Fpage",
		} {
			urls, matched, err := parseDownloadDeepLink(raw)
			if err != nil || !matched || len(urls) != 0 {
				t.Errorf("parseDownloadDeepLink(%q) = (%v, %v, %v), want (nil, true, nil)", raw, urls, matched, err)
			}
		}
	})

	t.Run("non-download routes do not match", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{
			"",
			"https://music.apple.com/us/album/x/1",
			"amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev&ticket=1",
			"amdl://download/extra?url=https%3A%2F%2Fmusic.apple.com%2Fus%2Falbum%2Fx%2F1",
		} {
			urls, matched, err := parseDownloadDeepLink(raw)
			if err != nil || matched || len(urls) != 0 {
				t.Errorf("parseDownloadDeepLink(%q) = (%v, %v, %v), want (nil, false, nil)", raw, urls, matched, err)
			}
		}
	})

	t.Run("caps excessive link lists", func(t *testing.T) {
		t.Parallel()
		var q strings.Builder
		q.WriteString("amdl://download?")
		for i := range maxDirectDownloadLinks + 15 {
			if i > 0 {
				q.WriteByte('&')
			}
			q.WriteString("url=")
			q.WriteString(url.QueryEscape(fmt.Sprintf("https://music.apple.com/us/album/a/%d", i+1)))
		}
		urls, matched, err := parseDownloadDeepLink(q.String())
		if err != nil || !matched {
			t.Fatalf("parseDownloadDeepLink = (%d urls, %v, %v)", len(urls), matched, err)
		}
		if len(urls) != maxDirectDownloadLinks {
			t.Fatalf("len(urls) = %d, want %d", len(urls), maxDirectDownloadLinks)
		}
	})
}

func TestFormatShareSubmitNotification(t *testing.T) {
	t.Parallel()

	t.Run("single accepted job includes title artist and jobID", func(t *testing.T) {
		t.Parallel()
		title, body, jobID := formatShareSubmitNotification(domain.BatchSubmitResponse{
			Accepted: 1,
			Results: []domain.SubmitResult{{
				URL:    "https://music.apple.com/cn/album/x/1490256978",
				Status: domain.SubmitAccepted,
				Job: &domain.Job{
					ID:         "job-42",
					Title:      "夜に駆ける - Single",
					ArtistName: "YOASOBI",
				},
			}},
		}, nil)
		if title != locales.NotifyShareStartedTitle() {
			t.Fatalf("title = %q, want %q", title, locales.NotifyShareStartedTitle())
		}
		if body != "夜に駆ける - Single — YOASOBI" {
			t.Fatalf("body = %q", body)
		}
		if jobID != "job-42" {
			t.Fatalf("jobID = %q, want job-42", jobID)
		}
	})

	t.Run("single already downloaded", func(t *testing.T) {
		t.Parallel()
		title, _, jobID := formatShareSubmitNotification(domain.BatchSubmitResponse{
			Accepted: 1,
			Results: []domain.SubmitResult{{
				URL:    "https://music.apple.com/cn/album/x/1490256978",
				Status: domain.SubmitAlreadyDownloaded,
			}},
		}, nil)
		if title != locales.NotifyShareAlreadyDownloadedTitle() || jobID != "" {
			t.Fatalf("got (%q, %q), want (%q, \"\")", title, jobID, locales.NotifyShareAlreadyDownloadedTitle())
		}
	})

	t.Run("duplicate active routes click to existing job", func(t *testing.T) {
		t.Parallel()
		title, body, jobID := formatShareSubmitNotification(domain.BatchSubmitResponse{
			Rejected: 1,
			Results: []domain.SubmitResult{{
				URL:           "https://music.apple.com/cn/album/x/1490256978",
				Status:        domain.SubmitDuplicateActive,
				ExistingJobID: "job-running",
				Error:         &domain.SubmitError{Code: domain.SubmitCodeDuplicateActive, Message: "already downloading"},
			}},
		}, nil)
		if title != locales.NotifyShareAlreadyQueuedTitle() || body != "already downloading" || jobID != "job-running" {
			t.Fatalf("got (%q, %q, %q)", title, body, jobID)
		}
	})

	t.Run("rejected surfaces backend error message", func(t *testing.T) {
		t.Parallel()
		title, body, jobID := formatShareSubmitNotification(domain.BatchSubmitResponse{
			Rejected: 1,
			Results: []domain.SubmitResult{{
				URL:    "https://music.apple.com/cn/album/x/404",
				Status: domain.SubmitInvalid,
				Error:  &domain.SubmitError{Code: domain.SubmitCodeCatalogNotFound, Message: "album not found"},
			}},
		}, nil)
		if title != locales.NotifyShareFailedTitle() || body != "album not found" || jobID != "" {
			t.Fatalf("got (%q, %q, %q)", title, body, jobID)
		}
	})

	t.Run("transport error", func(t *testing.T) {
		t.Parallel()
		title, body, jobID := formatShareSubmitNotification(domain.BatchSubmitResponse{}, errors.New("backend offline"))
		if title != locales.NotifyShareFailedTitle() || body != "backend offline" || jobID != "" {
			t.Fatalf("got (%q, %q, %q)", title, body, jobID)
		}
	})
}

func TestParseDeepLink(t *testing.T) {
	t.Parallel()

	t.Run("ticket mode valid", func(t *testing.T) {
		t.Parallel()
		req, err := parseDeepLink("amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev%2F&ticket=ctk_abc123&name=Hiro%20Manager%0ARelay")
		if err != nil {
			t.Fatalf("parseDeepLink unexpected err: %v", err)
		}
		if req == nil {
			t.Fatal("parseDeepLink returned nil")
		}
		if req.Server != "https://hm.amdl.dev" || req.Host != "hm.amdl.dev" {
			t.Fatalf("server/host = (%q, %q)", req.Server, req.Host)
		}
		if req.Ticket != "ctk_abc123" || req.Token != "" {
			t.Fatalf("ticket/token = (%q, %q)", req.Ticket, req.Token)
		}
		if req.Name != "Hiro Manager Relay" {
			t.Fatalf("sanitized Name = %q, want %q", req.Name, "Hiro Manager Relay")
		}
	})

	t.Run("direct token mode valid", func(t *testing.T) {
		t.Parallel()
		req, err := parseDeepLink("amdl://wrapper/connect?server=https%3A%2F%2Frelay.example.com&token=tok_xyz")
		if err != nil || req == nil {
			t.Fatalf("parseDeepLink = (%+v, %v)", req, err)
		}
		if req.Server != "https://relay.example.com" || req.Host != "relay.example.com" || req.Token != "tok_xyz" || req.Ticket != "" {
			t.Fatalf("unexpected direct req: %+v", req)
		}
	})

	t.Run("localhost dev server allowed", func(t *testing.T) {
		t.Parallel()
		req, err := parseDeepLink("amdl://wrapper/connect?server=http%3A%2F%2F127.0.0.1%3A8080&ticket=ctk_local")
		if err != nil || req == nil || req.Server != "http://127.0.0.1:8080" {
			t.Fatalf("localhost parseDeepLink = (%+v, %v)", req, err)
		}
	})

	t.Run("unrelated scheme or route ignored", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{"", "https://hm.amdl.dev/connect/abc", "amdl://other/path?server=https://hm.amdl.dev&ticket=1"} {
			req, err := parseDeepLink(raw)
			if req != nil || err != nil {
				t.Errorf("parseDeepLink(%q) = (%+v, %v), want (nil, nil)", raw, req, err)
			}
		}
	})

	t.Run("malformed or insecure connect links rejected", func(t *testing.T) {
		t.Parallel()
		bad := []string{
			"amdl://wrapper/connect?server=http%3A%2F%2Fhm.amdl.dev&ticket=ctk_1",
			"amdl://wrapper/connect?server=https%3A%2F%2Fuser%3Apass%40hm.amdl.dev&ticket=ctk_1",
			"amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev%3Ffoo%3Dbar&ticket=ctk_1",
			"amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev%23frag&ticket=ctk_1",
			"amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev",
			"amdl://wrapper/connect?ticket=ctk_1",
		}
		for _, raw := range bad {
			if req, err := parseDeepLink(raw); err == nil {
				t.Errorf("parseDeepLink(%q) succeeded with %+v, want error", raw, req)
			}
		}
	})
}

func TestSingleInstanceOptOutForNonInteractiveModes(t *testing.T) {
	t.Parallel()
	if !shouldUseSingleInstance(Options{}) {
		t.Fatal("normal GUI Options{} should use single instance lock")
	}
	nonGUI := []Options{
		{Headless: true, Shots: "/tmp/s"},
		{Shots: "/tmp/s"},
		{Preview: "/tmp/p"},
		{Demo: true},
		{DataDir: "/tmp/custom-data"},
	}
	for _, opts := range nonGUI {
		if shouldUseSingleInstance(opts) {
			t.Errorf("shouldUseSingleInstance(%+v) = true, want false", opts)
		}
		if shouldRegisterURLScheme(opts) {
			t.Errorf("shouldRegisterURLScheme(%+v) = true, want false", opts)
		}
	}
}

func TestColdStartDeepLinkBufferedUntilReady(t *testing.T) {
	t.Parallel()
	a := &App{log: newClientLogging("").Logger}
	const (
		raw1 = "amdl://download?url=https%3A%2F%2Fmusic.apple.com%2Fcn%2Falbum%2Fx%2F1490256978"
		raw2 = "amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev&ticket=ctk_cold"
	)
	a.handleOpenURL(raw1)
	a.handleOpenURL(raw2)
	if !slices.Equal(a.pendingDeepLinks, []string{raw1, raw2}) {
		t.Fatalf("pendingDeepLinks = %v, want [%q %q]", a.pendingDeepLinks, raw1, raw2)
	}
	// Draining marks readyDone and clears pendingDeepLinks without panic even if view/store are nil.
	a.drainPendingDeepLink()
	if !a.readyDone || len(a.pendingDeepLinks) != 0 {
		t.Fatalf("after drain: readyDone=%v pending=%v", a.readyDone, a.pendingDeepLinks)
	}
}

func TestParseBrowserHashDeepLink(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		hash       string
		wantOK     bool
		wantServer string
		wantTicket string
		wantToken  string
	}{
		{
			name:       "standard wrapper-connect ticket hash",
			hash:       "#wrapper-connect?server=https%3A%2F%2Fhm.amdl.dev&ticket=ctk_web123",
			wantOK:     true,
			wantServer: "https://hm.amdl.dev",
			wantTicket: "ctk_web123",
		},
		{
			name:       "slash alias direct token hash",
			hash:       "#wrapper/connect?server=https%3A%2F%2Frelay.example.com&token=hm_direct",
			wantOK:     true,
			wantServer: "https://relay.example.com",
			wantToken:  "hm_direct",
		},
		{
			name:       "case insensitive prefix without leading hash",
			hash:       "WRAPPER-CONNECT?server=https%3A%2F%2Fhm.amdl.dev&ticket=ctk_upper",
			wantOK:     true,
			wantServer: "https://hm.amdl.dev",
			wantTicket: "ctk_upper",
		},
		{name: "empty hash", hash: "", wantOK: false},
		{name: "unrelated route hash", hash: "#/settings/account", wantOK: false},
		{name: "wrapper-connect without query", hash: "#wrapper-connect", wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotURL, ok := parseBrowserHashDeepLink(tc.hash)
			if ok != tc.wantOK {
				t.Fatalf("parseBrowserHashDeepLink(%q) ok = %v, want %v (url=%q)", tc.hash, ok, tc.wantOK, gotURL)
			}
			if !ok {
				return
			}
			req, err := parseDeepLink(gotURL)
			if err != nil || req == nil {
				t.Fatalf("parseDeepLink(%q) = (%+v, %v)", gotURL, req, err)
			}
			if req.Server != tc.wantServer || req.Ticket != tc.wantTicket || req.Token != tc.wantToken {
				t.Fatalf("parsed req = %+v, want server=%q ticket=%q token=%q", req, tc.wantServer, tc.wantTicket, tc.wantToken)
			}
		})
	}
}

func TestDeepLinkParseAndLogNeverLeakQuerySecrets(t *testing.T) {
	t.Parallel()

	t.Run("parseDeepLink strips raw query from url parse errors", func(t *testing.T) {
		t.Parallel()
		malformed := []struct {
			raw    string
			secret string
		}{
			{
				raw:    "amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev&token=tok_SECRET123&name=bad\nname",
				secret: "tok_SECRET123",
			},
			{
				raw:    "amdl://wrapper/connect%ZZ?server=https%3A%2F%2Fhm.amdl.dev&ticket=ctk_SECRET456",
				secret: "ctk_SECRET456",
			},
		}
		for _, tc := range malformed {
			req, err := parseDeepLink(tc.raw)
			if err == nil || req != nil {
				t.Fatalf("parseDeepLink(%q) = (%+v, %v), want error", tc.raw, req, err)
			}
			if strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("parseDeepLink error leaked secret %q: %v", tc.secret, err)
			}
		}
	})

	t.Run("parseDownloadDeepLink strips raw query from url parse errors", func(t *testing.T) {
		t.Parallel()
		_, _, err := parseDownloadDeepLink("amdl://download%ZZ?url=https%3A%2F%2Fmusic.apple.com%2Fus%2Falbum%2Fsecret_leak_789")
		if err == nil {
			t.Fatal("parseDownloadDeepLink succeeded on malformed percent escape, want error")
		}
		if strings.Contains(err.Error(), "secret_leak_789") {
			t.Fatalf("parseDownloadDeepLink error leaked query: %v", err)
		}
	})

	t.Run("presentDeepLink never writes connect token or ticket to desktop log", func(t *testing.T) {
		t.Parallel()
		sys := newClientLogging("")
		defer sys.Close()
		a := &App{clientLogs: sys, log: sys.Logger}

		a.presentDeepLink("amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev&token=tok_SECRET123&name=bad\nname")
		a.presentDeepLink("amdl://wrapper/connect%ZZ?server=https%3A%2F%2Fhm.amdl.dev&ticket=ctk_SECRET456")

		logText := a.formatDesktopLog("")
		for _, secret := range []string{"tok_SECRET123", "ctk_SECRET456"} {
			if strings.Contains(logText, secret) {
				t.Fatalf("formatDesktopLog leaked %q:\n%s", secret, logText)
			}
		}
		if !strings.Contains(logText, "ignored invalid deep link") {
			t.Fatalf("expected invalid deep link warning in desktop log:\n%s", logText)
		}
	})
}
