// Package playback resolves and streams audio and synced lyrics for optional
// desktop playback: locally downloaded files first, with lazy online Apple
// Music streaming via amcore-go/playback and amcore-go/amhelper as a fallback.
//
// Nothing is started at server boot; amhelper and the online resolver are
// created only when a caller asks for an online stream.
package playback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AMDL-Web/amcore-go/amhelper"
	"github.com/AMDL-Web/amcore-go/ampapi"
	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
	amplayback "github.com/AMDL-Web/amcore-go/playback"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
)

// ErrorKind categorizes playback resolution failures for HTTP status mapping.
type ErrorKind string

const (
	KindInvalid     ErrorKind = "invalid"
	KindSignIn      ErrorKind = "sign_in"
	KindNotFound    ErrorKind = "not_found"
	KindUnsupported ErrorKind = "unsupported"
	KindSetup       ErrorKind = "setup"
	KindUpstream    ErrorKind = "upstream"
)

// Error is a typed playback failure.
type Error struct {
	Kind    ErrorKind
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Kind)
}

func (e *Error) Unwrap() error { return e.Err }

// ResolveOptions configures one playback resolution request.
type ResolveOptions struct {
	// Quality is an Apple Music quality ask ("efficient", "high", "lossless",
	// "hires", optionally "+headphones" or "+speakers"). Empty defaults to
	// "hires".
	Quality string
	// Online allows falling back to Apple Music streaming when no playable
	// downloaded file exists on disk.
	Online bool
	// Storefront overrides the account storefront for catalog/token lookup.
	Storefront string
	// Source pins resolution to "local" or "online"; empty means local-first.
	Source string
}

// Stream describes a resolved audio stream served by the backend.
type Stream struct {
	SongID     string  `json:"song_id"`
	Source     string  `json:"source"`     // "local" or "online"
	AudioPath  string  `json:"audio_path"` // relative /api/v1/playback/songs/.../audio?...
	Type       string  `json:"type"`       // "m4a"
	Quality    string  `json:"quality"`
	Codec      string  `json:"codec,omitempty"`
	BitDepth   int     `json:"bit_depth,omitempty"`
	SampleRate int     `json:"sample_rate,omitempty"`
	BitRate    int     `json:"bit_rate,omitempty"`
	Size       int64   `json:"size,omitempty"`
	DurationMS int     `json:"duration_ms,omitempty"`
	NoAtmos    bool    `json:"no_atmos,omitempty"`
	Gain       float64 `json:"gain,omitempty"`
	Peak       float64 `json:"peak,omitempty"`
	AlbumGain  float64 `json:"album_gain,omitempty"`
	AlbumPeak  float64 `json:"album_peak,omitempty"`
}

// Deps wires the backend services playback reuses.
type Deps struct {
	Config            *config.Store
	Store             *db.Store
	Tokens            *usertoken.Provider
	Catalog           *applemusic.CatalogClient
	AccountStorefront func(ctx context.Context) (string, error)
	CacheDir          string
	Logger            *slog.Logger
}

type cachedOnline struct {
	url    string
	stream Stream
	at     time.Time
}

type cachedLoudness struct {
	mtime    int64
	size     int64
	loudness ammp4.Loudness
	ok       bool
}

// Service resolves and serves local and online audio streams and synced lyrics.
type Service struct {
	cfg               *config.Store
	store             *db.Store
	tokens            *usertoken.Provider
	catalog           *applemusic.CatalogClient
	accountStorefront func(ctx context.Context) (string, error)
	cacheDir          string
	logger            *slog.Logger
	httpClient        *http.Client

	mu           sync.Mutex
	helper       *amhelper.Server
	helperWrap   string
	helperTok    string
	resolver     *amplayback.Resolver
	resolverWrap string
	closed       bool

	onlineMu sync.Mutex
	online   map[string]cachedOnline

	loudMu sync.Mutex
	loud   map[string]cachedLoudness

	lyricsMu sync.Mutex
	lyrics   map[string]cachedLyrics
}

