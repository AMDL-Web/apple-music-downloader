//go:build !js

package ui

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/convert"
)

var convertTestAlbums = []convert.Album{
	convertTestAlbum("Milton Nascimento", "Clube da Esquina", 21),
	convertTestAlbum("Chico Buarque", "Construção", 10),
}

func convertTestAlbum(group, title string, songs int) convert.Album {
	al := convert.Album{Key: group + "/" + title, Title: title, Group: group}
	for i := range songs {
		al.Tracks = append(al.Tracks, convert.Track{Rel: fmt.Sprintf("%s/%02d. %s %d.m4a", al.Key, i+1, title, i+1), Size: 20 << 20})
		al.Size += 20 << 20
	}
	return al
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

// With edge fades on, the list reaches up behind the filter row, which has to
// stay the one that takes the clicks.
func TestConvertSelectsAllAndNoneOverTheListsEdge(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := convertTestApp(t, nil)
	waitText(t, tt, "Construção")
	a.sig.edgeFades.Set(true)
	tt.Frame()
	convertClick(t, tt, locales.ConvertSelectNone())
	if tracks, _ := a.convertSelection(); len(tracks) != 0 {
		t.Fatalf("Select none left %d songs", len(tracks))
	}
	convertClick(t, tt, locales.ConvertSelectAll())
	if tracks, _ := a.convertSelection(); len(tracks) != 31 {
		t.Fatalf("Select all chose %d songs of 31", len(tracks))
	}
}

func TestConvertTakesSingleSongsOfAnAlbum(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := convertTestApp(t, nil)
	waitText(t, tt, "Construção")
	const album = "Construção · Chico Buarque"
	state := func(name string) string {
		t.Helper()
		box, ok := tt.AccessByRole(ui.RoleCheckBox, name)
		switch {
		case !ok:
			t.Fatalf("no box %q", name)
		case box.Mixed:
			return "mixed"
		case box.Checked:
			return "on"
		}
		return "off"
	}
	chosen := func() int { tracks, _ := a.convertSelection(); return len(tracks) }

	convertClick(t, tt, locales.ConvertSelectNone())
	convertClick(t, tt, locales.ConvertSongs(10)+" · "+album)
	convertClick(t, tt, "02. Construção 2")
	if tracks, size := a.convertSelection(); len(tracks) != 1 || tracks[0].Rel != "Chico Buarque/Construção/02. Construção 2.m4a" || size != 20<<20 {
		t.Fatalf("chose %+v, %d bytes", tracks, size)
	}
	// The album's title opens and closes it, and chooses nothing.
	title, ok := tt.Find("Construção")
	if !ok {
		t.Fatal("no album title")
	}
	tt.ClickAt(title.Center())
	tt.Frame()
	if _, shown := tt.AccessByRole(ui.RoleCheckBox, "02. Construção 2"); shown || chosen() != 1 {
		t.Fatalf("title clicked: songs shown %v, %d chosen", shown, chosen())
	}
	tt.ClickAt(title.Center())
	tt.Frame()
	if got := state(album); got != "mixed" {
		t.Fatalf("album with one song chosen is %s", got)
	}
	convertClick(t, tt, album) // completes it
	if chosen() != 10 || state(album) != "on" || state("01. Construção 1") != "on" {
		t.Fatalf("%d songs, album %s, song %s", chosen(), state(album), state("01. Construção 1"))
	}
	convertClick(t, tt, album)
	if chosen() != 0 || state(album) != "off" || state("01. Construção 1") != "off" {
		t.Fatalf("%d songs, album %s, song %s", chosen(), state(album), state("01. Construção 1"))
	}
	convertClick(t, tt, "02. Construção 2")
	convertClick(t, tt, locales.ConvertSongs(10)+" · "+album) // closing keeps the choice
	if _, ok := tt.AccessByRole(ui.RoleCheckBox, "02. Construção 2"); ok || chosen() != 1 || state(album) != "mixed" {
		t.Fatalf("closed: song shown %v, %d songs, album %s", ok, chosen(), state(album))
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
