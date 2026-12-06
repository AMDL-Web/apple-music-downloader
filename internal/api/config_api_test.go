package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"amdl/internal/config"
	"amdl/internal/logging"
)

// GET /config answers every runtime key of the default config (restart keys
// included) and none of the file-only sections (server, database, tools),
// with persisted false: an in-memory store writes nothing back. The golden
// body pins every key and default; a changed default shows up in its diff.
func TestGetConfigReturnsEditableFields(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{Config: config.NewStore(config.Default())})
	recorder := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/config", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	assertGolden(t, "config_default", recorder.Body.Bytes())
}

func TestUpdateConfigMergesAndTakesEffect(t *testing.T) {
	t.Parallel()
	store := config.NewStore(config.Default())
	server := newServer(t, Deps{Config: store})

	recorder := requestJSON(t, server.Routes(), http.MethodPut, "/api/v1/config",
		`{"download":{"embed_lyrics":false,"cover_format":"png"},"simulate":{"enabled":true,"min_speed_kbps":10,"max_speed_kbps":20},"catalog":{"album_track_url_mode":"album"}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	// The response echoes the editable view only, never the file-only keys.
	if strings.Contains(recorder.Body.String(), `"server"`) || strings.Contains(recorder.Body.String(), `"ffmpeg"`) {
		t.Fatalf("update response leaks file-only fields: %s", recorder.Body.String())
	}

	got := store.Get()
	if got.Download.EmbedLyrics || got.Download.CoverFormat != "png" || !got.Simulate.Enabled {
		t.Fatalf("update not applied to store: %+v %+v", got.Download, got.Simulate)
	}
	if got.Catalog.AlbumTrackURLMode != "album" {
		t.Fatalf("catalog.album_track_url_mode not applied to store: %+v", got.Catalog)
	}
	// Merge semantics: fields absent from the body keep their current values.
	base := config.Default()
	if got.Download.LibraryPathFormat != base.Download.LibraryPathFormat || got.Server.Listen != base.Server.Listen {
		t.Fatalf("omitted fields changed: %+v", got)
	}
}

func TestConfigResponsesHideTheWrapperToken(t *testing.T) {
	t.Parallel()
	const token = "wrapper-static-token-9f3c"
	cfg := config.Default()
	cfg.Wrapper.Token = token
	store := config.NewStore(cfg)
	routes := newServer(t, Deps{Config: store}).Routes()
	tokenIn := func(body string) string {
		t.Helper()
		var resp struct {
			Config struct {
				Wrapper struct {
					Token string `json:"token"`
				} `json:"wrapper"`
			} `json:"config"`
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		if strings.Contains(body, "static-token") || strings.Contains(body, "9f3c") {
			t.Fatalf("response carries the token: %s", body)
		}
		return resp.Config.Wrapper.Token
	}
	if got := tokenIn(requestJSON(t, routes, http.MethodGet, "/api/v1/config", "").Body.String()); got != "..." {
		t.Fatalf("GET wrapper.token = %q, want ...", got)
	}
	put := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"token":"..."}}`)
	if put.Code != http.StatusOK || tokenIn(put.Body.String()) != "..." || store.Get().Wrapper.Token != token {
		t.Fatalf("writing back the hidden form: %d %s", put.Code, put.Body.String())
	}
	if bad := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"token":"two words"}}`); bad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a token with a space: %d %s", bad.Code, bad.Body.String())
	}
	set := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"token":"next-token"}}`)
	if set.Code != http.StatusOK || store.Get().Wrapper.Token != "next-token" || len(set.Body.String()) == 0 {
		t.Fatalf("setting a token: %d %s", set.Code, set.Body.String())
	}
	if pending := store.PendingRestart(store.Saved()); len(pending) != 0 {
		t.Fatalf("wrapper.token waits for a restart: %v", pending)
	}
	cleared := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"token":""}}`)
	if cleared.Code != http.StatusOK || tokenIn(cleared.Body.String()) != "" || store.Get().Wrapper.Token != "" {
		t.Fatalf("clearing the token: %d %s", cleared.Code, cleared.Body.String())
	}
}

func TestConfigResponsesRedactCatalogProxyCredentials(t *testing.T) {
	t.Parallel()
	const authProxy = "socks5://alice:proxy-secret-8a2b@127.0.0.1:40000"
	const redacted = "socks5://alice:...@127.0.0.1:40000"
	cfg := config.Default()
	cfg.Catalog.Proxy = authProxy
	store := config.NewStore(cfg)
	routes := newServer(t, Deps{Config: store}).Routes()
	proxyIn := func(body string) string {
		t.Helper()
		var resp struct {
			Config struct {
				Catalog struct {
					Proxy string `json:"proxy"`
				} `json:"catalog"`
			} `json:"config"`
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		if strings.Contains(body, "proxy-secret-8a2b") {
			t.Fatalf("response leaks proxy password: %s", body)
		}
		return resp.Config.Catalog.Proxy
	}
	if got := proxyIn(requestJSON(t, routes, http.MethodGet, "/api/v1/config", "").Body.String()); got != redacted {
		t.Fatalf("GET catalog.proxy = %q, want %q", got, redacted)
	}
	// Sending back the redacted URL preserves the saved credentials.
	put := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"catalog":{"proxy":"`+redacted+`"}}`)
	if put.Code != http.StatusOK || proxyIn(put.Body.String()) != redacted || store.Get().Catalog.Proxy != authProxy {
		t.Fatalf("writing back redacted proxy: %d %s (saved=%q)", put.Code, put.Body.String(), store.Get().Catalog.Proxy)
	}
	// Unauthenticated proxy URLs (the common WARP case) pass through verbatim and apply without restart.
	plain := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"catalog":{"proxy":"socks5://warp:1080"}}`)
	if plain.Code != http.StatusOK || proxyIn(plain.Body.String()) != "socks5://warp:1080" || store.Get().Catalog.Proxy != "socks5://warp:1080" {
		t.Fatalf("setting plain proxy: %d %s", plain.Code, plain.Body.String())
	}
	if pending := store.PendingRestart(store.Saved()); len(pending) != 0 {
		t.Fatalf("catalog.proxy waits for a restart: %v", pending)
	}
	// Invalid proxy URL is rejected without leaking embedded password.
	bad := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"catalog":{"proxy":"ftp://bob:leaked-pass@127.0.0.1:1080"}}`)
	if bad.Code != http.StatusUnprocessableEntity || strings.Contains(bad.Body.String(), "leaked-pass") {
		t.Fatalf("invalid proxy response: %d %s", bad.Code, bad.Body.String())
	}
	// Clearing the proxy works cleanly.
	cleared := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"catalog":{"proxy":""}}`)
	if cleared.Code != http.StatusOK || proxyIn(cleared.Body.String()) != "" || store.Get().Catalog.Proxy != "" {
		t.Fatalf("clearing proxy: %d %s", cleared.Code, cleared.Body.String())
	}
}

func TestUpdateConfigAppliesLoggingLevel(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Logging.Console = false
	system, err := logging.New(cfg.Logging)
	if err != nil {
		t.Fatal(err)
	}
	store := config.NewStore(cfg)
	server := newServer(t, Deps{Config: store, Logger: system.Logger, Logging: system})

	system.Logger.Debug("before-level-change")
	recorder := requestJSON(t, server.Routes(), http.MethodPut, "/api/v1/config", `{"logging":{"level":"debug","access_log":false}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	system.Logger.Debug("after-level-change")
	page := system.Store.List(logging.Filter{Query: "level-change", Limit: 10})
	if len(page.Entries) != 1 || page.Entries[0].Message != "after-level-change" {
		t.Fatalf("runtime level entries = %#v", page.Entries)
	}
	if got := store.Get().Logging; got.Level != "debug" || got.AccessLog {
		t.Fatalf("runtime logging config = %+v", got)
	}
}