// New builds a playback Service without starting any network listeners or
// background goroutines.
func New(deps Deps) *Service {
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		cfg:               deps.Config,
		store:             deps.Store,
		tokens:            deps.Tokens,
		catalog:           deps.Catalog,
		accountStorefront: deps.AccountStorefront,
		cacheDir:          deps.CacheDir,
		logger:            log,
		httpClient:        &http.Client{Timeout: 60 * time.Second},
		online:            map[string]cachedOnline{},
		loud:              map[string]cachedLoudness{},
		lyrics:            map[string]cachedLyrics{},
	}
}

// Close shuts down the lazy amhelper server if it was started.
func (s *Service) Close() error {
	s.mu.Lock()
	s.closed = true
	h := s.helper
	s.helper = nil
	s.resolver = nil
	s.mu.Unlock()
	if h != nil {
		return h.Close()
	}
	return nil
}

func (s *Service) currentConfig() config.Config {
	if s.cfg == nil {
		return config.Config{}
	}
	return s.cfg.Get()
}

func normalizeQuality(q string) string {
	q = strings.TrimSpace(strings.ToLower(q))
	if q == "" {
		return "hires"
	}
	return q
}

// playableLocalCodec reports whether a downloaded codec can be decoded by
// amcore-go/player (ALAC, AAC-LC, HE-AAC in MP4; excludes E-AC-3 / AC-3).
func playableLocalCodec(codec, path string) bool {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "alac", "aac", "aac-lc", "aac-binaural", "aac-downmix", "he-aac", "he":
		return true
	case "ec3", "ac3":
		return false
	case "":
		return strings.EqualFold(filepath.Ext(path), ".m4a")
	default:
		return false
	}
}

func localQuality(f domain.File) string {
	switch strings.ToLower(strings.TrimSpace(f.Codec)) {
	case "alac":
		if f.SampleRate > 48000 {
			return "hires"
		}
		return "lossless"
	case "aac-binaural":
		return "atmos-binaural"
	case "aac-downmix":
		return "atmos-downmix"
	case "he-aac", "he":
		return "efficient"
	default:
		return "high"
	}
}

type localPick struct {
	file domain.File
	path string
	info os.FileInfo
}

func (s *Service) pickLocalFile(ctx context.Context, songID string) (pick *localPick, hadUnsupported bool, err error) {
	if s.store == nil {
		return nil, false, nil
	}
	files, err := s.store.ListSongFiles(ctx, songID)
	if err != nil {
		return nil, false, err
	}
	dir := s.store.DownloadsDir()
	for _, f := range files {
		abs := domain.ResolveStoredPath(dir, f.Path)
		if abs == "" {
			continue
		}
		info, statErr := os.Stat(abs)
		if statErr != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		if !playableLocalCodec(f.Codec, abs) {
			hadUnsupported = true
			continue
		}
		return &localPick{file: f, path: abs, info: info}, false, nil
	}
	return nil, hadUnsupported, nil
}

func (s *Service) readFileLoudness(path string, info os.FileInfo) (ammp4.Loudness, bool) {
	mtime := info.ModTime().UnixNano()
	size := info.Size()
	s.loudMu.Lock()
	if c, ok := s.loud[path]; ok && c.mtime == mtime && c.size == size {
		s.loudMu.Unlock()
		return c.loudness, c.ok
	}
	s.loudMu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return ammp4.Loudness{}, false
	}
	defer f.Close()
	// Progressive MP4s produced by amdl place moov near the start of the file.
	headLen := min(size, int64(512<<10))
	buf := make([]byte, headLen)
	n, _ := io.ReadFull(f, buf)
	l, ok := ammp4.ReadLoudness(buf[:n])

	s.loudMu.Lock()
	if len(s.loud) > 512 {
		clear(s.loud)
	}
	s.loud[path] = cachedLoudness{mtime: mtime, size: size, loudness: l, ok: ok}
	s.loudMu.Unlock()
	return l, ok
}

