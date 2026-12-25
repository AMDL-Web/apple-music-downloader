package config

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestIsPortableKeyAccountsForEveryConfigField(t *testing.T) {
	t.Parallel()

	wantExcluded := map[string]bool{
		"server.listen":                               true,
		"database.path":                               true,
		"logging.level":                               true,
		"logging.console":                             true,
		"logging.access_log":                          true,
		"logging.buffer_size":                         true,
		"wrapper.enabled":                             true,
		"wrapper.address":                             true,
		"wrapper.token":                               true,
		"wrapper.timeout_seconds":                     true,
		"wrapper.max_requests_per_second":             true,
		"catalog.proxy":                               true,
		"download.downloads_dir":                      true,
		"download.temp_dir":                           true,
		"download.media_cdn_ip":                       true,
		"download.artist_separator":                   true,
		"download.alac_repair_remote_enabled":         true,
		"download.alac_repair_remote_url":             true,
		"download.alac_repair_remote_token":           true,
		"download.alac_repair_remote_timeout_seconds": true,
		"simulate.enabled":                            true,
		"simulate.min_speed_kbps":                     true,
		"simulate.max_speed_kbps":                     true,
	}

	seen := map[string]bool{}
	for _, f := range configFields() {
		seen[f.key] = true
		got := IsPortableKey(f.key)
		want := !wantExcluded[f.key]
		if got != want {
			t.Errorf("IsPortableKey(%q) = %v, want %v", f.key, got, want)
		}
	}

	for key := range wantExcluded {
		if !seen[key] {
			t.Errorf("excluded key %q no longer exists in Config", key)
		}
	}

	for _, unknown := range []string{"", "unknown", "download.nonexistent", "server.port", "wrapper.secret"} {
		if IsPortableKey(unknown) {
			t.Errorf("IsPortableKey(%q) = true, want false", unknown)
		}
	}
}

func TestPortableExportNeverIncludesSecretsOrMachinePaths(t *testing.T) {
	t.Parallel()

	cfg := Default()
	cfg.Server.Listen = "0.0.0.0:19999"
	cfg.Database.Path = "/secret/db/amdl.db"
	cfg.Logging.Level = "debug"
	cfg.Logging.Console = false
	cfg.Logging.AccessLog = true
	cfg.Logging.BufferSize = 500
	cfg.Wrapper.Enabled = true
	cfg.Wrapper.Address = "https://relay.internal:8443"
	cfg.Wrapper.Token = "super-secret-wrapper-token"
	cfg.Wrapper.TimeoutSeconds = 45
	cfg.Wrapper.MaxRequestsPerSecond = 12
	cfg.Catalog.Proxy = "socks5://user:super-secret-proxy-pass@127.0.0.1:1080"
	cfg.Catalog.DefaultStorefront = "jp"
	cfg.Catalog.Language = "ja-JP"
	cfg.Download.DownloadsDir = "/mnt/nas/music"
	cfg.Download.TempDir = "/mnt/nvme/tmp"
	cfg.Download.MediaCDNIP = "17.253.144.10"
	cfg.Download.ArtistSeparator = "; "
	cfg.Download.LosslessFormat = LosslessFormatFLAC
	cfg.Download.FLACCompressionLevel = 8
	cfg.Download.ReplayGain = ReplayGainAlbum
	cfg.Simulate.Enabled = true
	cfg.Simulate.MinSpeedKBps = 100
	cfg.Simulate.MaxSpeedKBps = 200
	cfg.LibrarySync.Enabled = true
	cfg.LibrarySync.IntervalMinutes = 30
	cfg.AppleLibrary.SyncIntervalMinutes = 60
	cfg.AppleLibrary.FullSyncHours = 12

	raw, err := MarshalPortableExport(cfg)
	if err != nil {
		t.Fatalf("MarshalPortableExport: %v", err)
	}
	text := string(raw)

	for _, forbidden := range []string{
		"super-secret-wrapper-token",
		"super-secret-proxy-pass",
		"relay.internal",
		"/mnt/nas/music",
		"/mnt/nvme/tmp",
		"/secret/db/amdl.db",
		"0.0.0.0:19999",
		"17.253.144.10",
		`"server"`,
		`"database"`,
		`"logging"`,
		`"wrapper"`,
		`"simulate"`,
		`"proxy"`,
		`"downloads_dir"`,
		`"temp_dir"`,
		`"media_cdn_ip"`,
		`"artist_separator"`,
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("portable export leaked forbidden token %q:\n%s", forbidden, text)
		}
	}

	// Verify envelope shape and roundtrip parse.
	var env PortableExport
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if env.Schema != PortableSchemaVersion {
		t.Fatalf("schema = %d, want %d", env.Schema, PortableSchemaVersion)
	}
	for _, sec := range []string{"catalog", "download", "library_sync", "apple_library"} {
		if _, ok := env.Config[sec]; !ok {
			t.Errorf("portable export missing section %q", sec)
		}
	}

	parsed, keys, err := ParsePortableExport(raw)
	if err != nil {
		t.Fatalf("ParsePortableExport: %v", err)
	}
	if len(keys) == 0 {
		t.Fatal("ParsePortableExport returned 0 keys")
	}

	// Apply onto a distinct target installation and verify all portable values
	// transfer while machine-local fields on the target remain intact.
	target := Default()
	target.Server.Listen = "127.0.0.1:18081"
	target.Database.Path = "/local/target.db"
	target.Wrapper.Address = "https://target-wrapper.local"
	target.Wrapper.Token = "target-token"
	target.Catalog.Proxy = "http://target-proxy:8080"
	target.Download.DownloadsDir = "/local/music"
	target.Download.TempDir = "/local/tmp"
	target.Download.MediaCDNIP = "17.253.144.20"

	merged, applied, skipped, err := ApplyPortable(target, parsed, nil)
	if err != nil {
		t.Fatalf("ApplyPortable: %v", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped = %v, want empty", skipped)
	}
	if merged.Catalog.DefaultStorefront != "jp" ||
		merged.Catalog.Language != "ja-JP" ||
		merged.Download.LosslessFormat != LosslessFormatFLAC ||
		merged.Download.FLACCompressionLevel != 8 ||
		merged.Download.ReplayGain != ReplayGainAlbum ||
		!merged.LibrarySync.Enabled ||
		merged.LibrarySync.IntervalMinutes != 30 ||
		merged.AppleLibrary.SyncIntervalMinutes != 60 ||
		merged.AppleLibrary.FullSyncHours != 12 {
		t.Fatalf("portable preferences did not transfer: %+v", merged)
	}
	for _, wantKey := range []string{
		"catalog.default_storefront",
		"catalog.language",
		"download.lossless_format",
		"download.flac_compression_level",
		"download.replaygain",
		"library_sync.enabled",
		"library_sync.interval_minutes",
		"apple_library.sync_interval_minutes",
		"apple_library.full_sync_hours",
	} {
		if !slices.Contains(applied, wantKey) {
			t.Errorf("applied_keys = %v, missing %q", applied, wantKey)
		}
	}
	if merged.Server.Listen != target.Server.Listen ||
		merged.Database.Path != target.Database.Path ||
		merged.Wrapper != target.Wrapper ||
		merged.Catalog.Proxy != target.Catalog.Proxy ||
		merged.Download.DownloadsDir != target.Download.DownloadsDir ||
		merged.Download.TempDir != target.Download.TempDir ||
		merged.Download.MediaCDNIP != target.Download.MediaCDNIP {
		t.Fatalf("machine-local fields were altered on import")
	}
}

