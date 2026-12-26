package config

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func FuzzLoadAndParsePartialYAML(f *testing.F) {
	if defYAML, err := yaml.Marshal(Default()); err == nil {
		f.Add(defYAML)
	}
	f.Add([]byte("logging:\n  level: debug\ndownload:\n  force_overwrite: true\ntools:\n  ffmpeg: /usr/bin/ffmpeg\n"))
	f.Add([]byte("base: &b\n  level: warn\nlogging:\n  <<: *b\n"))
	f.Add([]byte("tools: null\nlogging:\n  level: info\n"))
	f.Add([]byte("# comment only\n"))
	f.Add([]byte(""))
	// YAML billion-laughs alias bomb (must remain bounded in dropRetiredKeys/explicitKeys).
	f.Add([]byte("a: &a [1, 1]\nb: &b [*a, *a]\nc: &c [*b, *b]\nd: &d [*c, *c]\ne: &e [*d, *d]\nf: &f [*e, *e]\ng: &g [*f, *f]\nh: &h [*g, *g]\ni: &i [*h, *h]\nj: &j [*i, *i]\nk: &k [*j, *j]\nl: &l [*k, *k]\nm: &m [*l, *l]\nn: &n [*m, *m]\no: &o [*n, *n]\np: &p [*o, *o]\n"))
	// Cyclic YAML alias.
	f.Add([]byte("tools:\n  ffmpeg: x\na: &a [*a]\n"))
	// Sequence merge bomb.
	f.Add([]byte("m0: &m0 {x: 1}\nm1: &m1 {<<: [*m0, *m0]}\nm2: &m2 {<<: [*m1, *m1]}\nm3: &m3 {<<: [*m2, *m2]}\nm4: &m4 {<<: [*m3, *m3]}\nm5: &m5 {<<: [*m4, *m4]}\n"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 64<<10 {
			raw = raw[:64<<10]
		}
		_, _ = dropRetiredKeys(raw)
		_ = unknownKeys(raw)
		_ = explicitKeys(raw)
		_, _ = ParsePartial("fuzz.yaml", raw, false)
		_, _ = ParsePartial("fuzz.yaml", raw, true)

		cfg, err := loadBytes("fuzz.yaml", raw)
		if err != nil {
			return
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("loadBytes returned invalid config: %v", err)
		}
		// Round-trip stability: marshaling a loaded valid Config back to YAML
		// and loading it again must yield an identical Config.
		out, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatalf("yaml.Marshal(loaded cfg): %v", err)
		}
		again, err := loadBytes("roundtrip.yaml", out)
		if err != nil {
			t.Fatalf("loadBytes(roundtrip) failed: %v\n%s", err, out)
		}
		if !reflect.DeepEqual(cfg, again) {
			t.Fatalf("YAML round-trip mismatch:\nfirst: %+v\nagain: %+v", cfg, again)
		}
	})
}

