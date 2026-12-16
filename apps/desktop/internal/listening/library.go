//go:build !js

package listening

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/db"
	"amdl/internal/wrapper"
)

const DefaultVolume = 0.65

type Track struct {
	Entry                           string // local row identity, never sent to the player
	ID, Title, Artist, Album, Cover string
	Background, Motion              string
	ArtistID, AlbumID, Storefront   string
	Duration                        time.Duration
}

type (
	Start   = playeripc.Start
	Status  = playeripc.Status
	Command = playeripc.Command
)

// Library is owned by one embedded backend. A backend restart revokes the
// entire binding, including already buffered music, before closing the DB.
type Library struct {
	Log *slog.Logger
	mu  sync.Mutex
	b   *binding
}

type binding struct {
	ctx    context.Context
	store  *db.Store
	pool   *wrapper.Client
	song   func(context.Context, string, string) (ampapi.Song, error)
	motion func(context.Context, string, string) (string, error)
	users  sync.WaitGroup
}

func (l *Library) Attach(store *db.Store, pool *wrapper.Client, song func(context.Context, string, string) (ampapi.Song, error), motion func(context.Context, string, string) (string, error)) func() {
	ctx, cancel := context.WithCancel(context.Background())
	b := &binding{ctx: ctx, store: store, pool: pool, song: song, motion: motion}
	l.mu.Lock()
	l.b = b
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		l.b = nil
		l.mu.Unlock()
		cancel()
		b.users.Wait()
	}
}

func (l *Library) acquire() *binding {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b != nil {
		l.b.users.Add(1)
	}
	return l.b
}

