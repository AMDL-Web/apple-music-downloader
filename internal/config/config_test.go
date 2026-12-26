package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

func TestMaxParallelWrapperRequestsMatchesAmcore(t *testing.T) {
	t.Parallel()
	if MaxParallelWrapperRequests != amcore.DefaultStoreMaxParallel {
		t.Fatalf("MaxParallelWrapperRequests = %d, want amcore.DefaultStoreMaxParallel (%d)", MaxParallelWrapperRequests, amcore.DefaultStoreMaxParallel)
	}
}

// Legacy config files may still carry tools.ffmpeg (or an empty tools section)
// and download.integrity_mode (full or quick); Load drops them silently so
// upgraded installs keep starting, and RetiredKeys reports them for startup
// warnings.
func TestLegacyFFmpegAndIntegrityModeLoadCompatibly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		body        string
		wantRetired []string
		wantCheck   bool
		wantAttempt int
		wantDBPath  string
		wantDLDir   string
	}{
		{
			name:        "integrity_mode full and tools.ffmpeg",
			body:        "download:\n  check_integrity: true\n  integrity_mode: full\ntools:\n  ffmpeg: /usr/local/bin/ffmpeg\n",
			wantRetired: []string{"download.integrity_mode", "tools.ffmpeg"},
			wantCheck:   true,
		},
		{
			name:        "integrity_mode quick only",
			body:        "download:\n  check_integrity: false\n  integrity_mode: quick\n",
			wantRetired: []string{"download.integrity_mode"},
			wantCheck:   false,
		},
		{
			name:        "commented-out null tools section",
			body:        "download:\n  check_integrity: true\ntools:\n  # ffmpeg: ffmpeg\n",
			wantRetired: nil,
			wantCheck:   true,
		},
		{
			name:        "empty tools map",
			body:        "download:\n  check_integrity: true\ntools: {}\n",
			wantRetired: nil,
			wantCheck:   true,
		},
		{
			name:        "yaml merged tools.ffmpeg and download.integrity_mode",
			body:        "download:\n  <<: {check_integrity: false, integrity_mode: full, max_attempts: 5}\ntools:\n  <<: {ffmpeg: /usr/bin/ffmpeg}\n",
			wantRetired: []string{"download.integrity_mode", "tools.ffmpeg"},
			wantCheck:   false,
			wantAttempt: 5,
		},
		{
			name:        "preserves unquoted numeric and date-like paths when stripping retired keys",
			body:        "database:\n  path: 001\ndownload:\n  downloads_dir: 2026-01-01\n  check_integrity: true\n  integrity_mode: full\ntools:\n  ffmpeg: /usr/bin/ffmpeg\n",
			wantRetired: []string{"download.integrity_mode", "tools.ffmpeg"},
			wantCheck:   true,
			wantDBPath:  "001",
			wantDLDir:   "2026-01-01",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, tc.body)
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load() error = %v, want backward-compatible load", err)
			}
			if cfg.Download.CheckIntegrity != tc.wantCheck {
				t.Fatalf("CheckIntegrity = %v, want %v", cfg.Download.CheckIntegrity, tc.wantCheck)
			}
			if tc.wantAttempt > 0 && cfg.Download.MaxAttempts != tc.wantAttempt {
				t.Fatalf("MaxAttempts = %d, want %d", cfg.Download.MaxAttempts, tc.wantAttempt)
			}
			if tc.wantDBPath != "" && cfg.Database.Path != tc.wantDBPath {
				t.Fatalf("Database.Path = %q, want %q", cfg.Database.Path, tc.wantDBPath)
			}
			if tc.wantDLDir != "" && cfg.Download.DownloadsDir != tc.wantDLDir {
				t.Fatalf("Download.DownloadsDir = %q, want %q", cfg.Download.DownloadsDir, tc.wantDLDir)
			}
			var got []string
			for _, r := range RetiredKeys(path) {
				got = append(got, r.Key)
			}
			if !reflect.DeepEqual(got, tc.wantRetired) {
				t.Fatalf("RetiredKeys() = %v, want %v", got, tc.wantRetired)
			}
		})
	}
	// Unknown keys under tools (direct or via YAML merge) must still fail startup.
	for _, body := range []string{
		"tools:\n  unknown_tool: foo\n",
		"tools:\n  <<: {ffmpeg: /usr/bin/ffmpeg, unknown_tool: foo}\n",
	} {
		if _, err := Load(writeConfig(t, body)); err == nil {
			t.Fatalf("Load() accepted unknown key under tools in %q", body)
		}
	}
}

