//go:build !js

package main

import (
	"context"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/SyngUp/amcore-hiro-go/player/audio"

	"amdl/apps/desktop/internal/playeripc"
)

func equalizer(preset string) player.DSPConfig {
	var eq audio.Equalizer
	// Leave enough headroom for the boost at the center frequency.
	switch preset {
	case "bass":
		eq = audio.Equalizer{PreampDB: -3, Bands: []audio.EQBand{{Frequency: 85, GainDB: 3, Q: 0.8}}}
	case "vocal":
		eq = audio.Equalizer{PreampDB: -2, Bands: []audio.EQBand{{Frequency: 2400, GainDB: 2, Q: 0.9}}}
	}
	return player.DSPConfig{Equalizer: eq}
}

// A saved route may have disappeared since the last queue. Never alter
// the OS default or stop the current song on a failed route change.
func selectOutput(ctx context.Context, engine *player.Engine, id string) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return engine.SetOutput(ctx, player.OutputOptions{DeviceID: id}) == nil
}

// The settings screen can inspect the player even with no queue. During
// playback use the running cache's lock and leave active downloads alone.
func inspect(ctx context.Context, c *player.Cache, action string, limit int64) *playeripc.Details {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	d := &playeripc.Details{}
	switch action {
	case "clear":
		d.CacheError = c.ClearCache(ctx) != nil
	case "limit":
		c.SetLimit(limit)
	}
	report, err := c.CacheStats(ctx)
	d.CacheError = d.CacheError || err != nil
	d.CacheBytes = report.Total().Bytes
	devices, err := player.OutputDevices(ctx)
	d.DeviceError = err != nil
	for _, device := range devices {
		if device.ID != "" {
			d.Devices = append(d.Devices, playeripc.Device{ID: device.ID, Name: device.Name})
		}
	}
	return d
}

func signal(path player.SignalPath) playeripc.Signal {
	s := playeripc.Signal{
		BitDepth: path.Decoded.BitDepth, SampleRate: path.Decoded.SampleRate,
		Quality: path.Quality, Fallback: string(path.FallbackReason),
	}
	if path.Output.Active {
		s.MixerRate, s.HardwareRate = path.Output.SampleRate, path.Output.HardwareRate
	}
	return s
}
