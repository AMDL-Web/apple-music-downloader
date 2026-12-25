package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestWrapperConnectDialogNoNetworkBeforeConfirmAndTicketRedeemFlow(t *testing.T) {
	ui.TakeTurn(t)
	setTestLocale(t, "en")

	var (
		putCalls    atomic.Int32
		putDone     = make(chan struct{}, 4)
		savedAddr   string
		savedToken  string
		savedEnable any
		redeemCalls atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			putCalls.Add(1)
			var body map[string]map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if wp := body["wrapper"]; wp != nil {
				savedAddr, _ = wp["address"].(string)
				savedToken, _ = wp["token"].(string)
				savedEnable = wp["enabled"]
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config": map[string]any{
					"wrapper": map[string]any{
						"enabled":                 true,
						"address":                 savedAddr,
						"token":                   "...",
						"max_requests_per_second": 5,
					},
				},
				"persisted": true,
			})
			select {
			case putDone <- struct{}{}:
			default:
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/wrapper/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ready": true, "logged_in": true, "regions": []string{"jp", "us"}, "login_supported": true,
				"remote": map[string]any{
					"configured": true, "active": true, "ready": true,
					"address": savedAddr, "regions": []string{"jp", "us"},
					"limits": map[string]any{
						"max_concurrency":               8,
						"max_requests_per_second":       10,
						"effective_requests_per_second": 5,
						"tier":                          "user",
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	cl, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	postCh := make(chan func(), 32)
	drainPosts := func() {
		for {
			select {
			case fn := <-postCh:
				fn()
			default:
				return
			}
		}
	}
	st := store.New(func(fn func()) { postCh <- fn }, nil)
	st.Connect(cl)
	defer st.Close()
	st.Server.Wrapper = &client.WrapperStatus{
		Ready: true, LoggedIn: true, Regions: []string{"jp"},
		Remote: &client.RemoteWrapperStatus{
			Configured: true, Active: true, Ready: true,
			Address: "https://old.example.com",
			Regions: []string{"jp"},
		},
	}

	act := &fakeActions{
		redeemTicketFn: func(server, ticket string, done func(WrapperRedeemResult)) {
			redeemCalls.Add(1)
			if server != "https://hm.amdl.dev" || ticket != "ctk_once" {
				t.Errorf("unexpected redeem args: server=%q ticket=%q", server, ticket)
			}
			done(WrapperRedeemResult{
				Address: "https://hm.amdl.dev",
				Token:   "hm_live_token",
				Name:    "Hiro Manager Relay",
				Tier:    "user",
			})
		},
	}

	a := &App{
		Store:        st,
		Act:          act,
		Settings:     mode.Settings{Mode: mode.Standalone},
		NoMotion:     true,
		FlatBackdrop: true,
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	// 1. Open dialog: must show authoritative host + replacement warning, ZERO network calls.
	a.OpenWrapperConnect(WrapperConnectRequest{
		Server: "https://hm.amdl.dev",
		Host:   "hm.amdl.dev",
		Ticket: "ctk_once",
		Name:   "Hiro Manager Relay",
	})
	tt.Frame()

	if redeemCalls.Load() != 0 || putCalls.Load() != 0 {
		t.Fatalf("network I/O happened before user confirmation: redeem=%d put=%d", redeemCalls.Load(), putCalls.Load())
	}
	if _, ok := tt.Find("hm.amdl.dev"); !ok {
		t.Fatal("dialog did not display authoritative hostname hm.amdl.dev")
	}
	if _, ok := tt.Find(locales.WrapperConnectReplaceWarning("old.example.com")); !ok {
		t.Fatal("dialog did not display existing remote wrapper replacement warning")
	}

	// 2. Clicking Cancel closes dialog with zero network calls.
	a.CloseWrapperConnect()
	tt.Frame()
	if redeemCalls.Load() != 0 || putCalls.Load() != 0 {
		t.Fatalf("cancel triggered network I/O: redeem=%d put=%d", redeemCalls.Load(), putCalls.Load())
	}

	// 3. Re-open while backend is starting: Confirm must NOT burn the ticket.
	act.starting = true
	a.OpenWrapperConnect(WrapperConnectRequest{
		Server: "https://hm.amdl.dev",
		Host:   "hm.amdl.dev",
		Ticket: "ctk_once",
	})
	tt.Frame()
	a.confirmWrapperConnect()
	if redeemCalls.Load() != 0 {
		t.Fatal("burned one-time ticket while backend was still starting")
	}

	// 4. Backend ready: Confirm redeems ticket, persists confirmed server + token, clears setup flags.
	act.starting = false
	a.su.forceSignIn = true
	a.su.remoteWrapperMode = true
	a.confirmWrapperConnect()

	// Wait deterministically for the async PUT /api/v1/config goroutine to post back to the UI thread.
	select {
	case <-putDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ticket connect PUT /api/v1/config")
	}
	for a.wrapperConnect != nil && a.wrapperConnect.open {
		select {
		case fn := <-postCh:
			fn()
			drainPosts()
			tt.Frame()
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for ticket connect callback on UI thread")
		}
	}
	if redeemCalls.Load() != 1 || putCalls.Load() != 1 {
		t.Fatalf("expected 1 redeem and 1 config PUT, got redeem=%d put=%d", redeemCalls.Load(), putCalls.Load())
	}
	if savedAddr != "https://hm.amdl.dev" || savedToken != "hm_live_token" || savedEnable != true {
		t.Fatalf("saved config = (%q, %q, %v), want (https://hm.amdl.dev, hm_live_token, true)", savedAddr, savedToken, savedEnable)
	}
	if a.su.forceSignIn || a.su.remoteWrapperMode {
		t.Fatal("expected setup forceSignIn/remoteWrapperMode to reset after connect")
	}

	// 5. Direct token mode saves directly without calling RedeemWrapperTicket.
	a.OpenWrapperConnect(WrapperConnectRequest{
		Server: "https://relay.example.com",
		Host:   "relay.example.com",
		Token:  "direct_tok_456",
	})
	tt.Frame()
	a.confirmWrapperConnect()
	select {
	case <-putDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for direct token PUT /api/v1/config")
	}
	for a.wrapperConnect != nil && a.wrapperConnect.open {
		select {
		case fn := <-postCh:
			fn()
			drainPosts()
			tt.Frame()
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for direct token callback on UI thread")
		}
	}
	if redeemCalls.Load() != 1 || putCalls.Load() != 2 {
		t.Fatalf("direct mode: redeem=%d put=%d, want 1 and 2", redeemCalls.Load(), putCalls.Load())
	}
	if savedAddr != "https://relay.example.com" || savedToken != "direct_tok_456" {
		t.Fatalf("direct saved = (%q, %q), want (https://relay.example.com, direct_tok_456)", savedAddr, savedToken)
	}
}

func TestWrapperConnectDialogExpiredTicketErrorMapsAndDisablesRetry(t *testing.T) {
	ui.TakeTurn(t)
	setTestLocale(t, "en")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	cl, _ := client.New(srv.URL)
	thread := testkit.NewThread(t)
	st := store.New(thread.Post, nil)
	st.Connect(cl)
	defer st.Close()

	act := &fakeActions{
		redeemTicketFn: func(_, _ string, done func(WrapperRedeemResult)) {
			done(WrapperRedeemResult{HTTPStatus: http.StatusGone, Err: "ticket expired"})
		},
	}
	a := &App{Store: st, Act: act, Settings: mode.Settings{Mode: mode.Standalone}, NoMotion: true, FlatBackdrop: true}
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	a.OpenWrapperConnect(WrapperConnectRequest{
		Server: "https://hm.amdl.dev",
		Host:   "hm.amdl.dev",
		Ticket: "ctk_expired",
	})
	tt.Frame()
	a.confirmWrapperConnect()
	tt.Frame()

	if a.wrapperConnect == nil || !a.wrapperConnect.open || !a.wrapperConnect.ticketBurned {
		t.Fatalf("expected dialog open with ticketBurned=true, got %+v", a.wrapperConnect)
	}
	if a.wrapperConnect.errMsg != locales.WrapperConnectErrExpired() {
		t.Fatalf("errMsg = %q, want %q", a.wrapperConnect.errMsg, locales.WrapperConnectErrExpired())
	}
}

func TestWrapperConnectDialogUnlimitedTierSetsRateLimitZero(t *testing.T) {
	ui.TakeTurn(t)
	setTestLocale(t, "en")

	var (
		putDone      = make(chan struct{}, 2)
		savedMaxRPS  any
		hadMaxRPSKey bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			var body map[string]map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if wp := body["wrapper"]; wp != nil {
				savedMaxRPS, hadMaxRPSKey = wp["max_requests_per_second"]
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config": map[string]any{
					"wrapper": map[string]any{
						"enabled":                 true,
						"address":                 "https://hm.amdl.dev",
						"token":                   "...",
						"max_requests_per_second": 0,
					},
				},
				"persisted": true,
			})
			select {
			case putDone <- struct{}{}:
			default:
			}
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	cl, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	postCh := make(chan func(), 32)
	drainPosts := func() {
		for {
			select {
			case fn := <-postCh:
				fn()
			default:
				return
			}
		}
	}
	st := store.New(func(fn func()) { postCh <- fn }, nil)
	st.Connect(cl)
	defer st.Close()

	act := &fakeActions{
		redeemTicketFn: func(_, _ string, done func(WrapperRedeemResult)) {
			done(WrapperRedeemResult{
				Address:      "https://hm.amdl.dev",
				Token:        "hm_unlimited_tok",
				Tier:         "unlimited",
				ServerMaxRPS: 0,
			})
		},
	}
	a := &App{Store: st, Act: act, Settings: mode.Settings{Mode: mode.Standalone}, NoMotion: true, FlatBackdrop: true}
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	a.OpenWrapperConnect(WrapperConnectRequest{
		Server: "https://hm.amdl.dev",
		Host:   "hm.amdl.dev",
		Ticket: "ctk_unlim",
	})
	tt.Frame()
	a.confirmWrapperConnect()

	select {
	case <-putDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unlimited connect PUT /api/v1/config")
	}
	for a.wrapperConnect != nil && a.wrapperConnect.open {
		select {
		case fn := <-postCh:
			fn()
			drainPosts()
			tt.Frame()
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for unlimited connect callback")
		}
	}
	if !hadMaxRPSKey || savedMaxRPS != float64(0) {
		t.Fatalf("unlimited redeem PUT wrapper.max_requests_per_second = (%v, present=%v), want (0, true)", savedMaxRPS, hadMaxRPSKey)
	}
}

func TestRemoteWrapperLimitsInputDisabledAndCopySingleLineAllLocales(t *testing.T) {
	ui.TakeTurn(t)

	for _, loc := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			st := store.New(func(fn func()) { fn() }, nil)
			st.Server.Wrapper = &client.WrapperStatus{
				Ready: true, LoggedIn: true, Regions: []string{"jp"},
				Remote: &client.RemoteWrapperStatus{
					Configured: true, Active: true, Ready: true,
					Address: "https://hm.amdl.dev",
					Regions: []string{"jp"},
					Limits: &client.RemoteLimits{
						MaxConcurrency:       8,
						MaxRequestsPerSecond: 10,
						EffectiveRPS:         10,
						Tier:                 "user",
					},
				},
			}
			a := &App{Store: st}

			var rateField *configField
			for i := range configFields {
				if configFields[i].key == "wrapper.max_requests_per_second" {
					rateField = &configFields[i]
					break
				}
			}
			if rateField == nil {
				t.Fatal("wrapper.max_requests_per_second field missing")
			}
			if got := a.remoteServerMaxRPS(); got != 10 {
				t.Errorf("[%s] remoteServerMaxRPS() = %v, want 10", loc, got)
			}
			if !a.fieldOff(rateField) {
				t.Errorf("[%s] expected wrapper.max_requests_per_second disabled when server advertises maxRequestsPerSecond", loc)
			}
			// When server omits maxRequestsPerSecond (e.g. unlimited tier), field stays editable.
			st.Server.Wrapper.Remote.Limits.MaxRequestsPerSecond = 0
			if a.fieldOff(rateField) {
				t.Errorf("[%s] expected wrapper.max_requests_per_second editable when server omits maxRequestsPerSecond", loc)
			}

			// Verify all new explanatory strings stay single-line inside dialog widths.
			sample := "Ag"
			if locales.IsCJK(loc) {
				sample = "中文"
			}
			var refEl ui.Element
			mtt := stillTester(func() {
				refEl = ui.Text(sample).Style(style.FontSize(12.5), style.LineHeight(1.45))
			}, 400, 80)
			mtt.SetLocale(loc)
			mtt.Frame()
			singleH := refEl.LayoutBounds().H
			mtt.Close()

			cases := []struct {
				name  string
				text  string
				width float32
			}{
				{"rate-limit-server-managed", locales.FieldWrapperRateLimitServerManaged(), 420},
				{"connect-body", locales.WrapperConnectBody(), 412},
				{"connect-replace", locales.WrapperConnectReplaceWarning("old.example.com"), 380},
				{"connect-update", locales.WrapperConnectUpdateWarning("hm.amdl.dev"), 380},
				{"connect-expired", locales.WrapperConnectErrExpired(), 412},
				{"connect-forbidden", locales.WrapperConnectErrForbidden(), 412},
				{"connect-ratelimit", locales.WrapperConnectErrRateLimited(), 412},
				{"connect-badreq", locales.WrapperConnectErrBadRequest(), 412},
			}
			for _, tc := range cases {
				var el ui.Element
				tt := stillTester(func() {
					ui.Box().Style(style.Width(tc.width)).Children(func() {
						el = ui.Text(tc.text).Style(style.FontSize(12.5), style.LineHeight(1.45))
					})
				}, 520, 120)
				tt.SetLocale(loc)
				tt.Frame()
				h := el.LayoutBounds().H
				tt.Close()
				if h > singleH*1.45 {
					t.Errorf("[%s] %s wrapped onto multiple lines (h=%.1f, single=%.1f, w=%.0f): %q", loc, tc.name, h, singleH, tc.width, tc.text)
				}
			}
		})
	}
}