func TestALACEscapeRepairDefaultLoadAndValidate(t *testing.T) {
	t.Parallel()
	cfg, err := Load(writeConfig(t, "download:\n  check_integrity: true\n"))
	if err != nil || cfg.Download.ALACEscapeRepair != ALACEscapeRepairEndOnly {
		t.Fatalf("Load() default alac_escape_repair = %q, %v; want %q", cfg.Download.ALACEscapeRepair, err, ALACEscapeRepairEndOnly)
	}
	for _, valid := range []string{ALACEscapeRepairNone, ALACEscapeRepairEndOnly, ALACEscapeRepairConceal} {
		c := Default()
		c.Download.ALACEscapeRepair = valid
		if err := c.Validate(); err != nil {
			t.Errorf("Validate() rejected valid alac_escape_repair %q: %v", valid, err)
		}
	}
	for _, bad := range []string{"", "ar24", "off", "END_ONLY"} {
		c := Default()
		c.Download.ALACEscapeRepair = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "download.alac_escape_repair") {
			t.Errorf("Validate() with alac_escape_repair=%q error = %v, want download.alac_escape_repair error", bad, err)
		}
	}
}

func TestReplayGainDefaultLoadAndValidate(t *testing.T) {
	t.Parallel()
	cfg, err := Load(writeConfig(t, "download:\n  check_integrity: true\n"))
	if err != nil || cfg.Download.ReplayGain != ReplayGainOff {
		t.Fatalf("Load() default replaygain = %q, %v; want %q", cfg.Download.ReplayGain, err, ReplayGainOff)
	}
	for _, valid := range []string{ReplayGainOff, ReplayGainTrack, ReplayGainAlbum} {
		c := Default()
		c.Download.ReplayGain = valid
		if err := c.Validate(); err != nil {
			t.Errorf("Validate() rejected valid replaygain %q: %v", valid, err)
		}
	}
	for _, bad := range []string{"", "on", "true", "ALBUM"} {
		c := Default()
		c.Download.ReplayGain = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "download.replaygain") {
			t.Errorf("Validate() with replaygain=%q error = %v, want download.replaygain error", bad, err)
		}
	}
}

func TestMediaCDNIPDefaultLoadAndValidate(t *testing.T) {
	t.Parallel()
	cfg, err := Load(writeConfig(t, "download:\n  check_integrity: true\n"))
	if err != nil || cfg.Download.MediaCDNIP != "" {
		t.Fatalf("Load() config without media_cdn_ip = %q, %v; want empty", cfg.Download.MediaCDNIP, err)
	}
	for _, valid := range []string{
		"",
		"17.253.85.134",
		"2403:300:a0a:f000::136",
		"127.0.0.1",
		"::1",
		"17.253.85.134,17.253.85.138",
		"17.253.85.134, 2403:300:a0a:f000::136, 17.253.85.138",
	} {
		c := Default()
		c.Download.MediaCDNIP = valid
		if err := c.Validate(); err != nil {
			t.Errorf("Validate() rejected valid media_cdn_ip %q: %v", valid, err)
		}
	}
	// Duplicate entries are deduplicated while preserving order.
	parsed, err := ParseMediaCDNIPs("17.253.85.134, 17.253.85.138, 17.253.85.134")
	if err != nil || len(parsed) != 2 || parsed[0].String() != "17.253.85.134" || parsed[1].String() != "17.253.85.138" {
		t.Fatalf("ParseMediaCDNIPs deduplication = %v, %v; want [17.253.85.134 17.253.85.138]", parsed, err)
	}

	tooMany := make([]string, MaxMediaCDNIPs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("17.253.85.%d", i+1)
	}
	for _, bad := range []string{
		"aod.itunes.apple.com",
		"17.253.85.134:443",
		"fe80::1%eth0",
		"0.0.0.0",
		" 17.253.85.134",
		"17.253.85.134 ",
		"17.253.85.134,",
		",17.253.85.134",
		"17.253.85.134,,17.253.85.138",
		"17.253.85.134, not-an-ip",
		strings.Join(tooMany, ","),
	} {
		c := Default()
		c.Download.MediaCDNIP = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "download.media_cdn_ip") {
			t.Errorf("Validate() with media_cdn_ip=%q error = %v, want download.media_cdn_ip error", bad, err)
		}
	}
}

