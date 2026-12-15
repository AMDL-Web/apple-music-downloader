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
	"slices"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/listening"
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
	if err := enc.Encode(listening.Status{Protocol: listening.Protocol}); err != nil {
		return err
	}
	var start listening.Start
	if err := dec.Decode(&start); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := newSource(ctx, start)
	p, err := player.New(src, player.WithQuality("lossless", playback.QualityPolicy{}),
		player.WithEngineOptions(player.WithAudioStore(src), player.WithFades()))
	if err != nil {
		return err
	}
	defer p.Close()
	p.Engine().Configure(start.SoundCheck, start.MatchRate)
	p.Engine().SetVolume(start.Volume)
	if err := p.SetRepeat(player.RepeatMode(start.Repeat)); err != nil {
		return err
	}
	if err := p.SetShuffle(start.Shuffle); err != nil {
		return err
	}
	songs := make([]amsdk.Song, len(start.IDs))
	for i, id := range start.IDs {
		songs[i] = amsdk.SongFromID(id)
	}
	commands := make(chan listening.Command, 8)
	go func() {
		defer cancel()
		for {
			var c listening.Command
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
	// A slow start must not block progress reporting or cancellation.
	failures := make(chan error, 1)
	go func() {
		do := func(fn func(context.Context) error) {
			open, done := context.WithTimeout(ctx, 45*time.Second)
			defer done()
			if e := fn(open); e != nil && !errors.Is(e, player.ErrQueueBoundary) {
				select {
				case failures <- e:
				case <-ctx.Done():
				}
			}
		}
		do(func(ctx context.Context) error { return p.Play(ctx, songs...) })
		for {
			select {
			case <-ctx.Done():
				return
			case c := <-commands:
				do(func(ctx context.Context) error { return control(ctx, p, c) })
			}
		}
	}()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var order []string
	for {
		var failure error
		queueChanged := false
		select {
		case <-ctx.Done():
			return nil
		case failure = <-failures:
		case _, ok := <-p.Changes():
			if !ok {
				return nil
			}
			queueChanged = true
		case <-tick.C:
		}
		s := p.State()
		if s.Index < 0 {
			continue
		}
		st := listening.Status{
			ID: s.Song.CatalogID, Index: s.Index, Playing: s.Playing, Loading: s.Loading || s.Starved,
			Ended: s.Ended, Position: s.Position, Duration: s.Duration, Volume: s.Volume,
			Shuffle: s.Shuffle, Repeat: int(s.Repeat),
		}
		if s.Failed || failure != nil {
			st.Failure = "play"
			if errors.Is(errors.Join(s.Err, failure), errNoAccount) {
				st.Failure = "account"
			}
		}
		path := p.Engine().SignalPath()
		if path.TrackID == st.ID {
			st.Local, st.Codec = path.Quality == localQuality, path.Decoded.Codec
		}
		if order == nil || queueChanged {
			q := p.Queue()
			ids := make([]string, len(q))
			for i := range q {
				ids[i] = q[i].CatalogID
			}
			if !slices.Equal(order, ids) {
				st.Order, order = ids, ids
			}
		}
		if err := enc.Encode(st); err != nil {
			return err
		}
	}
}

func control(ctx context.Context, p *player.Player, c listening.Command) error {
	switch c.Action {
	case "pause":
		return p.Pause()
	case "resume":
		return p.Resume()
	case "next":
		return p.Next(ctx)
	case "previous":
		return p.Previous(ctx)
	case "seek":
		return p.Seek(time.Duration(c.Value * float64(time.Second)))
	case "volume":
		p.Engine().SetVolume(c.Value)
	case "shuffle":
		return p.SetShuffle(c.Value != 0)
	case "repeat":
		return p.SetRepeat(player.RepeatMode(c.Value))
	case "soundCheck":
		p.Engine().SetSoundCheck(c.Value != 0)
	case "matchRate":
		p.Engine().Configure(p.Engine().SignalPath().SoundCheck, c.Value != 0)
	}
	return nil
}
