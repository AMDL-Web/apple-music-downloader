//go:build !js

package ui

import (
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/locales"
)

func TestLyricClockBetweenSamples(t *testing.T) {
	t.Parallel()
	k := lyricClock{listening.Status{Playing: true, Position: 6 * time.Second}, time.Unix(0, 0)}
	between := k.at.Add(125 * time.Millisecond)
	if got := k.position(between); got != 6125*time.Millisecond {
		t.Fatalf("between audio samples: %v", got)
	}
	if got := k.position(k.at.Add(time.Minute)); got >= 7*time.Second {
		t.Fatalf("stalled audio advanced a full second: %v", got)
	}
	k.st.Loading = true
	k.st.Position = time.Second
	if got := k.position(between); got != time.Second {
		t.Fatalf("interpolated through a seek: %v", got)
	}
	k.st.Loading, k.st.Playing = false, false
	if got := k.position(between); got != time.Second {
		t.Fatalf("advanced while paused: %v", got)
	}
}

func TestLyricSyllableSpanningWrappedRows(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	line := listening.Line{Text: "青空と青空", Sung: true, Words: []lyrics.Word{
		{Text: "青", End: time.Second},
		{Text: "空と青空", Start: time.Second, End: 3 * time.Second},
	}}
	var face lyricFace
	tt := ui.NewTester(func() { face = shapeLyric(line, 30, 65) }, 160, 240)
	tt.Frame()
	spans := face.spans
	if len(spans) < 3 || spans[0].box.Y == spans[len(spans)-1].box.Y {
		t.Fatalf("missing wrapped highlights: %+v", spans)
	}
	var end time.Duration
	for _, s := range spans {
		if s.box.W <= 0 || s.start != end || s.end <= s.start {
			t.Fatalf("non-contiguous syllables: %+v", spans)
		}
		end = s.end
	}
	if spans[0].end != time.Second || (end-3*time.Second).Abs() > time.Microsecond {
		t.Fatalf("wrap changed the word boundaries: %+v", spans)
	}
}

func TestNowPlayingHiDPILyricSeek(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, scale := range []float32{1.25, 1.5} {
		a, _ := newTestApp(remoteSettings())
		a.Screen = ScreenHome
		p := NewPlayback(true)
		a.Player = p
		p.Available.Set(true)
		p.Begin([]listening.Track{{ID: "101", Title: "Title"}}, listening.Start{})
		p.Update(listening.Status{ID: "101", Position: time.Second, Duration: time.Minute})
		p.Lines.Set([]listening.Line{{Text: "First", At: time.Second}, {Text: "Second", At: 3250 * time.Millisecond}})
		var command listening.Command
		p.Send = func(action string, value float64) {
			command = listening.Command{Action: action, Value: value}
		}
		tt := ui.NewTester(a.View, 2560/scale, 1440/scale)
		tt.SetScale(scale)
		tt.Frame()
		if err := tt.Click(locales.PlayerLyrics()); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			tt.Frame()
		}
		seek, ok := tt.Find(locales.PlayerSeek())
		row, found := tt.Find("Second")
		if !ok || !found || seek.W < 450 || seek.X+seek.W >= row.X || row.H < 60 {
			t.Fatalf("scale %.2f: deck %v, lyric %v", scale, seek, row)
		}
		tt.ClickAt(ui.Point{X: row.X + row.W/2, Y: row.Y + row.H/2})
		if command.Action != "seek" || command.Value != 3.25 {
			t.Fatalf("scale %.2f: lyric seek %v", scale, command)
		}
	}
}
