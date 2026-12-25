package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/locales"
)

func TestPlaybackQueueKeepsCurrentNumberWhenToggling(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := NewPlayback()
	a := &App{Player: p}
	p.Begin([]listening.Track{{ID: "11", Title: "First"}, {ID: "22", Title: "Second"}}, listening.Start{})
	var sent string
	p.Send = func(cmd string, _ float64) { sent = cmd }
	tt := stillTester(a.playerQueue, 480, 360)
	defer tt.Close()
	tt.Frame()
	number, ok := tt.Find("2")
	if !ok {
		t.Fatal("missing second row number")
	}
	tt.MoveTo(number.Center())
	for _, cmd := range []string{"pause", "resume"} {
		p.Update(listening.Status{ID: "22", Index: 1, Playing: cmd == "pause"})
		tt.Frame()
		if got, ok := tt.Find("2"); !ok || got != number {
			t.Fatalf("before %s: row number moved or disappeared: %v, want %v", cmd, got, number)
		}
		tt.ClickAt(number.Center())
		if sent != cmd {
			t.Fatalf("click on current number sent %q, want %q", sent, cmd)
		}
	}
}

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
	if !slices.EqualFunc(p.order.Peek(), q, listening.Track.Equal) || sent.Action != "playAt" || sent.Value != 2 {
		t.Fatalf("jump lost selected occurrence: %v, %v", p.order.Peek(), sent)
	}
	sent = listening.Command{}
	p.Update(listening.Status{ID: "33", Index: 2, Failure: "play"})
	p.Resume()
	if !slices.EqualFunc(p.order.Peek(), q, listening.Track.Equal) || sent.Action != "playAt" || sent.Value != 2 {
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
		if sent.Action != "" || !slices.EqualFunc(p.order.Peek(), q, listening.Track.Equal) || p.Current().ID != "22" || !p.State.Peek().Loading || !p.HasNext() {
			t.Fatalf("retry after %s: command=%v queue=%v status=%+v", failure, sent, p.order.Peek(), p.State.Peek())
		}
	}
}

func TestPlaybackQueueFailureRetryPreservesOrderAndPreferences(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	base := []listening.Track{
		{Entry: "e0", ID: "11", Title: "Song A (1)", Account: "acct-a", Storefront: "jp"},
		{Entry: "e1", ID: "22", Title: "Song B", Account: "acct-b", Storefront: "us"},
		{Entry: "e2", ID: "11", Title: "Song A (2)", Account: "acct-c", Storefront: "jp"},
	}
	pref := playerstate.StreamSwitch{Slot: playerstate.SlotHigh}
	entries := func(ts []listening.Track) (out []string) {
		for _, tr := range ts {
			out = append(out, tr.Entry)
		}
		return out
	}

	for _, tc := range []struct {
		name, failure string
		shuffle       bool
		order         []int
		idx, jump     int
		wantPlayAt    bool
	}{
		{"shuffled-session", "session", true, []int{2, 1, 0}, 0, 2, false},
		{"shuffled-account", "account", true, []int{2, 1, 0}, 0, 2, false},
		{"early-shuffle-no-order", "session", true, nil, 1, -1, false},
		{"unshuffled-session", "session", false, nil, 1, -1, false},
		{"track-level-play", "play", true, []int{2, 1, 0}, 0, -1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPlayback()
			var playedQ []listening.Track
			var start listening.Start
			var sent string
			p.Play = func(q []listening.Track, s listening.Start) { playedQ, start = slices.Clone(q), s; p.Begin(q, s) }
			p.Send = func(a string, _ float64) { sent = a }

			p.Begin(slices.Clone(base), listening.Start{Index: tc.idx, Shuffle: tc.shuffle, Repeat: 2})
			occ := tc.idx
			if tc.order != nil {
				occ = tc.order[tc.idx]
			}
			curID := base[occ].ID
			p.Update(listening.Status{ID: curID, Index: tc.idx, Shuffle: tc.shuffle, Repeat: 2, Order: tc.order, Playing: true})
			wantPref := tc.order != nil || !tc.shuffle
			if wantPref && !p.RememberStream(pref) {
				t.Fatal("RememberStream returned false")
			}
			p.Update(listening.Status{ID: curID, Index: tc.idx, Shuffle: tc.shuffle, Repeat: 2, Failure: tc.failure})
			p.Resume()
			if tc.wantPlayAt {
				if playedQ != nil || sent != "playAt" || p.PreferredStream() != pref {
					t.Fatalf("track-level retry: played=%v sent=%q pref=%+v", playedQ != nil, sent, p.PreferredStream())
				}
				return
			}
			if sent != "" || !slices.Equal(entries(playedQ), []string{"e0", "e1", "e2"}) || !slices.Equal(entries(p.original), []string{"e0", "e1", "e2"}) {
				t.Fatalf("corrupted order: sent=%q played=%v orig=%v", sent, entries(playedQ), entries(p.original))
			}
			if start.Index != occ || start.Shuffle != tc.shuffle || !slices.Equal(start.Order, tc.order) || start.Account != base[occ].Account {
				t.Fatalf("unexpected Start: %+v (want occ=%d order=%v)", start, occ, tc.order)
			}
			if wantPref && (start.PreferredStream != pref || start.StreamOverrides[occ] != pref || p.PreferredStream() != pref) {
				t.Fatalf("lost stream prefs: start=%+v cur=%+v", start, p.PreferredStream())
			}
			if tc.jump >= 0 {
				p.Update(listening.Status{ID: curID, Index: tc.idx, Shuffle: true, Repeat: 2, Failure: tc.failure})
				p.playFrom(tc.jump)
				if start.Index != 0 || start.Account != "acct-a" || p.Current().Entry != "e0" {
					t.Fatalf("playFrom(%d): start=%+v cur=%+v", tc.jump, start, p.Current())
				}
				p.Update(listening.Status{ID: "11", Index: 0, Shuffle: false, Repeat: 2, Order: []int{0, 1, 2}, Playing: true})
				if !slices.Equal(entries(p.order.Peek()), []string{"e0", "e1", "e2"}) || p.Current().Entry != "e0" {
					t.Fatalf("unshuffle after retry: %v cur=%+v", entries(p.order.Peek()), p.Current())
				}
			}
		})
	}
}

