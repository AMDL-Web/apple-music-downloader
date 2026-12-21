//go:build !js

package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/playerstate"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
)

func newTestNotchApp(t *testing.T, settings mode.Settings) (*App, *notchHost) {
	t.Helper()
	p := appui.NewPlayback()
	p.Available.Set(true)
	p.NotchAvailable = true
	a := &App{
		headless: &headlessLoop{},
		settings: settings,
		log:      newClientLogging("").Logger,
		view: &appui.App{
			Settings:   settings,
			Player:     p,
			PageMotion: false,
			NoMotion:   true,
		},
	}
	a.view.Act = a
	st := &appui.NotchState{
		W0:          185,
		H0:          32,
		Real:        true,
		ShowVirtual: settings.NotchVirtual,
	}
	st.Ensure()
	n := &notchHost{
		a:     a,
		state: st,
		winW:  appui.NotchFullW,
		winH:  appui.NotchFullH,
	}
	st.OnKeep = n.keep
	a.notch = n
	return a, n
}

func cueNotchTrack(p *appui.Playback, playing bool) {
	tr := listening.Track{
		ID:         "1440935467",
		Title:      "Silhouette",
		Artist:     "KANA-BOON",
		ArtistID:   "724461855",
		Storefront: "jp",
		Duration:   240 * time.Second,
		Background: "1d2438",
	}
	p.Begin([]listening.Track{tr}, listening.Start{Index: 0})
	p.Update(listening.Status{
		ID:       tr.ID,
		Index:    0,
		Playing:  playing,
		Position: 45 * time.Second,
		Duration: 240 * time.Second,
	})
}

func TestNotchGreetsOnce(t *testing.T) {
	// Not t.Parallel(): swaps package-level notchOS.
	ui.TakeTurn(t)
	defer func(prev string) { notchOS = prev }(notchOS)
	notchOS = "darwin"

	a, n := newTestNotchApp(t, mode.DefaultSettings())
	p := a.view.Player

	// Paused restored track must not greet before playback starts.
	cueNotchTrack(p, false)
	n.syncPlayback()
	if n.state.Hello {
		t.Fatal("greeted before song started playing")
	}

	// First live play greets once and persists NotchGreeted.
	cueNotchTrack(p, true)
	n.syncPlayback()
	if !n.state.Hello || !a.settings.NotchGreeted {
		t.Fatalf("did not greet on first play: hello=%v greeted=%v", n.state.Hello, a.settings.NotchGreeted)
	}

	tt := ui.NewTester(func() { a.view.NotchView(n.state) }, n.winW, n.winH)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click(locales.PlayerNotchTurnOnLabel()); err != nil {
		t.Fatalf("click Turn On: %v", err)
	}
	if !a.settings.NotchPlayer || n.state.Hello {
		t.Fatalf("after Turn On: notch=%v hello=%v", a.settings.NotchPlayer, n.state.Hello)
	}

	// Turning it off later must not greet a second time.
	a.settings.NotchPlayer = false
	a.view.Settings.NotchPlayer = false
	cueNotchTrack(p, true)
	n.syncPlayback()
	if n.state.Hello {
		t.Fatal("greeted twice")
	}
}

func TestNotchGreetingKeptUnderPointer(t *testing.T) {
	// Not t.Parallel(): swaps package-level notchOS & cursorPoint.
	ui.TakeTurn(t)
	defer func(prev string) { notchOS = prev }(notchOS)
	notchOS = "darwin"
	defer func(prev func() mygo.Point) { cursorPoint = prev }(cursorPoint)

	a, n := newTestNotchApp(t, mode.DefaultSettings())
	cueNotchTrack(a.view.Player, true)
	n.greet()
	if !n.state.Hello {
		t.Fatal("did not enter greeting state")
	}

	cursorPoint = func() mygo.Point {
		return mygo.Point{X: int(n.screenX + n.winW/2 + 120), Y: int(n.screenY + n.state.H0 + 28)}
	}
	n.poll()
	n.enteredAt = n.lastInside.Add(-time.Second)
	n.poll()
	if n.state.Open {
		t.Fatal("opened expanded player over greeting banner")
	}

	tt := ui.NewTester(func() { a.view.NotchView(n.state) }, n.winW, n.winH)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click(locales.PlayerNotchTurnOnLabel()); err != nil {
		t.Fatalf("click Turn On: %v", err)
	}
	if !a.settings.NotchPlayer || n.state.Hello {
		t.Fatalf("after Turn On: notch=%v hello=%v", a.settings.NotchPlayer, n.state.Hello)
	}
}