func TestCatalogProxyDefaultLoadValidateAndRedact(t *testing.T) {
	t.Parallel()
	cfg, err := Load(writeConfig(t, "catalog:\n  language: en-US\n"))
	if err != nil || cfg.Catalog.Proxy != "" {
		t.Fatalf("Load() config without catalog.proxy = %q, %v; want empty", cfg.Catalog.Proxy, err)
	}
	for _, valid := range []string{
		"",
		"socks5://127.0.0.1:40000",
		"socks5h://warp:1080",
		"http://127.0.0.1:8080",
		"https://proxy.example.com:8443",
		"socks5://[::1]:1080",
		"socks5://alice:s3cr3t@127.0.0.1:1080",
		"HTTP://proxy.local:3128",
	} {
		c := Default()
		c.Catalog.Proxy = valid
		if err := c.Validate(); err != nil {
			t.Errorf("Validate() rejected valid catalog.proxy %q: %v", valid, err)
		}
	}
	for _, bad := range []string{
		"127.0.0.1:1080",
		"ftp://127.0.0.1:1080",
		"socks4://127.0.0.1:1080",
		"socks5://",
		"socks5://:1080",
		"socks5://127.0.0.1:0",
		"socks5://127.0.0.1:70000",
		"socks5://127.0.0.1:1080/path",
		"socks5://127.0.0.1:1080?x=1",
		"socks5://127.0.0.1:1080#frag",
		" socks5://127.0.0.1:1080",
		"socks5://user:supersecret@127.0.0.1:1080/bad",
	} {
		c := Default()
		c.Catalog.Proxy = bad
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "catalog.proxy") {
			t.Errorf("Validate() with catalog.proxy=%q error = %v, want catalog.proxy error", bad, err)
		}
		if err != nil && strings.Contains(err.Error(), "supersecret") {
			t.Errorf("Validate() leaked password in error: %v", err)
		}
	}
	if got := RedactProxyURL("socks5://127.0.0.1:40000"); got != "socks5://127.0.0.1:40000" {
		t.Errorf("RedactProxyURL(plain) = %q", got)
	}
	if got := RedactProxyURL("socks5://alice@127.0.0.1:1080"); got != "socks5://alice@127.0.0.1:1080" {
		t.Errorf("RedactProxyURL(user only) = %q", got)
	}
	if got := RedactProxyURL("socks5://alice:s3cr3t@127.0.0.1:1080"); got != "socks5://alice:...@127.0.0.1:1080" {
		t.Errorf("RedactProxyURL(user+pass) = %q", got)
	}
}

