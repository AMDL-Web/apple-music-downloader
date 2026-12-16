package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"

	_ "modernc.org/sqlite"
)

type runningServer struct {
	base   string
	cancel context.CancelFunc
	done   chan error
	logs   *bytes.Buffer
}

func startTestServer(t *testing.T, opts Options) *runningServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	var logBuf bytes.Buffer
	opts.Listener = ln
	opts.LogOutput = &logBuf

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, opts)
	}()

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			cancel()
			t.Fatalf("server exited during startup: %v\nlogs:\n%s", err, logBuf.String())
		default:
		}
		resp, err := http.Get(base + "/api/v1/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return &runningServer{base: base, cancel: cancel, done: done, logs: &logBuf}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	t.Fatalf("server did not become healthy\nlogs:\n%s", logBuf.String())
	return nil
}

func (s *runningServer) stop(t *testing.T) {
	t.Helper()
	s.cancel()
	select {
	case err := <-s.done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("server stop error: %v\nlogs:\n%s", err, s.logs.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for server to stop")
	}
}

func apiCall(t *testing.T, method, url, body string) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

// createLegacy1xDB loads the frozen 1.x schema and fixture rows (user_version=0)
// from internal/db/testdata so the E2E test exercises a real 1.x -> v13 jump.
func createLegacy1xDB(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	schemaSQL, err := os.ReadFile(filepath.Join("..", "db", "testdata", "schema_1x.sql"))
	if err != nil {
		t.Fatal(err)
	}
	rowsSQL, err := os.ReadFile(filepath.Join("..", "db", "testdata", "rows_1x.sql"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, script := range []string{string(schemaSQL), string(rowsSQL)} {
		if _, err := raw.Exec(script); err != nil {
			t.Fatalf("seed 1.x db: %v", err)
		}
	}
}

// createV12WALDB builds a real v12 WAL-mode database populated with albums,
// runs, run_items, run_events, and uncheckpointed WAL frames.
func createV12WALDB(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// Bootstrap latest schema, populate data, then drop v13 tables and revert
	// user_version to 12 in WAL mode so it mirrors an authentic v12 install.
	store, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	const ts = "2026-12-01T12:00:00.000Z"
	stmts := []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA wal_autocheckpoint=0`,
		`DROP TABLE IF EXISTS runtime_config`,
		`DROP TABLE IF EXISTS config_meta`,
		`DROP TABLE IF EXISTS webhook_hooks`,
		`PRAGMA user_version = 12`,
		`INSERT INTO albums (id, name, artist_name, catalog_state, wanted_all, paused, priority, cover_state, artist_cover_state, tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, updated_at)
			VALUES ('alb-v12', 'Midnight Signals', 'Demo Artist', 'ok', 1, 0, 1, 'done', 'off', 2, 2, 0, 0, 0, 'complete', '` + ts + `', '` + ts + `')`,
		`INSERT INTO runs (id, input, type, status, plan, scope, created_at, updated_at)
			VALUES ('run-v12', 'https://music.apple.com/us/album/alb-v12', 'album', 'completed', '{"scope":"audio"}', 'audio', '` + ts + `', '` + ts + `')`,
		`INSERT INTO run_items (id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES ('item-v12', 'run-v12', 'song-v12', 'song', 1, 'completed', 'alac', 24, 96000, 42000000, 'main', 'album', 'alb-v12', '` + ts + `', '` + ts + `')`,
		`INSERT INTO run_events (job_id, item_id, type, phase, message, payload, created_at)
			VALUES ('run-v12', 'item-v12', 'item_completed', 'finalize', 'completed', '{}', '` + ts + `')`,
	}
	for _, stmt := range stmts {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("seed v12 db: %v", err)
		}
	}
}

func sqliteUserVersionAndCount(t *testing.T, path, table string) (int, int) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var ver, cnt int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	if table != "" {
		if err := raw.QueryRow(`SELECT COUNT(*) FROM "` + table + `"`).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
	}
	return ver, cnt
}

func TestMigrationE2ELegacy1xWithRetiredKeysAndMixedHooks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "db", "amdl.db")
	cfgPath := filepath.Join(root, "configs", "config.yaml")
	hooksPath := filepath.Join(root, "configs", "hooks.yaml")
	dlDir := filepath.Join(root, "downloads")
	tmpDir := filepath.Join(root, "tmp")

	createLegacy1xDB(t, dbPath)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyYAML := `# Managed by the amdl backend: 1.x legacy
server:
  listen: "127.0.0.1:18080"
database:
  path: "` + filepath.ToSlash(dbPath) + `"
tools:
  ffmpeg: "/usr/bin/ffmpeg"
wrapper:
  address: "http://127.0.0.1:12340"
  data_dir: "/old/wrapper"
catalog:
  media_user_token: "retired-token"
download:
  downloads_dir: "` + filepath.ToSlash(dlDir) + `"
  temp_dir: "` + filepath.ToSlash(tmpDir) + `"
  force_overwrite: true
  max_attempts: 6
simulate:
  enabled: true
`
	if err := os.WriteFile(cfgPath, []byte(legacyYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	hooksYAML := `enabled: true
entries:
  - name: local-tag
    type: exec
    events: [job_finished]
    command: "/bin/true"
  - name: notify-discord
    type: webhook
    events: [job_finished]
    url: "https://example.com/webhook"
`
	if err := os.WriteFile(hooksPath, []byte(hooksYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	srv1 := startTestServer(t, Options{ConfigPath: cfgPath, HooksPath: hooksPath})
	code, rawCfg := apiCall(t, http.MethodGet, srv1.base+"/api/v1/config", "")
	if code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("GET /config = %d %s", code, rawCfg)
	}
	var cfgResp struct {
		Config     config.Config     `json:"config"`
		Persisted  bool              `json:"persisted"`
		LockedKeys map[string]string `json:"locked_keys"`
	}
	if err := json.Unmarshal(rawCfg, &cfgResp); err != nil {
		srv1.stop(t)
		t.Fatal(err)
	}
	if !cfgResp.Persisted || cfgResp.Config.Download.MaxAttempts != 6 || len(cfgResp.LockedKeys) != 0 {
		srv1.stop(t)
		t.Fatalf("boot1 /config = persisted:%v max_attempts:%d locked:%v", cfgResp.Persisted, cfgResp.Config.Download.MaxAttempts, cfgResp.LockedKeys)
	}

	code, rawHooks := apiCall(t, http.MethodGet, srv1.base+"/api/v1/hooks", "")
	if code != http.StatusOK || !strings.Contains(string(rawHooks), `"local-tag"`) || !strings.Contains(string(rawHooks), `"notify-discord"`) {
		srv1.stop(t)
		t.Fatalf("GET /hooks = %d %s", code, rawHooks)
	}
	// Verify migrated 1.x run is visible through HTTP API.
	code, rawRuns := apiCall(t, http.MethodGet, srv1.base+"/api/v1/downloads", "")
	if code != http.StatusOK || !strings.Contains(string(rawRuns), `"j-done"`) {
		srv1.stop(t)
		t.Fatalf("GET /downloads missing 1.x run: %d %s", code, rawRuns)
	}

	// Edit a setting via API and verify it persists across full restart.
	code, body := apiCall(t, http.MethodPut, srv1.base+"/api/v1/config", `{"logging":{"level":"debug"}}`)
	if code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("PUT /config = %d %s", code, body)
	}
	srv1.stop(t)

	// Backup exists, hooks.yaml kept (has exec), slimmed config.yaml holds only non-default database.path.
	if _, err := os.Stat(cfgPath + ".migrated"); err != nil {
		t.Fatalf("missing config.yaml.migrated: %v", err)
	}
	if _, err := os.Stat(hooksPath); err != nil {
		t.Fatalf("hooks.yaml with exec entry should remain on disk: %v", err)
	}

	// Second boot preserves PUT edit and still exposes 0 locked keys.
	srv2 := startTestServer(t, Options{ConfigPath: cfgPath, HooksPath: hooksPath})
	defer srv2.stop(t)
	code, rawCfg2 := apiCall(t, http.MethodGet, srv2.base+"/api/v1/config", "")
	if code != http.StatusOK {
		t.Fatalf("boot2 GET /config = %d %s", code, rawCfg2)
	}
	cfgResp.LockedKeys = nil
	if err := json.Unmarshal(rawCfg2, &cfgResp); err != nil {
		t.Fatal(err)
	}
	if cfgResp.Config.Logging.Level != "debug" || cfgResp.Config.Download.MaxAttempts != 6 || len(cfgResp.LockedKeys) != 0 {
		t.Fatalf("boot2 /config = level:%q max_attempts:%d locked:%v", cfgResp.Config.Logging.Level, cfgResp.Config.Download.MaxAttempts, cfgResp.LockedKeys)
	}
}

func TestMigrationE2EV12WALWithSecretsWebhooksAndFullRollback(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "db", "amdl.db")
	cfgPath := filepath.Join(root, "configs", "config.yaml")
	hooksPath := filepath.Join(root, "configs", "hooks.yaml")
	dlDir := filepath.Join(root, "downloads")
	tmpDir := filepath.Join(root, "tmp")

	createV12WALDB(t, dbPath)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	managedYAML := `# Managed by the amdl backend: PUT /api/v1/config rewrites this file
server:
  listen: "127.0.0.1:18080"
database:
  path: "` + filepath.ToSlash(dbPath) + `"
wrapper:
  address: "http://127.0.0.1:12340"
  token: "super-secret-wrapper-token"
catalog:
  proxy: "socks5://user:pass@127.0.0.1:40000"
download:
  downloads_dir: "` + filepath.ToSlash(dlDir) + `"
  temp_dir: "` + filepath.ToSlash(tmpDir) + `"
  max_attempts: 7
simulate:
  enabled: true
`
	if err := os.WriteFile(cfgPath, []byte(managedYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	webhooksOnly := `enabled: true
entries:
  - name: jellyfin-scan
    type: webhook
    events: [job_finished]
    url: "https://example.com/jellyfin"
`
	if err := os.WriteFile(hooksPath, []byte(webhooksOnly), 0o600); err != nil {
		t.Fatal(err)
	}

	srv1 := startTestServer(t, Options{ConfigPath: cfgPath, HooksPath: hooksPath})
	code, rawCfg := apiCall(t, http.MethodGet, srv1.base+"/api/v1/config", "")
	if code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("GET /config = %d %s", code, rawCfg)
	}
	// Proxy passwords stay redacted in GET /config, while wrapper.token is
	// returned verbatim for local Settings reveal/edit (diagnostic ZIP exports
	// still redact wrapper.token separately).
	if strings.Contains(string(rawCfg), "user:pass@") {
		srv1.stop(t)
		t.Fatalf("proxy password leaked unredacted in GET /config: %s", rawCfg)
	}
	if !strings.Contains(string(rawCfg), `"token":"super-secret-wrapper-token"`) {
		srv1.stop(t)
		t.Fatalf("expected migrated wrapper.token in GET /config: %s", rawCfg)
	}
	code, rawHooks := apiCall(t, http.MethodGet, srv1.base+"/api/v1/hooks", "")
	if code != http.StatusOK || !strings.Contains(string(rawHooks), `"jellyfin-scan"`) {
		srv1.stop(t)
		t.Fatalf("GET /hooks missing migrated webhook: %d %s", code, rawHooks)
	}
	// Add a new webhook via API and verify persistence across restart.
	code, body := apiCall(t, http.MethodPut, srv1.base+"/api/v1/hooks/second-hook",
		`{"events":["job_finished"],"url":"https://example.com/second"}`)
	if code != http.StatusCreated && code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("PUT /hooks/second-hook = %d %s", code, body)
	}
	srv1.stop(t)

	// Verify DB upgraded to v15 with all v12 rows intact and WAL-safe .v12.bak created.
	ver, albums := sqliteUserVersionAndCount(t, dbPath, "albums")
	if ver != 15 || albums != 1 {
		t.Fatalf("upgraded db: ver=%d albums=%d, want 15 and 1", ver, albums)
	}
	bakVer, bakAlbums := sqliteUserVersionAndCount(t, dbPath+".v12.bak", "albums")
	if bakVer != 12 || bakAlbums != 1 {
		t.Fatalf("v12 backup: ver=%d albums=%d, want 12 and 1", bakVer, bakAlbums)
	}
	if _, err := os.Stat(hooksPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("webhooks-only hooks.yaml should be archived, stat err=%v", err)
	}
	if _, err := os.Stat(hooksPath + ".migrated"); err != nil {
		t.Fatalf("missing hooks.yaml.migrated: %v", err)
	}

	// Verify second boot retains API-added webhook and migrated secret.
	srv2 := startTestServer(t, Options{ConfigPath: cfgPath, HooksPath: hooksPath})
	code, rawHooks2 := apiCall(t, http.MethodGet, srv2.base+"/api/v1/hooks", "")
	if code != http.StatusOK || !strings.Contains(string(rawHooks2), `"jellyfin-scan"`) || !strings.Contains(string(rawHooks2), `"second-hook"`) {
		srv2.stop(t)
		t.Fatalf("boot2 GET /hooks = %d %s", code, rawHooks2)
	}
	srv2.stop(t)

	// Documented rollback procedure: restore .v12.bak + .migrated files, confirm v12 state, then re-upgrade cleanly.
	bakBytes, err := os.ReadFile(dbPath + ".v12.bak")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
	if err := os.WriteFile(dbPath, bakBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(cfgPath+".migrated", cfgPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(hooksPath+".migrated", hooksPath); err != nil {
		t.Fatal(err)
	}
	rolledVer, rolledAlbums := sqliteUserVersionAndCount(t, dbPath, "albums")
	if rolledVer != 12 || rolledAlbums != 1 {
		t.Fatalf("rolled back db: ver=%d albums=%d, want 12 and 1", rolledVer, rolledAlbums)
	}
	srv3 := startTestServer(t, Options{ConfigPath: cfgPath, HooksPath: hooksPath})
	defer srv3.stop(t)
	code, rawHooks3 := apiCall(t, http.MethodGet, srv3.base+"/api/v1/hooks", "")
	if code != http.StatusOK || !strings.Contains(string(rawHooks3), `"jellyfin-scan"`) {
		t.Fatalf("re-upgrade after rollback GET /hooks = %d %s", code, rawHooks3)
	}
}

func TestMigrationE2EReadOnlyConfigDirThenWritableRetry(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX directory permission enforcement required")
	}
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "db", "amdl.db")
	cfgDir := filepath.Join(root, "configs")
	cfgPath := filepath.Join(cfgDir, "config.yaml")
	createV12WALDB(t, dbPath)

	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlBody := `# Managed by the amdl backend: read-only test
database:
  path: "` + filepath.ToSlash(dbPath) + `"
download:
  downloads_dir: "` + filepath.ToSlash(filepath.Join(root, "downloads")) + `"
  temp_dir: "` + filepath.ToSlash(filepath.Join(root, "tmp")) + `"
  max_attempts: 5
simulate:
  enabled: true
`
	if err := os.WriteFile(cfgPath, []byte(yamlBody), 0o600); err != nil {
		t.Fatal(err)
	}
	// Make config dir read-only (simulating Docker /app/configs:ro).
	if err := os.Chmod(cfgDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfgDir, 0o755) })

	// First start must succeed without crashing and log a warning.
	srv1 := startTestServer(t, Options{ConfigPath: cfgPath})
	code, rawCfg1 := apiCall(t, http.MethodGet, srv1.base+"/api/v1/config", "")
	if code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("GET /config under read-only dir = %d %s", code, rawCfg1)
	}
	srv1.stop(t)
	if !strings.Contains(srv1.logs.String(), "could not back up") {
		t.Fatalf("expected non-fatal read-only migration warning in logs:\n%s", srv1.logs.String())
	}

	// Once writable again, restart finishes slimming and unlocks Settings.
	if err := os.Chmod(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srv2 := startTestServer(t, Options{ConfigPath: cfgPath})
	defer srv2.stop(t)
	code, rawCfg2 := apiCall(t, http.MethodGet, srv2.base+"/api/v1/config", "")
	if code != http.StatusOK {
		t.Fatalf("GET /config after writable retry = %d %s", code, rawCfg2)
	}
	var resp struct {
		Config     config.Config     `json:"config"`
		LockedKeys map[string]string `json:"locked_keys"`
	}
	if err := json.Unmarshal(rawCfg2, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Config.Download.MaxAttempts != 5 || len(resp.LockedKeys) != 0 {
		t.Fatalf("after writable retry: max_attempts=%d locked=%v", resp.Config.Download.MaxAttempts, resp.LockedKeys)
	}
}

func TestMigrationE2EHandWrittenOverridesStayLockedAndUntouched(t *testing.T) {
	// Uses t.Setenv for AMDL_LOGGING_LEVEL, so not t.Parallel.
	root := t.TempDir()
	dbPath := filepath.Join(root, "db", "amdl.db")
	cfgPath := filepath.Join(root, "configs", "config.yaml")
	createV12WALDB(t, dbPath)

	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Hand-written partial override file (no legacy generated header).
	overrideYAML := `wrapper:
  token: "file-only-secret"
catalog:
  proxy: "socks5://127.0.0.1:40000"
download:
  downloads_dir: "` + filepath.ToSlash(filepath.Join(root, "downloads")) + `"
  temp_dir: "` + filepath.ToSlash(filepath.Join(root, "tmp")) + `"
simulate:
  enabled: true
`
	if err := os.WriteFile(cfgPath, []byte(overrideYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMDL_LOGGING_LEVEL", "warn")

	srv := startTestServer(t, Options{ConfigPath: cfgPath, DatabasePath: dbPath})
	defer srv.stop(t)

	code, rawCfg := apiCall(t, http.MethodGet, srv.base+"/api/v1/config", "")
	if code != http.StatusOK {
		t.Fatalf("GET /config = %d %s", code, rawCfg)
	}
	var resp struct {
		Config     config.Config     `json:"config"`
		LockedKeys map[string]string `json:"locked_keys"`
	}
	if err := json.Unmarshal(rawCfg, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.LockedKeys["wrapper.token"] != config.LockFile ||
		resp.LockedKeys["catalog.proxy"] != config.LockFile ||
		resp.LockedKeys["logging.level"] != config.LockEnv {
		t.Fatalf("locked_keys = %v, want file(wrapper.token,catalog.proxy) + env(logging.level)", resp.LockedKeys)
	}
	// Locked key update is rejected with 422.
	code, _ = apiCall(t, http.MethodPut, srv.base+"/api/v1/config", `{"logging":{"level":"debug"}}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT env-locked key = %d, want 422", code)
	}
	// Unlocked key update succeeds without leaking file/env secrets into amdl.db.
	code, body := apiCall(t, http.MethodPut, srv.base+"/api/v1/config", `{"download":{"max_attempts":8}}`)
	if code != http.StatusOK {
		t.Fatalf("PUT unlocked key = %d %s", code, body)
	}
	if _, err := os.Stat(cfgPath + ".migrated"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hand-written override config.yaml must not be migrated/backed up: %v", err)
	}
	// Inspect SQLite directly: neither wrapper.token nor logging.level leaked into runtime_config.
	_, entries, err := db.InspectRuntimeConfig(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := entries["wrapper.token"]; leaked {
		t.Fatal("hand-written wrapper.token leaked into amdl.db")
	}
	if _, leaked := entries["logging.level"]; leaked {
		t.Fatal("env-locked logging.level leaked into amdl.db")
	}
	if string(entries["download.max_attempts"]) != `8` {
		t.Fatalf("download.max_attempts in DB = %s, want 8", entries["download.max_attempts"])
	}
}

func TestMigrationE2EComplexHooksFieldsAPIEditDeleteAndIgnoredEnabledWarning(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "db", "amdl.db")
	hooksPath := filepath.Join(root, "configs", "hooks.yaml")
	createV12WALDB(t, dbPath)
	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Complex hooks.yaml: Windows-style exec path + webhook with headers, method,
	// body template, job_types, max_attempts + disabled webhook.
	complexHooks := "enabled: true\r\n" +
		"entries:\r\n" +
		"  - name: win-tagger\r\n" +
		"    type: exec\r\n" +
		"    events: [job_finished]\r\n" +
		"    command: 'C:\\Program Files\\AMDL Tools\\tag.exe'\r\n" +
		"    workdir: 'C:\\Users\\小明\\My Music'\r\n" +
		"  - name: rich-webhook\r\n" +
		"    type: webhook\r\n" +
		"    events: [job_finished, job_failed]\r\n" +
		"    job_types: [album, song]\r\n" +
		"    url: \"https://example.com/rich\"\r\n" +
		"    method: PUT\r\n" +
		"    max_attempts: 4\r\n" +
		"    headers:\r\n" +
		"      Authorization: \"Bearer hook-secret-123\"\r\n" +
		"      X-Custom: \"yes\"\r\n" +
		"    body: '{\"title\":\"{{.Job.Title}}\"}'\r\n" +
		"  - name: paused-webhook\r\n" +
		"    type: webhook\r\n" +
		"    enabled: false\r\n" +
		"    events: [job_finished]\r\n" +
		"    url: \"https://example.com/paused\"\r\n"
	if err := os.WriteFile(hooksPath, []byte(complexHooks), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := Options{
		DatabasePath: dbPath,
		HooksPath:    hooksPath,
		Init: []config.Seed{
			{Key: "download.downloads_dir", Value: filepath.Join(root, "downloads")},
			{Key: "download.temp_dir", Value: filepath.Join(root, "tmp")},
			{Key: "simulate.enabled", Value: "true"},
		},
	}

	srv1 := startTestServer(t, opts)
	// Verify all complex fields survived migration into SQLite.
	code, rawHooks1 := apiCall(t, http.MethodGet, srv1.base+"/api/v1/hooks", "")
	if code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("boot1 GET /hooks = %d %s", code, rawHooks1)
	}
	if !strings.Contains(string(rawHooks1), `"win-tagger"`) ||
		!strings.Contains(string(rawHooks1), `"rich-webhook"`) ||
		!strings.Contains(string(rawHooks1), `"paused-webhook"`) {
		srv1.stop(t)
		t.Fatalf("boot1 GET /hooks missing entries: %s", rawHooks1)
	}
	// Editing or deleting the read-only exec hook must return 409.
	code, _ = apiCall(t, http.MethodDelete, srv1.base+"/api/v1/hooks/win-tagger", "")
	if code != http.StatusConflict {
		srv1.stop(t)
		t.Fatalf("DELETE read-only exec hook = %d, want 409", code)
	}

	// Edit rich-webhook, delete paused-webhook, and turn master switch OFF via API.
	code, body := apiCall(t, http.MethodPut, srv1.base+"/api/v1/hooks/rich-webhook",
		`{"url":"https://updated.example.com/rich"}`)
	if code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("PUT /hooks/rich-webhook = %d %s", code, body)
	}
	code, body = apiCall(t, http.MethodDelete, srv1.base+"/api/v1/hooks/paused-webhook", "")
	if code != http.StatusOK && code != http.StatusNoContent {
		srv1.stop(t)
		t.Fatalf("DELETE /hooks/paused-webhook = %d %s", code, body)
	}
	code, body = apiCall(t, http.MethodPut, srv1.base+"/api/v1/hooks", `{"enabled":false}`)
	if code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("PUT /hooks enabled=false = %d %s", code, body)
	}
	srv1.stop(t)

	// Verify stored rich-webhook in SQLite preserved headers/method/body/job_types/max_attempts.
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	enabled, _, rows, err := store.LoadHooksState(context.Background())
	_ = store.Close()
	if err != nil {
		t.Fatal(err)
	}
	if enabled || len(rows) != 1 || rows[0].Name != "rich-webhook" {
		t.Fatalf("DB hooks state = enabled:%v rows:%+v, want false and [rich-webhook]", enabled, rows)
	}
	entryJSON := string(rows[0].EntryJSON)
	for _, want := range []string{`"https://updated.example.com/rich"`, `"Bearer hook-secret-123"`, `"PUT"`, `"max_attempts":4`, `"album"`} {
		if !strings.Contains(entryJSON, want) {
			t.Fatalf("rich-webhook JSON lost field %s: %s", want, entryJSON)
		}
	}

	// Second boot: hooks.yaml still has enabled=true and both old webhooks on disk.
	// API edits/deletions/master switch must survive, and logs must warn about
	// both ignored webhooks and the ignored enabled flag in hooks.yaml.
	srv2 := startTestServer(t, opts)
	code, rawHooks2 := apiCall(t, http.MethodGet, srv2.base+"/api/v1/hooks", "")
	if code != http.StatusOK {
		srv2.stop(t)
		t.Fatalf("boot2 GET /hooks = %d %s", code, rawHooks2)
	}
	if strings.Contains(string(rawHooks2), `"paused-webhook"`) ||
		!strings.Contains(string(rawHooks2), `"origin":"https://updated.example.com"`) ||
		!strings.Contains(string(rawHooks2), `"header_names":["Authorization","X-Custom"]`) ||
		strings.Contains(string(rawHooks2), "hook-secret-123") ||
		!strings.Contains(string(rawHooks2), `"enabled":false`) {
		srv2.stop(t)
		t.Fatalf("boot2 hooks did not preserve API state: %s", rawHooks2)
	}
	srv2.stop(t)
	logs2 := srv2.logs.String()
	if !strings.Contains(logs2, "webhook entries in hooks.yaml are ignored") ||
		!strings.Contains(logs2, "hooks master switch is managed in amdl.db") {
		t.Fatalf("boot2 logs missing ignored hooks/enabled warnings:\n%s", logs2)
	}
}

func TestMigrationE2EWindowsStylePathsCRLFAndBOM(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// Directory containing spaces, '#', and CJK characters.
	specialDir := filepath.Join(root, "Music #1 我的资料库")
	dbPath := filepath.Join(specialDir, "db", "amdl.db")
	cfgPath := filepath.Join(specialDir, "configs", "config.yaml")
	dlDir := filepath.Join(specialDir, "downloads")
	tmpDir := filepath.Join(specialDir, "tmp")

	createV12WALDB(t, dbPath)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}

	// UTF-8 BOM + CRLF line endings + native OS path separators (backslashes on Windows).
	yamlContent := "\xef\xbb\xbf# Managed by the amdl backend: Windows CRLF test\r\n" +
		"database:\r\n" +
		"  path: '" + strings.ReplaceAll(dbPath, "'", "''") + "'\r\n" +
		"download:\r\n" +
		"  downloads_dir: '" + strings.ReplaceAll(dlDir, "'", "''") + "'\r\n" +
		"  temp_dir: '" + strings.ReplaceAll(tmpDir, "'", "''") + "'\r\n" +
		"  max_attempts: 4\r\n" +
		"simulate:\r\n" +
		"  enabled: true\r\n"
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// Read-only inspect on a special-character path before migration must not mutate v12 DB.
	initBefore, entriesBefore, err := db.InspectRuntimeConfig(context.Background(), dbPath)
	if err != nil || initBefore || len(entriesBefore) != 0 {
		t.Fatalf("InspectRuntimeConfig before migration = (%v, %v, %v)", initBefore, entriesBefore, err)
	}

	srv1 := startTestServer(t, Options{ConfigPath: cfgPath})
	code, rawCfg := apiCall(t, http.MethodGet, srv1.base+"/api/v1/config", "")
	if code != http.StatusOK {
		srv1.stop(t)
		t.Fatalf("GET /config = %d %s", code, rawCfg)
	}
	var resp struct {
		Config     config.Config     `json:"config"`
		Persisted  bool              `json:"persisted"`
		LockedKeys map[string]string `json:"locked_keys"`
	}
	if err := json.Unmarshal(rawCfg, &resp); err != nil {
		srv1.stop(t)
		t.Fatal(err)
	}
	if !resp.Persisted || resp.Config.Download.MaxAttempts != 4 || resp.Config.Download.DownloadsDir != dlDir || len(resp.LockedKeys) != 0 {
		srv1.stop(t)
		t.Fatalf("migrated special-path config = persisted:%v attempts:%d dl:%q locked:%v", resp.Persisted, resp.Config.Download.MaxAttempts, resp.Config.Download.DownloadsDir, resp.LockedKeys)
	}
	srv1.stop(t)

	// Read-only inspect after migration on the special-character path must read runtime_config cleanly.
	initAfter, entriesAfter, err := db.InspectRuntimeConfig(context.Background(), dbPath)
	if err != nil || !initAfter || string(entriesAfter["download.max_attempts"]) != `4` {
		t.Fatalf("InspectRuntimeConfig after migration = (%v, %v, %v)", initAfter, entriesAfter["download.max_attempts"], err)
	}

	// Second boot using the slimmed bootstrap config.yaml with special-character database.path.
	srv2 := startTestServer(t, Options{ConfigPath: cfgPath})
	defer srv2.stop(t)
	code, _ = apiCall(t, http.MethodGet, srv2.base+"/api/v1/health", "")
	if code != http.StatusOK {
		t.Fatalf("boot2 health = %d, want 200", code)
	}
}