func FuzzParsePortableExport(f *testing.F) {
	if defJSON, err := MarshalPortableExport(Default()); err == nil {
		f.Add(defJSON)
	}
	f.Add([]byte(`{"schema":1,"config":{"catalog":{"default_storefront":"jp","language":"ja-JP"},"download":{"cover_size":"2000","lossless_format":"flac","flac_compression_level":8}}}`))
	f.Add([]byte("\xef\xbb\xbf{\"schema\":1,\"config\":{}}"))
	f.Add([]byte(`{"schema":1,"config":{"wrapper":{"token":"secret"},"download":{"downloads_dir":"/tmp"}}}`))
	f.Add([]byte(`{"schema":1,"config":{"download":{"disabled_tags":[null]}}}`))
	f.Add([]byte(`{"schema":1,"config":{"download":{"max_attempts":3.5}}}`))
	f.Add([]byte(`{"schema":1,"config":{}} trailing`))
	f.Add([]byte(`{"schema":2,"config":{}}`))
	f.Add([]byte(`{`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > MaxPortableExportBytes+64 {
			raw = raw[:MaxPortableExportBytes+64]
		}
		parsed, keys, err := ParsePortableExport(raw)
		if err != nil {
			return
		}
		if !slices.IsSorted(keys) {
			t.Fatalf("ParsePortableExport returned unsorted keys: %v", keys)
		}
		for _, k := range keys {
			if !IsPortableKey(k) {
				t.Fatalf("ParsePortableExport accepted non-portable key %q", k)
			}
		}

		// Applying parsed portable config must never alter secrets or machine-local fields.
		base := Default()
		base.Server.Listen = "127.0.0.1:19090"
		base.Database.Path = "/sentinel/amdl.db"
		base.Logging.Level = "warn"
		base.Wrapper.Address = "https://sentinel.example.com"
		base.Wrapper.Token = "sentinel-wrapper-token"
		base.Catalog.Proxy = "socks5://user:sentinel-proxy@127.0.0.1:1080"
		base.Download.DownloadsDir = "/sentinel/downloads"
		base.Download.TempDir = "/sentinel/tmp"
		base.Download.MediaCDNIP = "17.253.85.134"
		base.Download.ArtistSeparator = "; "
		base.Download.ALACRepairRemoteEnabled = true
		base.Download.ALACRepairRemoteURL = "https://repair.example.com"
		base.Download.ALACRepairRemoteToken = "sentinel-repair-token"
		base.Download.ALACRepairRemoteTimeoutSeconds = 45
		base.Simulate.Enabled = true

		merged, _, skipped, err := ApplyPortable(base, parsed, nil)
		if err != nil {
			t.Fatalf("ApplyPortable failed on ParsePortableExport output: %v", err)
		}
		if len(skipped) != 0 {
			t.Fatalf("ApplyPortable with nil skip returned skipped=%v", skipped)
		}
		if merged.Server != base.Server ||
			merged.Database != base.Database ||
			merged.Logging != base.Logging ||
			merged.Wrapper != base.Wrapper ||
			merged.Catalog.Proxy != base.Catalog.Proxy ||
			merged.Download.DownloadsDir != base.Download.DownloadsDir ||
			merged.Download.TempDir != base.Download.TempDir ||
			merged.Download.MediaCDNIP != base.Download.MediaCDNIP ||
			merged.Download.ArtistSeparator != base.Download.ArtistSeparator ||
			merged.Download.ALACRepairRemoteEnabled != base.Download.ALACRepairRemoteEnabled ||
			merged.Download.ALACRepairRemoteURL != base.Download.ALACRepairRemoteURL ||
			merged.Download.ALACRepairRemoteToken != base.Download.ALACRepairRemoteToken ||
			merged.Download.ALACRepairRemoteTimeoutSeconds != base.Download.ALACRepairRemoteTimeoutSeconds ||
			merged.Simulate != base.Simulate {
			t.Fatalf("ApplyPortable altered non-portable host/secret field")
		}

		// Valid merged config must round-trip cleanly with zero further changes.
		if merged.Validate() == nil {
			exported, err := MarshalPortableExport(merged)
			if err != nil {
				t.Fatalf("MarshalPortableExport(merged): %v", err)
			}
			reparsed, _, err := ParsePortableExport(exported)
			if err != nil {
				t.Fatalf("ParsePortableExport(re-exported): %v", err)
			}
			_, applied2, _, err := ApplyPortable(merged, reparsed, nil)
			if err != nil {
				t.Fatalf("ApplyPortable(re-exported): %v", err)
			}
			if len(applied2) != 0 {
				t.Fatalf("portable round-trip not idempotent; changed keys: %v", applied2)
			}
		}
	})
}