func TestValidateBoundsResourceAmplifyingDownloadSettings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		apply func(*Config, int)
		key   string
		max   int
	}{
		{name: "running jobs", apply: func(c *Config, value int) { c.Download.MaxRunningJobs = value }, key: "max_running_jobs", max: maxRunningJobsLimit},
		{name: "parallel downloads", apply: func(c *Config, value int) { c.Download.MaxParallelDownloads = value }, key: "max_parallel_downloads", max: maxGlobalPoolLimit},
		{name: "catalog parallel requests", apply: func(c *Config, value int) { c.Catalog.MaxParallelRequests = value }, key: "max_parallel_requests", max: maxGlobalPoolLimit},
		{name: "attempts", apply: func(c *Config, value int) { c.Download.MaxAttempts = value }, key: "max_attempts", max: maxAttemptsLimit},
		{name: "progress event interval", apply: func(c *Config, value int) { c.Download.ProgressEventIntervalMS = value }, key: "progress_event_interval_ms", max: maxProgressEventIntervalMSLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, value := range []int{tt.max + 1} {
				cfg := Default()
				tt.apply(&cfg, value)
				if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), tt.key) {
					t.Fatalf("Validate() with %s=%d error = %v, want %s bounds error", tt.key, value, err, tt.key)
				}
			}
			// Preserve the established compatibility contract: non-positive
			// values are normalized to one by their consumers.
			for _, value := range []int{-1, 0, 1, tt.max} {
				cfg := Default()
				tt.apply(&cfg, value)
				if err := cfg.Validate(); err != nil {
					t.Fatalf("Validate() rejected boundary %s=%d: %v", tt.key, value, err)
				}
			}
		})
	}
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// An unknown key fails startup with an error naming every unknown dotted key
// and the upgrade guide, so an operator upgrading from 1.x learns what to edit.
func TestLoadRejectsUnknownKeysNamingThemAndTheUpgradeGuide(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
		want []string
	}{
		{name: "typo", body: "download:\n  codec: alac\n", want: []string{"download.codec"}},
		{name: "unknown section", body: "storage:\n  path: x\n", want: []string{"storage"}},
		{
			name: "removed 1.x keys",
			body: "catalog:\n  media_user_token_priority: request\ndownload:\n  max_parallel_tracks: 5\n  max_parallel_metadata_requests: 5\n  max_parallel_media_downloads: 5\n",
			want: []string{
				"catalog.media_user_token_priority",
				"download.max_parallel_media_downloads, download.max_parallel_metadata_requests, download.max_parallel_tracks",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tt.body))
			if err == nil {
				t.Fatal("Load() accepted an unknown key")
			}
			for _, want := range append(tt.want, "docs/upgrading-to-2.0.md") {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("Load() error = %v, want it to contain %q", err, want)
				}
			}
		})
	}
}

// Apple's artwork URLs take a "{width}x{height}" size; anything else is an
// error there, after which the fetcher falls back to its standard sizes, so
// the setting would silently never apply.
func TestValidateCoverSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"5000x5000", "5000x5000"},
		{"600x600", "600x600"},
		{"1200x800", "1200x800"},
		{"1x1", "1x1"},
		{"5000", "5000x5000"},
		{"2000", "2000x2000"},
		{" 1400 ", "1400x1400"},
		{"\u30002000\u3000", "2000x2000"},
		{"2000×2000", "2000x2000"},
		{"2000X2000", "2000x2000"},
		{"2000 x 2000", "2000x2000"},
		{"2000\u3000×\u30001400", "2000x1400"},
		{"2000\u00a0×\u00a01400", "2000x1400"},
		{"1200*800", "1200x800"},
	} {
		norm, ok := NormalizeCoverSize(tc.raw)
		if !ok || norm != tc.want {
			t.Errorf("NormalizeCoverSize(%q) = (%q, %v), want (%q, true)", tc.raw, norm, ok, tc.want)
		}
		cfg := Default()
		cfg.Download.CoverSize = tc.raw
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() rejected cover_size %q: %v", tc.raw, err)
		}
	}
	for _, size := range []string{"big", "", "   ", "0", "05000", "0x0", "05000x5000", "5000x0", "5000x", "x5000"} {
		cfg := Default()
		cfg.Download.CoverSize = size
		if err := cfg.Validate(); err == nil || !strings.HasPrefix(err.Error(), "download.cover_size ") {
			t.Errorf("Validate() with cover_size %q = %v, want a download.cover_size error", size, err)
		}
	}
}

