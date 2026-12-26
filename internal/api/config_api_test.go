package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/logging"
)

// GET /config answers every runtime key of the default config (restart keys
// included) and none of the file-only sections (server, database),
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
		`{"download":{"artist_separator":"","embed_lyrics":false,"cover_format":"png"},"simulate":{"enabled":true,"min_speed_kbps":10,"max_speed_kbps":20},"catalog":{"album_track_url_mode":"album"}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	// The response echoes the editable view only, never the file-only keys.
	if strings.Contains(recorder.Body.String(), `"server"`) || strings.Contains(recorder.Body.String(), `"database"`) {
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
		{name: "legacy separator", body: `{"download":{"artist_separator":"; ","cover_format":"png"}}`, status: http.StatusUnprocessableEntity, code: CodeConfigKeyNotMutable, want: "artist_separator"},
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

func TestLayeredConfigLockedKeysAPI(t *testing.T) {
	t.Parallel()
	deps := fillDeps(t, Deps{})
	envEntries, _, err := config.LoadEnv([]string{
		"AMDL_CATALOG_PROXY=socks5://warp:1080",
		"AMDL_WRAPPER_TOKEN=env-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	live, err := config.ApplyOverrideEntries(config.Default(), envEntries)
	if err != nil {
		t.Fatal(err)
	}
	cfgStore := config.NewLayeredStore(live, config.LayeredStoreOptions{
		Backend:      deps.Store,
		DBBaseline:   config.Default(),
		EnvOverrides: envEntries,
	})
	deps.Config = cfgStore
	routes := newServer(t, deps).Routes()

	get := requestJSON(t, routes, http.MethodGet, "/api/v1/config", "")
	if get.Code != http.StatusOK {
		t.Fatalf("GET /config = %d %s", get.Code, get.Body.String())
	}
	var resp struct {
		Persisted  bool              `json:"persisted"`
		LockedKeys map[string]string `json:"locked_keys"`
	}
	if err := json.Unmarshal(get.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Persisted || resp.LockedKeys["catalog.proxy"] != config.LockEnv || resp.LockedKeys["wrapper.token"] != config.LockEnv {
		t.Fatalf("GET /config = %+v", resp)
	}

	putOK := requestJSON(t, routes, http.MethodPut, "/api/v1/config",
		`{"catalog":{"proxy":"socks5://warp:1080","default_storefront":"jp"},"wrapper":{"token":"..."}}`)
	if putOK.Code != http.StatusOK {
		t.Fatalf("PUT with unchanged locked keys = %d %s", putOK.Code, putOK.Body.String())
	}
	if got := cfgStore.Get().Catalog.DefaultStorefront; got != "jp" {
		t.Fatalf("default_storefront = %q, want jp", got)
	}
	dbEntries, err := deps.Store.LoadRuntimeConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := dbEntries["wrapper.token"]; leaked {
		t.Fatal("env-locked wrapper.token leaked into SQLite")
	}
	if string(dbEntries["catalog.default_storefront"]) != `"jp"` {
		t.Fatalf("SQLite default_storefront = %s, want \"jp\"", dbEntries["catalog.default_storefront"])
	}

	putBad := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"catalog":{"proxy":"socks5://other:1080"}}`)
	assertErrorCode(t, putBad, http.StatusUnprocessableEntity, CodeConfigKeyNotMutable)
	if !strings.Contains(putBad.Body.String(), `"locked_by"`) || !strings.Contains(putBad.Body.String(), `"env"`) {
		t.Fatalf("error body missing locked_by/env: %s", putBad.Body.String())
	}

	reload := requestJSON(t, routes, http.MethodPost, "/api/v1/config/reload", "")
	if reload.Code != http.StatusOK || strings.Contains(reload.Body.String(), "reload_error") {
		t.Fatalf("POST /config/reload without file = %d %s", reload.Code, reload.Body.String())
	}
}