func FuzzParsersAndValidators(f *testing.F) {
	f.Add("YYYY.MM.DD", "2024-05-17T00:00:00Z", "5000 x 5000", "17.253.85.134, 2606:4700:4700::1111", "socks5://alice:s3cr3t@127.0.0.1:1080", "https://mysecret@wrapper.example.com:8443/", "https://repair.amdl.dev", "{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}")
	f.Add("YYMMDD", "2024-05", "original", "0.0.0.0", "http://127.0.0.1:8080", "mysecret@wrapper.example.com", "https://127.0.0.1", "../{AlbumName}/{SongNumber}")
	f.Add("DD - MM - YYYY", "2024", "0x0ss", "::1", "user:s3cr3t@proxy.example.com:1080", "user:s3cr3t@wrapper.example.com:12340", "https://[::ffff:127.0.0.1]", `C:\music\{AlbumName}\{SongNumber}`)
	f.Add("YYYY/MM/DD", "invalid", "1400×1400", "17.253.85.134%eth0", "socks5h://proxy.local:1080", "mysecret@127.0.0.1:12340", "https://localhost..", "library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}")
	f.Add("YYYY-MM-DD", "2024-05-17", "original", "17.253.85.134", "http://0@0", "0@0", "https://repair.amdl.dev", "{AlbumName}/{SongNumber}")

	f.Fuzz(func(t *testing.T, dateLayout, rawDate, coverSize, cdnIP, proxyRaw, wrapperAddr, repairURL, pathFmt string) {
		// 1. ReleaseDate layout & formatting invariants.
		if parts, ok := ParseReleaseDateLayout(dateLayout); ok {
			if len(dateLayout) > maxReleaseDateLayoutBytes || len(parts) == 0 || parts[0].Sep != "" {
				t.Fatalf("ParseReleaseDateLayout(%q) returned invalid parts: %+v", dateLayout, parts)
			}
			formatted, fok := FormatReleaseDate(rawDate, dateLayout)
			if !fok {
				t.Fatalf("FormatReleaseDate rejected valid layout %q", dateLayout)
			}
			if formatted != "" {
				if isDateLayoutSep(formatted[0]) || isDateLayoutSep(formatted[len(formatted)-1]) {
					t.Fatalf("FormatReleaseDate(%q, %q) = %q has dangling separator", rawDate, dateLayout, formatted)
				}
			}
		}

		// 2. Cover size normalization idempotence.
		if norm, ok := NormalizeCoverSize(coverSize); ok {
			if norm2, ok2 := NormalizeCoverSize(norm); !ok2 || norm2 != norm {
				t.Fatalf("NormalizeCoverSize not idempotent: %q -> %q -> (%q, %v)", coverSize, norm, norm2, ok2)
			}
		}

		// 3. Media CDN IP parsing invariants.
		if addrs, err := ParseMediaCDNIPs(cdnIP); err == nil {
			if len(addrs) > MaxMediaCDNIPs {
				t.Fatalf("ParseMediaCDNIPs returned %d > %d addrs", len(addrs), MaxMediaCDNIPs)
			}
			seen := map[netip.Addr]bool{}
			for _, a := range addrs {
				if !a.IsValid() || a.Zone() != "" || a.IsUnspecified() {
					t.Fatalf("ParseMediaCDNIPs(%q) accepted invalid addr %v", cdnIP, a)
				}
				if seen[a] {
					t.Fatalf("ParseMediaCDNIPs(%q) returned duplicate addr %v", cdnIP, a)
				}
				seen[a] = true
			}
		}

		// 4. Catalog proxy validation & redaction invariants.
		const secretMarker = "SUPERSECRET999"
		if u, err := ParseCatalogProxy(proxyRaw); err == nil && u != nil {
			switch u.Scheme {
			case "http", "https", "socks5", "socks5h":
			default:
				t.Fatalf("ParseCatalogProxy(%q) allowed scheme %q", proxyRaw, u.Scheme)
			}
			if u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
				t.Fatalf("ParseCatalogProxy(%q) allowed bad URL %+v", proxyRaw, u)
			}
		}
		if _, err := ParseCatalogProxy("socks5://u:" + secretMarker + "@bad host"); err != nil {
			if strings.Contains(err.Error(), secretMarker) {
				t.Fatalf("ParseCatalogProxy leaked secret in error: %v", err)
			}
		}
		_ = RedactProxyURL(proxyRaw)
		for _, candidate := range []string{
			"socks5://alice:" + secretMarker + "@127.0.0.1:1080",
			"alice:" + secretMarker + "@127.0.0.1:1080",
		} {
			if red := RedactProxyURL(candidate); strings.Contains(red, secretMarker) {
				t.Fatalf("RedactProxyURL(%q) leaked password: %q", candidate, red)
			}
		}

		// 5. Wrapper address validation, normalization & redaction invariants.
		w := WrapperConfig{Enabled: true, Address: wrapperAddr, TimeoutSeconds: 30, MaxRequestsPerSecond: 5}
		if validateWrapperConfig(w) == nil && strings.TrimSpace(wrapperAddr) != "" {
			norm := NormalizeWrapperConfig(w)
			red := RedactWrapperAddress(wrapperAddr)
			// Parse redacted output to verify URL userinfo is completely removed
			// without false positives when a fuzzed credential equals the host
			// (e.g. "0@0").
			parseRed := red
			if !strings.Contains(parseRed, "://") {
				parseRed = "http://" + parseRed
			}
			ru, err := url.Parse(parseRed)
			if err != nil {
				t.Fatalf("RedactWrapperAddress(%q) = %q produced unparseable URL: %v", wrapperAddr, red, err)
			}
			if ru.User != nil {
				t.Fatalf("RedactWrapperAddress(%q) = %q retained userinfo %q", wrapperAddr, red, ru.User.String())
			}
			if norm.Address != "" {
				wantRed := norm.Address
				if !strings.Contains(strings.TrimSpace(wrapperAddr), "://") {
					wantRed = strings.TrimPrefix(wantRed, "http://")
				}
				if red != wantRed {
					t.Fatalf("RedactWrapperAddress(%q) = %q, want %q", wrapperAddr, red, wantRed)
				}
			}
			// Verify leak-freedom using a distinct sentinel credential injected
			// into the normalized address (scheme-bearing and schemeless).
			if u, err := url.Parse(norm.Address); err == nil && !strings.Contains(norm.Address, secretMarker) {
				for _, user := range []*url.Userinfo{
					url.User(secretMarker),
					url.UserPassword("user", secretMarker),
				} {
					cp := *u
					cp.User = user
					withScheme := cp.String()
					if got := RedactWrapperAddress(withScheme); strings.Contains(got, secretMarker) {
						t.Fatalf("RedactWrapperAddress(%q) = %q leaked sentinel credential", withScheme, got)
					}
					schemeless := strings.TrimPrefix(withScheme, cp.Scheme+"://")
					if got := RedactWrapperAddress(schemeless); strings.Contains(got, secretMarker) {
						t.Fatalf("RedactWrapperAddress(%q) = %q leaked sentinel credential", schemeless, got)
					}
				}
			}
		}
		_ = RedactWrapperAddress(wrapperAddr)

		// 6. ALAC remote repair URL safety invariants (http/https allowed, no credentials/query/fragment).
		if err := ValidateALACRepairRemoteURL(repairURL); err == nil && strings.TrimSpace(repairURL) != "" {
			lower := strings.ToLower(strings.TrimSpace(repairURL))
			if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
				t.Fatalf("ValidateALACRepairRemoteURL(%q) allowed non-http(s) scheme", repairURL)
			}
			if strings.ContainsAny(repairURL, "?#@") {
				t.Fatalf("ValidateALACRepairRemoteURL(%q) allowed query/fragment/userinfo", repairURL)
			}
		}

		// 7. Path format validators.
		if err := ValidateLibraryPathFormat(pathFmt); err == nil {
			if isAbsolutePathFormat(pathFmt) {
				t.Fatalf("ValidateLibraryPathFormat accepted absolute path %q", pathFmt)
			}
			for _, seg := range strings.Split(pathFmt, "/") {
				if seg == ".." {
					t.Fatalf("ValidateLibraryPathFormat accepted '..' in %q", pathFmt)
				}
			}
		}
		_ = validateDiscFolderFormat(pathFmt)
		_ = validateArtistSeparator(pathFmt)

		// 8. Seed & env parsing must never panic.
		if seed, err := ParseSeed(dateLayout + "=" + rawDate); err == nil {
			_, _ = EncodeSeedValue(seed)
		}
		_, _, _ = loadEnv([]string{dateLayout + "=" + rawDate, "AMDL_DOWNLOAD_QUALITY_PRIORITY=" + coverSize}, false)
		_, _, _ = loadEnv([]string{dateLayout + "=" + rawDate, "amdl_download_quality_priority=" + coverSize}, true)
		_ = unreadEnv([]string{dateLayout + "=" + rawDate}, false)
	})
}

