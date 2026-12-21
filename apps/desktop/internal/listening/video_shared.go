package listening

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/internal/client"
	"amdl/internal/mvstream"
)

// ResolvedVideo is a local file, enhanced HLS, Classic MP4 or preview.
type ResolvedVideo struct {
	Protocol       string // "local", "hls", "classic", "preview"
	LocalPath      string
	Flavor         string
	Quality        string // "local", "2160p", "1080p", "720p", "480p", "sd", "preview"
	FallbackReason string // "account", "browser", "unavailable" when degraded to preview
	StreamID       string // exact stream identifier ("local", "hls:<uri>", "classic:<flavor>")
	AudioGroup     string // active HLS audio GROUP-ID when Protocol == "hls"
	Codec          string
	Duration       time.Duration
	StartAt        time.Duration // optional mid-stream switch start hint (#EXT-X-START + prefetch)
	MediaURL       string
	FileSize       int64
	Keys           map[string]amclassic.TrackKey
	Available      []string
	Streams        []mvstream.StreamOption
	AudioTracks    []mvstream.AudioOption
	Subtitles      []mvstream.SubtitleOption
	OnCaptions     func([]subtitles.Cue)
	OnMediaOrigin  func(time.Duration)
	HLS            *mvstream.Plan
	Startup        *mvstream.Startup
	CanResume      func() bool
	HTTPClient     *http.Client
}

// VideoCapabilities describes the host decoder's stream capabilities for
// resolution and menu discovery (e.g. browser MSE codec constraints on Wasm).
type VideoCapabilities struct {
	Enhanced bool
	AVCOnly  bool
	AACOnly  bool
}

// VideoError categorizes video playback resolution failures into the desktop
// player's failure taxonomy ("account", "quality", "network", "rateLimited", "play").
type VideoError struct {
	Category string
	Err      error
}

func (e *VideoError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "video: " + e.Category
}

func (e *VideoError) Unwrap() error { return e.Err }

// ClassifyVideoError maps local or remote video resolution errors into the
// shared player failure taxonomy across native and Wasm builds.
func ClassifyVideoError(err error) string {
	if err == nil {
		return ""
	}
	var ve *VideoError
	if errors.As(err, &ve) && ve.Category != "" {
		return ve.Category
	}
	if cat := classifyLocalVideoError(err); cat != "" {
		return cat
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusForbidden, http.StatusUnauthorized:
			return "account"
		case http.StatusNotAcceptable:
			return "quality"
		case http.StatusTooManyRequests:
			return "rateLimited"
		case http.StatusServiceUnavailable:
			return "network"
		}
	}
	return "play"
}

// MapVideoResult translates an RPC or local mvstream.Result into ResolvedVideo,
// decoding Classic key material and classifying failures identically on native
// and Wasm.
func MapVideoResult(res mvstream.Result, hc *http.Client, err error) (ResolvedVideo, error) {
	if err != nil {
		return ResolvedVideo{}, &VideoError{Category: ClassifyVideoError(err), Err: err}
	}
	keys := make(map[string]amclassic.TrackKey, len(res.Keys))
	for _, k := range res.Keys {
		rawKey, kerr := base64.StdEncoding.DecodeString(k.Key)
		if kerr != nil {
			return ResolvedVideo{}, &VideoError{Category: "play", Err: kerr}
		}
		rawIV, ierr := base64.StdEncoding.DecodeString(k.IV)
		if ierr != nil {
			return ResolvedVideo{}, &VideoError{Category: "play", Err: ierr}
		}
		keys[k.Track] = amclassic.TrackKey{Key: rawKey, IV: rawIV}
	}
	return ResolvedVideo{
		Protocol:       res.Protocol,
		Flavor:         res.Flavor,
		Quality:        res.Quality,
		FallbackReason: res.FallbackReason,
		StreamID:       res.StreamID,
		AudioGroup:     res.AudioGroup,
		Codec:          res.Codec,
		Duration:       time.Duration(res.DurationMS) * time.Millisecond,
		MediaURL:       res.MediaURL,
		FileSize:       res.FileSize,
		Keys:           keys,
		Available:      res.Available,
		Streams:        res.Streams,
		AudioTracks:    res.AudioTracks,
		Subtitles:      res.Subtitles,
		HTTPClient:     hc,
		HLS:            res.HLS,
	}, nil
}

