//go:build !js

package ui

import (
	"math"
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
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, act := newTestApp(prefs)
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
	before, ok := tt.Find(locales.PlayerTransition())
	if !ok {
		t.Fatal("installed player settings did not mount")
	}
	click(locales.PlayerStreamQuality())
	click(locales.PlayerLossless())
	click(locales.PlayerPolicy())
	click(locales.PlayerStrict())
	click(locales.PlayerSoundCheck())
	if live.ListeningHistory {
		t.Fatal("changing playback settings opted into history")
	}
	click(locales.PlayerHistory())
	if !live.ListeningHistory || !a.Settings.ListeningHistory || !a.set.draft.ListeningHistory {
		t.Fatal("history opt-in did not reach the running player and settings draft")
	}
	click(locales.PlayerHistory())
	if live.ListeningHistory || a.Settings.ListeningHistory || a.set.draft.ListeningHistory {
		t.Fatal("history opt-out did not take effect")
	}
	// The device arrives after opening. The menu must stay open, accept
	// the new route and refrain from inspecting again on each response.
	count := len(requests)
	click(locales.PlayerOutput())
	p.Details.Set(&playeripc.Details{Devices: []playeripc.Device{{ID: "out-1", Name: "Desk"}}, CacheBytes: 3000})
	tt.Frame()
	if len(requests) != count+1 || requests[count] != "inspect" {
		t.Fatalf("opening the output picker: %v", requests)
	}
	click("Desk")
	click(locales.PlayerOutput())
	if len(requests) != count+2 {
		t.Fatalf("reopening the output picker: %v", requests)
	}
	click(locales.PlayerSystemOutput())
	click(locales.PlayerOutput())
	click("Desk")
	click(locales.PlayerCache())
	click("2 GiB")
	if live.DeviceID != "out-1" || live.Stream.Level != "lossless" || live.Stream.Policy != "strict" || live.SoundCheck || live.CacheBytes() != 2<<30 {
		t.Fatalf("changes did not reach audio: %+v", live)
	}
	if act.applied == nil || act.applied.AudioPreferences != live || a.set.draft.AudioPreferences != live || act.applied.RemoteURL != "" || a.set.draft.RemoteURL != "http://pending.invalid" {
		t.Fatalf("settings and pending edits diverged: saved=%+v draft=%+v", act.applied, a.set.draft)
	}
	if after, _ := tt.Find(locales.PlayerTransition()); before != after {
		t.Fatalf("settings shifted: %v -> %v", before, after)
	}
	click(locales.PlayerRemove())
	if _, ok := tt.Find(locales.PlayerTransition()); ok {
		t.Fatal("uninstall left the controls active")
	}
}