func FuzzDownloadOverridesAndDBEntries(f *testing.F) {
	f.Add([]byte(`{"quality_priority":["alac","aac"],"lossless_format":"flac","flac_compression_level":8}`), "download.lossless_format", []byte(`"flac"`))
	f.Add([]byte(`{"quality_priority":["aac-lc","aac"],"music_video_quality":"best"}`), "download.quality_priority", []byte(`["aac-lc"]`))
	f.Add([]byte(`{"quality_priority":[]}`), "download.max_running_jobs", []byte(`9999`))
	f.Add([]byte(`{}`), "unknown.key", []byte(`true`))

	f.Fuzz(func(t *testing.T, overrideJSON []byte, entryKey string, entryVal []byte) {
		var ov DownloadOverrides
		if json.Unmarshal(overrideJSON, &ov) == nil {
			base := Default()
			origQP := slices.Clone(base.Download.QualityPriority)
			applied, err := ov.ApplyValidated(base)
			if !slices.Equal(base.Download.QualityPriority, origQP) {
				t.Fatalf("ApplyValidated mutated caller base.Download.QualityPriority")
			}
			if err == nil {
				if err := applied.Validate(); err != nil {
					t.Fatalf("ApplyValidated returned invalid config: %v", err)
				}
				again, err := ov.ApplyValidated(applied)
				if err != nil {
					t.Fatalf("ApplyValidated second pass failed: %v", err)
				}
				if !reflect.DeepEqual(applied, again) {
					t.Fatalf("ApplyValidated not idempotent")
				}
			}
		}

		entries := map[string]json.RawMessage{entryKey: json.RawMessage(entryVal)}
		_, _, _ = ApplyDBEntries(Default(), entries)
		_, _ = ApplyOverrideEntries(Default(), entries)
	})
}