func TestParsePortableExportRejections(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		body         string
		wantRejected []string
		wantErrSub   string
	}{
		{
			name:       "empty",
			body:       "   ",
			wantErrSub: "empty",
		},
		{
			name:       "malformed json",
			body:       `{"schema": 1, "config": {`,
			wantErrSub: "invalid portable config JSON",
		},
		{
			name:       "trailing tokens",
			body:       `{"schema": 1, "config": {}} {}`,
			wantErrSub: "trailing",
		},
		{
			name:       "missing schema",
			body:       `{"config": {}}`,
			wantErrSub: `"schema"`,
		},
		{
			name:       "wrong schema version",
			body:       `{"schema": 2, "config": {}}`,
			wantErrSub: "unsupported portable config schema version 2",
		},
		{
			name:       "float schema version",
			body:       `{"schema": 1.5, "config": {}}`,
			wantErrSub: "integer 1",
		},
		{
			name:       "string schema version",
			body:       `{"schema": "1", "config": {}}`,
			wantErrSub: "integer 1",
		},
		{
			name:       "unknown top-level field",
			body:       `{"schema": 1, "config": {}, "extra": true}`,
			wantErrSub: "unknown top-level field",
		},
		{
			name:       "missing config object",
			body:       `{"schema": 1}`,
			wantErrSub: `"config"`,
		},
		{
			name:       "config not an object",
			body:       `{"schema": 1, "config": []}`,
			wantErrSub: "JSON object",
		},
		{
			name:         "rejects secrets and machine paths",
			body:         `{"schema":1,"config":{"server":{"listen":":8080"},"database":{"path":"/tmp/db"},"wrapper":{"address":"https://w","token":"secret"},"catalog":{"proxy":"socks5://127.0.0.1:1080","default_storefront":"us"},"download":{"downloads_dir":"/music","temp_dir":"/tmp","media_cdn_ip":"1.2.3.4","artist_separator":"; "},"logging":{"level":"debug"},"simulate":{"enabled":true}}}`,
			wantRejected: []string{"catalog.proxy", "database.path", "download.artist_separator", "download.downloads_dir", "download.media_cdn_ip", "download.temp_dir", "logging.level", "server.listen", "simulate.enabled", "wrapper.address", "wrapper.token"},
		},
		{
			name:         "rejects unknown key",
			body:         `{"schema":1,"config":{"download":{"future_magic_flag":true}}}`,
			wantRejected: []string{"download.future_magic_flag"},
		},
		{
			name:         "rejects non-object section",
			body:         `{"schema":1,"config":{"download":"bad"}}`,
			wantRejected: []string{"download"},
		},
		{
			name:       "rejects null leaf",
			body:       `{"schema":1,"config":{"download":{"cover_format":null}}}`,
			wantErrSub: "must not be null",
		},
		{
			name:       "rejects wrong leaf type",
			body:       `{"schema":1,"config":{"download":{"max_attempts":"three"}}}`,
			wantErrSub: "must be an integer",
		},
		{
			name:       "rejects float for int leaf",
			body:       `{"schema":1,"config":{"download":{"max_attempts":3.5}}}`,
			wantErrSub: "must be an integer",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, rejected, err := ParsePortableExport([]byte(tc.body))
			if err == nil {
				t.Fatalf("ParsePortableExport succeeded, want error")
			}
			if len(tc.wantRejected) > 0 {
				var rejectErr *PortableRejectError
				if !errors.As(err, &rejectErr) {
					t.Fatalf("err = %T (%v), want *PortableRejectError", err, err)
				}
				if !reflect.DeepEqual(rejectErr.Keys, tc.wantRejected) || !reflect.DeepEqual(rejected, tc.wantRejected) {
					t.Fatalf("rejected = %v (err keys %v), want %v", rejected, rejectErr.Keys, tc.wantRejected)
				}
				return
			}
			if tc.wantErrSub != "" && !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSub)
			}
		})
	}
}

