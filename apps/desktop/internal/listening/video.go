//go:build !js

package listening

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/internal/client"
	"amdl/internal/mvstream"
	"amdl/internal/webplayer"
)

// ResolvedVideo is a local file, enhanced HLS, Classic MP4 or preview.
type ResolvedVideo struct {
	Protocol      string // "local", "hls", "classic", "preview"
	LocalPath     string
	Flavor        string
	Quality       string // "local", "2160p", "1080p", "720p", "480p", "sd", "preview"
	StreamID      string // exact stream identifier ("local", "hls:<uri>", "classic:<flavor>")
	AudioGroup    string // active HLS audio GROUP-ID when Protocol == "hls"
	Codec         string
	Duration      time.Duration
	StartAt       time.Duration // optional mid-stream switch start hint (#EXT-X-START + prefetch)
	MediaURL      string
	FileSize      int64
	Keys          map[string]amclassic.TrackKey
	Available     []string
	Streams       []mvstream.StreamOption
	AudioTracks   []mvstream.AudioOption
	Subtitles     []mvstream.SubtitleOption
	OnCaptions    func([]subtitles.Cue)
	OnMediaOrigin func(time.Duration)
	HLS           *mvstream.Plan
	Startup       *mvstream.Startup
	CanResume     func() bool
	HTTPClient    *http.Client
}

// VideoError categorizes video playback resolution failures into the desktop
// player's failure taxonomy ("account", "quality", "network", "play").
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

