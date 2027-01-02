package mode

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := LoadSettings(dir)
	if err != nil || s != DefaultSettings() {
		t.Fatalf("first launch: %+v, %v", s, err)
	}
	if !s.AutoCheckUpdates || s.AutoDownloadUpdates || s.UpdateChannel != UpdateChannelStable || s.SkippedVersion != "" {
		t.Fatalf("unexpected update defaults: %+v", s)
	}
	s.Mode, s.RemoteURL = Remote, "http://192.168.3.5:18570"
	s.AutoCheckUpdates = false
	s.AutoDownloadUpdates = true
	s.UpdateChannel = UpdateChannelRC
	s.SkippedVersion = "2.2.0"
	if s.ListeningHistory || !s.SoundCheck || s.Stream.Normalized().Level != "hires" {
		t.Fatalf("initial audio preferences: %+v", s.AudioPreferences)
	}
	s.SoundCheck = false
	s.ListeningHistory = true
	s.Stream.Level, s.Stream.Atmos, s.Stream.Policy = "lossless", "headphones", "strict"
	s.DeviceID, s.CrossfadeSeconds = "external", 6
	s.CacheMiB, s.LyricDetail, s.LyricSize, s.SubtitleOffsetMS = -1, "translation", "125", 900
	s.ReleaseDateFull = true
	s.HideHomeLogo = true
	s.HomeLogoStyle = 3
	if err := SaveSettings(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(dir)
	if err != nil || got != s {
		t.Fatalf("got %+v, %v", got, err)
	}
	// Out-of-range persisted home_logo_style normalizes back to 0 (default).
	bad := filepath.Join(dir, settingsFile)
	if err := os.WriteFile(bad, []byte(`{"mode":"remote","home_logo_style":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	norm, err := LoadSettings(dir)
	if err != nil || norm.HomeLogoStyle != 0 {
		t.Fatalf("out-of-range home_logo_style = %d (err=%v), want 0", norm.HomeLogoStyle, err)
	}
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", LyricSizeStandard, true},
		{"100", LyricSizeStandard, true},
		{"100%", LyricSizeStandard, true},
		{"50", "50", true},
		{"200%", "200", true},
		{" 108％ ", "108", true},
		{"small", LyricSizeSmall, true},
		{"xlarge", LyricSizeExtraLarge, true},
		{"49", "", false},
		{"201", "", false},
		{"abc", "", false},
	} {
		v, ok := ParseLyricSize(tc.in)
		if ok != tc.ok || v != tc.want {
			t.Fatalf("ParseLyricSize(%q) = (%q, %v), want (%q, %v)", tc.in, v, ok, tc.want, tc.ok)
		}
	}
	if LyricSizePercent("108") != 108 || LyricSizePercent("") != 100 || LyricSizePercent("bogus") != 100 {
		t.Fatalf("LyricSizePercent mismatch")
	}
	if NormalizeSubtitleOffsetMS(-9999) != SubtitleOffsetMinMS || NormalizeSubtitleOffsetMS(9999) != SubtitleOffsetMaxMS || NormalizeSubtitleOffsetMS(-300) != -300 {
		t.Fatalf("NormalizeSubtitleOffsetMS mismatch")
	}
}

func TestSettingsUpgradeKeepsUpdateDefaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// An older settings.json written before update preferences existed (or
	// carrying the retired ffmpeg override) keeps update defaults and loads
	// cleanly.
	old := `{"mode":"remote","remote_url":"http://nas:18570","ffmpeg":"/usr/local/bin/ffmpeg","keep_awake":true,"notify":false,"theme":"dark","match_rate":true}`
	if err := os.WriteFile(filepath.Join(dir, settingsFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AutoCheckUpdates || got.AutoDownloadUpdates || got.UpdateChannel != UpdateChannelStable || got.SkippedVersion != "" {
		t.Fatalf("upgraded settings lost update defaults: %+v", got)
	}
	p := got.AudioPreferences.Normalized()
	if p.ListeningHistory || !p.SoundCheck || !p.MatchRate || p.Stream.Level != "hires" || p.CacheBytes() != 512<<20 || p.CrossfadeSeconds != 0 {
		t.Fatalf("legacy player defaults or switches changed: %+v", p)
	}
	if got.Notify || got.Theme != "dark" {
		t.Fatalf("upgraded settings clobbered saved fields: %+v", got)
	}
}

func TestReleaseWelcomeVersionLifecycle(t *testing.T) {
	t.Parallel()

	// Fresh install (Mode == "") never intercepts with the post-update welcome.
	fresh := DefaultSettings()
	if fresh.ShouldShowReleaseWelcome("v2.5.0") {
		t.Fatal("fresh install should not trigger post-update welcome")
	}

	// Existing install upgrading from v2.4.1 (no LastSeenVersion) lands directly on welcome.
	existing := DefaultSettings()
	existing.Mode = Standalone
	if !existing.ShouldShowReleaseWelcome("v2.5.0") {
		t.Fatal("existing install without LastSeenVersion should show 2.5 welcome")
	}
	if existing.ShouldShowReleaseWelcome("dev") || existing.ShouldShowReleaseWelcome("0.0.0") || existing.ShouldShowReleaseWelcome("v2.4.1-10-gabcdef0") {
		t.Fatal("dev/snapshot builds must not trigger release welcome")
	}

	// Marking 2.5 seen prevents repeat prompts on 2.5.0 or 2.5.1, while 2.6.0 prompts again.
	existing.MarkReleaseWelcomeSeen("v2.5.0")
	if existing.LastSeenVersion != "2.5" || existing.PendingWelcomeVersion != "" {
		t.Fatalf("unexpected seen state: %+v", existing)
	}
	if existing.ShouldShowReleaseWelcome("v2.5.0") || existing.ShouldShowReleaseWelcome("v2.5.1") {
		t.Fatal("seen 2.5 welcome should not repeat on 2.5.x")
	}
	if !existing.ShouldShowReleaseWelcome("v2.6.0") {
		t.Fatal("2.6.0 should trigger welcome after 2.5")
	}

	// Graduating from RC to stable sets PendingWelcomeVersion and triggers frame-1 welcome.
	if !ShouldForceWelcomeOnUpdate("v2.5.0-rc.5", "2.5.0") {
		t.Fatal("RC -> stable should force welcome")
	}
	if !ShouldForceWelcomeOnUpdate("2.4.1", "2.5.0") {
		t.Fatal("minor bump should force welcome")
	}
	if ShouldForceWelcomeOnUpdate("2.5.0", "2.5.1") {
		t.Fatal("patch bump within same stable minor should not force welcome")
	}
	existing.PendingWelcomeVersion = "2.5"
	if !existing.ShouldShowReleaseWelcome("v2.5.0") {
		t.Fatal("PendingWelcomeVersion matching minor should force welcome")
	}
	existing.MarkReleaseWelcomeSeen("v2.5.0")
	if existing.PendingWelcomeVersion != "" || existing.ShouldShowReleaseWelcome("v2.5.0") {
		t.Fatalf("MarkReleaseWelcomeSeen did not clear pending welcome: %+v", existing)
	}
}

func TestUpdateChannelPlatformGuardAndNormalization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		goos, goarch string
		wantMain     bool
	}{
		{"darwin", "arm64", true},
		{"linux", "amd64", true},
		{"darwin", "amd64", false},
		{"linux", "arm64", false},
		{"windows", "amd64", false},
		{"windows", "arm64", false},
	} {
		if got := SupportsMainUpdateChannel(tc.goos, tc.goarch); got != tc.wantMain {
			t.Errorf("SupportsMainUpdateChannel(%q, %q) = %v, want %v", tc.goos, tc.goarch, got, tc.wantMain)
		}
		wantMainNorm := UpdateChannelStable
		if tc.wantMain {
			wantMainNorm = UpdateChannelMain
		}
		if got := NormalizeUpdateChannelForTarget("MAIN", tc.goos, tc.goarch); got != wantMainNorm {
			t.Errorf("NormalizeUpdateChannelForTarget(MAIN, %s, %s) = %q, want %q", tc.goos, tc.goarch, got, wantMainNorm)
		}
		if got := NormalizeUpdateChannelForTarget("rc", tc.goos, tc.goarch); got != UpdateChannelRC {
			t.Errorf("NormalizeUpdateChannelForTarget(rc, %s, %s) = %q, want rc", tc.goos, tc.goarch, got)
		}
		if got := NormalizeUpdateChannelForTarget("unknown", tc.goos, tc.goarch); got != UpdateChannelStable {
			t.Errorf("NormalizeUpdateChannelForTarget(unknown, %s, %s) = %q, want stable", tc.goos, tc.goarch, got)
		}
	}

	strPtr := func(s string) *string { return &s }
	boolPtr := func(b bool) *bool { return &b }
	if got := ResolveSavedUpdateChannel(strPtr("main"), boolPtr(true), "windows", "amd64"); got != UpdateChannelStable {
		t.Fatalf("explicit main on unsupported platform = %q, want stable", got)
	}
	if got := ResolveSavedUpdateChannel(strPtr("main"), boolPtr(false), "darwin", "arm64"); got != UpdateChannelMain {
		t.Fatalf("explicit main on darwin/arm64 = %q, want main", got)
	}
	if got := ResolveSavedUpdateChannel(nil, boolPtr(false), "linux", "amd64"); got != UpdateChannelStable {
		t.Fatalf("legacy false = %q, want stable", got)
	}
	if got := ResolveSavedUpdateChannel(nil, boolPtr(true), "windows", "amd64"); got != UpdateChannelRC {
		t.Fatalf("legacy true = %q, want rc", got)
	}
}
