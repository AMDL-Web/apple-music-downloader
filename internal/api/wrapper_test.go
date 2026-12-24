package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/config"
	"amdl/internal/logging"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

func TestWrapperStatusEndpoint(t *testing.T) {
	t.Parallel()
	fake := &fakeWrapperService{statusResult: wrapper.Status{
		Ready: true, LoggedIn: true, Regions: []string{"us"},
		Instances: []wrapper.Instance{{ID: "a", Region: "us", Name: "user@example.com"}}, Listed: true,
	}}
	server := newServer(t, Deps{Wrapper: fake})
	recorder := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/wrapper/status", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	want := `{"ready":true,"logged_in":true,"regions":["us"],"login_supported":false,"token_set":false}` + "\n"
	if recorder.Body.String() != want {
		t.Fatalf("body = %s, want %s", recorder.Body.String(), want)
	}
}

// GET /wrapper/status never carries a media-user-token, masked or not.
func TestWrapperStatusCarriesNoToken(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("A", 196) + "wxyz"
	server := newServer(t, Deps{Config: config.NewStore(config.Default()), Tokens: usertoken.NewReading(func(string) (string, error) { return token, nil }),
		Wrapper: &fakeWrapperService{statusResult: wrapper.Status{Ready: true}}})
	recorder := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/wrapper/status", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if body := recorder.Body.String(); strings.Contains(body, "wxyz") || strings.Contains(body, "media_user_token") {
		t.Fatalf("the response mentions a token: %s", body)
	}
}

func TestWrapperStatusUnavailable(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{Wrapper: &fakeWrapperService{statusErr: errors.New("offline")}})
	recorder := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/wrapper/status", "")
	assertErrorCode(t, recorder, http.StatusServiceUnavailable, "wrapper_unavailable")
}

func TestWrapperLoginResponses(t *testing.T) {
	t.Parallel()
	fake := &fakeWrapperService{}
	routes := newServer(t, Deps{Wrapper: fake}).Routes()
	tests := []struct {
		name   string
		result wrapper.LoginResult
		err    error
		status int
		code   ErrorCode
	}{
		{name: "logged in", result: wrapper.LoginResult{Status: wrapper.LoginStatusLoggedIn}, status: http.StatusOK},
		{name: "needs two step", result: wrapper.LoginResult{Status: wrapper.LoginStatusNeedsTwoStep, LoginID: "login-1"}, status: http.StatusAccepted},
		{name: "authentication failed", err: wrapper.ErrAuthenticationFailed, status: http.StatusUnauthorized, code: "authentication_failed"},
		{name: "already logged in", err: wrapper.ErrAlreadyLoggedIn, status: http.StatusConflict, code: "already_logged_in"},
		{name: "login pending", err: wrapper.ErrLoginPending, status: http.StatusConflict, code: "login_pending"},
		{name: "timeout", err: wrapper.ErrLoginTimeout, status: http.StatusGatewayTimeout, code: "upstream_timeout"},
		{name: "unsupported", err: wrapper.ErrLoginUnsupported, status: http.StatusNotImplemented, code: "login_unsupported"},
		{name: "upstream", err: errors.New("connection refused"), status: http.StatusBadGateway, code: "upstream_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake.startResult, fake.startErr = tt.result, tt.err
			fake.username, fake.password = "", ""
			recorder := requestJSON(t, routes, http.MethodPost, "/api/v1/wrapper/login", `{"username":" user ","password":" p@ss "}`)
			if tt.code != "" {
				assertErrorCode(t, recorder, tt.status, tt.code)
			} else if recorder.Code != tt.status {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, tt.status, recorder.Body.String())
			}
			// The username is trimmed; the password reaches the wrapper as
			// typed, because spaces can be part of it.
			if fake.username != "user" || fake.password != " p@ss " {
				t.Fatalf("credentials forwarded as %q %q, want %q %q", fake.username, fake.password, "user", " p@ss ")
			}
		})
	}
}

