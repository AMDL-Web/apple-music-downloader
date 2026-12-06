//go:build !js

package player

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AMDL-Web/amcore-go/amhelper"
	"github.com/AMDL-Web/amcore-go/ampapi"
	"github.com/AMDL-Web/amcore-go/playback"
	engine "github.com/AMDL-Web/amcore-go/player"
	amwrapper "github.com/AMDL-Web/amcore-go/wrapper"
)

const (
	defaultCacheLimit = 512 << 20 // 512 MiB LRU audio cache
	localFileHost     = "localfile.amdl.invalid"
)

// Player manages desktop audio playback using amcore-go's shared player,
// playback resolver, and amhelper streaming decryptor.
type Player struct {
	post     func(func())
	cacheDir string
	quality  string

	mu           sync.Mutex
	engine       *engine.Engine
	cache        *engine.Cache
	helper       *amhelper.Server
	helperWrap   string
	resolver     *playback.Resolver
	resolverWrap string
	localFiles   *localFileTransport

	queue      []Track
	index      int
	loading    bool
	buffering  bool
	source     SourceKind
	format     engine.Format
	lastErr    string
	gen        atomic.Int64
	loadCancel context.CancelFunc
	closed     bool
}

// New creates a Player wired to amcore-go/player.Engine. Call Close on app exit.
func New(opts Options) *Player {
	post := opts.Post
	if post == nil {
		post = func(fn func()) { fn() }
	}
	quality := strings.TrimSpace(opts.Quality)
	if quality == "" {
		quality = "lossless"
	}

	lft := newLocalFileTransport(http.DefaultTransport)
	p := &Player{
		post:       post,
		cacheDir:   opts.CacheDir,
		quality:    quality,
		index:      -1,
		localFiles: lft,
	}

	ev := engine.Events{
		Started: func(ev engine.StartedEvent) {
			p.mu.Lock()
			p.loading = false
			p.buffering = false
			if ev.Format.Codec != "" {
				p.format = ev.Format
			}
			p.mu.Unlock()
			p.notify()
		},
		Buffering: func(ev engine.BufferingEvent) {
			p.mu.Lock()
			p.buffering = ev.Buffering
			p.mu.Unlock()
			p.notify()
		},
		Format: func(ev engine.FormatEvent) {
			p.mu.Lock()
			if ev.Format.Codec != "" {
				p.format = ev.Format
			}
			p.mu.Unlock()
			p.notify()
		},
		Error: func(ev engine.ErrorEvent) {
			if ev.Err == nil {
				return
			}
			p.mu.Lock()
			p.loading = false
			p.buffering = false
			p.lastErr = ev.Err.Error()
			p.mu.Unlock()
			p.notify()
		},
		Ended: func(ev engine.EndedEvent) {
			go p.advanceAfterEnd()
		},
	}

	eng := engine.NewEngine(ev)
	eng.SetHTTPClient(&http.Client{Transport: lft})
	eng.Configure(true, false)
	if opts.CacheDir != "" {
		cache := engine.NewCache(filepath.Join(opts.CacheDir, "streams"), defaultCacheLimit)
		eng.SetCache(cache)
		p.cache = cache
	}
	p.engine = eng
	return p
}

// PlayQueue replaces the playback queue with tracks and starts playing index.
func (p *Player) PlayQueue(tracks []Track, index int) {
	if len(tracks) == 0 {
		return
	}
	if index < 0 || index >= len(tracks) {
		index = 0
	}
	cp := make([]Track, len(tracks))
	copy(cp, tracks)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.queue = cp
	p.index = index
	p.mu.Unlock()

	p.startIndex(index)
}

// TogglePause toggles play/pause on the current track.
func (p *Player) TogglePause() {
	p.mu.Lock()
	eng := p.engine
	if eng == nil || p.index < 0 || p.index >= len(p.queue) {
		p.mu.Unlock()
		return
	}
	st := eng.State()
	p.mu.Unlock()

	if st.Playing {
		eng.Pause()
	} else {
		_, _ = eng.Resume()
	}
	p.notify()
}

// Seek moves playback to position.
func (p *Player) Seek(pos time.Duration) {
	p.mu.Lock()
	eng := p.engine
	p.mu.Unlock()
	if eng == nil {
		return
	}
	if pos < 0 {
		pos = 0
	}
	_, _ = eng.Seek(pos)
	p.notify()
}