func TestNormalizeCoverSizeOnLoadAndOverrides(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("download:\n  cover_size: 2000\n  embed_cover_size: \"1400 × 1400\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() rejected shorthand cover_size: %v", err)
	}
	if cfg.Download.CoverSize != "2000x2000" {
		t.Errorf("CoverSize = %q, want 2000x2000", cfg.Download.CoverSize)
	}
	if cfg.Download.EmbedCoverSize != "1400x1400" {
		t.Errorf("EmbedCoverSize = %q, want 1400x1400", cfg.Download.EmbedCoverSize)
	}

	// Layered DB and env overrides normalize into canonical WxH.
	fromDB, _, err := ApplyDBEntries(Default(), map[string]json.RawMessage{
		"download.cover_size":       json.RawMessage(`"3000"`),
		"download.embed_cover_size": json.RawMessage(`"1200 X 800"`),
	})
	if err != nil {
		t.Fatalf("ApplyDBEntries: %v", err)
	}
	if fromDB.Download.CoverSize != "3000x3000" || fromDB.Download.EmbedCoverSize != "1200x800" {
		t.Fatalf("ApplyDBEntries cover sizes = (%q, %q), want (3000x3000, 1200x800)", fromDB.Download.CoverSize, fromDB.Download.EmbedCoverSize)
	}
	fromEnv, err := ApplyOverrideEntries(Default(), map[string]json.RawMessage{
		"download.cover_size": json.RawMessage(`"1400"`),
	})
	if err != nil {
		t.Fatalf("ApplyOverrideEntries: %v", err)
	}
	if fromEnv.Download.CoverSize != "1400x1400" {
		t.Fatalf("ApplyOverrideEntries CoverSize = %q, want 1400x1400", fromEnv.Download.CoverSize)
	}

	// --init seed accepts shorthand and passes read-back verification.
	seedPath := filepath.Join(dir, "seeded.yaml")
	if _, err := EnsureFile(seedPath, []byte("download:\n  cover_size: \"5000x5000\"\n"), Seed{Key: "download.cover_size", Value: "2000"}, Seed{Key: "download.embed_cover_size", Value: "1400×1400"}); err != nil {
		t.Fatalf("EnsureFile with cover_size seeds: %v", err)
	}
	seeded, err := Load(seedPath)
	if err != nil {
		t.Fatalf("Load seeded: %v", err)
	}
	if seeded.Download.CoverSize != "2000x2000" || seeded.Download.EmbedCoverSize != "1400x1400" {
		t.Fatalf("seeded cover sizes = (%q, %q), want (2000x2000, 1400x1400)", seeded.Download.CoverSize, seeded.Download.EmbedCoverSize)
	}
}

func TestValidateAndResolveEmbedCoverOverrides(t *testing.T) {
	t.Parallel()
	for _, size := range []string{"", "original", "Original", "0x0ss", "5000x5000", "1400x1400", "600x600", "1200x800", "1400", "1400×1400", "1400 X 1400"} {
		cfg := Default()
		cfg.Download.EmbedCoverSize = size
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() rejected embed_cover_size %q: %v", size, err)
		}
	}
	for _, size := range []string{"big", "   ", "0", "01400", "0x0", "01400x1400", "1400x0"} {
		cfg := Default()
		cfg.Download.EmbedCoverSize = size
		if err := cfg.Validate(); err == nil || !strings.HasPrefix(err.Error(), "download.embed_cover_size ") {
			t.Errorf("Validate() with embed_cover_size %q = %v, want download.embed_cover_size error", size, err)
		}
	}
	for _, format := range []string{"", "jpg", "jpg-100", "jpeg", "png"} {
		cfg := Default()
		cfg.Download.EmbedCoverFormat = format
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() rejected embed_cover_format %q: %v", format, err)
		}
	}
	for _, format := range []string{"webp", "gif", "JPG"} {
		cfg := Default()
		cfg.Download.EmbedCoverFormat = format
		if err := cfg.Validate(); err == nil || !strings.HasPrefix(err.Error(), "download.embed_cover_format ") {
			t.Errorf("Validate() with embed_cover_format %q = %v, want download.embed_cover_format error", format, err)
		}
	}

	cfg := Default()
	cfg.Download.CoverSize = "5000x5000"
	cfg.Download.CoverFormat = "png"
	if got := cfg.Download.EffectiveEmbedCoverSize(); got != "5000x5000" {
		t.Fatalf("EffectiveEmbedCoverSize() default = %q, want 5000x5000", got)
	}
	if got := cfg.Download.EffectiveEmbedCoverFormat(); got != "png" {
		t.Fatalf("EffectiveEmbedCoverFormat() default = %q, want png", got)
	}
	cfg.Download.EmbedCoverSize = "1400x1400"
	cfg.Download.EmbedCoverFormat = "jpg"
	if got := cfg.Download.EffectiveEmbedCoverSize(); got != "1400x1400" {
		t.Fatalf("EffectiveEmbedCoverSize() override = %q, want 1400x1400", got)
	}
	if got := cfg.Download.EffectiveEmbedCoverFormat(); got != "jpg" {
		t.Fatalf("EffectiveEmbedCoverFormat() override = %q, want jpg", got)
	}
}

