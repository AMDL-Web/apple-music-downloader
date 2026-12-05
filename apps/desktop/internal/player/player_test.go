//go:build !js

package player

import (
	"testing"
	"time"
)

func TestQueueOperations(t *testing.T) {
	t.Parallel()
	pl := New(nil, nil, "", Settings{Enabled: true, Volume: 0.75})
	tracks := []Track{
		{ID: "1", Name: "One", DurationMS: 180000},
		{ID: "2", Name: "Two", DurationMS: 200000},
		{ID: "3", Name: "Three", DurationMS: 210000},
	}
	pl.SetFixture(tracks, 0, &Stream{Source: "local", Quality: "lossless"}, nil, false, 15*time.Second, 3*time.Minute, true)

	if cur := pl.Current(); cur == nil || cur.ID != "1" {
		t.Fatalf("current = %+v, want track 1", cur)
	}
	pl.PlayNext([]Track{{ID: "4", Name: "Four"}})
	order, at := pl.PlayOrder()
	if at != 0 || len(order) != 4 || pl.Queue()[order[1]].ID != "4" {
		t.Fatalf("after PlayNext: order=%v at=%d queue=%+v", order, at, pl.Queue())
	}

	if !pl.Move(order[3], 1) {
		t.Fatal("Move failed")
	}
	order, _ = pl.PlayOrder()
	if pl.Queue()[order[1]].ID != "3" {
		t.Fatalf("after Move: next track = %s, want 3", pl.Queue()[order[1]].ID)
	}

	if !pl.Remove(order[1]) {
		t.Fatal("Remove failed")
	}
	if len(pl.Queue()) != 3 {
		t.Fatalf("queue len = %d, want 3", len(pl.Queue()))
	}

	pl.ClearNext()
	if len(pl.Queue()) != 1 {
		t.Fatalf("after ClearNext: queue len = %d, want 1", len(pl.Queue()))
	}

	// Disabling playback clears queue and stops playback.
	pl.ApplySettings(Settings{Enabled: false})
	if pl.Current() != nil || pl.Playing() || len(pl.Queue()) != 0 {
		t.Fatal("disabling playback did not clear state")
	}
}

func TestActiveLyricIndex(t *testing.T) {
	t.Parallel()
	lines := []LyricLine{
		{AtMS: 1000, EndMS: 4000, Text: "A"},
		{AtMS: 4500, EndMS: 8000, Text: "B"},
		{AtMS: 9000, EndMS: 12000, Text: "C"},
	}
	if got := ActiveLyricIndex(lines, 500*time.Millisecond); got != -1 {
		t.Fatalf("500ms -> %d, want -1", got)
	}
	if got := ActiveLyricIndex(lines, 2000*time.Millisecond); got != 0 {
		t.Fatalf("2000ms -> %d, want 0", got)
	}
	if got := ActiveLyricIndex(lines, 4500*time.Millisecond); got != 1 {
		t.Fatalf("4500ms -> %d, want 1", got)
	}
	if got := ActiveLyricIndex(lines, 15*time.Second); got != 2 {
		t.Fatalf("15s -> %d, want 2", got)
	}
}

func TestAskFormatting(t *testing.T) {
	t.Parallel()
	if got := Ask("hires", "off"); got != "hires" {
		t.Fatalf("Ask(hires, off) = %q", got)
	}
	if got := Ask("lossless", "headphones"); got != "lossless+headphones" {
		t.Fatalf("Ask(lossless, headphones) = %q", got)
	}
	if got := Ask("invalid", "speakers"); got != "hires+speakers" {
		t.Fatalf("Ask(invalid, speakers) = %q", got)
	}
}