// SetVolume sets linear volume in [0, 1].
func (p *Player) SetVolume(v float64) {
	p.mu.Lock()
	eng := p.engine
	p.mu.Unlock()
	if eng == nil {
		return
	}
	eng.SetVolume(v)
	p.notify()
}

// Next advances to the next track in the queue, if any.
func (p *Player) Next() {
	p.mu.Lock()
	next := p.index + 1
	ok := next >= 0 && next < len(p.queue)
	if ok {
		p.index = next
	}
	p.mu.Unlock()
	if ok {
		p.startIndex(next)
	}
}

// Prev moves to the previous track (or restarts the current track past 3s).
func (p *Player) Prev() {
	p.mu.Lock()
	eng := p.engine
	idx := p.index
	p.mu.Unlock()
	if eng != nil && eng.State().Position > 3*time.Second {
		p.Seek(0)
		return
	}
	if idx > 0 {
		p.mu.Lock()
		p.index = idx - 1
		p.mu.Unlock()
		p.startIndex(idx - 1)
	}
}

// Stop stops playback and clears the active track bar.
func (p *Player) Stop() {
	p.mu.Lock()
	if p.loadCancel != nil {
		p.loadCancel()
		p.loadCancel = nil
	}
	p.gen.Add(1)
	p.queue = nil
	p.index = -1
	p.loading = false
	p.buffering = false
	p.source = SourceNone
	p.format = engine.Format{}
	p.lastErr = ""
	eng := p.engine
	p.mu.Unlock()

	if eng != nil {
		eng.Stop()
	}
	p.notify()
}

// Snapshot returns a thread-safe playback snapshot for the UI.
func (p *Player) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	snap := Snapshot{
		QueueLen:   len(p.queue),
		QueueIndex: p.index,
		Loading:    p.loading,
		Buffering:  p.buffering,
		Source:     p.source,
		Codec:      p.format.Codec,
		SampleRate: p.format.SampleRate,
		BitDepth:   p.format.BitDepth,
		Error:      p.lastErr,
		Volume:     1,
	}
	if p.index >= 0 && p.index < len(p.queue) {
		tr := p.queue[p.index]
		snap.Track = &tr
		snap.Duration = tr.Duration
	}
	if p.engine != nil {
		st := p.engine.State()
		snap.Playing = st.Playing
		snap.Position = st.Position
		if st.Duration > 0 {
			snap.Duration = st.Duration
		}
		snap.Volume = st.Volume
		if st.Starved {
			snap.Buffering = true
		}
	}
	return snap
}

// Close releases the audio engine, amhelper server, and background work.
func (p *Player) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	if p.loadCancel != nil {
		p.loadCancel()
		p.loadCancel = nil
	}
	eng := p.engine
	helper := p.helper
	p.helper = nil
	p.mu.Unlock()

	if eng != nil {
		eng.Close()
	}
	if helper != nil {
		_ = helper.Close()
	}
}

func (p *Player) advanceAfterEnd() {
	p.mu.Lock()
	next := p.index + 1
	ok := !p.closed && next >= 0 && next < len(p.queue)
	if ok {
		p.index = next
	}
	p.mu.Unlock()
	if ok {
		p.startIndex(next)
		return
	}
	p.notify()
}

func (p *Player) startIndex(index int) {
	gen := p.gen.Add(1)
	ctx, cancel := context.WithCancel(context.Background())

	p.mu.Lock()
	if p.closed || index < 0 || index >= len(p.queue) {
		p.mu.Unlock()
		cancel()
		return
	}
	if p.loadCancel != nil {
		p.loadCancel()
	}
	p.loadCancel = cancel
	tr := p.queue[index]
	p.loading = true
	p.buffering = false
	p.lastErr = ""
	p.source = SourceNone
	p.format = engine.Format{}
	eng := p.engine
	p.mu.Unlock()

	eng.BeginGeneration(gen)
	p.notify()

	go func() {
		defer cancel()
		req, src, err := p.resolveTrack(ctx, tr)
		if err != nil {
			p.setError(gen, err)
			return
		}
		handle, err := eng.OpenTrack(ctx, req)
		if err != nil {
			// If Tier-2 stream open failed and a Tier-3 remote file fallback
			// exists, try the remote file before surfacing an error.
			if src == SourceStream && tr.FallbackAudioURL != "" && ctx.Err() == nil {
				fallbackReq := engine.TrackRequest{
					Key:              "remote:" + tr.SongID + ":" + tr.FallbackAudioURL,
					TrackID:          tr.SongID,
					URL:              tr.FallbackAudioURL,
					ExpectedDuration: tr.Duration,
				}
				if fh, ferr := eng.OpenTrack(ctx, fallbackReq); ferr == nil {
					handle = fh
					src = SourceRemoteFile
					err = nil
				}
			}
			if err != nil {
				p.setError(gen, err)
				return
			}
		}
		if ctx.Err() != nil || p.gen.Load() != gen {
			handle.Close()
			return
		}
		p.mu.Lock()
		p.source = src
		if handle.Format.Codec != "" {
			p.format = handle.Format
		}
		p.mu.Unlock()
		if _, err := eng.Activate(handle, engine.ActivationRequest{Generation: gen}); err != nil {
			handle.Close()
			if !errors.Is(err, context.Canceled) {
				p.setError(gen, err)
			}
			return
		}
		p.mu.Lock()
		if p.gen.Load() == gen {
			p.loading = false
		}
		p.mu.Unlock()
		p.notify()
	}()
}