func applyLoudness(st *Stream, l *ammp4.Loudness) {
	if l == nil {
		return
	}
	if l.LKFS != 0 || l.Peak != 0 {
		st.Gain = l.SoundCheckGain()
		st.Peak = l.Peak
	}
	if l.Album != nil && (l.Album.LKFS != 0 || l.Album.Peak != 0) {
		st.AlbumGain = l.Album.SoundCheckGain()
		st.AlbumPeak = l.Album.Peak
	}
}

func applyHelperLoudness(st *Stream, l *amhelper.Loudness) {
	if l == nil {
		return
	}
	var mp4L ammp4.Loudness
	mp4L.LKFS = l.LKFS
	mp4L.Peak = l.Peak
	if l.Album != nil {
		mp4L.Album = &ammp4.Loudness{LKFS: l.Album.LKFS, Peak: l.Album.Peak}
	}
	applyLoudness(st, &mp4L)
}

func buildAudioPath(songID, source, quality, storefront string) string {
	q := url.Values{}
	q.Set("source", source)
	if source == "online" {
		if quality != "" {
			q.Set("quality", quality)
		}
		if storefront != "" {
			q.Set("storefront", storefront)
		}
	}
	return "/api/v1/playback/songs/" + url.PathEscape(songID) + "/audio?" + q.Encode()
}

