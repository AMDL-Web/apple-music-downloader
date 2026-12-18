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
	prefs := start.AudioPreferences.Normalized()
	if start.Inspect != "" {
		cache := player.NewCache(start.Cache, prefs.CacheBytes())
		return enc.Encode(playeripc.Status{Details: inspect(ctx, cache, start.Inspect, prefs.CacheBytes())})
	}
	// EOF cancels commands first. Keep the source valid through Close so
	// the SDK can deliver the final stop before retiring this process.
	lifetime, retire := context.WithCancel(context.Background())
	defer retire()
	src := newSource(lifetime, start)
	// PrepareSong may run concurrently for the current song and a prefetch.
	var stream atomic.Value
	stream.Store(prefs.Stream)
	output := &playerOutput{enc: enc, cancel: cancel}
	var sink player.Activity
	if start.Base != "" {
		sink = output
		output.setHistory(prefs.ListeningHistory)
	}
	p, err := player.New(src,
		player.WithActivity(sink),
		player.WithQualityFor(func(song amsdk.Song) (string, playback.QualityPolicy) {
			if ov := src.override.Load(); ov != nil && ov.song == song.CatalogID && playeripc.IsPlayableOnlineSlot(ov.sw.Slot) {
				return ov.sw.Slot, playback.QualityPolicy{Mode: playback.Strict}
			}
			return stream.Load().(playeripc.Stream).Rendition()
		}),
		player.WithCrossfade(time.Duration(prefs.CrossfadeSeconds)*time.Second),
		player.WithNext(func(i int, _ []amsdk.Song) int { return output.plan.Load().next(i) }),
		player.WithEngineOptions(player.WithAudioStore(src), player.WithFades()))
	if err != nil {
		return err
	}
	var starts sync.WaitGroup
	defer starts.Wait()
	defer p.Close()
	unavailable := prefs.DeviceID != "" && !selectOutput(ctx, p.Engine(), prefs.DeviceID)
	p.Engine().Configure(prefs.SoundCheck, prefs.MatchRate)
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
	playAt := func(index int, override *streamOverride) {
		p.Stop()
		src.override.Store(override)
		songs := q.rotate(start.IDs, index)
		output.plan.Store(q.snapshot())
		open(-1, func(ctx context.Context) error { return p.Play(ctx, songs...) })
	}
	playAt(q.indexOf(start.Index), nil)
	orderChanged := true
	var details *playeripc.Details
	var switchID uint64
	var switched <-chan error
	var cancelSwitch context.CancelFunc
	retireSwitch := func() {
		if cancelSwitch != nil {
			cancelSwitch()
			cancelSwitch = nil
		}
		switched = nil
	}
	defer retireSwitch()
	command := func(c playeripc.Command) error {
		s := p.State()
		if s.Index < 0 {
			return nil
		}
		index := q.index(s.Index)
		switch c.Action {
		case "inspect", "clear":
			details = inspect(ctx, src.Cache, c.Action, prefs.CacheBytes())
		case "preferences":
			if c.Preferences == nil {
				return nil
			}
			next := c.Preferences.Normalized()
			output.setHistory(next.ListeningHistory)
			old := prefs
			if old.SoundCheck != next.SoundCheck || old.MatchRate != next.MatchRate {
				p.Engine().Configure(next.SoundCheck, next.MatchRate)
			}
			if old.DeviceID != next.DeviceID {
				unavailable = !selectOutput(ctx, p.Engine(), next.DeviceID)
			}
			if old.CacheMiB != next.CacheMiB {
				details = inspect(ctx, src.Cache, "limit", next.CacheBytes())
			}
			prefs = next
			if old.Stream != next.Stream {
				stream.Store(next.Stream)
				return p.SetRepeat(q.repeat) // replace the prefetch, keep current audio
			}
		case "switchStream":
			if c.StreamSwitch == nil || !playeripc.IsKnownStreamSlot(c.StreamSwitch.Slot) {
				return nil
			}
			retireSwitch()
			switchID = c.SwitchID
			target := *c.StreamSwitch
			if s.Token == 0 || s.Failed {
				// Only a failed or not-yet-open selection has no live voice.
				playAt(index, &streamOverride{song: s.Song.CatalogID, sw: target})
				return nil
			}
			quality, policy := prefs.Stream.Rendition()
			if playeripc.IsPlayableOnlineSlot(target.Slot) {
				quality, policy = target.Slot, playback.QualityPolicy{Mode: playback.Strict}
			}
			r := player.Rendition{Quality: quality, Policy: policy, Store: &selectedStore{src, target}}
			stage, cancel := context.WithTimeout(ctx, 45*time.Second)
			result := make(chan error, 1)
			switched, cancelSwitch = result, cancel
			starts.Go(func() {
				defer cancel()
				result <- p.SwitchRendition(stage, s.Token, r)
			})
		case "playAt":
			if i := int(c.Value); i >= 0 && i < len(q.order) {
				retireSwitch()
				playAt(i, nil)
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
			retireSwitch()
			// Prefer native skips: Next can claim an in-flight prefetch.
			if target != index && q.step(s.Index, delta) == q.slot(target) {
				src.override.Store(nil)
				open(s.Index, skip)
			} else {
				playAt(target, nil)
			}
		case "shuffle", "repeat":
			if c.Action == "shuffle" {
				q.reorder(len(start.IDs), q.order[index], c.Value != 0)
				orderChanged = true
			} else {
				q.repeat = player.RepeatMode(c.Value)
			}
			output.plan.Store(q.snapshot())
			return p.SetRepeat(q.repeat) // replan the ahead slot
		default:
			return control(p, c)
		}
		return nil
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var failure error
	var switchFailure string
	lastSongID := ""
	for {
		s := p.State()
		if s.Index < 0 {
			return nil
		}
		if lastSongID != "" && s.Song.CatalogID != lastSongID {
			src.override.Store(nil)
		}
		lastSongID = s.Song.CatalogID
		st := playeripc.Status{
			PrefetchID: s.PrefetchID,
			ID:         s.Song.CatalogID, Index: q.index(s.Index), Playing: s.Playing, Loading: s.Loading || s.Starved,
			Ended: s.Ended, Position: s.Position, Duration: s.Duration, Volume: s.Volume,
			Shuffle: q.shuffle, Repeat: int(s.Repeat),
			Details: details, DeviceUnavailable: unavailable,
			SwitchID: switchID, Switching: switched != nil || switchID != 0 && s.Loading, SwitchFailure: switchFailure,
		}
		details = nil
		if s.Failed || failure != nil {
			st.Failure = playbackFailure(errors.Join(s.Err, failure))
		}
		path := p.Engine().SignalPath()
		if path.TrackID == st.ID {
			st.Codec, st.Signal = path.Decoded.Codec, src.signal(path)
			st.Local = st.Signal.Quality == localQuality
		}
		if orderChanged {
			st.Order = q.order
			orderChanged = false
		}
		if err := output.write(st); err != nil {
			return err
		}
		failure = nil
		switchFailure = ""
		select {
		case <-ctx.Done():
			return nil
		case c := <-commands:
			failure = command(c)
		case err := <-switched:
			retireSwitch()
			if err != nil && !errors.Is(err, context.Canceled) {
				switchFailure = playbackFailure(err)
			}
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
	}
	return nil
}