// VideoStreamChoices probes every obtainable raw stream (local file + raw
// HLS variants + raw Classic assets) and available HLS audio renditions when
// the stream picker opens.
func (l *Library) VideoStreamChoices(parent context.Context, track Track, current ResolvedVideo) ([]string, []mvstream.StreamOption, []mvstream.AudioOption, error) {
	if current.Protocol == "preview" {
		return current.Available, current.Streams, current.AudioTracks, nil
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()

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
		res, err = rb.player.ResolveVideo(ctx, mvstream.Request{
			Storefront:   track.Storefront,
			VideoID:      track.ID,
			Enhanced:     true,
			DiscoverOnly: true,
		})
	} else {
		b := l.acquire()
		if b == nil {
			return current.Available, current.Streams, current.AudioTracks, nil
		}
		defer b.users.Done()
		defer context.AfterFunc(b.ctx, cancel)()
		if lv, lerr := b.localVideo(ctx, track.ID); lerr == nil && len(lv.Streams) > 0 {
			opt := lv.Streams[0]
			localOpt = &opt
		}
		if b.ResolveVideo != nil {
			res, err = b.ResolveVideo(ctx, mvstream.Request{
				Storefront:   track.Storefront,
				VideoID:      track.ID,
				Enhanced:     true,
				DiscoverOnly: true,
			})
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

// ResolveVideo prefers local files before consulting the same control plane
// used by remote desktop and browser players.
func (l *Library) ResolveVideo(parent context.Context, req mvstream.Request) (ResolvedVideo, error) {
	videoID := strings.TrimSpace(req.VideoID)
	quality := strings.ToLower(strings.TrimSpace(req.Quality))
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		defer context.AfterFunc(rb.ctx, cancel)()
		if rb.player == nil {
			return ResolvedVideo{}, &VideoError{Category: "play", Err: errors.New("remote player RPC unavailable")}
		}
		res, err := rb.player.ResolveVideo(ctx, req)
		return mapVideoResult(res, rb.directHTTP, err)
	}
	b := l.acquire()
	if b == nil {
		return ResolvedVideo{}, &VideoError{Category: "play", Err: errors.New("library unavailable")}
	}
	defer b.users.Done()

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
	rv, err := mapVideoResult(res, http.DefaultClient, err)
	if err == nil && (rv.Protocol == "hls" || rv.Protocol == "classic") {
		rv.CanResume = canResume
	}
	return rv, err
}

func mapVideoResult(res mvstream.Result, hc *http.Client, err error) (ResolvedVideo, error) {
	if err != nil {
		var re *webplayer.ResolveError
		if errors.As(err, &re) {
			category := re.Category
			if category == "unavailable" {
				category = "quality"
			}
			return ResolvedVideo{}, &VideoError{Category: category, Err: err}
		}
		if apiErr, ok := err.(*client.APIError); ok {
			switch apiErr.Status {
			case http.StatusForbidden, http.StatusUnauthorized:
				return ResolvedVideo{}, &VideoError{Category: "account", Err: err}
			case http.StatusNotAcceptable:
				return ResolvedVideo{}, &VideoError{Category: "quality", Err: err}
			case http.StatusTooManyRequests:
				return ResolvedVideo{}, &VideoError{Category: "rateLimited", Err: err}
			case http.StatusServiceUnavailable:
				return ResolvedVideo{}, &VideoError{Category: "network", Err: err}
			}
		}
		return ResolvedVideo{}, &VideoError{Category: "play", Err: err}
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
		Protocol:    res.Protocol,
		Flavor:      res.Flavor,
		Quality:     res.Quality,
		StreamID:    res.StreamID,
		AudioGroup:  res.AudioGroup,
		Codec:       res.Codec,
		Duration:    time.Duration(res.DurationMS) * time.Millisecond,
		MediaURL:    res.MediaURL,
		FileSize:    res.FileSize,
		Keys:        keys,
		Available:   res.Available,
		Streams:     res.Streams,
		AudioTracks: res.AudioTracks,
		Subtitles:   res.Subtitles,
		HTTPClient:  hc,
		HLS:         res.HLS,
	}, nil
}

type httpRangeSource struct {
	client *http.Client
	url    string
	cache  *mvstream.Startup
}

func (h httpRangeSource) ReadRange(ctx context.Context, offset, length int64) ([]byte, error) {
	if offset >= 0 && offset < 1<<20 && length > 0 && length <= 1<<20 {
		return h.cache.Read(ctx, h.url, mvstream.ByteRange{Offset: offset, Length: length}, func() ([]byte, error) { return h.fetch(ctx, offset, length) })
	}
	return h.fetch(ctx, offset, length)
}

func (h httpRangeSource) fetch(ctx context.Context, offset, length int64) ([]byte, error) {
	if length <= 0 {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("classic video upstream http %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusOK && offset > 0 {
		return nil, errors.New("classic video upstream ignored Range header")
	}
	return io.ReadAll(io.LimitReader(resp.Body, length))
}

// StartClassicVideoLoopback opens an on-demand Classic random-access reader
// against resolved.MediaURL and serves cleartext HTTP 206 Range responses on a
// short-lived 127.0.0.1 loopback URL for MyGo's native ui/video player.
func StartClassicVideoLoopback(ctx context.Context, resolved ResolvedVideo) (string, func(), error) {
	if resolved.MediaURL == "" || resolved.FileSize <= 0 || len(resolved.Keys) == 0 {
		return "", nil, errors.New("classic video loopback requires MediaURL, FileSize, and Keys")
	}
	hc := resolved.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 0}
	}
	rar, err := amclassic.OpenRandomAccess(ctx, httpRangeSource{client: hc, url: resolved.MediaURL, cache: resolved.Startup}, resolved.FileSize, resolved.Keys, amclassic.RandomAccessOptions{})
	if err != nil {
		return "", nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /mv.mp4", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.mp4", time.Time{}, rar.NewReadSeeker(r.Context()))
	})
	return startVideoLoopback(ctx, mux, "mv.mp4")
}

func startVideoLoopback(ctx context.Context, handler http.Handler, name string) (string, func(), error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	prefix := "/" + rand.Text()
	mux := http.NewServeMux()
	mux.Handle(prefix+"/", http.StripPrefix(prefix, handler))
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go srv.Serve(ln)

	shutdown := sync.OnceFunc(func() { _ = srv.Close(); _ = ln.Close() })
	unregister := context.AfterFunc(ctx, shutdown)
	stop := func() { unregister(); shutdown() }
	if ctx.Err() != nil {
		stop()
		return "", nil, ctx.Err()
	}
	return "http://" + ln.Addr().String() + prefix + "/" + name, stop, nil
}