// writeConfigFile writes cfg as the config file at path, the way a user's
// editor would leave it.
func writeConfigFile(t *testing.T, path string, cfg config.Config) {
	t.Helper()
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReloadConfigAppliesManualFileEdits(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	base := config.Default()
	writeConfigFile(t, path, base)
	server := newServer(t, Deps{Config: config.NewFileStore(base, path)})

	// Edit the file behind the running store, as a user would with an editor.
	edited := base
	edited.Download.CoverFormat = "png"
	edited.Catalog.AlbumTrackURLMode = "album"
	writeConfigFile(t, path, edited)

	// GET is a pure read of the snapshot: it does not pick the edit up.
	recorder := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/config", "")
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"cover_format":"jpg"`) {
		t.Fatalf("GET before reload = %d %s, want the old snapshot (cover_format jpg)", recorder.Code, recorder.Body.String())
	}

	recorder = requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/config/reload", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `"cover_format":"png"`) || !strings.Contains(recorder.Body.String(), `"album_track_url_mode":"album"`) {
		t.Fatalf("reload did not pick up the manual file edit: %s", recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "reload_error") {
		t.Fatalf("unexpected reload_error: %s", recorder.Body.String())
	}
	if got := server.cfg.Get(); got.Download.CoverFormat != "png" || got.Catalog.AlbumTrackURLMode != "album" {
		t.Fatalf("store snapshot not refreshed: %+v", got.Catalog)
	}

	// A broken file (an edit in progress) keeps the last good snapshot; the
	// reload still answers 200 and reload_error says why.
	if err := os.WriteFile(path, []byte("download: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder = requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/config/reload", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var resp struct {
		ReloadError string `json:"reload_error"`
		Config      struct {
			Download struct {
				CoverFormat string `json:"cover_format"`
			} `json:"download"`
		} `json:"config"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.ReloadError == "" || resp.Config.Download.CoverFormat != "png" {
		t.Fatalf("reload of a broken file = %s, want reload_error and the last good snapshot", recorder.Body.String())
	}
}

// PUT re-reads the file before applying the patch. When a hand edit left the
// file invalid, that is the file's fault, not the request's and not the
// server's: 422 invalid_config, and neither the file nor the snapshot changes.
func TestUpdateConfigWithInvalidFileIsInvalidConfig(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeConfigFile(t, path, config.Default())
	server := newServer(t, Deps{Config: config.NewFileStore(config.Default(), path)})
	broken := []byte("download: [")
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}

	recorder := requestJSON(t, server.Routes(), http.MethodPut, "/api/v1/config", `{"download":{"cover_format":"png"}}`)
	assertErrorCode(t, recorder, http.StatusUnprocessableEntity, "invalid_config")
	if got := server.cfg.Get().Download.CoverFormat; got != "jpg" {
		t.Fatalf("snapshot cover_format = %q, want jpg unchanged", got)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(broken) {
		t.Fatalf("config file = %q, %v; want the hand edit left alone", raw, err)
	}
}

func TestUpdateConfigPersistsToBackingFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	server := newServer(t, Deps{Config: config.NewFileStore(config.Default(), path)})

	recorder := requestJSON(t, server.Routes(), http.MethodPut, "/api/v1/config", `{"download":{"cover_format":"png"}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `"persisted":true`) {
		t.Fatalf("response does not report persisted=true: %s", recorder.Body.String())
	}
	// The change must survive a restart: reloading the file yields it back.
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
	if loaded.Download.CoverFormat != "png" {
		t.Fatalf("persisted cover_format = %q, want png", loaded.Download.CoverFormat)
	}
}

func TestUpdateConfigRejectsBadInput(t *testing.T) {
	t.Parallel()
	store := config.NewStore(config.Default())
	routes := newServer(t, Deps{Config: store}).Routes()
	cases := []struct {
		name   string
		body   string
		status int
		code   ErrorCode
		want   string
	}{
		{name: "unknown field", body: `{"download":{"nope":true}}`, status: http.StatusBadRequest, code: "invalid_request", want: "unknown field"},
		{name: "malformed json", body: `{`, status: http.StatusBadRequest, code: "invalid_json", want: ""},
		{name: "validation failure", body: `{"download":{"cover_format":"gif"}}`, status: http.StatusUnprocessableEntity, code: "invalid_config", want: "cover_format"},
		{name: "retired media user token", body: `{"catalog":{"media_user_token":"configured-token"}}`, status: http.StatusBadRequest, code: "invalid_request", want: "media_user_token"},
		{name: "locked field", body: `{"server":{"listen":"0.0.0.0:1"}}`, status: http.StatusUnprocessableEntity, code: "config_key_not_mutable", want: "server.listen"},
		{name: "list given a string", body: `{"download":{"quality_priority":"bogus"}}`, status: http.StatusBadRequest, code: "invalid_request", want: "download.quality_priority must be a list, got a string"},
		{name: "number given a string", body: `{"download":{"max_attempts":"abc"}}`, status: http.StatusBadRequest, code: "invalid_request", want: "download.max_attempts must be a whole number, got a string"},
		{name: "removed song path format", body: `{"download":{"song_path_format":"x/{SongName}"}}`, status: http.StatusBadRequest, code: "invalid_request", want: "song_path_format"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := requestJSON(t, routes, http.MethodPut, "/api/v1/config", tc.body)
			assertErrorCode(t, recorder, tc.status, tc.code)
			if tc.want != "" && !strings.Contains(recorder.Body.String(), tc.want) {
				t.Fatalf("error body %q does not mention %q", recorder.Body.String(), tc.want)
			}
			if got := store.Get(); got.Download.CoverFormat != "jpg" || got.Server.Listen != config.Default().Server.Listen {
				t.Fatalf("rejected update leaked into the store: %+v", got)
			}
		})
	}
}
