package shellcache

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/themes"
)

func TestScopeKeyPreservesProxyPrefixAndStripsSecrets(t *testing.T) {
	t.Parallel()
	if got := ScopeKey(mode.Standalone, "", false); got != "standalone" {
		t.Fatalf("standalone key = %q, want standalone", got)
	}
	if got := ScopeKey(mode.Remote, "https://user:pass@Music.Example.com:8443/amdl/sub/?token=abc#frag", false); got != "remote:https://music.example.com:8443/amdl/sub" {
		t.Fatalf("remote key = %q", got)
	}
	if got := ScopeKey(mode.Remote, "http://192.168.1.10:8080/prefix/", true); got != "web:http://192.168.1.10:8080/prefix" {
		t.Fatalf("web key = %q", got)
	}
	a := ScopeKey(mode.Remote, "https://host.example/app-a/", true)
	b := ScopeKey(mode.Remote, "https://host.example/app-b/", true)
	if a == b {
		t.Fatalf("distinct reverse-proxy prefixes collided: %q", a)
	}
}

func TestStateLRUBoundAndIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := Load(dir)
	for i := range MaxScopes + 3 {
		key := ScopeKey(mode.Remote, "http://host-"+string(rune('a'+i))+":8080", false)
		st.SetScope(key, ScopeSnapshot{
			HasAccounts:    true,
			LibraryVisible: i%2 == 0,
			LocalRegions:   []string{"jp", "us"},
			HasThemes:      true,
			ThemeActive:    themes.Selection{ThemeID: "album-glass"},
		})
	}
	if err := Save(dir, st); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded := Load(dir)
	if len(reloaded.Scopes) != MaxScopes {
		t.Fatalf("retained scopes = %d, want %d", len(reloaded.Scopes), MaxScopes)
	}
	oldest := ScopeKey(mode.Remote, "http://host-a:8080", false)
	if _, ok := reloaded.GetScope(oldest); ok {
		t.Fatalf("expected oldest scope %q to be evicted", oldest)
	}
	newest := ScopeKey(mode.Remote, "http://host-"+string(rune('a'+MaxScopes+2))+":8080", false)
	snap, ok := reloaded.GetScope(newest)
	if !ok || !slices.Equal(snap.LocalRegions, []string{"jp", "us"}) || snap.ThemeActive.ThemeID != "album-glass" {
		t.Fatalf("unexpected reloaded snapshot: ok=%v snap=%+v", ok, snap)
	}
}

func TestLoadCorruptedDegradesCleanly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shell_state.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := Load(dir)
	if st.Version != SchemaVersion || len(st.Scopes) != 0 || st.Updater != nil {
		t.Fatalf("corrupted state should degrade to empty, got %+v", st)
	}
	// Unknown schema version also degrades cleanly.
	if err := os.WriteFile(filepath.Join(dir, "shell_state.json"), []byte(`{"version":999,"scopes":{"standalone":{"library_visible":true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st = Load(dir)
	if len(st.Scopes) != 0 {
		t.Fatalf("future version should degrade to empty, got %+v", st)
	}
}

func TestUpdaterHintValidation(t *testing.T) {
	t.Parallel()
	h := &UpdaterHint{
		AppVersion: "v2.8.2",
		Channel:    "stable",
		Version:    "v2.9.0",
		Breaking:   true,
	}
	if !h.ValidFor("v2.8.2", "stable", "") {
		t.Fatal("expected hint valid for matching version and channel")
	}
	if h.ValidFor("v2.9.0", "stable", "") {
		t.Fatal("hint must invalidate after upgrading app version")
	}
	if h.ValidFor("v2.8.2", "rc", "") {
		t.Fatal("hint must invalidate after switching update channel")
	}
	if h.ValidFor("v2.8.2", "stable", "v2.9.0") {
		t.Fatal("hint must invalidate when version is skipped")
	}
}

func TestSanitizeScrubsInvalidThemeAssetID(t *testing.T) {
	t.Parallel()
	st := State{Version: SchemaVersion}
	st.SetScope("standalone", ScopeSnapshot{
		HasThemes: true,
		CustomThemes: []themes.Theme{{
			ID: "custom-1",
			Background: &themes.Background{
				Mode:    "image",
				AssetID: "../escape.png",
			},
		}},
	})
	raw, err := Marshal(st, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := Unmarshal(raw)
	snap, ok := got.GetScope("standalone")
	if !ok || len(snap.CustomThemes) != 1 {
		t.Fatalf("expected custom theme retained: %+v", snap)
	}
	if snap.CustomThemes[0].Background.AssetID != "" {
		t.Fatalf("invalid asset id survived sanitize: %q", snap.CustomThemes[0].Background.AssetID)
	}
}
