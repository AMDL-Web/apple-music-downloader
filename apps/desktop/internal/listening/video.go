//go:build !js

package listening

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/videoloop"

	"amdl/internal/mvstream"
	"amdl/internal/webplayer"
)

func classifyLocalVideoError(err error) string {
	var re *webplayer.ResolveError
	if errors.As(err, &re) {
		category := re.Category
		if category == "unavailable" {
			category = "quality"
		}
		return category
	}
	return ""
}

func (b *binding) localVideo(ctx context.Context, id string) (ResolvedVideo, error) {
	if b.Store != nil {
		paths, _, err := b.Store.CompletedPaths(ctx, []string{id})
		if err != nil {
			return ResolvedVideo{}, err
		}
		for _, path := range paths[id] {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
				opt := mvstream.StreamOption{
					ID:       "local",
					Protocol: "local",
					Label:    "Local · " + filepath.Base(path),
					Quality:  "local",
				}
				rv := ResolvedVideo{
					Protocol:  "local",
					Quality:   "local",
					StreamID:  "local",
					LocalPath: path,
					FileSize:  info.Size(),
					Available: []string{"local"},
				}
				if probed, ok := probeLocalVideoFile(path, info.Size()); ok {
					if probed.Quality != "" {
						opt.Quality = probed.Quality
					}
					opt.Width = probed.Width
					opt.Height = probed.Height
					opt.VideoCodec = probed.VideoCodec
					opt.VideoRange = probed.VideoRange
					opt.FrameRate = probed.FrameRate
					opt.Bandwidth = probed.Bandwidth
					rv.Codec = probed.VideoCodec
					if probed.Duration > 0 {
						rv.Duration = probed.Duration
					}
				}
				rv.Streams = []mvstream.StreamOption{opt}
				return rv, nil
			}
		}
	}
	return ResolvedVideo{}, &VideoError{Category: "quality", Err: os.ErrNotExist}
}

// VideoChoices probes the other source only when the menu opens. Playing a
// download never has to wait for the network or request playback keys.
func (l *Library) VideoChoices(parent context.Context, track Track, current ResolvedVideo) ([]string, error) {
	if current.Protocol == "preview" {
		return current.Available, nil
	}
	b := l.acquire()
	if b == nil {
		return current.Available, nil
	}
	defer b.users.Done()
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	if current.Protocol == "local" {
		if b.ResolveVideo == nil {
			return current.Available, nil
		}
		res, err := b.ResolveVideo(ctx, mvstream.Request{
			Account:      strings.TrimSpace(track.Account),
			Storefront:   track.Storefront,
			VideoID:      track.ID,
			Enhanced:     true,
			DiscoverOnly: true,
		})
		if err != nil {
			return current.Available, err
		}
		choices := []string{"local"}
		for _, q := range res.Available {
			if q != "" && !slices.Contains(choices, q) {
				choices = append(choices, q)
			}
		}
		return choices, nil
	}
	if _, err := b.localVideo(ctx, track.ID); err == nil {
		if slices.Contains(current.Available, "local") {
			return current.Available, nil
		}
		return append([]string{"local"}, current.Available...), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return current.Available, err
	}
	return current.Available, nil
}

func (l *Library) discoverLocalVideoStreams(ctx context.Context, track Track, discoverReq mvstream.Request) (*mvstream.StreamOption, mvstream.Result, bool, error) {
	b := l.acquire()
	if b == nil {
		return nil, mvstream.Result{}, false, nil
	}
	defer b.users.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()

	var localOpt *mvstream.StreamOption
	if lv, lerr := b.localVideo(ctx, track.ID); lerr == nil && len(lv.Streams) > 0 {
		opt := lv.Streams[0]
		localOpt = &opt
	}
	var res mvstream.Result
	var err error
	if b.ResolveVideo != nil {
		res, err = b.ResolveVideo(ctx, discoverReq)
	}
	return localOpt, res, true, err
}

func (l *Library) resolveLocalVideo(ctx context.Context, req mvstream.Request) (ResolvedVideo, error) {
	videoID := strings.TrimSpace(req.VideoID)
	quality := strings.ToLower(strings.TrimSpace(req.Quality))
	b := l.acquire()
	if b == nil {
		return ResolvedVideo{}, &VideoError{Category: "play", Err: errors.New("library unavailable")}
	}
	defer b.users.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()

	// Prefer an already-downloaded local file when explicitly requested or when no specific online tier/stream is requested.
	streamID := strings.TrimSpace(req.StreamID)
	if !req.Preview && (streamID == "local" || (streamID == "" && (quality == "" || quality == "best" || quality == "local"))) {
		if rv, err := b.localVideo(ctx, videoID); err == nil || quality == "local" || streamID == "local" {
			return rv, err
		}
	}

	if b.ResolveVideo == nil {
		return ResolvedVideo{}, &VideoError{Category: "play", Err: errors.New("video resolver unavailable")}
	}
	var canResume func() bool
	if b.CaptureVideoPolicy != nil && !req.Preview {
		rev, valid := b.videoRevision.Load(), b.CaptureVideoPolicy()
		canResume = func() bool { return b.ctx.Err() == nil && rev == b.videoRevision.Load() && valid() }
	}
	res, err := b.ResolveVideo(ctx, req)
	rv, err := MapVideoResult(res, http.DefaultClient, err)
	if err == nil && (rv.Protocol == "hls" || rv.Protocol == "classic") {
		rv.CanResume = canResume
	}
	return rv, err
}

// StartClassicVideoLoopback opens an on-demand Classic random-access reader
// against resolved.MediaURL and serves cleartext HTTP 206 Range responses on a
// short-lived 127.0.0.1 loopback URL for MyGo's native ui/video player.
func StartClassicVideoLoopback(ctx context.Context, resolved ResolvedVideo) (string, func(), error) {
	return videoloop.ServeClassic(ctx, videoloop.ClassicOptions{
		MediaURL:   resolved.MediaURL,
		FileSize:   resolved.FileSize,
		Keys:       resolved.Keys,
		HTTPClient: resolved.HTTPClient,
		InitCache:  resolved.Startup,
	})
}