func TestWrapperEndpointsValidateRequiredFields(t *testing.T) {
	t.Parallel()
	fake := &fakeWrapperService{}
	routes := newServer(t, Deps{Wrapper: fake}).Routes()
	tests := []struct {
		name string
		path string
		body string
		code ErrorCode
	}{
		{name: "login empty username", path: "/api/v1/wrapper/login", body: `{"username":"","password":"secret"}`, code: "invalid_request"},
		{name: "login blank password", path: "/api/v1/wrapper/login", body: `{"username":"user","password":" "}`, code: "invalid_request"},
		{name: "login empty password", path: "/api/v1/wrapper/login", body: `{"username":"user","password":""}`, code: "invalid_request"},
		{name: "login bad json", path: "/api/v1/wrapper/login", body: `{`, code: "invalid_json"},
		{name: "two step blank code", path: "/api/v1/wrapper/login/login-1/2fa", body: `{"two_step_code":" "}`, code: "invalid_request"},
		{name: "logout blank username", path: "/api/v1/wrapper/logout", body: `{"username":" "}`, code: "invalid_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := requestJSON(t, routes, http.MethodPost, tt.path, tt.body)
			assertErrorCode(t, recorder, http.StatusBadRequest, tt.code)
			if fake.username != "" || fake.password != "" || fake.twoStepCode != "" {
				t.Fatalf("body %s reached the wrapper", tt.body)
			}
		})
	}
}

func TestWrapperTwoStepResponses(t *testing.T) {
	t.Parallel()
	fake := &fakeWrapperService{verifyResult: wrapper.LoginResult{Status: wrapper.LoginStatusLoggedIn}}
	routes := newServer(t, Deps{Wrapper: fake}).Routes()
	tests := []struct {
		name   string
		err    error
		status int
		code   ErrorCode
	}{
		{name: "success", status: http.StatusOK},
		{name: "failed", err: wrapper.ErrAuthenticationFailed, status: http.StatusUnauthorized, code: "authentication_failed"},
		{name: "not found", err: wrapper.ErrLoginSessionNotFound, status: http.StatusNotFound, code: "login_not_found"},
		{name: "busy", err: wrapper.ErrLoginSessionBusy, status: http.StatusConflict, code: "login_pending"},
		{name: "timeout", err: wrapper.ErrLoginTimeout, status: http.StatusGatewayTimeout, code: "upstream_timeout"},
		{name: "upstream", err: errors.New("stream failed"), status: http.StatusBadGateway, code: "upstream_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake.verifyErr = tt.err
			fake.loginID, fake.twoStepCode = "", ""
			recorder := requestJSON(t, routes, http.MethodPost, "/api/v1/wrapper/login/login-1/2fa", `{"two_step_code":" 123456 "}`)
			if tt.code != "" {
				assertErrorCode(t, recorder, tt.status, tt.code)
			} else if recorder.Code != tt.status {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, tt.status, recorder.Body.String())
			}
			if fake.loginID != "login-1" || fake.twoStepCode != "123456" {
				t.Fatalf("unexpected verification input: %q %q", fake.loginID, fake.twoStepCode)
			}
		})
	}
}

func TestWrapperLogoutResponses(t *testing.T) {
	t.Parallel()
	fake := &fakeWrapperService{}
	routes := newServer(t, Deps{Wrapper: fake}).Routes()
	tests := []struct {
		name   string
		err    error
		status int
		code   ErrorCode
	}{
		{name: "success", status: http.StatusOK},
		{name: "not found", err: wrapper.ErrAccountNotFound, status: http.StatusNotFound, code: "account_not_found"},
		{name: "unsupported", err: wrapper.ErrLoginUnsupported, status: http.StatusNotImplemented, code: "login_unsupported"},
		{name: "upstream", err: errors.New("unavailable"), status: http.StatusBadGateway, code: "upstream_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake.logoutErr = tt.err
			fake.username = ""
			recorder := requestJSON(t, routes, http.MethodPost, "/api/v1/wrapper/logout", `{"username":" user "}`)
			if tt.code != "" {
				assertErrorCode(t, recorder, tt.status, tt.code)
			} else if recorder.Code != tt.status {
				t.Fatalf("status = %d, want %d", recorder.Code, tt.status)
			}
			if fake.username != "user" {
				t.Fatalf("username = %q", fake.username)
			}
		})
	}
}

