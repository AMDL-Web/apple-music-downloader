//go:build !js

package main

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/apps/desktop/internal/playeripc"
)

// The SDK delivers ordered activity off the mixer thread. Share the status
// pipe with the control loop without ever giving the component a login.
type playerOutput struct {
	mu      sync.Mutex
	enc     *json.Encoder
	cancel  func()
	plan    atomic.Pointer[playOrder]
	history bool
	active  string // start accepted while history was enabled
}

func (o *playerOutput) write(st playeripc.Status) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.enc.Encode(st)
}

func (o *playerOutput) setHistory(enabled bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.history = enabled
	if !enabled {
		o.active = ""
	}
}

func (o *playerOutput) send(e playeripc.Activity) {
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
	if err := o.enc.Encode(playeripc.Status{Activity: &e}); err != nil {
		o.cancel()
	}
}

func (o *playerOutput) Start(song activity.Song, pos time.Duration, resumed bool) {
	// AMDL owns the shuffle order. The SDK sees the already reordered queue.
	o.send(playeripc.Activity{Kind: "start", ID: song.ID, Position: pos, Duration: song.Duration,
		Resumed: resumed, Repeat: song.Mode.Repeat, Shuffle: o.plan.Load().shuffle})
}

func (o *playerOutput) End(id string, pos time.Duration, reason int, duration time.Duration) {
	o.send(playeripc.Activity{Kind: "end", ID: id, Position: pos, Duration: duration, Reason: reason})
}

func (o *playerOutput) Seek(id string, from, to, duration time.Duration) {
	o.send(playeripc.Activity{Kind: "seek", ID: id, From: from, Position: to, Duration: duration})
}
