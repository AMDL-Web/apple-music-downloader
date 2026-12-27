package mode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSavedDesktopUpdateChannelMigration(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		raw, channel string
		auto         bool
	}{
		{`{}`, "stable", true},
		{`{"include_prereleases":true,"auto_check_updates":false}`, "rc", false},
		{`{"include_prereleases":true,"update_channel":"stable"}`, "stable", true},
		{`{"update_channel":"rc"}`, "rc", true},
	} {
		dir := t.TempDir()
		file := filepath.Join(dir, "settings.json")
		if err := os.WriteFile(file, []byte(tt.raw), 0600); err != nil {
			t.Fatal(err)
		}
		s, err := LoadSettings(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := SaveSettings(dir, s); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var saved struct {
			Channel   string `json:"update_channel"`
			AutoCheck bool   `json:"auto_check_updates"`
		}
		if err := json.Unmarshal(b, &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Channel != tt.channel || saved.AutoCheck != tt.auto {
			t.Errorf("settings %s persisted channel %q and auto-check %v, want %q with existing preference", tt.raw, saved.Channel, saved.AutoCheck, tt.channel)
		}
	}
}