// resolveTrack implements the 3-tier resolution order:
//  1. Local disk file (fast path, offline-capable)
//  2. Direct Apple CDN streaming via amcore-go/playback + amhelper using the
//     node's root / wrapper endpoints (~81 B keys)
//  3. Remote AMDL server /audio Range fallback
func (p *Player) resolveTrack(ctx context.Context, tr Track) (engine.TrackRequest, SourceKind, error) {
	// Tier 1: Local file on this machine.
	if tr.LocalPath != "" && PlayableLocalCodec(strings.ToLower(tr.LocalCodec)) {
		if st, err := os.Stat(tr.LocalPath); err == nil && !st.IsDir() && st.Size() > 0 {
			u := p.localFiles.Register(tr.LocalPath)
			return engine.TrackRequest{
				Key:              "local:" + tr.LocalPath,
				TrackID:          tr.SongID,
				URL:              u,
				ExpectedDuration: tr.Duration,
				Info: &engine.StreamInfo{
					URL:  u,
					Type: "m4a",
					Size: st.Size(),
				},
			}, SourceLocalFile, nil
		}
	}

	// Tier 2: Direct Apple CDN streaming via amcore-go using the node's root / wrapper.
	var streamErr error
	if tr.SongID != "" && tr.WrapperBase != "" {
		req, err := p.resolveViaStream(ctx, tr)
		if err == nil {
			return req, SourceStream, nil
		}
		streamErr = err
	}

	// Tier 3: Remote AMDL server Range audio fallback (e.g. delisted catalog track).
	if tr.FallbackAudioURL != "" {
		return engine.TrackRequest{
			Key:              "remote:" + tr.SongID + ":" + tr.FallbackAudioURL,
			TrackID:          tr.SongID,
			URL:              tr.FallbackAudioURL,
			ExpectedDuration: tr.Duration,
		}, SourceRemoteFile, nil
	}

	if streamErr != nil {
		return engine.TrackRequest{}, SourceNone, streamErr
	}
	return engine.TrackRequest{}, SourceNone, errors.New("track has no local file, streaming wrapper, or remote audio source")
}

func (p *Player) resolveViaStream(ctx context.Context, tr Track) (engine.TrackRequest, error) {
	r, err := p.ensureResolver(tr.WrapperBase)
	if err != nil {
		return engine.TrackRequest{}, err
	}
	st, err := r.Resolve(ctx, playback.Request{
		ID:      tr.SongID,
		Kind:    playback.KindCatalog,
		Quality: p.quality,
	})
	if err != nil {
		return engine.TrackRequest{}, err
	}
	info := &engine.StreamInfo{
		URL:        st.URL,
		Type:       st.Type,
		Quality:    st.Quality,
		NoAtmos:    st.NoAtmos,
		BitRate:    st.BitRate,
		SampleRate: st.SampleRate,
		BitDepth:   st.BitDepth,
		Size:       st.Size,
	}
	if st.Loudness != nil {
		info.Gain = st.Loudness.SoundCheckGain()
		info.Peak = st.Loudness.Peak
		if st.Loudness.Album != nil {
			info.AlbumGain = st.Loudness.Album.SoundCheckGain()
			info.AlbumPeak = st.Loudness.Album.Peak
		}
	}
	return engine.TrackRequest{
		Key:              fmt.Sprintf("stream:%s:%s:%s", tr.SongID, st.Quality, st.URL),
		TrackID:          tr.SongID,
		CacheID:          tr.SongID,
		Quality:          st.Quality,
		URL:              st.URL,
		Headers:          st.Headers,
		ExpectedDuration: tr.Duration,
		Info:             info,
		Format: engine.Format{
			Codec:      st.Codec,
			SampleRate: st.SampleRate,
			BitDepth:   st.BitDepth,
		},
	}, nil
}