func TestPlaybackQualityFollowsDecoderWithoutShiftingTimeline(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	p := NewPlayback(true)
	a.Player = p
	p.Begin([]listening.Track{{ID: "1", Title: "First"}, {ID: "2", Title: "Next"}}, listening.Start{})
	p.expanded.Set(true)
	tt := stillTester(a.View, 820, 560)
	defer tt.Close()
	tt.Advance(time.Second)
	find := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %q", label)
		}
		return r
	}
	bar := find(locales.PlayerSeek())
	st := listening.Status{ID: "1", Local: true, Codec: "alac", Duration: 4 * time.Minute, Position: 10 * time.Second,
		Signal: playeripc.Signal{BitDepth: 24, SampleRate: 96000, MixerRate: 48000, HardwareRate: 44100}}
	p.Update(st)
	tt.Frame()
	q := find("ALAC 24-bit · 96 kHz")
	left, right := find("0:10"), find("−3:50")
	if _, ok := tt.Find(locales.PlayerLocal()); ok || q.X < left.X+left.W || q.X+q.W > right.X || math.Abs(float64(q.Center().X-bar.Center().X)) > 1 {
		t.Fatalf("quality badge not alone and centered at minimum width: %v %v %v", left, q, right)
	}
	if err := tt.Click("ALAC 24-bit · 96 kHz"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if icon := find(locales.PlayerLocal()); icon.Y >= q.Y || find(locales.PlayerHiRes()).Y >= icon.Y || find(locales.PlayerSeek()) != bar {
		t.Fatalf("download mark not in the popover above the timeline: %v", icon)
	}
	st.ID, st.Index, st.Local, st.Codec = "2", 1, false, "aac"
	st.Signal = playeripc.Signal{Bitrate: 256000, SampleRate: 44100, Quality: "high", Fallback: "unavailable"}
	p.Update(st)
	tt.Frame()
	find("AAC 256 kbps")
	if _, ok := tt.Find(locales.PlayerLocal()); ok || find(locales.PlayerSeek()) != bar || find("0:10").X != left.X {
		t.Fatal("an online fallback retained the download mark or moved the controls")
	}
	if _, ok := tt.Find(locales.PlayerHiRes()); ok {
		t.Fatal("old popover survived a song change")
	}
	if err := tt.Click("AAC 256 kbps"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	find(locales.PlayerHigh())
	if _, ok := tt.Find(locales.PlayerLocal()); ok {
		t.Fatal("stream presented as downloaded")
	}
	if err := tt.Click("AAC 256 kbps"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.Find(locales.PlayerHigh()); ok {
		t.Fatal("second click left the popover open")
	}
	st.Signal.Bitrate = 0
	p.Update(st)
	tt.Frame()
	if _, ok := tt.Find("AAC 256 kbps"); ok {
		t.Fatal("unknown bitrate retained a previous value")
	}
}

func TestPlaybackQualityOpensSettingsWithoutStopping(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, _ := newTestApp(prefs)
	p := NewPlayback(true)
	a.Player = p
	p.Available.Set(true)
	p.Begin([]listening.Track{{ID: "1", Title: "Song"}}, listening.Start{})
	p.Update(listening.Status{ID: "1", Playing: true, Codec: "alac", Position: time.Minute, Signal: playeripc.Signal{BitDepth: 24, SampleRate: 48000}})
	p.Send = func(command string, _ float64) { t.Fatalf("unexpected player command %s", command) }
	p.expanded.Set(true)
	tt := stillTester(a.View, 1280, 840)
	defer tt.Close()
	tt.Advance(time.Second)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	const quality = "ALAC 24-bit · 48 kHz"
	click(quality)
	if _, ok := tt.Find(locales.PlayerLossless()); !ok {
		t.Fatal("24/48 treated as hi-res")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if _, ok := tt.Find(locales.PlayerQualitySettings()); ok || !p.expanded.Peek() {
		t.Fatal("escape should only dismiss quality details")
	}
	click(quality)
	click(locales.PlayerQualitySettings())
	tt.Advance(time.Second)
	if a.Screen != ScreenSettings || a.set.page != "playback" || p.expanded.Peek() || !p.Playing() || p.State.Peek().Position != time.Minute {
		t.Fatal("expected playback settings with the same active track and position")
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

func TestPlaybackQualityFadesContentWithGlass(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.PageMotion = true
	p := NewPlayback(true)
	a.Player = p
	p.Available.Set(true)
	p.Begin([]listening.Track{{ID: "1", Title: "Song"}}, listening.Start{})
	p.Update(listening.Status{ID: "1", Codec: "alac", Local: true})
	p.expanded.Set(true)
	tt := ui.NewTester(a.View, 820, 560)
	defer tt.Close()
	tt.Advance(time.Second)
	if err := tt.Click("ALAC"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(45 * time.Millisecond)
	r, ok := tt.Find(locales.PlayerQualitySettings())
	if !ok {
		t.Fatal("missing quality action")
	}
	// Measure the blue button against the glass above it. Its contrast
	// should rise gradually, then stay visible as dismissal starts.
	contrast := func() int {
		img := tt.Image()
		x, y := int(r.X+9), int(r.Center().Y)
		return int(img.RGBAAt(x, y).B) - int(img.RGBAAt(x, y-21).B)
	}
	opening := contrast()
	tt.Advance(time.Second)
	before := contrast()
	if opening <= 0 || opening >= before {
		t.Fatalf("button appeared without fading: contrast %d -> %d", opening, before)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if during := contrast(); during < before/2 {
		t.Fatalf("button disappeared before glass: contrast %d -> %d", before, during)
	}
}

func TestBrowserPlaybackSettingsHideInstallAndUnsupportedOutput(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := remoteSettings()
	a, _ := newTestApp(prefs)
	a.BrowserConsole = true
	a.Screen = ScreenSettings
	p := NewPlayback(true)
	p.HideInstall = true
	p.HideOutputDevice = true
	p.HideCache = true
	p.RemoteSource.Set(true)
	p.Available.Set(true)
	a.Player = p
	tt := stillTester(a.View, 1280, 920)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click(locales.PlayerTitle()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if _, ok := tt.Find(locales.PlayerStreamQuality()); !ok {
		t.Fatal("browser playback settings missing stream quality")
	}
	if _, ok := tt.Find(locales.PlayerSource()); !ok {
		t.Fatal("browser playback settings missing remote playback source selector")
	}
	if _, ok := tt.Find(locales.PlayerTransition()); !ok {
		t.Fatal("browser playback settings missing track transitions")
	}
	if _, ok := tt.Find(locales.PlayerRemove()); ok {
		t.Fatal("browser playback settings must hide desktop uninstall control")
	}
	if _, ok := tt.Find(locales.PlayerOutput()); ok {
		t.Fatal("browser playback settings must hide output picker when setSinkId is unsupported")
	}
	if _, ok := tt.Find(locales.PlayerCache()); ok {
		t.Fatal("browser playback settings must hide server cache row when HideCache is set")
	}
}

func TestFLACLosslessQualityBadge(t *testing.T) {
	t.Parallel()
	if got := qualityTitle(qualityKey{codec: "flac", depth: 24, rate: 96000}, "local"); got != locales.PlayerHiRes() {
		t.Fatalf("24/96 FLAC title = %q, want %q", got, locales.PlayerHiRes())
	}
	if got := qualityTitle(qualityKey{codec: "flac", depth: 16, rate: 44100}, "local"); got != locales.PlayerLossless() {
		t.Fatalf("16/44.1 FLAC title = %q, want %q", got, locales.PlayerLossless())
	}
	label, gold := qualitySpec("flac", 24, 96000)
	if label != "FLAC 24-bit · 96 kHz" || !gold {
		t.Fatalf("qualitySpec(flac 24/96) = (%q, %v)", label, gold)
	}
}