func TestNotchActivityTucksAfterPause(t *testing.T) {
	// Not t.Parallel(): swaps package-level notchNow & cursorPoint.
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	defer func(prev func() time.Time) { notchNow = prev }(notchNow)
	notchNow = func() time.Time { return now }
	defer func(prev func() mygo.Point) { cursorPoint = prev }(cursorPoint)
	cursorPoint = func() mygo.Point { return mygo.Point{X: 0, Y: 500} }

	settings := mode.DefaultSettings()
	settings.NotchPlayer = true
	settings.NotchActivity = true
	a, n := newTestNotchApp(t, settings)
	p := a.view.Player

	// A restored paused session does not claim wings beside the notch.
	cueNotchTrack(p, false)
	if w, _ := n.target(); w != n.state.W0 || n.state.Activity {
		t.Fatalf("paused before playing: w=%v activity=%v", w, n.state.Activity)
	}

	// Playing extends the activity wings.
	cueNotchTrack(p, true)
	wingsW := n.state.W0 + 2*max(0, n.state.H0-12) + 20
	if w, _ := n.target(); w != wingsW || !n.state.Activity {
		t.Fatalf("while playing: w=%v want %v activity=%v", w, wingsW, n.state.Activity)
	}

	// Pausing holds the wings for notchPauseGrace; resuming resets the timer.
	cueNotchTrack(p, false)
	if w, _ := n.target(); w != wingsW {
		t.Fatalf("just paused: w=%v want %v", w, wingsW)
	}
	now = now.Add(notchPauseGrace - time.Second)
	if w, _ := n.target(); w != wingsW {
		t.Fatalf("within grace period: w=%v want %v", w, wingsW)
	}

	cueNotchTrack(p, true)
	if w, _ := n.target(); w != wingsW || !n.pausedAt.IsZero() {
		t.Fatalf("resumed: w=%v pausedAt=%v", w, n.pausedAt)
	}
	cueNotchTrack(p, false)
	n.target()
	now = now.Add(notchPauseGrace - 5*time.Second)
	if w, _ := n.target(); w != wingsW {
		t.Fatalf("within reset grace: w=%v want %v", w, wingsW)
	}

	// Past grace period, wings tuck cleanly back into the housing.
	now = now.Add(5 * time.Second)
	if w, _ := n.target(); w != n.state.W0 || n.state.Activity {
		t.Fatalf("past grace period: w=%v want %v activity=%v", w, n.state.W0, n.state.Activity)
	}

	// Resting pointer over tucked housing still opens the expanded player.
	cursorPoint = func() mygo.Point {
		return mygo.Point{X: int(n.screenX + n.winW/2), Y: int(n.screenY + n.state.H0/2)}
	}
	n.poll()
	n.enteredAt = n.lastInside.Add(-time.Second)
	n.poll()
	if !n.state.Open {
		t.Fatal("hovering tucked housing did not open expanded player")
	}
	if w, _ := n.target(); w != appui.NotchOpenW {
		t.Fatalf("opened while paused: w=%v want %v", w, appui.NotchOpenW)
	}

	// Resuming and moving pointer away restores the wings.
	cueNotchTrack(p, true)
	n.syncActivity()
	cursorPoint = func() mygo.Point { return mygo.Point{X: 0, Y: 500} }
	n.lastInside = now.Add(-time.Second)
	n.poll()
	if n.state.Open {
		t.Fatal("did not close after pointer left")
	}
	if w, _ := n.target(); w != wingsW || !n.state.Activity {
		t.Fatalf("after resuming: w=%v want %v activity=%v", w, wingsW, n.state.Activity)
	}

	// Pausing and expiring grace while hovered keeps player open until pointer leaves.
	n.state.Open = true
	cueNotchTrack(p, false)
	n.syncActivity()
	now = now.Add(notchPauseGrace)
	if w, _ := n.target(); w != appui.NotchOpenW || n.state.Activity {
		t.Fatalf("expired while open: w=%v want %v activity=%v", w, appui.NotchOpenW, n.state.Activity)
	}
	n.state.Open = false
	if w, _ := n.target(); w != n.state.W0 {
		t.Fatalf("closed after expiring: w=%v want %v", w, n.state.W0)
	}
}

func TestNotchCompactSizeFitsWings(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	settings := mode.DefaultSettings()
	settings.NotchPlayer = true
	settings.NotchActivity = true
	a, n := newTestNotchApp(t, settings)
	n.state.H0 = 37
	cueNotchTrack(a.view.Player, true)

	tw, th := n.target()
	cw, ch := n.state.CompactFrameSize()
	if int(cw)%2 != 0 {
		t.Fatalf("compact width %v is not even", cw)
	}
	if cw < tw+20 || ch < th+6 {
		t.Fatalf("compact frame %vx%v too small for wings %vx%v", cw, ch, tw, th)
	}
	if cw*ch >= appui.NotchFullW*appui.NotchFullH/4 {
		t.Fatalf("compact frame %vx%v did not shrink meaningfully below %vx%v", cw, ch, appui.NotchFullW, appui.NotchFullH)
	}
	n.winW, n.winH = cw, ch
	n.ensureFullFrame()
	if n.winW != appui.NotchFullW || n.winH != appui.NotchFullH {
		t.Fatalf("ensureFullFrame left %vx%v, want %vx%v", n.winW, n.winH, appui.NotchFullW, appui.NotchFullH)
	}
}