func TestWrapperLoginAndTwoStepFailuresEmitSanitizedWarnLogs(t *testing.T) {
	t.Parallel()
	logCfg := config.Default().Logging
	logCfg.Level = "info"
	logCfg.Console = false
	logCfg.BufferSize = 64
	logSys, err := logging.New(logCfg)
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	defer func() { _ = logSys.Close() }()

	fake := &fakeWrapperService{
		startErr:  fmt.Errorf("%w: amcore: authentication failed: auth: store authentication rejected for jamshbk@icloud.com: failure -5000, errorCode -22406", wrapper.ErrAuthenticationFailed),
		verifyErr: fmt.Errorf("%w: amcore: authentication failed: auth: store login verification code rejected", wrapper.ErrAuthenticationFailed),
	}
	routes := newServer(t, Deps{Wrapper: fake, Logger: logSys.Logger, Logging: logSys}).Routes()

	const rawEmail = "jamshbk@icloud.com"
	const secretPass = "TopSecretPass!42"
	const secretCode = "654321"

	rec := requestJSON(t, routes, http.MethodPost, "/api/v1/wrapper/login",
		fmt.Sprintf(`{"username":%q,"password":%q}`, rawEmail, secretPass))
	assertErrorCode(t, rec, http.StatusUnauthorized, CodeAuthenticationFailed)

	rec2 := requestJSON(t, routes, http.MethodPost, "/api/v1/wrapper/login/"+rawEmail+"/2fa",
		fmt.Sprintf(`{"two_step_code":%q}`, secretCode))
	assertErrorCode(t, rec2, http.StatusUnauthorized, CodeAuthenticationFailed)

	// Failures must be recorded at warn level so default logging.level=info
	// surfaces them in the live log store and protects them in Flight.Errors.
	entries := logSys.Store.List(logging.Filter{Levels: []string{"warn"}, Limit: 10}).Entries
	var loginEntry, twoFAEntry *logging.Entry
	for i := range entries {
		switch entries[i].Message {
		case "wrapper login failed":
			loginEntry = &entries[i]
		case "wrapper 2fa failed":
			twoFAEntry = &entries[i]
		}
	}
	if loginEntry == nil {
		t.Fatalf("expected warn log for wrapper login failed at level=info; got %#v", entries)
	}
	if got := loginEntry.Attributes["account"]; got != "j***@icloud.com" {
		t.Errorf("login account attr = %#v, want j***@icloud.com", got)
	}
	if got := loginEntry.Attributes["code"]; got != string(CodeAuthenticationFailed) {
		t.Errorf("login code attr = %#v, want %q", got, CodeAuthenticationFailed)
	}
	if got := loginEntry.Attributes["status"]; got != int64(http.StatusUnauthorized) {
		t.Errorf("login status attr = %#v, want %d", got, http.StatusUnauthorized)
	}
	errAttr, _ := loginEntry.Attributes["error"].(string)
	if !strings.Contains(errAttr, "errorCode -22406") || !strings.Contains(errAttr, "j***@icloud.com") {
		t.Errorf("login error attr = %q, want redacted detail with errorCode -22406", errAttr)
	}

	if twoFAEntry == nil {
		t.Fatalf("expected warn log for wrapper 2fa failed at level=info; got %#v", entries)
	}
	if got := twoFAEntry.Attributes["login_id"]; got != "j***@icloud.com" {
		t.Errorf("2fa login_id attr = %#v, want j***@icloud.com", got)
	}
	if got := twoFAEntry.Attributes["code"]; got != string(CodeAuthenticationFailed) {
		t.Errorf("2fa code attr = %#v, want %q", got, CodeAuthenticationFailed)
	}

	// Ensure neither live store nor flight recorder leaked raw email, password, or 2FA code.
	for _, entry := range logSys.Flight.Snapshot(logging.Filter{}) {
		line := logging.FormatTextLine(entry)
		for _, secret := range []string{rawEmail, secretPass, secretCode} {
			if strings.Contains(line, secret) {
				t.Errorf("flight log leaked %q: %s", secret, line)
			}
		}
	}
}

type configurableTestWrapper struct {
	*fakeWrapperService
	configured int
	lastCfg    config.WrapperConfig
}

func (f *configurableTestWrapper) ConfigureRemote(cfg config.WrapperConfig) error {
	f.configured++
	f.lastCfg = cfg
	return nil
}
func (f *configurableTestWrapper) TokenSet() bool { return false }

