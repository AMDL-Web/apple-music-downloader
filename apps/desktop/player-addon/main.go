//go:build !js

// amdl-player is an optional native desktop component. The parent supplies
// one queue over stdin. Closing the pipe retires the entire audio session.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/SyngUp/amcore-hiro-go/player/audio"

	"amdl/apps/desktop/internal/playeripc"
)

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		// Errors may contain private URLs or file names. Only typed state
		// crosses the pipe; the parent handles unexpected exits.
		os.Exit(1)
	}
}

func run(in io.Reader, out io.Writer) error {
	dec, enc := json.NewDecoder(in), json.NewEncoder(out)
	if err := enc.Encode(playeripc.Status{Protocol: playeripc.Protocol}); err != nil {
		return err
	}
	var start playeripc.Start
	if err := dec.Decode(&start); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := newSource(ctx, start)
	var plan atomic.Pointer[playOrder]
	p, err := player.New(src, player.WithQuality("lossless", playback.QualityPolicy{}),
		player.WithNext(func(i int, _ []amsdk.Song) int { return plan.Load().next(i) }),
		player.WithEngineOptions(player.WithAudioStore(src), player.WithFades()))
	if err != nil {
		return err
	}
	var starts sync.WaitGroup
	defer starts.Wait()
	defer p.Close()
	p.Engine().Configure(start.SoundCheck, start.MatchRate)
	p.Engine().SetVolume(start.Volume)
	if err := p.SetRepeat(player.RepeatMode(start.Repeat)); err != nil {
		return err
	}
	if start.Index < 0 || start.Index >= len(start.IDs) {
		return player.ErrQueueBoundary
	}
	commands := make(chan playeripc.Command, 8)
	go func() {
		defer cancel()
		for {
			var c playeripc.Command
			if dec.Decode(&c) != nil {
				return
			}
			select {
			case commands <- c:
			case <-ctx.Done():
				return
			}
		}
	}()
	// Serialize selection, not resolution. Once State reflects the selection,
	// the SDK can supersede that start (including a blocked prefetch claim).
	// Only State owns playback errors; a retired start may return much later.
	open := func(before int, fn func(context.Context) error) {
		done := make(chan struct{})
		starts.Go(func() {
			defer close(done)
			open, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			_ = fn(open)
		})
		for p.State().Index == before {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-p.Changes():
			}
		}
	}
	q := playOrder{repeat: player.RepeatMode(start.Repeat)}
	q.reorder(len(start.IDs), start.Index, start.Shuffle)
	playAt := func(index int) {
		p.Stop()
		songs := q.rotate(start.IDs, index)
		plan.Store(q.snapshot())
		open(-1, func(ctx context.Context) error { return p.Play(ctx, songs...) })
	}
	playAt(q.indexOf(start.Index))
	orderChanged := true
	command := func(c playeripc.Command) error {
		s := p.State()
		if s.Index < 0 {
			return nil
		}
		index := q.index(s.Index)
		switch c.Action {
		case "playAt":
			if i := int(c.Value); i >= 0 && i < len(q.order) {
				playAt(i)
			}
		case "next", "previous":
			delta, skip := 1, p.Next
			if c.Action == "previous" {
				delta, skip = -1, p.Previous
			}
			target := q.step(index, delta)
			if target < 0 {
				if delta < 0 && !s.Loading && !s.Failed {
					return p.Seek(0)
				}
				return nil
			}
			// Prefer native skips: Next can claim an in-flight prefetch.
			if target != index && q.step(s.Index, delta) == q.slot(target) {
				open(s.Index, skip)
			} else {
				playAt(target)
			}
		case "shuffle", "repeat":
			if c.Action == "shuffle" {
				q.reorder(len(start.IDs), q.order[index], c.Value != 0)
				orderChanged = true
			} else {
				q.repeat = player.RepeatMode(c.Value)
			}
			plan.Store(q.snapshot())
			return p.SetRepeat(q.repeat) // replan the ahead slot
		default:
			return control(p, c)
		}
		return nil
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var failure error
	for {
		s := p.State()
		if s.Index < 0 {
			return nil
		}
		st := playeripc.Status{
			ID: s.Song.CatalogID, Index: q.index(s.Index), Playing: s.Playing, Loading: s.Loading || s.Starved,
			Ended: s.Ended, Position: s.Position, Duration: s.Duration, Volume: s.Volume,
			Shuffle: q.shuffle, Repeat: int(s.Repeat),
		}
		if s.Failed || failure != nil {
			st.Failure = playbackFailure(errors.Join(s.Err, failure))
		}
		path := p.Engine().SignalPath()
		if path.TrackID == st.ID {
			st.Local, st.Codec = path.Quality == localQuality, path.Decoded.Codec
		}
		if orderChanged {
			st.Order = make([]string, len(q.order))
			for i, occurrence := range q.order {
				st.Order[i] = start.IDs[occurrence]
			}
			orderChanged = false
		}
		if err := enc.Encode(st); err != nil {
			return err
		}
		failure = nil
		select {
		case <-ctx.Done():
			return nil
		case c := <-commands:
			failure = command(c)
		case _, ok := <-p.Changes():
			if !ok {
				return nil
			}
		case <-tick.C:
		}
	}
}

// Only closed categories cross the process boundary. Errors can contain
// file paths or private URLs, including in wrapped decoder failures.
func playbackFailure(err error) string {
	switch {
	case errors.Is(err, errNoAccount):
		return "account"
	case errors.Is(err, audio.ErrDevice), errors.Is(err, audio.ErrExclusive):
		return "device"
	case errors.Is(err, audio.ErrFormat):
		return "format"
	case errors.Is(err, player.ErrStreamChanged):
		return "stream_changed"
	case errors.Is(err, player.ErrQueueBoundary):
		return "queue"
	}
	switch d := playback.Diagnose(err); d.Code {
	case "network", "timeout", "unavailable", "quality", "rateLimited":
		return d.Code
	}
	return "play"
}

func control(p *player.Player, c playeripc.Command) error {
	switch c.Action {
	case "pause":
		return p.Pause()
	case "resume":
		return p.Resume()
	case "seek":
		return p.Seek(time.Duration(c.Value * float64(time.Second)))
	case "volume":
		p.Engine().SetVolume(c.Value)
	case "soundCheck":
		p.Engine().SetSoundCheck(c.Value != 0)
	case "matchRate":
		p.Engine().Configure(p.Engine().SignalPath().SoundCheck, c.Value != 0)
	}
	return nil
}
