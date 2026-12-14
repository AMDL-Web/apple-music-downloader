package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestEnvVarNamesUnique(t *testing.T) {
	t.Parallel()
	fields := configFields()
	seen := map[string]string{}
	for _, f := range fields {
		envName := EnvVarName(f.key)
		if prev, dup := seen[envName]; dup {
			t.Fatalf("env var %s collides between %s and %s", envName, prev, f.key)
		}
		seen[envName] = f.key
	}
	if len(EnvKeyMap()) != len(fields) {
		t.Fatalf("EnvKeyMap len = %d, want %d", len(EnvKeyMap()), len(fields))
	}
}

func TestLoadEnvParsesTypedOverrides(t *testing.T) {
	t.Parallel()
	environ := []string{
		"AMDL_SERVER_LISTEN=:19090",
		"AMDL_DATABASE_PATH=/srv/amdl/amdl.db",
		"AMDL_SIMULATE_ENABLED=true",
		"AMDL_DOWNLOAD_MAX_ATTEMPTS=7",
		"AMDL_DOWNLOAD_QUALITY_PRIORITY=alac, aac-lc",
		"AMDL_DOWNLOAD_LYRICS_FILES=[lrc, ttml]",
		"AMDL_CATALOG_LANGUAGE=",
		"AMDL_CONFIG=/etc/amdl/config.yaml",
		"AMDL_HOOKS_CONFIG=/etc/amdl/hooks.yaml",
		"AMDL_URL=http://nas:18080",
		"AMDL_WASM_DIR=/opt/amdl/wasm",
		"AMDL_WASM_BASE_URL=https://mirror.example/releases",
		"HOME=/root",
	}
	entries, overrides, err := LoadEnv(environ)
	if err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	if len(overrides) != 7 {
		t.Fatalf("len(overrides) = %d, want 7 (%+v)", len(overrides), overrides)
	}
	cfg, err := ApplyOverrideEntries(Default(), entries)
	if err != nil {
		t.Fatalf("ApplyOverrideEntries: %v", err)
	}
	if cfg.Server.Listen != ":19090" {
		t.Errorf("Server.Listen = %q, want :19090", cfg.Server.Listen)
	}
	if cfg.Database.Path != "/srv/amdl/amdl.db" {
		t.Errorf("Database.Path = %q, want /srv/amdl/amdl.db", cfg.Database.Path)
	}
	if !cfg.Simulate.Enabled {
		t.Errorf("Simulate.Enabled = false, want true")
	}
	if cfg.Download.MaxAttempts != 7 {
		t.Errorf("Download.MaxAttempts = %d, want 7", cfg.Download.MaxAttempts)
	}
	if !reflect.DeepEqual(cfg.Download.QualityPriority, []string{"alac", "aac"}) {
		t.Errorf("QualityPriority = %v, want [alac aac]", cfg.Download.QualityPriority)
	}
	if !reflect.DeepEqual(cfg.Download.LyricsFiles, []string{"lrc", "ttml"}) {
		t.Errorf("LyricsFiles = %v, want [lrc ttml]", cfg.Download.LyricsFiles)
	}
	if cfg.Catalog.Language != "" {
		t.Errorf("Catalog.Language = %q, want empty", cfg.Catalog.Language)
	}
}

func TestLoadEnvRejectsInvalidTypesWithoutLeakingValue(t *testing.T) {
	t.Parallel()
	_, _, err := LoadEnv([]string{"AMDL_DOWNLOAD_MAX_ATTEMPTS=not-a-number"})
	if err == nil || !strings.Contains(err.Error(), "AMDL_DOWNLOAD_MAX_ATTEMPTS") {
		t.Fatalf("err = %v, want error naming AMDL_DOWNLOAD_MAX_ATTEMPTS", err)
	}
	_, _, err = LoadEnv([]string{"AMDL_SIMULATE_ENABLED=maybe"})
	if err == nil || !strings.Contains(err.Error(), "AMDL_SIMULATE_ENABLED") {
		t.Fatalf("err = %v, want error naming AMDL_SIMULATE_ENABLED", err)
	}
}

func TestUnreadEnvNamesOnlyUnknownAMDLVariables(t *testing.T) {
	t.Parallel()
	environ := []string{
		"AMDL_SIMULATE_ENABLED=true",
		"AMDL_SERVER_LISTEN=:19090",
		"AMDL_WRAPPER_ADDRESS=http://wrapper:12340",
		"AMDL_RUNTIME_CONFIG=/old/runtime.yaml",
		"AMDL_LISTEN=:18080",
		"AMDL_LISTEN=:18080",
		"AMDL_CONFIG=/etc/amdl/config.yaml",
		"AMDL_HOOKS_CONFIG=/etc/amdl/hooks.yaml",
		"AMDL_URL=http://nas:18080",
		"AMDL_WASM_DIR=/opt/amdl/wasm",
		"AMDL_WASM_BASE_URL=https://mirror.example/releases",
		"HOME=/root",
	}
	want := []string{"AMDL_LISTEN", "AMDL_RUNTIME_CONFIG"}
	if got := UnreadEnv(environ); !reflect.DeepEqual(got, want) {
		t.Fatalf("UnreadEnv = %v, want %v", got, want)
	}
	if got := UnreadEnv([]string{"AMDL_URL=http://nas:18080", "AMDL_CATALOG_PROXY=socks5://warp:1080", "PATH=/bin"}); len(got) != 0 {
		t.Fatalf("UnreadEnv = %v, want none", got)
	}
}

func TestLoadEnvAndUnreadEnvCaseInsensitiveWindows(t *testing.T) {
	t.Parallel()
	environ := []string{
		"amdl_logging_level=debug",
		`Amdl_Database_Path=C:\Users\Alice\AMDL\amdl.db`,
		`amdl_config=C:\Users\Alice\AMDL\config.yaml`,
		"amdl_unknown_setting=1",
	}
	entries, _, err := loadEnv(environ, true)
	if err != nil {
		t.Fatalf("loadEnv(caseInsensitive=true): %v", err)
	}
	if string(entries["logging.level"]) != `"debug"` || string(entries["database.path"]) != `"C:\\Users\\Alice\\AMDL\\amdl.db"` {
		t.Fatalf("entries = %v", entries)
	}
	if got := unreadEnv(environ, true); !reflect.DeepEqual(got, []string{"amdl_unknown_setting"}) {
		t.Fatalf("unreadEnv(caseInsensitive=true) = %v, want [amdl_unknown_setting]", got)
	}
}
