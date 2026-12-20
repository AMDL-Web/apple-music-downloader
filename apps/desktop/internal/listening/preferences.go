package listening

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playerstate"
)

// A saved route may have disappeared since the last queue. Never alter
// the OS default or stop the current song on a failed route change.
func selectOutput(ctx context.Context, engine *player.Engine, id string) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return engine.SetOutput(ctx, player.OutputOptions{DeviceID: id}) == nil
}

// Inspect handles settings requests when there is no active queue.
func Inspect(ctx context.Context, cache, action string, prefs playerstate.AudioPreferences) (*playerstate.Details, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit := prefs.CacheBytes()
	d := inspect(ctx, newAudioCache(cache, limit), action, limit)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d, nil
}

// During playback use the running cache's lock and leave active downloads alone.
func inspect(ctx context.Context, c *player.Cache, action string, limit int64) *playerstate.Details {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	d := &playerstate.Details{}
	if c != nil {
		switch action {
		case "clear":
			d.CacheError = c.ClearCache(ctx) != nil
		case "limit":
			c.SetLimit(limit)
		}
		report, err := c.CacheStats(ctx)
		d.CacheError = d.CacheError || err != nil
		d.CacheBytes = report.Total().Bytes
	}
	devices, err := player.OutputDevices(ctx)
	d.DeviceError = err != nil
	for _, device := range devices {
		if device.ID != "" {
			d.Devices = append(d.Devices, playerstate.Device{ID: device.ID, Name: device.Name})
		}
	}
	return d
}

func (src *source) signal(path player.SignalPath) playerstate.Signal {
	s := playerstate.Signal{
		BitDepth: path.Decoded.BitDepth, SampleRate: path.Decoded.SampleRate,
		Quality: path.Quality, Fallback: string(path.FallbackReason),
		SpatialLayout: string(path.Decoded.Spatial), HeadTracking: path.HeadTracking,
		Cached: path.Cached,
	}
	if rest, ok := strings.CutPrefix(path.Quality, localQuality+"/"); ok {
		s.Quality = localQuality
		if idx, err := strconv.Atoi(rest); err == nil && idx >= 0 {
			s.LocalIndex = idx
		}
	}
	if path.Decoded.Codec == "aac" {
		rate, _ := src.bitrates.Load(bitrateKey{path.TrackID, path.Quality})
		s.Bitrate, _ = rate.(int)
	}
	if path.Output.Active {
		s.MixerRate, s.HardwareRate = path.Output.SampleRate, path.Output.HardwareRate
	}
	return s
}