func TestPlaybackQueueKeepsRepeatedTrackMetadata(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p := NewPlayback()
	q := []listening.Track{{ID: "11", Title: "First occurrence"}, {ID: "22"}, {ID: "11", Title: "Another occurrence"}}
	p.Begin(q, listening.Start{})
	p.Update(listening.Status{ID: "11", Order: []int{0, 1, 2}, Playing: true})
	if !p.Current().Equal(q[0]) || !slices.EqualFunc(p.order.Peek(), q, listening.Track.Equal) {
		t.Errorf("a repeated ID overwrote the current track: %v", p.order.Peek())
	}
	p.Update(listening.Status{ID: "11", Index: 2, Playing: true})
	p.Update(listening.Status{ID: "11", Index: 0, Shuffle: true, Order: []int{2, 0, 1}, Playing: true})
	if !p.Current().Equal(q[2]) || !slices.EqualFunc(p.order.Peek(), []listening.Track{q[2], q[0], q[1]}, listening.Track.Equal) {
		t.Errorf("shuffle changed the track under the playhead: %v", p.order.Peek())
	}
	p.Update(listening.Status{ID: "11", Index: 2, Order: []int{0, 1, 2}, Playing: true})
	if !p.Current().Equal(q[2]) || !slices.EqualFunc(p.order.Peek(), q, listening.Track.Equal) {
		t.Errorf("disabling shuffle lost the original order: %v", p.order.Peek())
	}
}

func TestPlaybackRestoreDormantUIAndPane(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	p := NewPlayback()
	p.Available.Set(true)
	a.Player = p
	tracks := []listening.Track{
		{ID: "11", Title: "Alpha", Artist: "Singer", Duration: 3 * time.Minute},
		{ID: "22", Title: "Beta", Artist: "Singer", Duration: 4 * time.Minute},
		{ID: "33", Title: "Gamma", Artist: "Singer", Duration: 5 * time.Minute},
	}
	snap := listening.BuildSnapshot(tracks, []int{2, 0, 1}, 1, listening.Status{
		ID: "11", Index: 1, Position: 75 * time.Second, Duration: 3 * time.Minute,
		Volume: 0.4, Shuffle: true, Repeat: 2,
	}, 0.8, "queue")
	snap.PreferredStream = playerstate.StreamSwitch{Slot: playerstate.SlotAtmosEC3}
	if !p.Restore(snap) {
		t.Fatal("Restore returned false for valid queue")
	}
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	if _, ok := tt.Find(locales.PlayerPlay()); !ok {
		t.Fatal("restored dormant player missing Play button")
	}
	if _, ok := tt.Find("Alpha"); !ok {
		t.Fatal("restored dormant player missing track title")
	}
	if p.pane.Peek() != queuePane || p.beforeMute != 0.8 {
		t.Fatalf("pane=%v beforeMute=%v, want queuePane / 0.8", p.pane.Peek(), p.beforeMute)
	}
	p.Lines.Set([]listening.Line{{Text: "Keep me"}})
	q, start, ok := p.DormantStart(1, 75*time.Second)
	if !ok || start.Index != 0 || !slices.Equal(start.Order, []int{2, 0, 1}) ||
		start.Position != 75*time.Second || start.PreferredStream.Slot != playerstate.SlotAtmosEC3 {
		t.Fatalf("DormantStart = ok:%v start:%+v", ok, start)
	}
	p.Begin(q, start)
	if st := p.State.Peek(); !st.Loading || st.Position != 75*time.Second || st.Duration != 3*time.Minute || st.Index != 1 {
		t.Fatalf("Begin from restored start = %+v", st)
	}
	if lines := p.Lines.Peek(); len(lines) != 1 || lines[0].Text != "Keep me" {
		t.Fatalf("Begin cleared already-loaded dormant lyrics for the same track: %+v", lines)
	}
}