func TestAccountChangesOnlyRetireTheirOwnPass(t *testing.T) {
	t.Parallel()
	b := amcore.AccountID("b@example.com")
	for _, tt := range []struct{ name, method, path, body string }{
		{"login", "POST", "/api/v1/wrapper/login", `{"username":"b@example.com","password":"dummy"}`},
		{"two step", "POST", "/api/v1/wrapper/login/" + b + "/2fa", `{"two_step_code":"123456"}`},
		{"logout id", "POST", "/api/v1/wrapper/logout", `{"account_id":"` + b + `"}`},
		{"logout name", "POST", "/api/v1/wrapper/logout", `{"username":"B@example.com"}`},
		{"delete", "DELETE", "/api/v1/accounts/" + b, ""},
		{"unchanged config", "POST", "/api/v1/config/reload", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := wrapper.LoginResult{Status: wrapper.LoginStatusLoggedIn, LoginID: b}
			fake := &configurableTestWrapper{fakeWrapperService: &fakeWrapperService{startResult: result, verifyResult: result, statusResult: wrapper.Status{
				Ready: true, Listed: true, LoginSupported: true, Instances: []wrapper.Instance{{ID: "a", Region: "jp", Ready: true}, {ID: b, Name: "b@example.com", Region: "us", Ready: true}},
			}}}
			p := usertoken.NewReading(func(id string) (string, error) { return strings.Repeat("A", 32) + id, nil })
			defer p.Close()
			s := newServer(t, Deps{Wrapper: fake, Tokens: p, LibrarySync: &fakeLibrarySync{}})
			s.syncAccountsNow(t.Context())
			first, second := p.BeginPass(t.Context(), "a"), p.BeginPass(t.Context(), b)
			if first == nil || second == nil {
				t.Fatal("missing initial passes")
			}
			r := requestJSON(t, s.Routes(), tt.method, tt.path, tt.body)
			if r.Code != http.StatusOK {
				t.Fatalf("%s: status %d", tt.name, r.Code)
			}
			if !first.Current() || second.Current() != (tt.name == "unchanged config") || fake.configured != 0 {
				t.Fatalf("passes still current: A=%v B=%v, remote changes=%d", first.Current(), second.Current(), fake.configured)
			}
		})
	}
}