func TestUpdateConfigReorderingEqualLengthSlicePersistsAndRespectsLocks(t *testing.T) {
	t.Parallel()
	deps := fillDeps(t, Deps{})
	base := config.Default()
	cfgStore := config.NewLayeredStore(base, config.LayeredStoreOptions{
		Backend:    deps.Store,
		DBBaseline: base,
	})
	deps.Config = cfgStore
	routes := newServer(t, deps).Routes()

	put := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"download":{"quality_priority":["aac","alac"]}}`)
	if put.Code != http.StatusOK {
		t.Fatalf("PUT reorder quality_priority = %d %s", put.Code, put.Body.String())
	}
	if got := cfgStore.Get().Download.QualityPriority; len(got) != 2 || got[0] != "aac" || got[1] != "alac" {
		t.Fatalf("live quality_priority = %v, want [aac alac]", got)
	}
	dbEntries, err := deps.Store.LoadRuntimeConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if string(dbEntries["download.quality_priority"]) != `["aac","alac"]` {
		t.Fatalf("persisted quality_priority = %s, want [\"aac\",\"alac\"]", dbEntries["download.quality_priority"])
	}

	envEntries, _, err := config.LoadEnv([]string{"AMDL_DOWNLOAD_QUALITY_PRIORITY=alac,aac"})
	if err != nil {
		t.Fatal(err)
	}
	lockedLive, err := config.ApplyOverrideEntries(config.Default(), envEntries)
	if err != nil {
		t.Fatal(err)
	}
	lockedStore := config.NewLayeredStore(lockedLive, config.LayeredStoreOptions{
		Backend:      deps.Store,
		DBBaseline:   config.Default(),
		EnvOverrides: envEntries,
	})
	deps.Config = lockedStore
	lockedRoutes := newServer(t, deps).Routes()

	putLocked := requestJSON(t, lockedRoutes, http.MethodPut, "/api/v1/config", `{"download":{"quality_priority":["aac","alac"]}}`)
	assertErrorCode(t, putLocked, http.StatusUnprocessableEntity, CodeConfigKeyNotMutable)
	if got := lockedStore.Get().Download.QualityPriority; len(got) != 2 || got[0] != "alac" || got[1] != "aac" {
		t.Fatalf("rejected reorder mutated live snapshot: %v", got)
	}
}

func TestLayeredConfigClampedEnvOverrideAllowsUnrelatedPUT(t *testing.T) {
	t.Parallel()
	deps := fillDeps(t, Deps{})
	envEntries, _, err := config.LoadEnv([]string{"AMDL_DOWNLOAD_MAX_RUNNING_JOBS=33"})
	if err != nil {
		t.Fatal(err)
	}
	live, err := config.ApplyOverrideEntries(config.Default(), envEntries)
	if err != nil {
		t.Fatal(err)
	}
	config.ClampLimits(&live)
	cfgStore := config.NewLayeredStore(live, config.LayeredStoreOptions{
		Backend:      deps.Store,
		DBBaseline:   config.Default(),
		EnvOverrides: envEntries,
	})
	deps.Config = cfgStore
	routes := newServer(t, deps).Routes()

	put := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"logging":{"level":"debug"}}`)
	if put.Code != http.StatusOK {
		t.Fatalf("PUT with clamped env override = %d %s", put.Code, put.Body.String())
	}
	if got := cfgStore.Get().Logging.Level; got != "debug" {
		t.Fatalf("logging.level = %q, want debug", got)
	}
	if got := cfgStore.Saved().Download.MaxRunningJobs; got != 32 {
		t.Fatalf("Saved max_running_jobs = %d, want clamped 32", got)
	}
}

