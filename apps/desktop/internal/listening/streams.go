//go:build !js

package listening

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playerstate"
)

func playableLocalCodec(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "alac":
		return "alac", true
	case "flac":
		return "flac", true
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

func (l *Library) localTrackStreams(parent context.Context, t Track) ([]playerstate.TrackStream, error) {
	songID := t.ID
	if !ampapi.IsCatalogID(songID) {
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
					Quality:    playerstate.SlotLocal,
				})
			}
		}
	}

	account, storefront, edge, err := b.selectStreamAccount(t)
	if err != nil || account == nil {
		return out, nil
	}

	var hints playback.AudioHints
	if b.Hints != nil {
		hints, _ = b.Hints.Lookup(storefront, songID)
	}
	hc := &http.Client{Timeout: 15 * time.Second}
	if edge != nil {
		hc.Transport = edge
	} else if b.NewPlaybackTransport != nil {
		hc.Transport = b.NewPlaybackTransport()
	}

	streams, err := playback.ResolveStreams(ctx, hints, playback.EnhancedSelectOptions{
		SongID:     songID,
		HTTPClient: hc,
		DeviceManifest: func(callCtx context.Context) (string, error) {
			return account.M3U8(callCtx, songID)
		},
		InvalidateDeviceManifest: func(callCtx context.Context) {
			account.InvalidateM3U8(callCtx, songID)
		},
		WebPlaybackFallback: func(callCtx context.Context) ([]hls.AudioVariant, error) {
			return account.WebPlaybackVariants(callCtx, songID)
		},
	})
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
