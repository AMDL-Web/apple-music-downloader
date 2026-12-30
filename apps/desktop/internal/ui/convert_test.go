//go:build !js

package ui

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/convert"
)

var convertTestAlbums = []convert.Album{
	{Key: "a", Title: "Clube da Esquina", Group: "Milton Nascimento", Size: 410 << 20, Tracks: make([]convert.Track, 21)},
	{Key: "b", Title: "Construção", Group: "Chico Buarque", Size: 180 << 20, Tracks: make([]convert.Track, 10)},
}

func convertTestApp(t *testing.T, run func(context.Context, convert.Request, func(convert.Progress)) (convert.Progress, error)) (*App, *ui.Tester) {
	t.Helper()
	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	s.Convert = mode.ConvertSettings{Source: "/Volumes/Music/AMDL", Dest: "/Volumes/Music/iPod"}
	a, _ := newTestApp(s)
	a.Screen = ScreenConvert
	a.Convert = &ConvertHost{
		Formats: []convert.Format{convert.AAC, convert.HEAAC, convert.MP3, convert.ALAC, convert.FLAC, convert.AIFF, convert.WAV},
		Scan:    func(context.Context, string) ([]convert.Album, error) { return convertTestAlbums, nil },
		Run:     run,
	}
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	return a, tt
}

func waitText(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !tt.HasText(text); {
		if time.Now().After(deadline) {
			t.Fatalf("%q never shown; texts %q", text, tt.Texts())
		}
		time.Sleep(time.Millisecond)
		tt.Frame()
	}
	tt.Frame() // lays out what the text just mounted, for clicks
}

func convertClick(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if err := tt.Click(name); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
}

func TestConvertSendsTheChosenAlbumsAndProfile(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	got := make(chan convert.Request, 1)
	a, tt := convertTestApp(t, func(_ context.Context, r convert.Request, report func(convert.Progress)) (convert.Progress, error) {
		got <- r
		p := convert.Progress{Total: len(r.Tracks), Done: len(r.Tracks) - 1, Failed: 1, Err: "x"}
		report(p)
		return p, nil
	})
	waitText(t, tt, "Construção")
	convertClick(t, tt, "Construção · Chico Buarque")
	convertClick(t, tt, locales.ConvertMono())
	a.startConvert()
	waitText(t, tt, locales.ConvertDone(20)+" · "+locales.ConvertFailed(1, "x"))
	r := <-got
	want := convert.Profile{Format: convert.AAC, Bitrate: 128, SampleRate: 44100, Channels: 1}
	if len(r.Tracks) != 21 || r.Profile != want || r.Dest != "/Volumes/Music/iPod" || r.Root != "/Volumes/Music/AMDL" || r.Replace {
		t.Fatalf("request %d tracks, %+v", len(r.Tracks), r)
	}
	if c := a.Settings.Convert; c.Channels != 1 || c.Bitrate != 128 {
		t.Fatalf("choices not kept: %+v", c)
	}
}

func TestConvertOffersOriginalOnlyWhereTheFormatTakesIt(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := convertTestApp(t, nil)
	waitText(t, tt, "Construção")
	convertClick(t, tt, "FLAC") // takes it on every system
	convertClick(t, tt, locales.ConvertOriginal())
	if c := a.Settings.Convert; c.Channels != convert.Original {
		t.Fatalf("Original not kept: %+v", c)
	}
	convertClick(t, tt, "MP3")
	if c := a.Settings.Convert; c.Channels != 2 {
		t.Fatalf("MP3 kept Original: %+v", c)
	}
	_ = tt.Click(locales.ConvertOriginal()) // disabled, so refused or ignored
	tt.Frame()
	if c := a.Settings.Convert; c.Channels != 2 {
		t.Fatalf("MP3 took Original: %+v", c)
	}
}

func TestConvertStopsAndLetsTheScreenChange(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := convertTestApp(t, func(ctx context.Context, r convert.Request, _ func(convert.Progress)) (convert.Progress, error) {
		<-ctx.Done()
		return convert.Progress{Total: len(r.Tracks), Done: 2}, ctx.Err()
	})
	waitText(t, tt, "Construção")
	a.startConvert()
	a.Go(ScreenHome)
	tt.Frame()
	a.Go(ScreenConvert)
	waitText(t, tt, locales.ConvertStop())
	convertClick(t, tt, locales.ConvertStop())
	waitText(t, tt, locales.ConvertStopped()+" · "+locales.ConvertDone(2))
}

func TestConvertStaysHiddenWithoutEncoders(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	if tt.HasText(locales.NavConvert()) {
		t.Fatal("Convert is offered on a computer that cannot encode")
	}
}
