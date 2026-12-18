//go:build !js

package listening

import (
	"context"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/webplayer"
)

func playableLocalCodec(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "alac":
		return "alac", true
	case "flac":
		return "flac", true
	case "aac", "aac-lc", "aac-classic", "he", "he-aac", "aac-binaural", "aac-downmix", "he-binaural", "he-downmix":
		return "aac", true
	default:
		// Standalone EC-3 / AC-3 / xHE are not decoded by the player yet.
		return "", false
	}
}

// TrackStreams returns the concrete playable streams for songID: in standalone
// mode, playable local downloads on disk followed by the song's live Apple
// Music HLS variants; in remote mode, the remote server's online stream list.
func (l *Library) TrackStreams(parent context.Context, songID string) ([]playeripc.TrackStream, error) {
	if !ampapi.IsCatalogID(songID) {
		return nil, nil
	}
	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		ctx, cancel := context.WithTimeout(parent, 15*time.Second)
		defer cancel()
		defer context.AfterFunc(rb.ctx, cancel)()
		opts, err := rb.client.PlayerStreams(ctx, songID)
		if err != nil {
			return nil, err
		}
		out := make([]playeripc.TrackStream, 0, len(opts))
		for _, o := range opts {
			out = append(out, playeripc.TrackStream{
				Slot:       o.Slot,
				Codec:      o.Codec,
				BitDepth:   o.BitDepth,
				SampleRate: o.SampleRate,
				BitRate:    o.BitRate,
				Quality:    o.Quality,
				AudioGroup: o.AudioGroup,
			})
		}
		return out, nil
	}
	b := l.acquire()
	if b == nil {
		return nil, nil
	}
	defer b.users.Done()

	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()

	var out []playeripc.TrackStream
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
				out = append(out, playeripc.TrackStream{
					Slot:       playeripc.SlotLocal,
					LocalIndex: i,
					Codec:      codec,
					BitDepth:   f.BitDepth,
					SampleRate: f.SampleRate,
					BitRate:    f.Bitrate,
					Quality:    playeripc.SlotLocal,
				})
			}
		}
	}

	owner, err := b.selectAccount(Start{})
	if err != nil || owner == nil {
		return out, nil
	}

	var hints playback.AudioHints
	var hasHints bool
	if b.Hints != nil {
		hints, hasHints = b.Hints.Lookup(owner.scope.Storefront, songID)
	}
	enhancedHLS := ""
	hiRes := true
	if hasHints {
		if hints.MasterKnown {
			enhancedHLS = hints.MasterURL
		}
		if hints.TraitsKnown {
			hiRes = slices.Contains(hints.Traits, "hi-res-lossless")
		}
	}
	hc := &http.Client{Timeout: 15 * time.Second}
	if owner.edge != nil {
		hc.Transport = owner.edge
	} else if b.NewPlaybackTransport != nil {
		hc.Transport = b.NewPlaybackTransport()
	}

	set, err := playback.ResolveEnhancedVariants(ctx, playback.EnhancedSelectOptions{
		SongID:        songID,
		Codec:         "",
		EnhancedHLS:   enhancedHLS,
		HiResLossless: hiRes,
		HTTPClient:    hc,
		DeviceManifest: func(callCtx context.Context) (string, error) {
			return owner.account.M3U8(callCtx, songID)
		},
		InvalidateDeviceManifest: func(callCtx context.Context) {
			owner.account.InvalidateM3U8(callCtx, songID)
		},
		WebPlaybackFallback: func(callCtx context.Context) ([]hls.AudioVariant, error) {
			return owner.account.WebPlaybackVariants(callCtx, songID)
		},
	})
	if err != nil {
		if len(out) > 0 {
			return out, nil
		}
		return nil, err
	}
	for _, o := range webplayer.InventoryPlayableVariants(set.Variants) {
		out = append(out, playeripc.TrackStream{
			Slot:       o.Slot,
			Codec:      o.Codec,
			BitDepth:   o.BitDepth,
			SampleRate: o.SampleRate,
			BitRate:    o.BitRate,
			Quality:    o.Quality,
			AudioGroup: o.AudioGroup,
		})
	}
	return out, nil
}
