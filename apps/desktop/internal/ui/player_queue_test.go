package ui

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
)

func TestPlaybackQueueJumpAndRetry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := NewPlayback()
	q := []listening.Track{{ID: "11"}, {ID: "22"}, {ID: "33"}}
	p.Play = p.Begin
	var sent listening.Command
	p.Send = func(action string, value float64) { sent = listening.Command{Action: action, Value: value} }
	p.play(q, 0)
	p.playFrom(2)
	if !slices.Equal(p.order.Peek(), q) || sent.Action != "playAt" || sent.Value != 2 {
		t.Fatalf("jump lost selected occurrence: %v, %v", p.order.Peek(), sent)
	}
	sent = listening.Command{}
	p.Update(listening.Status{ID: "33", Index: 2, Failure: "play"})
	p.Resume()
	if !slices.Equal(p.order.Peek(), q) || sent.Action != "playAt" || sent.Value != 2 {
		t.Fatalf("retry lost selected occurrence: %v, %v", p.order.Peek(), sent)
	}
	p.Previous()
	if sent.Action != "previous" {
		t.Fatalf("cannot return to previous song: %v", sent)
	}
	for _, failure := range []string{"session", "account"} {
		sent = listening.Command{}
		p.Update(listening.Status{ID: "22", Index: 1, Failure: failure})
		p.Resume()
		if sent.Action != "" || !slices.Equal(p.order.Peek(), q) || p.Current().ID != "22" || !p.State.Peek().Loading || !p.HasNext() {
			t.Fatalf("retry after %s: command=%v queue=%v status=%+v", failure, sent, p.order.Peek(), p.State.Peek())
		}
	}
}

func TestPlaybackQueueKeepsRepeatedTrackMetadata(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := NewPlayback()
	q := []listening.Track{{ID: "11", Title: "First occurrence"}, {ID: "22"}, {ID: "11", Title: "Another occurrence"}}
	p.Begin(q, listening.Start{})
	p.Update(listening.Status{ID: "11", Order: []int{0, 1, 2}, Playing: true})
	if p.Current() != q[0] || !slices.Equal(p.order.Peek(), q) {
		t.Errorf("a repeated ID overwrote the current track: %v", p.order.Peek())
	}
	p.Update(listening.Status{ID: "11", Index: 2, Playing: true})
	p.Update(listening.Status{ID: "11", Index: 0, Shuffle: true, Order: []int{2, 0, 1}, Playing: true})
	if p.Current() != q[2] || !slices.Equal(p.order.Peek(), []listening.Track{q[2], q[0], q[1]}) {
		t.Errorf("shuffle changed the track under the playhead: %v", p.order.Peek())
	}
	p.Update(listening.Status{ID: "11", Index: 2, Order: []int{0, 1, 2}, Playing: true})
	if p.Current() != q[2] || !slices.Equal(p.order.Peek(), q) {
		t.Errorf("disabling shuffle lost the original order: %v", p.order.Peek())
	}
}