func TestApplyPortableSkipsLockedKeysAndNormalizesCoverSize(t *testing.T) {
	t.Parallel()

	raw := []byte(`{
		"schema": 1,
		"config": {
			"catalog": { "default_storefront": "jp" },
			"download": {
				"cover_size": "2000",
				"lossless_format": "flac",
				"max_running_jobs": 8
			}
		}
	}`)
	parsed, _, err := ParsePortableExport(raw)
	if err != nil {
		t.Fatalf("ParsePortableExport: %v", err)
	}

	base := Default()
	base.Download.MaxRunningJobs = 4
	locked := map[string]bool{
		"download.max_running_jobs": true,
	}

	merged, applied, skipped, err := ApplyPortable(base, parsed, func(k string) bool { return locked[k] })
	if err != nil {
		t.Fatalf("ApplyPortable: %v", err)
	}
	if merged.Download.MaxRunningJobs != 4 {
		t.Fatalf("locked key max_running_jobs = %d, want 4", merged.Download.MaxRunningJobs)
	}
	if merged.Download.CoverSize != "2000x2000" {
		t.Fatalf("cover_size = %q, want 2000x2000", merged.Download.CoverSize)
	}
	if merged.Download.LosslessFormat != LosslessFormatFLAC || merged.Catalog.DefaultStorefront != "jp" {
		t.Fatalf("unlocked keys not applied: %+v", merged)
	}
	wantApplied := []string{"catalog.default_storefront", "download.cover_size", "download.lossless_format"}
	if !reflect.DeepEqual(applied, wantApplied) {
		t.Fatalf("applied = %v, want %v", applied, wantApplied)
	}
	wantSkipped := []string{"download.max_running_jobs"}
	if !reflect.DeepEqual(skipped, wantSkipped) {
		t.Fatalf("skipped = %v, want %v", skipped, wantSkipped)
	}
}

func TestConfigJSONAndYAMLTagsMatch(t *testing.T) {
	t.Parallel()

	cfgType := reflect.TypeOf(Config{})
	for i := 0; i < cfgType.NumField(); i++ {
		sec := cfgType.Field(i)
		secYAML, _, _ := strings.Cut(sec.Tag.Get("yaml"), ",")
		secJSON, _, _ := strings.Cut(sec.Tag.Get("json"), ",")
		if secYAML != secJSON {
			t.Errorf("section %s yaml tag %q != json tag %q", sec.Name, secYAML, secJSON)
		}
		for j := 0; j < sec.Type.NumField(); j++ {
			f := sec.Type.Field(j)
			fYAML, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			fJSON, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if fYAML != fJSON {
				t.Errorf("field %s.%s yaml tag %q != json tag %q", sec.Name, f.Name, fYAML, fJSON)
			}
		}
	}
}
