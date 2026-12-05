//go:build js

package player

import "time"

// Player is a no-op stub on the browser WASM build where native audio output
// is unavailable.
type Player struct {
	settings Settings
	volume   float64
	queue    []Track
	order    []int
	at       int
	shuffle  bool
	repeat   RepeatMode
	track    *Track
	info     *Stream
	playing  bool
	pos      time.Duration
	dur      time.Duration
	lyrics   []LyricLine
	synced   bool
	loaded   bool

	OnVolumeChange func(float64)
	ArtworkBytes   func(url string) []byte
}

func New(_ func(func()), _ Source, _ string, s Settings) *Player {
	return &Player{settings: s, at: -1, volume: s.Volume}
}

func Supported() bool                      { return false }
func (p *Player) Enabled() bool            { return false }
func (p *Player) ApplySettings(s Settings) { p.settings = s }
func (p *Player) CacheSize() int64         { return 0 }
func (p *Player) ClearCache()              {}
func (p *Player) Close()                   {}
func (p *Player) Stop()                    { p.playing = false }
func (p *Player) Clear() {
	p.queue, p.order, p.at, p.track, p.info, p.playing = nil, nil, -1, nil, nil, false
}
func (p *Player) PlayQueue([]Track, int) {}
func (p *Player) PlayTrack([]Track, int) {}
func (p *Player) PlayShuffled([]Track)   {}
func (p *Player) PlayNext([]Track)       {}
func (p *Player) PlayLast([]Track)       {}
func (p *Player) Remove(int) bool        { return false }
func (p *Player) Move(int, int) bool     { return false }
func (p *Player) ClearNext()             {}
func (p *Player) ToggleShuffle()         { p.shuffle = !p.shuffle }
func (p *Player) CycleRepeat()           { p.repeat = (p.repeat + 1) % 3 }
func (p *Player) Jump(int)               {}
func (p *Player) Next()                  {}
func (p *Player) Prev()                  {}
func (p *Player) TogglePlay()            { p.playing = !p.playing }
func (p *Player) Seek(pos time.Duration) { p.pos = pos }
func (p *Player) SetVolume(v float64)    { p.volume = min(max(v, 0), 1) }

func (p *Player) Current() *Track                   { return p.track }
func (p *Player) Stream() *Stream                   { return p.info }
func (p *Player) Queue() []Track                    { return p.queue }
func (p *Player) PlayOrder() ([]int, int)           { return p.order, p.at }
func (p *Player) Shuffle() bool                     { return p.shuffle }
func (p *Player) Repeat() RepeatMode                { return p.repeat }
func (p *Player) Volume() float64                   { return p.volume }
func (p *Player) Playing() bool                     { return p.playing }
func (p *Player) Ready() bool                       { return p.track != nil }
func (p *Player) Loading() bool                     { return false }
func (p *Player) Err() string                       { return "" }
func (p *Player) Position() time.Duration           { return p.pos }
func (p *Player) Duration() time.Duration           { return p.dur }
func (p *Player) Downloaded() (float64, bool)       { return 0, false }
func (p *Player) Lyrics() ([]LyricLine, bool, bool) { return p.lyrics, p.synced, p.loaded }

func ActiveLyricIndex(lines []LyricLine, pos time.Duration) int {
	if len(lines) == 0 {
		return -1
	}
	ms := pos.Milliseconds()
	idx := -1
	for i, ln := range lines {
		if ln.AtMS <= ms {
			idx = i
		} else {
			break
		}
	}
	return idx
}

func (p *Player) SetFixture(tracks []Track, at int, st *Stream, lines []LyricLine, synced bool, pos, dur time.Duration, playing bool) {
	p.queue = append([]Track(nil), tracks...)
	p.order = make([]int, len(p.queue))
	for i := range p.order {
		p.order[i] = i
	}
	if at >= 0 && at < len(p.queue) {
		p.at = at
		tr := p.queue[at]
		p.track = &tr
	}
	p.info, p.lyrics, p.synced, p.loaded, p.pos, p.dur, p.playing = st, lines, synced, true, pos, dur, playing
}