func TestDropRetiredKeysAndExplicitKeysBoundAliasBombs(t *testing.T) {
	t.Parallel()

	// 28-level YAML billion-laughs bomb (~2^28 nodes if expanded unbounded).
	var b strings.Builder
	b.WriteString("a0: &a0 [1, 1]\n")
	for i := 1; i <= 28; i++ {
		fmt.Fprintf(&b, "a%d: &a%d [*a%d, *a%d]\n", i, i, i-1, i-1)
	}
	bomb := []byte(b.String())

	// dropRetiredKeys and explicitKeys must bail out cleanly via node budget
	// without OOMing or hanging.
	out, dropped := dropRetiredKeys(bomb)
	if len(dropped) != 0 || string(out) != string(bomb) {
		t.Fatalf("dropRetiredKeys(bomb) unexpectedly modified input: dropped=%v", dropped)
	}
	if exp := explicitKeys(bomb); exp != nil {
		t.Fatalf("explicitKeys(bomb) = %v, want nil on budget exhaustion", exp)
	}

	// Cyclic YAML alias must also terminate cleanly.
	cyclic := []byte("tools:\n  ffmpeg: /bin/true\nc: &c [*c]\n")
	outC, droppedC := dropRetiredKeys(cyclic)
	if len(droppedC) != 0 || string(outC) != string(cyclic) {
		t.Fatalf("dropRetiredKeys(cyclic) unexpectedly modified input: dropped=%v", droppedC)
	}
	if exp := explicitKeys(cyclic); exp != nil {
		t.Fatalf("explicitKeys(cyclic) = %v, want nil on cycle", exp)
	}
}

func TestParsePartialRejectsYAMLFlattenBudgetAndCycles(t *testing.T) {
	t.Parallel()

	// 1. << merge aliases exhausting maxYAMLFlattenNodes (8192) alongside valid
	// top-level database.path and server.listen keys. Because yaml.v3 accepts
	// modest alias ratios on larger anchors, ParsePartial previously returned
	// err==nil with an EMPTY Explicit map (silently dropping database.path and
	// server.listen from Explicit!).
	var mergeBomb strings.Builder
	mergeBomb.WriteString("database:\n  path: /custom/amdl.db\nserver:\n  listen: 127.0.0.1:19090\ndownload:\n  <<:\n    - &m0\n      disabled_tags: [")
	for i := range 500 {
		if i > 0 {
			mergeBomb.WriteString(", ")
		}
		mergeBomb.WriteString("LYRICS")
	}
	mergeBomb.WriteString("]\n")
	for range 20 {
		mergeBomb.WriteString("    - *m0\n")
	}

	// 2. Deeply nested << merge chain exceeding flatten recursion depth (> 16)
	// alongside top-level database.path and server.listen.
	var deepChain strings.Builder
	deepChain.WriteString("database:\n  path: /custom/amdl.db\nserver:\n  listen: 127.0.0.1:19090\ndownload:\n")
	for i := range 20 {
		deepChain.WriteString(strings.Repeat("  ", i+1))
		deepChain.WriteString("<<:\n")
	}
	deepChain.WriteString(strings.Repeat("  ", 21))
	deepChain.WriteString("max_attempts: 4\n")

	// 3. Direct cyclic << alias alongside top-level database.path and server.listen.
	cyclicMerge := "database:\n  path: /custom/amdl.db\nserver:\n  listen: 127.0.0.1:19090\ndownload: &d\n  <<: *d\n  max_attempts: 4\n"

	cases := []struct {
		name string
		raw  []byte
	}{
		{"merge_alias_budget_exceeded", []byte(mergeBomb.String())},
		{"deep_merge_depth_exceeded", []byte(deepChain.String())},
		{"cyclic_merge_alias", []byte(cyclicMerge)},
	}
	for _, tc := range cases {
		for _, allowUnknown := range []bool{false, true} {
			name := fmt.Sprintf("%s/allowUnknown=%v", tc.name, allowUnknown)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				p, err := ParsePartial("config.yaml", tc.raw, allowUnknown)
				if err == nil {
					t.Fatalf("ParsePartial(%s) succeeded with Explicit=%v; want explicit error", name, p.Explicit)
				}
			})
		}
	}
}