// Resolve resolves songID into a playable Stream according to opts.
func (s *Service) Resolve(ctx context.Context, songID string, opts ResolveOptions) (*Stream, error) {
	songID = strings.TrimSpace(songID)
	if songID == "" {
		return nil, &Error{Kind: KindInvalid, Message: "song_id is required"}
	}
	quality := normalizeQuality(opts.Quality)
	sf := strings.ToLower(strings.TrimSpace(opts.Storefront))

	if opts.Source != "online" {
		pick, hadUnsupported, err := s.pickLocalFile(ctx, songID)
		if err != nil {
			return nil, fmt.Errorf("lookup local file for song %s: %w", songID, err)
		}
		if pick != nil {
			st := Stream{
				SongID:     songID,
				Source:     "local",
				AudioPath:  buildAudioPath(songID, "local", "", ""),
				Type:       "m4a",
				Quality:    localQuality(pick.file),
				Codec:      pick.file.Codec,
				BitDepth:   pick.file.BitDepth,
				SampleRate: pick.file.SampleRate,
				BitRate:    pick.file.Bitrate,
				Size:       pick.info.Size(),
			}
			if l, ok := s.readFileLoudness(pick.path, pick.info); ok {
				applyLoudness(&st, &l)
			}
			return &st, nil
		}
		if opts.Source == "local" || !opts.Online {
			if hadUnsupported {
				return nil, &Error{
					Kind:    KindUnsupported,
					Message: "Downloaded track uses Dolby Digital (EC-3/AC-3), which cannot be decoded by the built-in player",
				}
			}
			return nil, &Error{
				Kind:    KindNotFound,
				Message: "Track is not downloaded locally and online streaming is disabled",
			}
		}
	}

	st, _, err := s.resolveOnline(ctx, songID, quality, sf)
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (s *Service) ensureOnlineResolver() (*amplayback.Resolver, error) {
	cfg := s.currentConfig()
	wrapAddr := strings.TrimRight(strings.TrimSpace(cfg.Wrapper.Address), "/")
	wrapTok := strings.TrimSpace(cfg.Wrapper.Token)
	if cfg.Simulate.Enabled {
		wrapAddr, wrapTok = "", ""
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, context.Canceled
	}
	if s.helper == nil {
		cache := ""
		if s.cacheDir != "" {
			cache = filepath.Join(s.cacheDir, "amhelper")
		}
		h, err := amhelper.Start(amhelper.Config{
			Wrapper: wrapAddr,
			Token:   wrapTok,
			Cache:   cache,
		})
		if err != nil {
			return nil, fmt.Errorf("start playback helper: %w", err)
		}
		s.helper = h
		s.helperWrap = wrapAddr
		s.helperTok = wrapTok
	} else if s.helperWrap != wrapAddr || s.helperTok != wrapTok {
		if err := s.helper.SetWrapper(wrapAddr, wrapTok); err != nil {
			s.logger.Warn("sync playback helper wrapper", "error", err)
		} else {
			s.helperWrap = wrapAddr
			s.helperTok = wrapTok
		}
	}

	if s.resolver != nil && s.resolverWrap == wrapAddr {
		return s.resolver, nil
	}

	resolverCache := ""
	if s.cacheDir != "" {
		resolverCache = filepath.Join(s.cacheDir, "resolver")
	}
	r, err := amplayback.New(amplayback.Config{
		HTTPClient: s.httpClient,
		APIConfig: ampapi.Config{
			HTTPClient: s.httpClient,
			Language:   "en-US",
		},
		MediaUserToken: func(ctx context.Context, refresh bool) (string, error) {
			if s.tokens == nil {
				return "", nil
			}
			sf := s.storefrontForContext(ctx)
			tok := s.tokens.TokenFor(s.currentConfig(), sf)
			if refresh {
				s.tokens.RefreshSoon()
			}
			return tok.Value, nil
		},
		Storefront: func(ctx context.Context) (string, error) {
			if sf := s.storefrontForContext(ctx); sf != "" {
				return sf, nil
			}
			if s.accountStorefront != nil {
				return s.accountStorefront(ctx)
			}
			return "", nil
		},
		WrapperEndpoint: func(ctx context.Context) (amplayback.Endpoint, error) {
			c := s.currentConfig()
			addr := strings.TrimRight(strings.TrimSpace(c.Wrapper.Address), "/")
			if c.Simulate.Enabled || addr == "" {
				return amplayback.Endpoint{}, amplayback.ErrNoWrapper
			}
			return amplayback.Endpoint{
				URL:  addr,
				Key:  strings.TrimSpace(c.Wrapper.Token),
				Mode: "remote",
			}, nil
		},
		HelperBase: func(ctx context.Context) (string, error) {
			s.mu.Lock()
			h := s.helper
			s.mu.Unlock()
			if h == nil {
				return "", errors.New("playback helper is not running")
			}
			return h.Base(), nil
		},
		CacheDir: resolverCache,
	})
	if err != nil {
		return nil, fmt.Errorf("create playback resolver: %w", err)
	}
	s.resolver = r
	s.resolverWrap = wrapAddr
	return r, nil
}

type storefrontCtxKey struct{}

func withStorefront(ctx context.Context, sf string) context.Context {
	if sf == "" {
		return ctx
	}
	return context.WithValue(ctx, storefrontCtxKey{}, sf)
}

func (s *Service) storefrontForContext(ctx context.Context) string {
	if sf, ok := ctx.Value(storefrontCtxKey{}).(string); ok && sf != "" {
		return sf
	}
	return ""
}

const onlineCacheTTL = 5 * time.Minute

func onlineCacheKey(songID, quality, sf string) string {
	return songID + "\x00" + quality + "\x00" + sf
}

func (s *Service) resolveOnline(ctx context.Context, songID, quality, sf string) (*Stream, string, error) {
	if s.currentConfig().Simulate.Enabled {
		return nil, "", &Error{
			Kind:    KindUnsupported,
			Message: "Online playback is unavailable in simulate mode",
		}
	}
	key := onlineCacheKey(songID, quality, sf)
	s.onlineMu.Lock()
	if cached, ok := s.online[key]; ok && time.Since(cached.at) < onlineCacheTTL && cached.url != "" {
		st := cached.stream
		u := cached.url
		s.onlineMu.Unlock()
		return &st, u, nil
	}
	s.onlineMu.Unlock()

	r, err := s.ensureOnlineResolver()
	if err != nil {
		return nil, "", &Error{Kind: KindSetup, Message: err.Error(), Err: err}
	}
	res, err := r.Resolve(withStorefront(ctx, sf), amplayback.Request{
		ID:      songID,
		Kind:    amplayback.KindCatalog,
		Quality: quality,
	})
	if err != nil {
		return nil, "", mapPlaybackError(err)
	}
	st := Stream{
		SongID:     songID,
		Source:     "online",
		AudioPath:  buildAudioPath(songID, "online", quality, sf),
		Type:       res.Type,
		Quality:    res.Quality,
		Codec:      res.Codec,
		BitDepth:   res.BitDepth,
		SampleRate: res.SampleRate,
		BitRate:    res.BitRate,
		Size:       res.Size,
		DurationMS: int(res.Duration / time.Millisecond),
		NoAtmos:    res.NoAtmos,
	}
	if st.Type == "" {
		st.Type = "m4a"
	}
	applyHelperLoudness(&st, res.Loudness)

	s.onlineMu.Lock()
	if len(s.online) > 128 {
		clear(s.online)
	}
	s.online[key] = cachedOnline{url: res.URL, stream: st, at: time.Now()}
	s.onlineMu.Unlock()
	return &st, res.URL, nil
}

func mapPlaybackError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch amplayback.CodeOf(err) {
	case "signIn":
		return &Error{Kind: KindSignIn, Message: "Sign in to an Apple Music account (or set a media-user-token) for online playback", Err: err}
	case "setup":
		return &Error{Kind: KindSetup, Message: err.Error(), Err: err}
	case "unavailable":
		if amplayback.InRegionError(err) {
			return &Error{Kind: KindNotFound, Message: "This song isn't available in your account's country or region", Err: err}
		}
		return &Error{Kind: KindNotFound, Message: "Apple Music couldn't play this song", Err: err}
	case "unsupported":
		return &Error{Kind: KindUnsupported, Message: err.Error(), Err: err}
	default:
		return &Error{Kind: KindUpstream, Message: err.Error(), Err: err}
	}
}

