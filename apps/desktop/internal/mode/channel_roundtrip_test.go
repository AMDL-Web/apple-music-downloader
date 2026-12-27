package mode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestUpdateChannelRoundTripWithManualPreferences(t *testing.T) {
	t.Parallel()
	want := "stable"
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" || runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		want = "main"
	}
	d := t.TempDir()
	file := filepath.Join(d, "settings.json")
	if err := os.WriteFile(file, []byte(`{"update_channel":"main","include_prereleases":true,"auto_check_updates":false,"skipped_version":"2.8.2-rc.1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err := LoadSettings(d)
		if err != nil {
			t.Fatal(err)
		}
		if err := SaveSettings(d, s); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		if result["update_channel"] != want || result["auto_check_updates"] != false || result["skipped_version"] != "2.8.2-rc.1" {
			t.Fatalf("lost explicit channel or update choices: %v", result)
		}
	}
}
