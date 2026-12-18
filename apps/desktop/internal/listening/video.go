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
	"slices"
	"strings"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"

	"amdl/internal/client"
)

// ResolvedVideo describes a playable music video source resolved for the
// native desktop player: either a local downloaded file on disk, a direct
// Apple CDN Classic stream with FairPlay Classic per-track keys, or an
// official cleartext preview URL.
type ResolvedVideo struct {
	Protocol   string // "local", "classic", "preview"
	LocalPath  string
	Flavor     string
	Quality    string // "local", "1080p", "720p", "480p", "sd", "preview"
	Codec      string
	Duration   time.Duration
	MediaURL   string
	FileSize   int64
	Keys       map[string]amclassic.TrackKey
	Available  []string
	HTTPClient *http.Client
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

func classicVideoQualityTier(flavor string) string {
	switch strings.ToLower(strings.TrimSpace(flavor)) {
	case "1080p":
		return "1080p"
	case "hdmv", "720p":
		return "720p"
	case "480p", "sdmv", "sd":
		return "480p"
	default:
		return strings.ToLower(strings.TrimSpace(flavor))
	}
}

// ResolveVideo resolves a music video for native desktop playback. In local
// mode it prefers an existing downloaded file on disk when quality is empty or
// "best"/"local", then resolves a direct Apple CDN Classic stream, falling
// back to the official preview URL when no account or Classic asset is
// available. In remote mode it queries the stateless server control plane and
// never fetches video bytes through the AMDL server.
func (l *Library) ResolveVideo(parent context.Context, storefront, videoID, quality string, previewOnly bool) (ResolvedVideo, error) {
	videoID = strings.TrimSpace(videoID)
	storefront = strings.ToLower(strings.TrimSpace(storefront))
	quality = strings.ToLower(strings.TrimSpace(quality))

	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		return l.resolveVideoRemote(parent, rb, storefront, videoID, quality, previewOnly)
	}
	b := l.acquire()
	if b == nil {
		return ResolvedVideo{}, &VideoError{Category: "play", Err: errors.New("library unavailable")}
	}
	defer b.users.Done()

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()

	// Prefer an already-downloaded local file when no specific online tier is requested.
	if !previewOnly && (quality == "" || quality == "best" || quality == "local") && b.Store != nil {
		if paths, _, err := b.Store.CompletedPaths(ctx, []string{videoID}); err == nil {
			for _, p := range paths[videoID] {
				if info, serr := os.Stat(p); serr == nil && !info.IsDir() && info.Size() > 0 {
					return ResolvedVideo{
						Protocol:  "local",
						LocalPath: p,
						Quality:   "local",
						FileSize:  info.Size(),
						Available: []string{"local"},
					}, nil
				}
			}
		}
	}

	previewFallback := func() (ResolvedVideo, bool) {
		if b.MusicVideoPreview == nil {
			return ResolvedVideo{}, false
		}
		u, err := b.MusicVideoPreview(ctx, storefront, videoID)
		u = strings.TrimSpace(u)
		if err != nil || u == "" {
			return ResolvedVideo{}, false
		}
		return ResolvedVideo{
			Protocol: "preview",
			Quality:  "preview",
			MediaURL: u,
		}, true
	}

	if previewOnly {
		if rv, ok := previewFallback(); ok {
			return rv, nil
		}
		return ResolvedVideo{}, &VideoError{Category: "quality", Err: errors.New("music video preview unavailable")}
	}

	if b.Pool == nil {
		if quality == "" || quality == "best" {
			if rv, ok := previewFallback(); ok {
				return rv, nil
			}
		}
		return ResolvedVideo{}, &VideoError{Category: "account", Err: errors.New("no Apple Music account available")}
	}

	dispatchCtx := ctx
	if storefront != "" {
		dispatchCtx = amcore.WithRegion(ctx, storefront)
	}
	disp, err := b.Pool.ClassicDispatch(dispatchCtx, videoID)
	if err != nil {
		if quality == "" || quality == "best" {
			if rv, ok := previewFallback(); ok {
				return rv, nil
			}
		}
		return ResolvedVideo{}, classifyVideoResolveError(err)
	}

	var videos []amclassic.ClassicAsset
	if disp != nil {
		for _, a := range disp.Assets {
			if a.IsVideo() && strings.TrimSpace(a.URL) != "" && len(a.Sinfs) > 0 {
				videos = append(videos, a)
			}
		}
	}
	if len(videos) == 0 {
		if quality == "" || quality == "best" {
			if rv, ok := previewFallback(); ok {
				return rv, nil
			}
		}
		return ResolvedVideo{}, &VideoError{Category: "quality", Err: amcore.ErrNoClassicAssets}
	}

	reqQuality := quality
	switch reqQuality {
	case "", "local":
		reqQuality = "best"
	case "sd", "sdmv":
		reqQuality = "480p"
	}
	ordered, err := amclassic.OrderClassicAssets(videos, reqQuality, true)
	if err != nil || len(ordered) == 0 {
		return ResolvedVideo{}, &VideoError{Category: "quality", Err: err}
	}

	bestOrder, _ := amclassic.OrderClassicAssets(videos, "best", true)
	available := make([]string, 0, len(bestOrder))
	for _, a := range bestOrder {
		tier := classicVideoQualityTier(a.Flavor)
		if tier != "" && !slices.Contains(available, tier) {
			available = append(available, tier)
		}
	}

	var (
		chosen    amclassic.ClassicAsset
		trackKeys map[string]amclassic.TrackKey
		lastErr   error
	)
	for _, cand := range ordered {
		tk, kerr := disp.DeriveKeys(cand, true)
		if kerr != nil {
			lastErr = kerr
			continue
		}
		if _, hasVideo := tk["video"]; !hasVideo {
			lastErr = errors.New("classic video asset missing video track key")
			continue
		}
		chosen = cand
		trackKeys = tk
		break
	}
	if len(trackKeys) == 0 {
		return ResolvedVideo{}, &VideoError{Category: "play", Err: lastErr}
	}

	return ResolvedVideo{
		Protocol:   "classic",
		Flavor:     chosen.Flavor,
		Quality:    classicVideoQualityTier(chosen.Flavor),
		Codec:      "h264",
		Duration:   time.Duration(chosen.DurationMS()) * time.Millisecond,
		MediaURL:   chosen.URL,
		FileSize:   chosen.FileSize,
		Keys:       trackKeys,
		Available:  available,
		HTTPClient: &http.Client{Timeout: 0},
	}, nil
}