func TestUnlimitedRemoteWrapperInitializesRateLimitToZeroOnce(t *testing.T) {
	t.Parallel()

	t.Run("unlimited tier initializes default 5 to 0 once and preserves later manual edit", func(t *testing.T) {
		t.Parallel()
		fake := &configurableTestWrapper{fakeWrapperService: &fakeWrapperService{
			statusResult: wrapper.Status{
				Ready: true, LoggedIn: true, Regions: []string{"jp"},
				Remote: &wrapper.RemoteStatus{
					Configured: true, Active: true, Ready: true,
					Address: "https://hm.amdl.dev", Regions: []string{"jp"},
					Limits: &wrapper.RemoteLimits{
						MaxConcurrency: 64,
						Tier:           "unlimited",
						EffectiveRPS:   5,
					},
				},
			},
		}}
		s := newServer(t, Deps{Wrapper: fake})
		routes := s.Routes()

		// 1. Add remote wrapper without specifying max_requests_per_second (stays at legacy default 5).
		r := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"enabled":true,"address":"https://hm.amdl.dev","token":"tok_unlim"}}`)
		if r.Code != http.StatusOK {
			t.Fatalf("PUT /config status = %d: %s", r.Code, r.Body.String())
		}
		if got := s.currentConfig().Wrapper.MaxRequestsPerSecond; got != 5 {
			t.Fatalf("before /status, max_requests_per_second = %d, want 5", got)
		}

		// 2. First ready /status reports tier="unlimited" -> initializes max_requests_per_second to 0.
		sr := requestJSON(t, routes, http.MethodGet, "/api/v1/wrapper/status", "")
		if sr.Code != http.StatusOK {
			t.Fatalf("GET /wrapper/status = %d: %s", sr.Code, sr.Body.String())
		}
		var statusBody struct {
			Remote *struct {
				Limits *struct {
					EffectiveRPS float64 `json:"effective_requests_per_second"`
				} `json:"limits"`
			} `json:"remote"`
		}
		if err := json.Unmarshal(sr.Body.Bytes(), &statusBody); err != nil {
			t.Fatal(err)
		}
		if statusBody.Remote == nil || statusBody.Remote.Limits == nil || statusBody.Remote.Limits.EffectiveRPS != 0 {
			t.Fatalf("expected status effective_requests_per_second=0 after unlimited init, got %s", sr.Body.String())
		}
		if got := s.currentConfig().Wrapper.MaxRequestsPerSecond; got != 0 {
			t.Fatalf("after unlimited /status, max_requests_per_second = %d, want 0", got)
		}
		if fake.lastCfg.MaxRequestsPerSecond != 0 {
			t.Fatalf("ConfigureRemote lastCfg.MaxRequestsPerSecond = %d, want 0", fake.lastCfg.MaxRequestsPerSecond)
		}

		// 3. Subsequent explicit user edit back to 5 is respected and never overwritten by later /status polls.
		r = requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"max_requests_per_second":5}}`)
		if r.Code != http.StatusOK {
			t.Fatalf("PUT manual rate status = %d: %s", r.Code, r.Body.String())
		}
		sr = requestJSON(t, routes, http.MethodGet, "/api/v1/wrapper/status", "")
		if sr.Code != http.StatusOK {
			t.Fatalf("second GET /wrapper/status = %d", sr.Code)
		}
		if got := s.currentConfig().Wrapper.MaxRequestsPerSecond; got != 5 {
			t.Fatalf("after manual edit to 5, max_requests_per_second = %d, want 5", got)
		}
	})

	t.Run("legacy wrapper-lite without limits keeps default 5", func(t *testing.T) {
		t.Parallel()
		fake := &configurableTestWrapper{fakeWrapperService: &fakeWrapperService{
			statusResult: wrapper.Status{
				Ready: true, LoggedIn: true, Regions: []string{"jp"},
				Remote: &wrapper.RemoteStatus{
					Configured: true, Active: true, Ready: true,
					Address: "https://legacy.example.com", Regions: []string{"jp"},
				},
			},
		}}
		s := newServer(t, Deps{Wrapper: fake})
		routes := s.Routes()

		r := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"enabled":true,"address":"https://legacy.example.com","token":"tok_old"}}`)
		if r.Code != http.StatusOK {
			t.Fatalf("PUT /config status = %d", r.Code)
		}
		if sr := requestJSON(t, routes, http.MethodGet, "/api/v1/wrapper/status", ""); sr.Code != http.StatusOK {
			t.Fatalf("GET /wrapper/status = %d", sr.Code)
		}
		if got := s.currentConfig().Wrapper.MaxRequestsPerSecond; got != 5 {
			t.Fatalf("legacy wrapper-lite max_requests_per_second = %d, want 5", got)
		}
	})

	t.Run("explicit max_requests_per_second on add is not overwritten for unlimited tier", func(t *testing.T) {
		t.Parallel()
		fake := &configurableTestWrapper{fakeWrapperService: &fakeWrapperService{
			statusResult: wrapper.Status{
				Ready: true, LoggedIn: true, Regions: []string{"jp"},
				Remote: &wrapper.RemoteStatus{
					Configured: true, Active: true, Ready: true,
					Address: "https://hm.amdl.dev", Regions: []string{"jp"},
					Limits: &wrapper.RemoteLimits{
						MaxConcurrency: 64,
						Tier:           "unlimited",
						EffectiveRPS:   5,
					},
				},
			},
		}}
		s := newServer(t, Deps{Wrapper: fake})
		routes := s.Routes()

		r := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"enabled":true,"address":"https://hm.amdl.dev","token":"tok_unlim","max_requests_per_second":5}}`)
		if r.Code != http.StatusOK {
			t.Fatalf("PUT /config status = %d", r.Code)
		}
		if sr := requestJSON(t, routes, http.MethodGet, "/api/v1/wrapper/status", ""); sr.Code != http.StatusOK {
			t.Fatalf("GET /wrapper/status = %d", sr.Code)
		}
		if got := s.currentConfig().Wrapper.MaxRequestsPerSecond; got != 5 {
			t.Fatalf("explicit max_requests_per_second = %d, want 5", got)
		}
	})
}