// ResolveVideo prefers local files (on native hosts) before consulting the same
// control plane used by remote desktop and browser players.
func (l *Library) ResolveVideo(parent context.Context, req mvstream.Request) (ResolvedVideo, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		defer context.AfterFunc(rb.ctx, cancel)()
		if rb.player == nil {
			return ResolvedVideo{}, &VideoError{Category: "play", Err: errors.New("remote player RPC unavailable")}
		}
		res, err := rb.player.ResolveVideo(ctx, req)
		return MapVideoResult(res, rb.directHTTP, err)
	}
	return l.resolveLocalVideo(ctx, req)
}

// VideoStreamChoices probes every obtainable raw stream (local file + raw
// HLS variants + raw Classic assets) and available HLS audio renditions when
// the stream picker opens.
func (l *Library) VideoStreamChoices(parent context.Context, track Track, current ResolvedVideo) ([]string, []mvstream.StreamOption, []mvstream.AudioOption, error) {
	return l.VideoStreamChoicesWithCaps(parent, track, current, VideoCapabilities{Enhanced: true})
}

// VideoStreamChoicesWithCaps probes available video streams and audio tracks
// subject to the caller's codec capabilities (e.g. browser MSE constraints).
func (l *Library) VideoStreamChoicesWithCaps(parent context.Context, track Track, current ResolvedVideo, caps VideoCapabilities) ([]string, []mvstream.StreamOption, []mvstream.AudioOption, error) {
	if current.Protocol == "preview" {
		return current.Available, current.Streams, current.AudioTracks, nil
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()

	discoverReq := mvstream.Request{
		Account:      strings.TrimSpace(track.Account),
		Storefront:   track.Storefront,
		VideoID:      track.ID,
		Enhanced:     caps.Enhanced,
		AVCOnly:      caps.AVCOnly,
		AACOnly:      caps.AACOnly,
		DiscoverOnly: true,
	}

	var (
		localOpt *mvstream.StreamOption
		res      mvstream.Result
		err      error
	)
	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		defer context.AfterFunc(rb.ctx, cancel)()
		if rb.player == nil {
			return current.Available, current.Streams, current.AudioTracks, nil
		}
		res, err = rb.player.ResolveVideo(ctx, discoverReq)
	} else {
		var ok bool
		localOpt, res, ok, err = l.discoverLocalVideoStreams(ctx, track, discoverReq)
		if !ok {
			return current.Available, current.Streams, current.AudioTracks, nil
		}
	}

	var tiers []string
	var streams []mvstream.StreamOption
	var audioTracks []mvstream.AudioOption
	if localOpt != nil {
		tiers = append(tiers, "local")
		streams = append(streams, *localOpt)
	}
	if err == nil {
		for _, q := range res.Available {
			if q != "" && !slices.Contains(tiers, q) {
				tiers = append(tiers, q)
			}
		}
		seenID := make(map[string]bool, len(streams)+len(res.Streams))
		for _, s := range streams {
			seenID[s.ID] = true
		}
		for _, s := range res.Streams {
			if s.ID != "" && !seenID[s.ID] {
				seenID[s.ID] = true
				streams = append(streams, s)
			}
		}
		audioTracks = res.AudioTracks
	}
	if len(tiers) == 0 {
		tiers = current.Available
	}
	if len(streams) == 0 {
		streams = current.Streams
	}
	if len(audioTracks) == 0 {
		audioTracks = current.AudioTracks
	}
	return tiers, streams, audioTracks, err
}

// FetchWebVTTSegments downloads raw WebVTT segment text(s) for interactive playback.
func FetchWebVTTSegments(ctx context.Context, hc *http.Client, playlistURL string) ([]string, error) {
	return mvstream.FetchWebVTTSegments(ctx, hc, playlistURL)
}

// FetchWebVTTSubtitles downloads and merges an HLS WebVTT subtitle rendition
// (or direct .vtt URL) on demand for interactive playback.
func FetchWebVTTSubtitles(ctx context.Context, hc *http.Client, playlistURL string) ([]subtitles.Cue, error) {
	return mvstream.FetchWebVTTSubtitles(ctx, hc, playlistURL)
}