// ServeAudio streams the audio bytes for songID to w with HTTP Range support.
func (s *Service) ServeAudio(w http.ResponseWriter, r *http.Request, songID string, opts ResolveOptions) error {
	songID = strings.TrimSpace(songID)
	if songID == "" {
		return &Error{Kind: KindInvalid, Message: "song_id is required"}
	}
	if opts.Source != "online" {
		pick, hadUnsupported, err := s.pickLocalFile(r.Context(), songID)
		if err != nil {
			return fmt.Errorf("lookup local file for song %s: %w", songID, err)
		}
		if pick != nil {
			f, err := os.Open(pick.path)
			if err != nil {
				return &Error{Kind: KindNotFound, Message: "Downloaded file could not be opened", Err: err}
			}
			defer f.Close()
			w.Header().Set("Content-Type", "audio/mp4")
			http.ServeContent(w, r, filepath.Base(pick.path), pick.info.ModTime(), f)
			return nil
		}
		if opts.Source == "local" || !opts.Online {
			if hadUnsupported {
				return &Error{Kind: KindUnsupported, Message: "Downloaded track uses Dolby Digital (EC-3/AC-3), which cannot be decoded by the built-in player"}
			}
			return &Error{Kind: KindNotFound, Message: "Track is not downloaded locally"}
		}
	}

	quality := normalizeQuality(opts.Quality)
	sf := strings.ToLower(strings.TrimSpace(opts.Storefront))
	_, helperURL, err := s.resolveOnline(r.Context(), songID, quality, sf)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, helperURL, nil)
	if err != nil {
		return &Error{Kind: KindUpstream, Message: err.Error(), Err: err}
	}
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	// Stream responses can last several minutes; use a transport without a
	// whole-request Timeout so long tracks aren't cut off mid-stream.
	streamClient := &http.Client{Transport: http.DefaultTransport}
	resp, err := streamClient.Do(req)
	if err != nil {
		return &Error{Kind: KindUpstream, Message: err.Error(), Err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		// Drop cached helper URL so a subsequent attempt re-resolves cleanly.
		s.onlineMu.Lock()
		delete(s.online, onlineCacheKey(songID, quality, sf))
		s.onlineMu.Unlock()
		return &Error{Kind: KindUpstream, Message: fmt.Sprintf("playback stream returned HTTP %d", resp.StatusCode)}
	}

	for _, hdr := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "audio/mp4")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	return nil
}