// Load fails on a value it cannot honour, and the error names the offending
// key so an operator knows what to edit.
func TestLoadRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body, want string
	}{
		{"logging level", "logging:\n  level: trace\n", "logging"},
		{"logging all disabled", "logging:\n  console: false\n  buffer_size: 0\n", "logging"},
		{"explicit empty value", "catalog:\n  album_track_url_mode: \"\"\n", "album_track_url_mode"},
		// 2.0 removed developer-token signing. A config that still sets one of
		// its keys fails startup instead of being silently ignored, so an
		// install that relied on the signed token notices the change.
		{"removed signing private key", "catalog:\n  apple_music_private_key_path: \"x\"\n", "apple_music_private_key_path"},
		{"unknown tag", "download:\n  disabled_tags: [LYRICS]\n", "disabled_tags"},
		{"duplicate tag", "download:\n  disabled_tags: [ARTISTSORT, ARTISTSORT]\n", "disabled_tags"},
		{"unknown lyrics file", "download:\n  lyrics_files: [json]\n", "lyrics_files"},
		{"duplicate lyrics file", "download:\n  lyrics_files: [lrc, lrc]\n", "lyrics_files"},
		{"unknown motion cover file", "download:\n  motion_cover_files: [wide]\n", "motion_cover_files"},
		{"duplicate motion cover file", "download:\n  motion_cover_files: [square, square]\n", "motion_cover_files"},
		{"unknown motion cover quality", "download:\n  motion_cover_quality: av1\n", "motion_cover_quality"},
		{"unknown lyrics timing", "download:\n  lyrics_timing: syllable\n", "lyrics_timing"},
		{"unknown file timing", "download:\n  lyrics_file_timing: syllable\n", "lyrics_file_timing"},
		{"unknown file extras", "download:\n  lyrics_file_extras: romanization\n", "lyrics_file_extras"},
		// 1.x lyrics keys are gone in 2.0; a config that still has one must
		// fail loudly instead of silently dropping the setting.
		{"removed save_lyrics_file", "download:\n  save_lyrics_file: true\n", "save_lyrics_file"},
		{"unknown lyrics extra", "download:\n  lyrics_extras: [translation, romanization]\n", "lyrics_extras"},
		{"unknown codec in priority", "download:\n  quality_priority: [alac, flac]\n", "flac"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, tt.body)); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Load() error = %v, want an error naming %q", err, tt.want)
			}
		})
	}
}

func TestLoadAcceptsExplicitFallbackAndHonorsExistingPriorityLiterally(t *testing.T) {
	t.Parallel()
	explicit, err := Load(writeConfig(t, "download:\n  quality_priority: [alac, aac, he]\n"))
	if err != nil {
		t.Fatalf("Load explicit priority: %v", err)
	}
	if !reflect.DeepEqual(explicit.Download.QualityPriority, []string{"alac", "aac", "he"}) {
		t.Fatalf("explicit quality_priority = %v, want [alac aac he]", explicit.Download.QualityPriority)
	}
	// Existing config.yaml files with only ["alac"] must be honored literally
	// without silently rewriting or appending fallbacks.
	strict, err := Load(writeConfig(t, "download:\n  quality_priority: [alac]\n"))
	if err != nil {
		t.Fatalf("Load alac-only: %v", err)
	}
	if !reflect.DeepEqual(strict.Download.QualityPriority, []string{"alac"}) {
		t.Fatalf("alac-only quality_priority = %v, want [alac]", strict.Download.QualityPriority)
	}
}