func (p *Player) ensureResolver(wrapperBase string) (*playback.Resolver, error) {
	wrapperBase = amwrapper.NormalizeAddress(wrapperBase)
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.resolver != nil && p.resolverWrap == wrapperBase {
		return p.resolver, nil
	}

	if p.helper == nil {
		h, err := amhelper.Start(amhelper.Config{
			Wrapper: wrapperBase,
			Cache:   p.helperCacheDir(),
		})
		if err != nil {
			return nil, fmt.Errorf("start stream helper: %w", err)
		}
		p.helper = h
		p.helperWrap = wrapperBase
	} else if p.helperWrap != wrapperBase {
		if err := p.helper.SetWrapper(wrapperBase, ""); err != nil {
			return nil, fmt.Errorf("update stream helper wrapper: %w", err)
		}
		p.helperWrap = wrapperBase
	}

	wc, err := amwrapper.NewClient(amwrapper.Config{Address: wrapperBase})
	if err != nil {
		return nil, err
	}

	helperBase := p.helper.BaseURL()
	res, err := playback.New(playback.Config{
		APIConfig: ampapi.Config{},
		MediaUserToken: func(ctx context.Context, _ bool) (string, error) {
			rep, err := wc.MusicToken(ctx, "")
			if err != nil {
				return "", err
			}
			return rep.MusicToken, nil
		},
		Storefront: func(ctx context.Context) (string, error) {
			st, err := wc.Status(ctx)
			if err == nil && len(st.Regions) > 0 {
				return st.Regions[0], nil
			}
			return "", nil
		},
		WrapperEndpoint: func(context.Context) (playback.Endpoint, error) {
			return playback.Endpoint{URL: wrapperBase, Mode: "remote"}, nil
		},
		HelperBase: func(context.Context) (string, error) {
			return helperBase, nil
		},
		CacheDir: p.playbackCacheDir(),
	})
	if err != nil {
		wc.Close()
		return nil, err
	}
	p.resolver = res
	p.resolverWrap = wrapperBase
	return res, nil
}

func (p *Player) helperCacheDir() string {
	if p.cacheDir == "" {
		return ""
	}
	return filepath.Join(p.cacheDir, "helper")
}

func (p *Player) playbackCacheDir() string {
	if p.cacheDir == "" {
		return ""
	}
	return filepath.Join(p.cacheDir, "playback")
}

func (p *Player) setError(gen int64, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	p.mu.Lock()
	if p.gen.Load() == gen {
		p.loading = false
		p.buffering = false
		p.lastErr = err.Error()
	}
	p.mu.Unlock()
	p.notify()
}

func (p *Player) notify() {
	p.post(func() {})
}

// localFileTransport intercepts requests to localFileHost and serves registered
// local audio files via http.ServeContent (supporting Range / seeking without
// opening a TCP socket), delegating all other URLs to base.
type localFileTransport struct {
	base  http.RoundTripper
	mu    sync.RWMutex
	seq   uint64
	paths map[string]string
}

func newLocalFileTransport(base http.RoundTripper) *localFileTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &localFileTransport{base: base, paths: map[string]string{}}
}

func (t *localFileTransport) Register(path string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	key := fmt.Sprintf("/track-%d%s", t.seq, filepath.Ext(path))
	t.paths[key] = path
	// Keep the map bounded to recent local plays.
	if len(t.paths) > 64 {
		for k := range t.paths {
			if k != key {
				delete(t.paths, k)
				break
			}
		}
	}
	return "http://" + localFileHost + key
}

func (t *localFileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || req.URL.Host != localFileHost {
		return t.base.RoundTrip(req)
	}
	t.mu.RLock()
	path, ok := t.paths[req.URL.Path]
	t.mu.RUnlock()
	if !ok {
		rec := httptest.NewRecorder()
		http.NotFound(rec, req)
		return rec.Result(), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	http.ServeContent(rec, req, filepath.Base(path), info.ModTime(), f)
	return rec.Result(), nil
}