func TestRedactWrapperAddressAndProxyURLHideSchemelessCredentials(t *testing.T) {
	t.Parallel()

	wrapperCases := []struct {
		raw, secret, want string
	}{
		{"https://secret-key@wrapper.example.com/", "secret-key", "https://wrapper.example.com"},
		{"secret-key@wrapper.example.com", "secret-key", "wrapper.example.com"},
		{"secret-key@127.0.0.1:12340/", "secret-key", "127.0.0.1:12340"},
		{"user:secret-pass@wrapper.example.com:12340", "secret-pass", "wrapper.example.com:12340"},
		{"user:secret-pass@host/foo://bar", "secret-pass", "..."},
		{"https://wrapper.example.com/path@ok", "", "https://wrapper.example.com/path@ok"},
		{"0@0", "", "0"},
	}
	for _, tc := range wrapperCases {
		got := RedactWrapperAddress(tc.raw)
		if tc.secret != "" && strings.Contains(got, tc.secret) {
			t.Errorf("RedactWrapperAddress(%q) = %q leaked %q", tc.raw, got, tc.secret)
		}
		if got != tc.want {
			t.Errorf("RedactWrapperAddress(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	for _, raw := range []string{
		"socks5://alice:s3cr3t@127.0.0.1:1080",
		"alice:s3cr3t@127.0.0.1:1080",
		"http:alice:s3cr3t@127.0.0.1:1080",
		"s3cr3t@proxy.example.com",
	} {
		if got := RedactProxyURL(raw); strings.Contains(got, "s3cr3t") {
			t.Errorf("RedactProxyURL(%q) = %q leaked password", raw, got)
		}
	}
}

func TestValidateALACRepairRemoteURLRejectsMultiDotAndZonedIPs(t *testing.T) {
	t.Parallel()

	for _, good := range []string{
		"https://repair.amdl.dev",
		"http://127.0.0.1:8080",
		"http://localhost:8080",
		"http://[::1]:8080/v2",
		"http://192.168.1.10:8080",
		"https://10.0.0.5:8443",
		"http://100.64.0.1:8080",
		"https://198.18.0.5",
		"http://repair.local:8080",
		"http://repair.internal:8080",
	} {
		if err := ValidateALACRepairRemoteURL(good); err != nil {
			t.Errorf("ValidateALACRepairRemoteURL(%q) = %v, want nil", good, err)
		}
	}

	for _, bad := range []string{
		"ftp://repair.example.com",
		"file:///etc/passwd",
		"http://user:pass@127.0.0.1:8080",
		"https://repair.example.com?foo=bar",
		"https://repair.example.com#frag",
		"https://localhost..",
		"https://foo.local..",
		"https://api.internal...",
		"https://[2606:4700:4700::1111%25eth0]",
	} {
		if err := ValidateALACRepairRemoteURL(bad); err == nil {
			t.Errorf("ValidateALACRepairRemoteURL(%q) = nil, want rejection", bad)
		}
	}
	zoned, err := netip.ParseAddr("2606:4700:4700::1111%eth0")
	if err != nil {
		t.Fatal(err)
	}
	if IsPublicGlobalIP(zoned) {
		t.Fatalf("IsPublicGlobalIP(%v) = true, want false for zoned IPv6", zoned)
	}
}