// TestLoadClampsResourceLimitsFromFile covers machine-managed config files
// that may hold values above limits introduced by a newer backend.
func TestLoadClampsResourceLimitsFromFile(t *testing.T) {
	t.Parallel()
	path := writeConfig(t, "catalog:\n  max_parallel_requests: 200\ndownload:\n  max_running_jobs: 100\n  max_parallel_downloads: 200\n  max_attempts: 50\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() with over-limit values failed: %v", err)
	}
	if cfg.Catalog.MaxParallelRequests != maxGlobalPoolLimit {
		t.Fatalf("Load() did not clamp catalog values: %+v", cfg.Catalog)
	}
	if cfg.Download.MaxRunningJobs != maxRunningJobsLimit || cfg.Download.MaxParallelDownloads != maxGlobalPoolLimit || cfg.Download.MaxAttempts != maxAttemptsLimit {
		t.Fatalf("Load() did not clamp download values: %+v", cfg.Download)
	}
}

// Validate returns the first violation; with several invalid keys of one group
// the message must not depend on map iteration order.
func TestValidateReportsViolationsInKeyOrder(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.Catalog.MaxParallelRequests = maxGlobalPoolLimit + 1
	cfg.Logging.BufferSize = -1
	cfg.Download.LibraryPathFormat = ""
	cfg.Download.StationPathFormat = ""
	for range 20 {
		if err := cfg.Validate(); err == nil || !strings.HasPrefix(err.Error(), "logging.buffer_size ") {
			t.Fatalf("Validate() = %v, want the logging.buffer_size error every time", err)
		}
	}
	cfg.Logging = Default().Logging
	for range 20 {
		if err := cfg.Validate(); err == nil || !strings.HasPrefix(err.Error(), "catalog.max_parallel_requests ") {
			t.Fatalf("Validate() = %v, want the catalog.max_parallel_requests error every time", err)
		}
	}
	cfg.Catalog = Default().Catalog
	for range 20 {
		if err := cfg.Validate(); err == nil || !strings.HasPrefix(err.Error(), "download.library_path_format ") {
			t.Fatalf("Validate() = %v, want the download.library_path_format error every time", err)
		}
	}
}

// download.force_overwrite, wrapper.data_dir and catalog.media_user_token were
// written into config.yaml by PUT /api/v1/config. Their removal must not stop
// an upgraded install: Load drops them, RetiredKeys names them for the startup
// warning, and the other keys of their sections still load.
func TestLoadDropsRetiredKeys(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		body        string
		wantRetired []string
		check       func(t *testing.T, cfg Config)
	}{
		{
			name:        "force_overwrite",
			body:        "download:\n  force_overwrite: true\n  max_attempts: 5\n",
			wantRetired: []string{"download.force_overwrite"},
			check: func(t *testing.T, cfg Config) {
				if cfg.Download.MaxAttempts != 5 {
					t.Fatalf("max_attempts = %d, want 5 from the file", cfg.Download.MaxAttempts)
				}
			},
		},
		{
			name:        "wrapper retired keys",
			body:        "wrapper:\n  address: \"http://10.0.0.1:12340\"\n  data_dir: /wrapper-data\n  login_timeout_seconds: 90\ncatalog:\n  media_user_token: old-token\n  language: en-US\n",
			wantRetired: []string{"catalog.media_user_token", "wrapper.data_dir", "wrapper.login_timeout_seconds"},
			check: func(t *testing.T, cfg Config) {
				if cfg.Catalog.Language != "en-US" {
					t.Fatalf("kept keys lost: catalog %+v", cfg.Catalog)
				}
				if cfg.Wrapper.Address != "http://10.0.0.1:12340" {
					t.Fatalf("wrapper keys lost: %+v", cfg.Wrapper)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, tt.body)
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load() error = %v, want the retired keys dropped", err)
			}
			tt.check(t, cfg)
			var got []string
			for _, r := range RetiredKeys(path) {
				if r.Replacement == "" {
					t.Fatalf("retired key %s has no replacement text", r.Key)
				}
				got = append(got, r.Key)
			}
			if !reflect.DeepEqual(got, tt.wantRetired) {
				t.Fatalf("RetiredKeys() = %v, want %v", got, tt.wantRetired)
			}
		})
	}
	if got := RetiredKeys(writeConfig(t, "download:\n  max_attempts: 5\n")); len(got) != 0 {
		t.Fatalf("RetiredKeys() of a current file = %+v, want none", got)
	}
}

