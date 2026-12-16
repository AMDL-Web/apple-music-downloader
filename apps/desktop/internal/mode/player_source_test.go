package mode

import "testing"

func TestPlaybackSourcePreference(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := DefaultSettings()
	if !s.PreferRemoteSource {
		t.Fatal("first launch should prefer online")
	}
	s.PreferRemoteSource = false
	if err := SaveSettings(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.PreferRemoteSource {
		t.Fatal("explicit local preference lost on reload")
	}
}
