package app

import (
	"testing"
)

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
	const raw = "amdl://wrapper/connect?server=https%3A%2F%2Fhm.amdl.dev&ticket=ctk_cold"
	a.handleOpenURL(raw)
	if a.pendingDeepLink != raw {
		t.Fatalf("pendingDeepLink = %q, want %q", a.pendingDeepLink, raw)
	}
	// Draining marks readyDone and clears pendingDeepLink without panic even if view is nil.
	a.drainPendingDeepLink()
	if !a.readyDone || a.pendingDeepLink != "" {
		t.Fatalf("after drain: readyDone=%v pending=%q", a.readyDone, a.pendingDeepLink)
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