func TestLayeredConfigSavePublishesRuntimeOverridesAndGuardsDBFallback(t *testing.T) {
	t.Parallel()
	deps := fillDeps(t, Deps{})
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	base := config.Default()
	cfgStore := config.NewLayeredStore(base, config.LayeredStoreOptions{
		Backend:    deps.Store,
		DBBaseline: base,
		FilePath:   cfgPath,
		FileExists: false,
	})
	deps.Config = cfgStore
	routes := newServer(t, deps).Routes()

	if err := os.WriteFile(cfgPath, []byte("download:\n  disc_folder_format: \"CD{DiscNumber}\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	putDependent := requestJSON(t, routes, http.MethodPut, "/api/v1/config",
		`{"download":{"library_path_format":"library/{AlbumName}/{TrackNumber:02d}. {SongName}"}}`)
	assertErrorCode(t, putDependent, http.StatusUnprocessableEntity, CodeInvalidConfig)

	putOK := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"logging":{"level":"debug"}}`)
	if putOK.Code != http.StatusOK {
		t.Fatalf("PUT independent key = %d %s", putOK.Code, putOK.Body.String())
	}
	if got := cfgStore.Get(); got.Logging.Level != "debug" || got.Download.DiscFolderFormat != "CD{DiscNumber}" {
		t.Fatalf("live config after save = level:%q disc:%q, want debug and CD{DiscNumber}", got.Logging.Level, got.Download.DiscFolderFormat)
	}
}

func TestLayeredConfigUnnormalizedLockedWrapperAllowsUnrelatedPUT(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		env            []string
		lockedKey      string
		mutateLocked   string
		echoWrapperReq bool
	}{
		{
			name:           "embedded userinfo in locked wrapper.address",
			env:            []string{"AMDL_WRAPPER_ADDRESS=https://embed-secret@wrapper.example.com"},
			lockedKey:      "wrapper.address",
			mutateLocked:   `{"wrapper":{"address":"https://other.example.com"}}`,
			echoWrapperReq: true,
		},
		{
			name:           "bare host:port in locked wrapper.address",
			env:            []string{"AMDL_WRAPPER_ADDRESS=wrapper.lan:30020"},
			lockedKey:      "wrapper.address",
			mutateLocked:   `{"wrapper":{"address":"http://other:30020"}}`,
			echoWrapperReq: true,
		},
		{
			name:           "trailing slash in locked wrapper.address",
			env:            []string{"AMDL_WRAPPER_ADDRESS=http://wrapper.lan:30020/"},
			lockedKey:      "wrapper.address",
			mutateLocked:   `{"wrapper":{"address":"http://other:30020"}}`,
			echoWrapperReq: true,
		},
		{
			name:           "whitespace in locked wrapper.token",
			env:            []string{"AMDL_WRAPPER_TOKEN=  spaced-secret  "},
			lockedKey:      "wrapper.token",
			mutateLocked:   `{"wrapper":{"token":"changed-secret"}}`,
			echoWrapperReq: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps := fillDeps(t, Deps{})
			envEntries, _, err := config.LoadEnv(tc.env)
			if err != nil {
				t.Fatal(err)
			}
			live, err := config.ApplyOverrideEntries(config.Default(), envEntries)
			if err != nil {
				t.Fatal(err)
			}
			cfgStore := config.NewLayeredStore(live, config.LayeredStoreOptions{
				Backend:      deps.Store,
				DBBaseline:   config.Default(),
				EnvOverrides: envEntries,
			})
			deps.Config = cfgStore
			routes := newServer(t, deps).Routes()

			// Minimal unrelated PUT must succeed without tripping the locked wrapper field.
			putMin := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"logging":{"level":"debug"}}`)
			if putMin.Code != http.StatusOK {
				t.Fatalf("unrelated PUT = %d %s", putMin.Code, putMin.Body.String())
			}
			if got := cfgStore.Get().Logging.Level; got != "debug" {
				t.Fatalf("logging.level = %q, want debug", got)
			}

			// Echoing back GET's redacted/masked wrapper section alongside an unrelated change must also succeed.
			if tc.echoWrapperReq {
				get := requestJSON(t, routes, http.MethodGet, "/api/v1/config", "")
				if get.Code != http.StatusOK {
					t.Fatalf("GET /config = %d %s", get.Code, get.Body.String())
				}
				var view struct {
					Config struct {
						Wrapper map[string]any `json:"wrapper"`
					} `json:"config"`
				}
				if err := json.Unmarshal(get.Body.Bytes(), &view); err != nil {
					t.Fatal(err)
				}
				echoBody, err := json.Marshal(map[string]any{
					"logging": map[string]any{"level": "warn"},
					"wrapper": view.Config.Wrapper,
				})
				if err != nil {
					t.Fatal(err)
				}
				putEcho := requestJSON(t, routes, http.MethodPut, "/api/v1/config", string(echoBody))
				if putEcho.Code != http.StatusOK {
					t.Fatalf("PUT echoing GET wrapper = %d %s", putEcho.Code, putEcho.Body.String())
				}
				if got := cfgStore.Get().Logging.Level; got != "warn" {
					t.Fatalf("logging.level after echo PUT = %q, want warn", got)
				}
			}

			// Neither the locked override nor an embedded userinfo token may leak into SQLite.
			dbEntries, err := deps.Store.LoadRuntimeConfig(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, leaked := dbEntries["wrapper.address"]; leaked {
				t.Fatalf("wrapper.address leaked into SQLite: %s", dbEntries["wrapper.address"])
			}
			if _, leaked := dbEntries["wrapper.token"]; leaked {
				t.Fatalf("wrapper.token leaked into SQLite: %s", dbEntries["wrapper.token"])
			}

			// Attempting to mutate the locked key must still be rejected with 422.
			putBad := requestJSON(t, routes, http.MethodPut, "/api/v1/config", tc.mutateLocked)
			assertErrorCode(t, putBad, http.StatusUnprocessableEntity, CodeConfigKeyNotMutable)
			if !strings.Contains(putBad.Body.String(), tc.lockedKey) || !strings.Contains(putBad.Body.String(), `"locked_by"`) {
				t.Fatalf("expected locked_by for %s, got %s", tc.lockedKey, putBad.Body.String())
			}
		})
	}
}