// SongCredits fills missing links from the exact song relationship. The
// catalog coalesces this metadata read with the optional artwork lookup.
func (l *Library) SongCredits(parent context.Context, t Track) Track {
	b := l.acquire()
	if b == nil {
		return t
	}
	defer b.users.Done()
	if b.song == nil {
		return t
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	song, err := b.song(ctx, t.Storefront, t.ID)
	if err != nil || song.ID != t.ID {
		if l.Log != nil && !errors.Is(err, context.Canceled) {
			l.Log.Debug("player song links unavailable", "timeout", errors.Is(err, context.DeadlineExceeded))
		}
		return t
	}
	if !ampapi.IsCatalogID(t.ArtistID) {
		t.ArtistID = song.ArtistID
		if !ampapi.IsCatalogID(t.ArtistID) {
			t.ArtistID = ampapi.ArtistIDFromURL(song.ArtistURL)
		}
	}
	if !ampapi.IsCatalogID(t.AlbumID) {
		t.AlbumID = song.AlbumID
	}
	if t.Artist == "" {
		t.Artist = song.ArtistName
	}
	if t.Album == "" {
		t.Album = song.AlbumName
	}
	return t
}

// SongMotion shares the backend's catalog cache and cancellation scope.
// An unavailable video must leave playback and the still cover untouched.
func (l *Library) SongMotion(parent context.Context, storefront, id string) string {
	b := l.acquire()
	if b == nil {
		return ""
	}
	defer b.users.Done()
	if b.motion == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	master, err := b.motion(ctx, storefront, id)
	if err != nil {
		if l.Log != nil && !errors.Is(err, context.Canceled) {
			l.Log.Debug("player motion cover unavailable", "timeout", errors.Is(err, context.DeadlineExceeded))
		}
		return ""
	}
	return master
}

// A private, short-lived bridge for one queue. Neither the general amhelper
// endpoint (which can mint tokens) nor the user's account directory is
// passed to the child. Only the SDK sees upstream headers and stream URLs.
type streamKey struct {
	id     string
	stream playeripc.Stream
}

type bridge struct {
	log     *slog.Logger
	allowed map[string]bool
	session func() (*amsdk.Session, error)
	streams sync.Map
}

// Keep the upstream reason before the local bridge turns it into a generic
// HTTP failure. The SDK classifies the cause without exposing request data.
func (p *bridge) failure(stage string, err error) {
	if p.log == nil || errors.Is(err, context.Canceled) {
		return
	}
	d := playback.Diagnose(err)
	p.log.Debug("player source", "stage", stage, "reason", d.Code, "status", d.Status, "retryable", d.Retryable, "region", d.Region)
}

func (p *bridge) resolve(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !p.allowed[id] {
		http.NotFound(w, r)
		return
	}
	s, err := p.session()
	if err != nil {
		p.failure("session", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	key := streamKey{id, playeripc.ReadStream(r.URL.Query())}
	ask, policy := key.stream.Rendition()
	req := playback.Request{ID: id, Kind: playback.KindCatalog, Quality: ask, Policy: policy, Ahead: r.URL.Query().Has("ahead")}
	if r.URL.Query().Has("refresh") {
		s.Invalidate(req)
	}
	stream, err := s.Resolve(r.Context(), req)
	if err != nil {
		p.failure("resolve", err)
		if errors.Is(err, playback.ErrQualityUnavailable) {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	p.streams.Store(key, stream)
	meta := *stream
	meta.URL, meta.Headers, meta.CacheScope = "", nil, ""
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(meta)
}

func (p *bridge) audio(w http.ResponseWriter, r *http.Request) {
	value, ok := p.streams.Load(streamKey{r.PathValue("id"), playeripc.ReadStream(r.URL.Query())})
	if !ok {
		http.NotFound(w, r)
		return
	}
	st := value.(*playback.Stream)
	s, err := p.session()
	if err != nil {
		p.failure("session", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, st.URL, nil)
	if err != nil {
		p.failure("stream", err)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	for k, v := range st.Headers {
		req.Header[k] = v
	}
	for _, k := range []string{"Range", "If-Range"} {
		if v := r.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	res, err := s.HTTPClient().Do(req)
	if err != nil {
		p.failure("audio", err)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Retry-After"} {
		if v := res.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	if res.StatusCode == http.StatusOK || res.StatusCode == http.StatusPartialContent {
		if _, err := io.Copy(w, res.Body); err != nil {
			p.failure("read", err)
			panic(http.ErrAbortHandler)
		}
	} else if res.StatusCode >= 400 {
		p.failure("audio", playback.HTTPFailure(res))
	}
}

func (p *bridge) listen(ctx context.Context) (string, func(), error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	path := "/" + rand.Text()
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+path+"/resolve/{id}", p.resolve)
	mux.HandleFunc("GET "+path+"/audio/{id}", p.audio)
	srv := http.Server{
		Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go srv.Serve(ln)
	return "http://" + ln.Addr().String() + path, func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(shutdown) != nil {
			_ = srv.Close()
		}
	}, nil
}

// Play blocks off the UI thread until stop, sign-out, backend shutdown or
// process exit. A queue of local songs needs neither a login nor a helper.
func (l *Library) Play(parent context.Context, path string, start Start, commands Controls, report func(Status), lines func(string, []Line)) error {
	b := l.acquire()
	if b == nil {
		return errors.New("library unavailable")
	}
	defer b.users.Done()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	allowed := make(map[string]bool)
	unique := make([]string, 0, len(start.IDs))
	for _, id := range start.IDs {
		if !ampapi.IsCatalogID(id) {
			return errors.New("invalid song ID")
		}
		if !allowed[id] {
			unique = append(unique, id)
			allowed[id] = true
		}
	}
	files, err := b.store.CompletedPaths(ctx, unique)
	if err != nil {
		return err
	}
	start.Files = files
	var workers sync.WaitGroup
	var catalog func(context.Context, string) (string, error)
	if id := b.pool.LocalPlaybackAccount(); id != "" {
		mgr := b.pool.Manager()
		account, err := mgr.BindPlayback(id)
		if err != nil {
			return err
		}
		info, err := account.Info()
		if err != nil {
			return err
		}
		defer context.AfterFunc(account.Lifetime(), cancel)()
		scope := playback.Scope{AccountID: id, Storefront: info.Region}
		start.Scope = scope.Key()
		var session *amsdk.Session
		var mu sync.Mutex
		defer func() {
			cancel()
			mu.Lock()
			defer mu.Unlock()
			if session != nil {
				_ = session.Close()
			}
		}()
		p := bridge{log: l.Log, allowed: allowed, session: func() (*amsdk.Session, error) {
			mu.Lock()
			defer mu.Unlock()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if session == nil {
				var err error
				session, err = amsdk.NewSession(amsdk.SessionConfig{
					Playback: playback.Config{Scope: scope, API: mgr.AMPClient()},
					Helper:   amhelper.Config{Engine: account},
				})
				return session, err
			}
			return session, nil
		}}
		base, closeBridge, err := p.listen(ctx)
		if err != nil {
			return err
		}
		defer closeBridge()
		start.Base = base
		catalog = func(ctx context.Context, song string) (string, error) {
			return mgr.Lyrics(amcore.WithAccount(ctx, id), song, amcore.LyricsOptions{Language: commands.LyricLanguage, Script: ampapi.DefaultLyricsScript})
		}
		// A disabled or demoted account can remain logged in. Revoke the
		// queue rather than silently reusing its cache for the next login.
		workers.Go(func() {
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if b.pool.LocalPlaybackAccount() != id {
						cancel()
						return
					}
				}
			}
		})
	}
	defer func() { cancel(); workers.Wait() }()
	follow := followLyrics(ctx, &workers, files, commands.LyricLanguage, catalog, lines)
	return execute(ctx, path, start, commands, func(st Status) {
		report(st)
		if lines != nil && allowed[st.ID] {
			follow(st)
		}
	})
}

func followLyrics(ctx context.Context, workers *sync.WaitGroup, files map[string][]string, language string, catalog func(context.Context, string) (string, error), lines func(string, []Line)) func(Status) {
	var current string
	var stopLyrics context.CancelFunc
	return func(st Status) {
		// The UI clears the previous lyrics on selection, not on success.
		// Retire the old request even if the next song never finishes loading.
		if current != st.ID && stopLyrics != nil {
			stopLyrics()
			stopLyrics = nil
		}
		current = st.ID
		if stopLyrics != nil || st.Loading || st.Failure != "" {
			return
		}
		lyricsCtx, stop := context.WithTimeout(ctx, 15*time.Second)
		stopLyrics = stop
		workers.Go(func() {
			defer stop()
			lyrics := readLyrics(lyricsCtx, st.ID, files[st.ID], language, catalog)
			if !errors.Is(lyricsCtx.Err(), context.Canceled) {
				if lyrics == nil {
					lyrics = []Line{}
				}
				lines(st.ID, lyrics)
			}
		})
	}
}