func TestValidateGiveUpAfterRuns(t *testing.T) {
	t.Parallel()
	if got := Default().Download.GiveUpAfterRuns; got != 3 {
		t.Fatalf("default give_up_after_runs = %d, want 3", got)
	}
	for _, value := range []int{0, 1, giveUpAfterRunsLimit} {
		cfg := Default()
		cfg.Download.GiveUpAfterRuns = value
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() rejected give_up_after_runs=%d: %v", value, err)
		}
	}
	for _, value := range []int{-1, giveUpAfterRunsLimit + 1} {
		cfg := Default()
		cfg.Download.GiveUpAfterRuns = value
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "give_up_after_runs") {
			t.Errorf("Validate() with give_up_after_runs=%d error = %v, want a bounds error", value, err)
		}
	}
}

// A file a program writes for itself loses the keys this version removed,
// and keeps every other value.
func TestLoadGeneratedDropsRemovedKeys(t *testing.T) {
	t.Parallel()
	path := writeConfig(t, "download:\n  memory_mode: low\n  max_attempts: 7\nstorage:\n  path: x\ncatalog:\n  language: en-US\n")
	if _, err := Load(path); err == nil {
		t.Fatal("Load accepted removed keys")
	}
	cfg, dropped, err := LoadGenerated(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(dropped, ",") != "download.memory_mode,storage" {
		t.Errorf("dropped %v", dropped)
	}
	if cfg.Download.MaxAttempts != 7 || cfg.Catalog.Language != "en-US" {
		t.Errorf("kept max_attempts %d, language %q", cfg.Download.MaxAttempts, cfg.Catalog.Language)
	}
}

func TestValidateCatalogLanguage(t *testing.T) {
	t.Parallel()
	if got := Default().Catalog.Language; got != "" {
		t.Fatalf("default catalog.language = %q, want empty (follow storefront)", got)
	}
	for _, valid := range []string{"", "en", "ja", "en-US", "zh-Hans_CN", "zh-Hans-CN", "zh-Hant_TW", "es-419"} {
		cfg := Default()
		cfg.Catalog.Language = valid
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() rejected catalog.language=%q: %v", valid, err)
		}
	}
	for _, invalid := range []string{" ", " en-US", "en-US ", "123", "a", "zh Hans", "en/US", "en-US&foo=1"} {
		cfg := Default()
		cfg.Catalog.Language = invalid
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "catalog.language") {
			t.Errorf("Validate() with catalog.language=%q error = %v, want catalog.language error", invalid, err)
		}
	}
}

func TestValidateWrapperMaxRequestsPerSecond(t *testing.T) {
	t.Parallel()
	if got := Default().Wrapper.MaxRequestsPerSecond; got != 5 {
		t.Fatalf("default wrapper.max_requests_per_second = %d, want 5", got)
	}
	for _, valid := range []int{0, 1, 5, 50, 1000} {
		cfg := Default()
		cfg.Wrapper.MaxRequestsPerSecond = valid
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() rejected wrapper.max_requests_per_second=%d: %v", valid, err)
		}
	}
	for _, invalid := range []int{-1, 1001} {
		cfg := Default()
		cfg.Wrapper.MaxRequestsPerSecond = invalid
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "wrapper.max_requests_per_second") {
			t.Errorf("Validate() with wrapper.max_requests_per_second=%d error = %v, want wrapper.max_requests_per_second error", invalid, err)
		}
	}
}

func TestValidateStorageDirectoriesNonEmpty(t *testing.T) {
	t.Parallel()
	for _, empty := range []string{"", "   "} {
		cfg := Default()
		cfg.Download.DownloadsDir = empty
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "download.downloads_dir") {
			t.Errorf("Validate() with downloads_dir=%q error = %v, want download.downloads_dir error", empty, err)
		}
		cfg = Default()
		cfg.Download.TempDir = empty
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "download.temp_dir") {
			t.Errorf("Validate() with temp_dir=%q error = %v, want download.temp_dir error", empty, err)
		}
	}
}