func TestUpdateConfigNormalizesCoverSizeShorthand(t *testing.T) {
	t.Parallel()
	store := config.NewStore(config.Default())
	routes := newServer(t, Deps{Config: store}).Routes()

	put := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"download":{"cover_size":"2000","embed_cover_size":"1400 × 1400"}}`)
	if put.Code != http.StatusOK {
		t.Fatalf("PUT shorthand cover_size = %d %s", put.Code, put.Body.String())
	}
	got := store.Get().Download
	if got.CoverSize != "2000x2000" || got.EmbedCoverSize != "1400x1400" {
		t.Fatalf("stored cover sizes = (%q, %q), want (2000x2000, 1400x1400)", got.CoverSize, got.EmbedCoverSize)
	}
	if !strings.Contains(put.Body.String(), `"cover_size":"2000x2000"`) || !strings.Contains(put.Body.String(), `"embed_cover_size":"1400x1400"`) {
		t.Fatalf("response did not return canonical WxH: %s", put.Body.String())
	}

	// Clearing embed_cover_size and setting rectangular cover_size with spaces both normalize cleanly.
	put2 := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"download":{"cover_size":"1200 X 800","embed_cover_size":""}}`)
	if put2.Code != http.StatusOK {
		t.Fatalf("PUT rectangular cover_size = %d %s", put2.Code, put2.Body.String())
	}
	if got := store.Get().Download; got.CoverSize != "1200x800" || got.EmbedCoverSize != "" {
		t.Fatalf("stored after second PUT = (%q, %q), want (1200x800, \"\")", got.CoverSize, got.EmbedCoverSize)
	}

	// Full-width (U+3000) and non-breaking (U+00A0) spaces around the separator match OpenAPI/JS \s.
	put3 := requestJSON(t, routes, http.MethodPut, "/api/v1/config", "{\"download\":{\"cover_size\":\"2000\u3000×\u30001400\",\"embed_cover_size\":\"1400\u00a0×\u00a01400\"}}")
	if put3.Code != http.StatusOK {
		t.Fatalf("PUT unicode-space cover_size = %d %s", put3.Code, put3.Body.String())
	}
	if got := store.Get().Download; got.CoverSize != "2000x1400" || got.EmbedCoverSize != "1400x1400" {
		t.Fatalf("stored after unicode-space PUT = (%q, %q), want (2000x1400, 1400x1400)", got.CoverSize, got.EmbedCoverSize)
	}

	// Invalid shorthand still fails with 422 invalid_config.
	bad := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"download":{"cover_size":"0"}}`)
	assertErrorCode(t, bad, http.StatusUnprocessableEntity, CodeInvalidConfig)
}

func TestUpdateConfigWrapperTokenPlaintextEmbeddedReplaceAndToggle(t *testing.T) {
	t.Parallel()
	store := config.NewStore(config.Default())
	routes := newServer(t, Deps{Config: store}).Routes()

	type wrapperView struct {
		Config struct {
			Wrapper struct {
				Enabled bool   `json:"enabled"`
				Address string `json:"address"`
				Token   string `json:"token"`
			} `json:"wrapper"`
		} `json:"config"`
	}
	decodeWrapper := func(body []byte) wrapperView {
		t.Helper()
		var v wrapperView
		if err := json.Unmarshal(body, &v); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		return v
	}

	// 1. Pasting an embedded-credential URL extracts the token and returns the
	// real token verbatim in both PUT and GET /config (never "...").
	const tok1 = "tok_9xK2pL7vQ4mR8nT3"
	put1 := requestJSON(t, routes, http.MethodPut, "/api/v1/config",
		`{"wrapper":{"address":"https://`+tok1+`@wrapper.example.com"}}`)
	if put1.Code != http.StatusOK {
		t.Fatalf("PUT embedded URL = %d %s", put1.Code, put1.Body.String())
	}
	v1 := decodeWrapper(put1.Body.Bytes())
	if !v1.Config.Wrapper.Enabled || v1.Config.Wrapper.Address != "https://wrapper.example.com" || v1.Config.Wrapper.Token != tok1 {
		t.Fatalf("PUT response wrapper = %+v, want enabled=true address=https://wrapper.example.com token=%q", v1.Config.Wrapper, tok1)
	}
	get1 := requestJSON(t, routes, http.MethodGet, "/api/v1/config", "")
	if get1.Code != http.StatusOK {
		t.Fatalf("GET /config = %d %s", get1.Code, get1.Body.String())
	}
	if vg := decodeWrapper(get1.Body.Bytes()); vg.Config.Wrapper.Token != tok1 || vg.Config.Wrapper.Address != "https://wrapper.example.com" {
		t.Fatalf("GET response wrapper = %+v, want plaintext token %q", vg.Config.Wrapper, tok1)
	}

	// Diagnostic export view must still redact wrapper.token.
	redacted, err := redactedConfigView(store.Get())
	if err != nil {
		t.Fatal(err)
	}
	if wv, _ := redacted["wrapper"].(map[string]any); wv["token"] != secretMask {
		t.Fatalf("redactedConfigView wrapper.token = %v, want %q", wv["token"], secretMask)
	}

	// 2. Pasting a new embedded-credential URL while an older token is already
	// saved replaces the old token when wrapper.token was not explicitly edited.
	const tok2 = "rotated-secret-token-42"
	put2 := requestJSON(t, routes, http.MethodPut, "/api/v1/config",
		`{"wrapper":{"address":"https://`+tok2+`@wrapper2.example.com"}}`)
	if put2.Code != http.StatusOK {
		t.Fatalf("PUT replacement embedded URL = %d %s", put2.Code, put2.Body.String())
	}
	if v2 := decodeWrapper(put2.Body.Bytes()); v2.Config.Wrapper.Address != "https://wrapper2.example.com" || v2.Config.Wrapper.Token != tok2 {
		t.Fatalf("replacement wrapper = %+v, want address=https://wrapper2.example.com token=%q", v2.Config.Wrapper, tok2)
	}

	// 3. Passing an explicit token alongside a URL with userinfo keeps the explicit token
	// (both when the explicit token is new and when it repeats the already-saved token).
	put3 := requestJSON(t, routes, http.MethodPut, "/api/v1/config",
		`{"wrapper":{"address":"https://ignored@wrapper3.example.com","token":"explicit-token"}}`)
	if put3.Code != http.StatusOK {
		t.Fatalf("PUT explicit token = %d %s", put3.Code, put3.Body.String())
	}
	if v3 := decodeWrapper(put3.Body.Bytes()); v3.Config.Wrapper.Address != "https://wrapper3.example.com" || v3.Config.Wrapper.Token != "explicit-token" {
		t.Fatalf("explicit token wrapper = %+v", v3.Config.Wrapper)
	}
	put3Repeat := requestJSON(t, routes, http.MethodPut, "/api/v1/config",
		`{"wrapper":{"address":"https://stale-url-key@wrapper4.example.com","token":"explicit-token"}}`)
	if put3Repeat.Code != http.StatusOK {
		t.Fatalf("PUT repeated explicit token = %d %s", put3Repeat.Code, put3Repeat.Body.String())
	}
	if v3r := decodeWrapper(put3Repeat.Body.Bytes()); v3r.Config.Wrapper.Address != "https://wrapper4.example.com" || v3r.Config.Wrapper.Token != "explicit-token" {
		t.Fatalf("repeated explicit token wrapper = %+v", v3r.Config.Wrapper)
	}

	// 4. Pausing via wrapper.enabled=false preserves address and token; re-enabling restores active state.
	pause := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"enabled":false}}`)
	if pause.Code != http.StatusOK {
		t.Fatalf("PUT wrapper.enabled=false = %d %s", pause.Code, pause.Body.String())
	}
	if vp := decodeWrapper(pause.Body.Bytes()); vp.Config.Wrapper.Enabled || vp.Config.Wrapper.Address != "https://wrapper4.example.com" || vp.Config.Wrapper.Token != "explicit-token" {
		t.Fatalf("paused wrapper = %+v, want enabled=false with preserved credentials", vp.Config.Wrapper)
	}
	resume := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"wrapper":{"enabled":true}}`)
	if resume.Code != http.StatusOK {
		t.Fatalf("PUT wrapper.enabled=true = %d %s", resume.Code, resume.Body.String())
	}
	if vr := decodeWrapper(resume.Body.Bytes()); !vr.Config.Wrapper.Enabled || vr.Config.Wrapper.Address != "https://wrapper4.example.com" || vr.Config.Wrapper.Token != "explicit-token" {
		t.Fatalf("resumed wrapper = %+v, want enabled=true with preserved credentials", vr.Config.Wrapper)
	}
}

func TestPortableConfigExportAndImport(t *testing.T) {
	t.Parallel()

	// Source server with secrets, host paths, and custom portable preferences.
	srcCfg := config.Default()
	srcCfg.Wrapper.Address = "https://relay.internal:8443"
	srcCfg.Wrapper.Token = "secret-wrapper-token"
	srcCfg.Catalog.Proxy = "socks5://user:pass@127.0.0.1:1080"
	srcCfg.Catalog.DefaultStorefront = "jp"
	srcCfg.Catalog.Language = "ja-JP"
	srcCfg.Download.DownloadsDir = "/mnt/source/music"
	srcCfg.Download.TempDir = "/mnt/source/tmp"
	srcCfg.Download.MediaCDNIP = "17.253.144.10"
	srcCfg.Download.LosslessFormat = config.LosslessFormatFLAC
	srcCfg.Download.FLACCompressionLevel = 7
	srcCfg.Download.ReplayGain = config.ReplayGainTrack
	srcCfg.LibrarySync.Enabled = true
	srcCfg.LibrarySync.IntervalMinutes = 20
	srcCfg.AppleLibrary.SyncIntervalMinutes = 45

	srcServer := newServer(t, Deps{Config: config.NewStore(srcCfg)})
	srcRoutes := srcServer.Routes()

	expRec := requestJSON(t, srcRoutes, http.MethodGet, "/api/v1/config/export", "")
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/config/export = %d %s", expRec.Code, expRec.Body.String())
	}
	if cd := expRec.Header().Get("Content-Disposition"); cd != `attachment; filename="amdl-config.json"` {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if cc := expRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	expBody := expRec.Body.String()
	for _, secret := range []string{"secret-wrapper-token", "relay.internal", "socks5://", "/mnt/source/music", "/mnt/source/tmp", "17.253.144.10"} {
		if strings.Contains(expBody, secret) {
			t.Fatalf("export leaked %q:\n%s", secret, expBody)
		}
	}

	// Destination server with SQLite persistence and one env-locked portable key.
	dstDeps := fillDeps(t, Deps{})
	dstBase := config.Default()
	dstBase.Download.DownloadsDir = "/mnt/dest/music"
	dstBase.Download.TempDir = "/mnt/dest/tmp"
	dstBase.Wrapper.Token = "dest-token"
	dstLive := dstBase.Clone()
	dstLive.Download.LosslessFormat = config.LosslessFormatALAC
	dstStore := config.NewLayeredStore(dstLive, config.LayeredStoreOptions{
		Backend:    dstDeps.Store,
		DBBaseline: dstBase,
		EnvOverrides: map[string]json.RawMessage{
			"download.lossless_format": json.RawMessage(`"alac"`),
		},
	})
	dstDeps.Config = dstStore
	dstServer := newServer(t, dstDeps)
	dstRoutes := dstServer.Routes()

	beforeCfgRev := dstDeps.Hub.StateRev(domain.StateConfig)
	beforeSyncRev := dstDeps.Hub.StateRev(domain.StateLibrarySync)

	impRec := requestJSON(t, dstRoutes, http.MethodPost, "/api/v1/config/import", expBody)
	if impRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/config/import = %d %s", impRec.Code, impRec.Body.String())
	}
	var impResp struct {
		Config            map[string]any    `json:"config"`
		Persisted         bool              `json:"persisted"`
		PendingRestart    []string          `json:"pending_restart"`
		LockedKeys        map[string]string `json:"locked_keys"`
		AppliedKeys       []string          `json:"applied_keys"`
		SkippedLockedKeys []string          `json:"skipped_locked_keys"`
	}
	if err := json.Unmarshal(impRec.Body.Bytes(), &impResp); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	if !impResp.Persisted {
		t.Fatalf("persisted = false, want true")
	}
	if impResp.LockedKeys["download.lossless_format"] != config.LockEnv {
		t.Fatalf("locked_keys = %v, want download.lossless_format=env", impResp.LockedKeys)
	}
	if !slices.Equal(impResp.SkippedLockedKeys, []string{"download.lossless_format"}) {
		t.Fatalf("skipped_locked_keys = %v, want [download.lossless_format]", impResp.SkippedLockedKeys)
	}
	for _, wantApplied := range []string{
		"catalog.default_storefront",
		"catalog.language",
		"download.flac_compression_level",
		"download.replaygain",
		"library_sync.enabled",
		"library_sync.interval_minutes",
		"apple_library.sync_interval_minutes",
	} {
		if !slices.Contains(impResp.AppliedKeys, wantApplied) {
			t.Errorf("applied_keys = %v, missing %q", impResp.AppliedKeys, wantApplied)
		}
	}
	if !slices.Contains(impResp.PendingRestart, "catalog.language") {
		t.Errorf("pending_restart = %v, want catalog.language", impResp.PendingRestart)
	}

	// Verify live runtime keys applied immediately while host paths & locked key stayed intact.
	live := dstStore.Get()
	if live.Catalog.DefaultStorefront != "jp" || live.Download.FLACCompressionLevel != 7 || live.Download.ReplayGain != config.ReplayGainTrack || !live.LibrarySync.Enabled {
		t.Fatalf("live config missing imported runtime values: %+v", live)
	}
	if live.Download.LosslessFormat != config.LosslessFormatALAC {
		t.Fatalf("locked lossless_format = %q, want alac", live.Download.LosslessFormat)
	}
	if live.Download.DownloadsDir != "/mnt/dest/music" || live.Download.TempDir != "/mnt/dest/tmp" || live.Wrapper.Token != "dest-token" {
		t.Fatalf("destination local fields changed: %+v", live)
	}

	// Verify invalidation revisions advanced for config and library_sync.
	if dstDeps.Hub.StateRev(domain.StateConfig) <= beforeCfgRev {
		t.Fatalf("StateRev(config) did not advance after portable config import")
	}
	if dstDeps.Hub.StateRev(domain.StateLibrarySync) <= beforeSyncRev {
		t.Fatalf("StateRev(library_sync) did not advance after portable config import")
	}

	// Re-importing the exact same document should be a clean no-op with empty applied_keys.
	impAgain := requestJSON(t, dstRoutes, http.MethodPost, "/api/v1/config/import", expBody)
	if impAgain.Code != http.StatusOK {
		t.Fatalf("re-import = %d %s", impAgain.Code, impAgain.Body.String())
	}
	var againResp struct {
		AppliedKeys       []string `json:"applied_keys"`
		SkippedLockedKeys []string `json:"skipped_locked_keys"`
	}
	if err := json.Unmarshal(impAgain.Body.Bytes(), &againResp); err != nil {
		t.Fatalf("decode re-import response: %v", err)
	}
	if len(againResp.AppliedKeys) != 0 {
		t.Fatalf("re-import applied_keys = %v, want []", againResp.AppliedKeys)
	}
	if !slices.Equal(againResp.SkippedLockedKeys, []string{"download.lossless_format"}) {
		t.Fatalf("re-import skipped_locked_keys = %v", againResp.SkippedLockedKeys)
	}
}

func TestPortableConfigImportErrors(t *testing.T) {
	t.Parallel()

	s := newServer(t, Deps{Config: config.NewStore(config.Default())})
	routes := s.Routes()

	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantCode   ErrorCode
		wantSub    string
	}{
		{
			name:       "malformed json",
			body:       `{"schema":1`,
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidJSON,
		},
		{
			name:       "wrong schema",
			body:       `{"schema":99,"config":{}}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidRequest,
			wantSub:    "schema version 99",
		},
		{
			name:       "non-portable secret and path keys",
			body:       `{"schema":1,"config":{"wrapper":{"token":"abc"},"download":{"downloads_dir":"/tmp/x"},"catalog":{"proxy":"socks5://127.0.0.1:1080"}}}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidRequest,
			wantSub:    "wrapper.token",
		},
		{
			name:       "unknown key",
			body:       `{"schema":1,"config":{"download":{"unknown_flag":true}}}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidRequest,
			wantSub:    "download.unknown_flag",
		},
		{
			name:       "validation failure returns 422",
			body:       `{"schema":1,"config":{"download":{"lossless_format":"wav"}}}`,
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   CodeInvalidConfig,
			wantSub:    "lossless_format",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := requestJSON(t, routes, http.MethodPost, "/api/v1/config/import", tc.body)
			assertErrorCode(t, rec, tc.wantStatus, tc.wantCode)
			if tc.wantSub != "" && !strings.Contains(rec.Body.String(), tc.wantSub) {
				t.Fatalf("body = %s, want substring %q", rec.Body.String(), tc.wantSub)
			}
		})
	}
}