func (l *Library) resolveVideoRemote(parent context.Context, rb *remoteBinding, storefront, videoID, quality string, previewOnly bool) (ResolvedVideo, error) {
	if rb.client == nil {
		return ResolvedVideo{}, &VideoError{Category: "play", Err: errors.New("remote client unavailable")}
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer context.AfterFunc(rb.ctx, cancel)()

	res, err := rb.client.ResolvePlayerVideo(ctx, client.PlayerVideoResolveRequest{
		VideoID:    videoID,
		Storefront: storefront,
		Quality:    quality,
		Preview:    previewOnly,
	})
	if err != nil {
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
		Protocol:   res.Protocol,
		Flavor:     res.Flavor,
		Quality:    res.Quality,
		Codec:      res.Codec,
		Duration:   time.Duration(res.DurationMS) * time.Millisecond,
		MediaURL:   res.MediaURL,
		FileSize:   res.FileSize,
		Keys:       keys,
		Available:  res.Available,
		HTTPClient: rb.directHTTP,
	}, nil
}

func classifyVideoResolveError(err error) error {
	if errors.Is(err, amcore.ErrNoClassicAssets) {
		return &VideoError{Category: "quality", Err: err}
	}
	switch amcore.ErrorCategory(err) {
	case amcore.ErrorCategorySignIn, amcore.ErrorCategorySetup, "auth", "subscription":
		return &VideoError{Category: "account", Err: err}
	case amcore.ErrorCategoryUnavailable:
		return &VideoError{Category: "quality", Err: err}
	}
	return &VideoError{Category: "play", Err: err}
}

type httpRangeSource struct {
	client *http.Client
	url    string
}

func (h httpRangeSource) ReadRange(ctx context.Context, offset, length int64) ([]byte, error) {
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
	rar, err := amclassic.OpenRandomAccess(ctx, httpRangeSource{client: hc, url: resolved.MediaURL}, resolved.FileSize, resolved.Keys, amclassic.RandomAccessOptions{})
	if err != nil {
		return "", nil, err
	}

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	token := rand.Text()
	route := "/" + token + "/mv.mp4"
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.mp4", time.Time{}, rar.NewReadSeeker(r.Context()))
	})
	mux.HandleFunc("HEAD "+route, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "mv.mp4", time.Time{}, rar.NewReadSeeker(r.Context()))
	})
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go srv.Serve(ln)

	var stopOnce sync.Once
	var stopAfter func() bool
	stop := func() {
		stopOnce.Do(func() {
			if stopAfter != nil {
				stopAfter()
			}
			_ = ln.Close()
			go func() {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if srv.Shutdown(shutdownCtx) != nil {
					_ = srv.Close()
				}
			}()
		})
	}
	stopAfter = context.AfterFunc(ctx, stop)
	if ctx.Err() != nil {
		stop()
		return "", nil, ctx.Err()
	}
	return "http://" + ln.Addr().String() + route, stop, nil
}
