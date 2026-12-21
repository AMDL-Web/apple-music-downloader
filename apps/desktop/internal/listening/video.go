//go:build !js

package listening

import (
	"context"
	"crypto/rand"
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
	"github.com/SyngUp/amcore-hiro-go/hls"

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

type httpRangeSource struct {
	client *http.Client
	url    string
	cache  *mvstream.Startup
}

func (h httpRangeSource) ReadRange(ctx context.Context, offset, length int64) ([]byte, error) {
	if offset >= 0 && offset < 1<<20 && length > 0 && length <= 1<<20 {
		return h.cache.Read(ctx, h.url, &hls.ByteRange{Offset: offset, Length: length, HasOffset: true}, func() ([]byte, error) { return h.fetch(ctx, offset, length) })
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