func TestUpdateConfigRejectsInvalidOrUnwritableStorageDirs(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	goodDL := filepath.Join(base, "downloads")
	goodTmp := filepath.Join(base, "tmp")
	if err := os.MkdirAll(goodDL, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(goodTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	regularFile := filepath.Join(base, "regular-file")
	if err := os.WriteFile(regularFile, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	roDir := filepath.Join(base, "readonly")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.DownloadsDir = goodDL
	cfg.Download.TempDir = goodTmp
	srv := newServer(t, Deps{Config: config.NewStore(cfg)})
	srv.dirWritableFn = func(p string) bool {
		return filepath.Clean(p) != filepath.Clean(roDir)
	}
	routes := srv.Routes()

	for _, tc := range []struct {
		name string
		key  string
		val  string
	}{
		{"empty downloads_dir", "downloads_dir", ""},
		{"blank downloads_dir", "downloads_dir", "   "},
		{"empty temp_dir", "temp_dir", ""},
		{"regular file as downloads_dir", "downloads_dir", regularFile},
		{"nested under regular file", "downloads_dir", filepath.Join(regularFile, "sub")},
		{"regular file as temp_dir", "temp_dir", regularFile},
		{"unwritable downloads_dir", "downloads_dir", roDir},
		{"nested under unwritable downloads_dir", "downloads_dir", filepath.Join(roDir, "sub")},
		{"unwritable temp_dir", "temp_dir", roDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"download": map[string]any{tc.key: tc.val}})
			rec := requestJSON(t, routes, http.MethodPut, "/api/v1/config", string(raw))
			assertErrorCode(t, rec, http.StatusUnprocessableEntity, CodeInvalidConfig)
		})
	}

	// Updating an unrelated key must still succeed even when a configured dir is synthetic.
	other := requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"download":{"embed_lyrics":false}}`)
	if other.Code != http.StatusOK {
		t.Fatalf("unrelated update status = %d, body = %s", other.Code, other.Body.String())
	}
}

func TestPutConfigPreservesMaskedALACRepairRemoteToken(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.ALACRepairRemoteToken = "real-alac-secret"
	store := config.NewStore(cfg)
	srv := newServer(t, Deps{Config: store})
	routes := srv.Routes()

	redacted, err := redactedConfigView(store.Get())
	if err != nil {
		t.Fatalf("redactedConfigView: %v", err)
	}
	dl, _ := redacted["download"].(map[string]any)
	if dl["alac_repair_remote_token"] != secretMask {
		t.Fatalf("redactedConfigView alac_repair_remote_token = %v, want %q", dl["alac_repair_remote_token"], secretMask)
	}

	// Sending the redacted placeholder ("...") back alongside another field must not overwrite the real token.
	putRec := requestJSON(t, routes, http.MethodPut, "/api/v1/config",
		`{"download":{"alac_repair_remote_token":"...","embed_lyrics":false}}`)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/config status = %d, body = %s", putRec.Code, putRec.Body.String())
	}
	saved := store.Get()
	if saved.Download.ALACRepairRemoteToken != "real-alac-secret" {
		t.Fatalf("saved ALACRepairRemoteToken = %q, want preserved %q", saved.Download.ALACRepairRemoteToken, "real-alac-secret")
	}
	if saved.Download.EmbedLyrics {
		t.Fatalf("saved EmbedLyrics = true, want false")
	}
}
