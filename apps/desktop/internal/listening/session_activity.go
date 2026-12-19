package listening

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/apps/desktop/internal/playerstate"
)

// The SDK delivers ordered activity off the mixer thread. Serialize it
// with control-loop updates, including the last stop during Player.Close.
type playerOutput struct {
	mu      sync.Mutex
	report  func(Status)
	plan    atomic.Pointer[playOrder]
	history bool
	active  string // start accepted while history was enabled
}

func (o *playerOutput) write(st Status) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.report(st)
}

func (o *playerOutput) setHistory(enabled bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.history = enabled
	if !enabled {
		o.active = ""
	}
}

func (o *playerOutput) send(e playerstate.Activity) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.history {
		return
	}
	// An opt-in between callbacks must not include the previous play.
	if e.Kind == "start" {
		o.active = e.ID
	} else if e.ID != o.active {
		return
	} else if e.Kind == "end" {
		o.active = ""
	}
	o.report(Status{Activity: &e})
}

func (o *playerOutput) Start(song activity.Song, pos time.Duration, resumed bool) {
	// AMDL owns the shuffle order. The SDK sees the already reordered queue.
	o.send(playerstate.Activity{Kind: "start", ID: song.ID, Position: pos, Duration: song.Duration,
		Resumed: resumed, Repeat: song.Mode.Repeat, Shuffle: o.plan.Load().shuffle})
}

func (o *playerOutput) End(id string, pos time.Duration, reason int, duration time.Duration) {
	o.send(playerstate.Activity{Kind: "end", ID: id, Position: pos, Duration: duration, Reason: reason})
}

func (o *playerOutput) Seek(id string, from, to, duration time.Duration) {
	o.send(playerstate.Activity{Kind: "seek", ID: id, From: from, Position: to, Duration: duration})
}
