//go:build !js

package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/playeripc"
	"amdl/apps/desktop/locales"
)

func TestPlaybackSettingsPreserveConnectionDraftAndApplyToPlayer(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(mode.Settings{Mode: mode.Standalone})
	a.Act = applyingActions{fakeActions: act, app: a}
	a.Screen = ScreenSettings
	p := NewPlayback(false)
	p.Available.Set(true)
	a.Player = p
	var live playeripc.AudioPreferences
	p.Configure = func(prefs playeripc.AudioPreferences) { live = prefs }
	var requests []string
	p.Inspect = func(action string) { requests = append(requests, action) }
	p.Manage = func(remove bool) { p.Installed.Set(!remove) }
	tt := stillTester(a.View, 1280, 920)
	defer tt.Close()
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(300 * time.Millisecond)
	}
	click(locales.PlayerTitle())
	if _, ok := tt.Find(locales.PlayerStreamQuality()); ok || len(requests) != 0 {
		t.Fatal("uninstalled player exposed settings or launched the component")
	}
	click(locales.PlayerInstall())
	if len(requests) != 1 || requests[0] != "inspect" {
		t.Fatalf("expected device and cache query after install, got %v", requests)
	}
	click(locales.PlayerTitle())
	a.set.draft.RemoteURL = "http://pending.invalid"
	before, ok := tt.Find(locales.PlayerEqualizer())
	if !ok {
		t.Fatal("installed player settings did not mount")
	}
	click(locales.PlayerStreamQuality())
	click(locales.PlayerHiRes())
	click(locales.PlayerPolicy())
	click(locales.PlayerStrict())
	click(locales.PlayerEqualizer())
	click(locales.PlayerVocal())
	click(locales.PlayerSoundCheck())
	p.Details.Set(&playeripc.Details{Devices: []playeripc.Device{{ID: "out-1", Name: "Desk"}}, CacheBytes: 3000})
	tt.Frame()
	click(locales.PlayerOutput())
	click("Desk")
	click(locales.PlayerCache())
	click("2 GiB")
	if live.DeviceID != "out-1" || live.Stream.Level != "hires" || live.Stream.Policy != "strict" || live.Equalizer != "vocal" || !live.SoundCheck || live.CacheBytes() != 2<<30 {
		t.Fatalf("changes did not reach audio: %+v", live)
	}
	if act.applied == nil || act.applied.AudioPreferences != live || a.set.draft.AudioPreferences != live || act.applied.RemoteURL != "" || a.set.draft.RemoteURL != "http://pending.invalid" {
		t.Fatalf("settings and pending edits diverged: saved=%+v draft=%+v", act.applied, a.set.draft)
	}
	if after, _ := tt.Find(locales.PlayerEqualizer()); before != after {
		t.Fatalf("settings shifted: %v -> %v", before, after)
	}
	click(locales.PlayerRemove())
	if _, ok := tt.Find(locales.PlayerEqualizer()); ok {
		t.Fatal("uninstall left the controls active")
	}
}

func TestNowPlayingLyricChoiceFollowsSongWithoutSeeking(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := newTestApp(remoteSettings())
	a.Act = applyingActions{fakeActions: act, app: a}
	p := NewPlayback(true)
	a.Player = p
	p.Available.Set(true)
	p.Begin([]listening.Track{{ID: "1", Title: "Song"}}, listening.Start{})
	p.Update(listening.Status{ID: "1", Playing: true, Position: time.Second, Duration: time.Minute})
	p.Lines.Set([]listening.Line{{Text: "空", Pronunciation: "sora", Translation: "Sky", At: time.Second}, {Text: "星", At: 8 * time.Second}})
	p.Send = func(command string, _ float64) { t.Fatalf("changed transport: %s", command) }
	tt := stillTester(a.View, 1280, 768)
	defer tt.Close()
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	click(locales.PlayerNow())
	btn, ok := tt.Find(locales.PlayerLyricDetail())
	if !ok {
		t.Fatal("missing lyric options")
	}
	base, _ := tt.Find("空")
	for _, ch := range []settingsChoice{{"pronunciation", locales.PlayerPronunciation()}, {"translation", locales.PlayerTranslation()}, {"", locales.PlayerOff()}} {
		tt.MoveTo(btn.Center())
		click(locales.PlayerLyricDetail())
		tt.Advance(4 * time.Second)
		click(ch.label)
		r, ok := tt.Find("空")
		if !ok || r.Y != base.Y || (r.H > base.H) != (ch.value != "") || a.Settings.LyricDetail != ch.value {
			t.Fatalf("detail=%q, settings=%q earlier=%v now=%v", ch.value, a.Settings.LyricDetail, base, r)
		}
	}
	// A missing or identical subtitle has no visible effect. A later
	// song's available choices must refresh even with the menu open.
	tt.MoveTo(btn.Center())
	click(locales.PlayerLyricDetail())
	p.Lines.Set([]listening.Line{{Text: "空", Pronunciation: "sora", Translation: "空", At: time.Second}})
	tt.Frame()
	if tr, ok := tt.AccessNamed(locales.PlayerTranslation()); !ok || !tr.Disabled {
		t.Fatal("an unavailable translation was selectable")
	}
	click(locales.PlayerPronunciation())
	p.Lines.Set([]listening.Line{{Text: "The sky", Translation: "天空", At: time.Second}})
	tt.Frame()
	click(locales.PlayerLyricDetail())
	if pr, ok := tt.AccessNamed(locales.PlayerPronunciation()); !ok || !pr.Disabled || a.Settings.LyricDetail != "pronunciation" {
		t.Fatal("song availability should not overwrite the saved choice")
	}
	click(locales.PlayerTranslation())
	tt.MoveTo(btn.Center())
	click(locales.PlayerQueue())
	if tt.Click(locales.PlayerLyricDetail()) == nil {
		t.Fatal("lyric menu active over queue")
	}
}
