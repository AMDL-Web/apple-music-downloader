//go:build !js

package listening

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playerstate"
)

func playableLocalCodec(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "alac":
		return "alac", true
	case "flac":
		return "flac", true
	case "mp3":
		return "mp3", true
	case "ec3", "ec-3":
		return "ec3", true
	case "ac3", "ac-3":
		return "ac3", true
	case "aac", "aac-lc", "aac-classic", "he", "he-aac", "aac-binaural", "aac-downmix", "he-binaural", "he-downmix":
		return "aac", true
	default:
		// xHE is not decoded by the player yet.
		return "", false
	}
}

func localStreamQuality(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "aac-binaural", "he-binaural":
		return playerstate.SlotAtmosBinaural
	case "aac-downmix", "he-downmix":
		return playerstate.SlotAtmosDownmix
	case "he", "he-aac":
		return playerstate.SlotEfficient
	default:
		return playerstate.SlotLocal
	}
}

func (l *Library) localTrackStreams(parent context.Context, t Track) ([]playerstate.TrackStream, error) {
	songID := t.ID
	if !isPlayableSongID(songID) {
		return nil, nil
	}
	b := l.acquire()
	if b == nil {
		return nil, nil
	}
	defer b.users.Done()

	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()

	var out []playerstate.TrackStream
	if b.Store != nil {
		if files, err := b.Store.CompletedSongFiles(ctx, songID); err == nil {
			for i, f := range files {
				fi, statErr := os.Stat(f.Path)
				if statErr != nil || !fi.Mode().IsRegular() {
					continue
				}
				codec, ok := playableLocalCodec(f.Codec)
				if !ok {
					continue
				}
				out = append(out, playerstate.TrackStream{
					Slot:       playerstate.SlotLocal,
					LocalIndex: i,
					Codec:      codec,
					BitDepth:   f.BitDepth,
					SampleRate: f.SampleRate,
					BitRate:    f.Bitrate,
					Quality:    localStreamQuality(f.Codec),
				})
			}
		}
	}

	binding, edge, err := b.selectStreamBinding(ctx, t)
	if err != nil || binding == nil {
		return out, nil
	}
	if ampapi.IsLibrarySongID(songID) {
		info, uerr := binding.UploadAsset(ctx, songID)
		if uerr != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, uerr
		}
		br := info.BitRate
		if br <= 0 {
			br = 256000
		}
		codec := "aac"
		switch info.FileExtension {
		case "flac":
			codec = "flac"
		case "mp3":
			codec = "mp3"
		}
		out = append(out, playerstate.TrackStream{
			Slot:       "high",
			Codec:      codec,
			Quality:    "high",
			SampleRate: info.SampleRate,
			BitRate:    br,
		})
		return out, nil
	}

	var hints playback.AudioHints
	if b.Hints != nil {
		hints, _ = b.Hints.Lookup(binding.StorefrontFor(t.Storefront), songID)
	}
	hc := &http.Client{Timeout: 15 * time.Second}
	if edge != nil {
		hc.Transport = edge
	} else if b.NewPlaybackTransport != nil {
		hc.Transport = b.NewPlaybackTransport()
	}

	streams, err := playback.ResolveStreams(ctx, hints, binding.StreamOptions(songID, hc))
	if err != nil {
		if len(out) > 0 {
			return out, nil
		}
		return nil, err
	}
	for _, o := range streams {
		out = append(out, onlineTrackStream(o))
	}
	return out, nil
}
