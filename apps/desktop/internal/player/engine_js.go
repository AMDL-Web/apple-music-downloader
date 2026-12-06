//go:build js

package player

import "time"

// Player is a no-op stub for the js/wasm browser demo build so desktop UI code
// compiles identically without pulling native audio output or wazero into WASM.
type Player struct{}

func New(Options) *Player              { return &Player{} }
func (*Player) PlayQueue([]Track, int) {}
func (*Player) TogglePause()           {}
func (*Player) Seek(time.Duration)     {}
func (*Player) SetVolume(float64)      {}
func (*Player) Next()                  {}
func (*Player) Prev()                  {}
func (*Player) Stop()                  {}
func (*Player) Snapshot() Snapshot     { return Snapshot{Volume: 1} }
func (*Player) Close()                 {}