func TestNotchSpectrumGating(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	settings := mode.DefaultSettings()
	settings.NotchPlayer = true
	a, n := newTestNotchApp(t, settings)

	var activeCalls []bool
	a.view.Player.Update(listening.Status{
		ID:      "1440935467",
		Playing: true,
		Spectrum: &playerstate.SpectrumControl{
			SetActive: func(on bool) { activeCalls = append(activeCalls, on) },
		},
	})

	// Without a visible window, spectrum capture stays disabled.
	n.syncSpectrum()
	if len(activeCalls) != 1 || activeCalls[0] {
		t.Fatalf("expected spectrum inactive when window absent, got %v", activeCalls)
	}
}

func TestNotchSettingsDefaultsAndPersistence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Legacy settings.json without notch fields inherits NotchActivity=true, NotchPlayer=false.
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"mode":"standalone"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := mode.LoadSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.NotchPlayer || !got.NotchActivity || got.NotchVirtual || got.NotchGreeted {
		t.Fatalf("unexpected legacy defaults: %+v", got)
	}

	// Explicit overrides round-trip cleanly.
	got.NotchPlayer = true
	got.NotchActivity = false
	got.NotchVirtual = true
	got.NotchGreeted = true
	if err := mode.SaveSettings(dir, got); err != nil {
		t.Fatal(err)
	}
	reloaded, err := mode.LoadSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.NotchPlayer || reloaded.NotchActivity || !reloaded.NotchVirtual || !reloaded.NotchGreeted {
		t.Fatalf("notch settings did not round-trip: %+v", reloaded)
	}
}

func TestNotchThrottleSchedulesTrailingPoll(t *testing.T) {
	// Not t.Parallel(): swaps package-level notchNow & cursorPoint.
	ui.TakeTurn(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	defer func(prev func() time.Time) { notchNow = prev }(notchNow)
	notchNow = func() time.Time { return now }
	defer func(prev func() mygo.Point) { cursorPoint = prev }(cursorPoint)

	settings := mode.DefaultSettings()
	settings.NotchPlayer = true
	_, n := newTestNotchApp(t, settings)
	n.passing = true

	// Initial move outside the notch starts the 40ms throttle window.
	cursorPoint = func() mygo.Point { return mygo.Point{X: 0, Y: 500} }
	n.onPointerMove()
	if n.moveTimer != nil {
		t.Fatal("unexpected moveTimer after unthrottled move")
	}

	// Moving into the notch 10ms later and stopping must arm a trailing timer
	// instead of silently dropping the final resting position.
	now = now.Add(10 * time.Millisecond)
	cursorPoint = func() mygo.Point {
		return mygo.Point{X: int(n.screenX + n.winW/2), Y: int(n.screenY + n.state.H0/2)}
	}
	n.onPointerMove()
	if n.moveTimer == nil {
		t.Fatal("throttled move into notch did not schedule trailing poll")
	}
	n.stopMoveTimer()
}

func TestNotchUpperMonitorDoesNotTriggerVirtualNotch(t *testing.T) {
	// Not t.Parallel(): swaps package-level notchNow & cursorPoint.
	ui.TakeTurn(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	defer func(prev func() time.Time) { notchNow = prev }(notchNow)
	notchNow = func() time.Time { return now }
	defer func(prev func() mygo.Point) { cursorPoint = prev }(cursorPoint)

	settings := mode.DefaultSettings()
	settings.NotchPlayer = true
	settings.NotchVirtual = false
	_, n := newTestNotchApp(t, settings)
	n.state.Real = false
	n.screenX, n.screenY = 0, 0

	// Pointer on a display stacked above the primary screen (Y = -420) must not trigger.
	cursorPoint = func() mygo.Point { return mygo.Point{X: int(n.winW / 2), Y: -420} }
	n.poll()
	now = now.Add(time.Second)
	n.poll()
	if n.state.Open {
		t.Fatal("pointer on upper monitor falsely opened primary virtual notch")
	}

	// Pointer resting at the primary display's top center edge (Y = 0) opens it
	// after the 300ms dwell (sampled smoothly as pollAgain runs every 33ms).
	cursorPoint = func() mygo.Point { return mygo.Point{X: int(n.winW / 2), Y: 0} }
	for range 8 {
		n.poll()
		now = now.Add(50 * time.Millisecond)
	}
	n.poll()
	if !n.state.Open {
		t.Fatal("pointer at primary top center edge did not open virtual notch")
	}
}
