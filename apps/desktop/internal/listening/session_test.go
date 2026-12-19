package listening

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playerstate"
)

// The binding outlives each queue, like a session borrowed from the library.
func fixtureSession(scope string, ids ...string) *boundSession {
	s := &boundSession{ctx: context.Background(), scope: playback.Scope{AccountID: scope}, allowed: make(map[string]bool)}
	for _, id := range ids {
		s.allowed[id] = true
	}
	return s
}

type runningQueue struct {
	commands    chan Command
	preferences chan playerstate.AudioPreferences
	volume      chan float64
	status      chan Status
	cancel      context.CancelFunc
	err         error // read only after status closes
}

func runQueue(t *testing.T, session player.Session, start Start) *runningQueue {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := &runningQueue{
		commands: make(chan Command, 16), preferences: make(chan playerstate.AudioPreferences, 1),
		volume: make(chan float64, 1), status: make(chan Status, 64), cancel: cancel,
	}
	go func() {
		controls := Controls{Commands: r.commands, Preferences: r.preferences, Volume: r.volume}
		r.err = execute(ctx, session, start, controls, func(st Status) { r.status <- st })
		close(r.status)
	}()
	t.Cleanup(func() {
		r.stop(t)
		if !errors.Is(r.err, context.Canceled) {
			t.Errorf("queue exit: %v, want cancellation", r.err)
		}
	})
	return r
}

func (r *runningQueue) stop(t *testing.T) []Status {
	t.Helper()
	r.cancel()
	var final []Status
	timeout := time.After(3 * time.Second)
	for {
		select {
		case st, ok := <-r.status:
			if !ok {
				return final
			}
			final = append(final, st)
		case <-timeout:
			t.Fatal("queue did not stop after cancellation")
		}
	}
}

func TestStatusOrderIsIndependentOfQueue(t *testing.T) {
	t.Parallel()
	start := Start{IDs: []string{"11", "22"}}
	r := runQueue(t, fixtureSession("", start.IDs...), start)
	timeout := time.After(2 * time.Second)
	for {
		select {
		case st, ok := <-r.status:
			if !ok || st.ID != "11" || st.Index != 0 {
				t.Fatalf("UI mutation changed the queue: %+v", st)
			}
			if st.Order != nil {
				st.Order[0] = -1
				r.volume <- 0.25
			}
			if st.Volume == 0.25 && st.Failure == "account" {
				return
			}
		case <-timeout:
			t.Fatal("missing order, volume update or offline failure")
		}
	}
}
