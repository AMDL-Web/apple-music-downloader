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
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/server"
)

// Library is owned by one embedded backend. A backend restart revokes the
// entire binding, including already buffered music, before closing the DB.
type Library struct {
	Log     *slog.Logger
	mu      sync.Mutex
	b       *binding
	remote  *remoteBinding
	history *playHistory
}

type binding struct {
	server.LocalLibrary
	ctx    context.Context
	users  sync.WaitGroup
	online onlineSource
}

func (l *Library) Attach(services server.LocalLibrary) func() {
	ctx, cancel := context.WithCancel(context.Background())
	b := &binding{ctx: ctx, LocalLibrary: services}
	b.Pool.SetPlaybackChangeHandler(b.recheck)
	l.mu.Lock()
	l.b = b
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		if l.b == b {
			l.b = nil
			l.stopHistoryLocked()
		}
		l.mu.Unlock()
		cancel()
		b.Pool.SetPlaybackChangeHandler(nil)
		b.online.close()
		b.users.Wait()
	}
}

func (l *Library) acquire() *binding {
	if l == nil {
		return nil
	}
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
	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		return l.songCreditsRemote(parent, rb, t)
	}
	b := l.acquire()
	if b == nil {
		return t
	}
	defer b.users.Done()
	if b.Song == nil {
		return t
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	song, err := b.Song(ctx, t.Storefront, t.ID)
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
	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		return l.songMotionRemote(parent, rb, storefront, id)
	}
	b := l.acquire()
	if b == nil {
		return ""
	}
	defer b.users.Done()
	if b.SongMotion == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	master, err := b.SongMotion(ctx, storefront, id)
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

// Stream URLs are local to the helper that resolved them. Keep its client
// even when subsequent tracks have switched to an in-memory resolver.
type resolvedStream struct {
	*playback.Stream
	client *http.Client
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
	p.streams.Store(key, resolvedStream{stream, s.HTTPClient()})
	meta := *stream
	meta.URL, meta.Headers, meta.CacheScope = "", nil, ""
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(meta)
}

// Keep a fragment's last bytes out of net/http's response buffer while
// the in-process helper is waiting for the next fragment.
type audioWriter struct{ http.ResponseWriter }

func (w audioWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err == nil && n != 0 {
		err = http.NewResponseController(w.ResponseWriter).Flush()
	}
	return n, err
}

func (p *bridge) audio(w http.ResponseWriter, r *http.Request) {
	value, ok := p.streams.Load(streamKey{r.PathValue("id"), playeripc.ReadStream(r.URL.Query())})
	if !ok {
		http.NotFound(w, r)
		return
	}
	st := value.(resolvedStream)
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
	res, err := st.client.Do(req)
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
		if _, err := io.Copy(audioWriter{w}, res.Body); err != nil {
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
	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		return l.playRemote(parent, rb, path, start, commands, report, lines)
	}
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
	files, rates, err := b.Store.CompletedPaths(ctx, unique)
	if err != nil {
		return err
	}
	start.Files, start.FileBitrates = files, rates
	var catalog func(context.Context, string) (string, error)
	owner, err := b.selectAccount(start)
	if err != nil {
		return err
	}
	if owner != nil {
		defer context.AfterFunc(owner.ctx, cancel)()
		start.Scope = owner.scope.Key()
		p := bridge{log: l.Log, allowed: allowed, session: func() (*amsdk.Session, error) {
			return b.session(ctx, owner, commands.BypassResolverCache != nil && commands.BypassResolverCache())
		}}
		base, closeBridge, err := p.listen(ctx)
		if err != nil {
			return err
		}
		defer closeBridge()
		start.Base = base
		catalog = func(ctx context.Context, song string) (string, error) {
			return b.Pool.Manager().Lyrics(amcore.WithAccount(ctx, owner.scope.AccountID), song, amcore.LyricsOptions{Language: commands.LyricLanguage, Script: ampapi.DefaultLyricsScript})
		}
	}
	queue := NewLyricQueue(ctx, func(ctx context.Context, id, language string) ([]Line, error) {
		return readLyrics(ctx, id, files[id], language, catalog), nil
	})
	defer func() { cancel(); queue.Wait() }()
	follow := followLyrics(queue, start.IDs, commands.LyricLanguage, lines)
	return execute(ctx, path, start, commands, func(st Status) {
		if e := st.Activity; e != nil {
			if owner != nil && allowed[e.ID] {
				ev := *e
				ev.Origin = start.Origin
				l.record(b, owner, ev)
			}
			return
		}
		report(st)
		if lines != nil && allowed[st.ID] {
			follow(st)
		}
	})
}

func followLyrics(q *LyricQueue, ids []string, language string, lines func(string, []Line)) func(Status) {
	var order playeripc.QueueOrder
	var current string
	return func(st Status) {
		if st.Order != nil {
			order.Order = st.Order
		}
		order.Repeat = st.Repeat
		if current != st.ID {
			// A predicted track can show its lyrics with the first loading
			// status. For a cold selection, give audio resolution priority.
			if st.Failure != "" || st.Loading && (q.ahead == nil || q.ahead.id != st.ID) {
				q.Select("", language, nil)
				current = ""
				return
			}
			current = st.ID
			emit := func(got []Line) { lines(st.ID, got) }
			if hit := q.Select(st.ID, language, emit); hit != nil {
				emit(hit)
			}
		}
		if st.Loading || st.Failure != "" {
			return
		}
		var next string
		if i := order.Occurrence(order.AutoNext(st.Index)); i >= 0 && i < len(ids) && ids[i] != st.ID {
			next = ids[i]
		}
		q.Prefetch(next, language)
	}
}
