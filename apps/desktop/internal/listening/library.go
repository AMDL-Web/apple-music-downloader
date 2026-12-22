//go:build !js

package listening

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/server"
)

type localLibrary struct{ b *binding }

type binding struct {
	server.LocalLibrary
	ctx           context.Context
	users         sync.WaitGroup
	online        onlineSource
	videoRevision atomic.Uint64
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

// ExportAccountFiles returns validated plaintext account files from the
// embedded backend in-process (never exposed over HTTP).
func (l *Library) ExportAccountFiles(selector string) (amcore.AccountFiles, error) {
	b := l.acquire()
	if b == nil {
		return amcore.AccountFiles{}, errors.New("embedded backend unavailable")
	}
	defer b.users.Done()
	if b.ExportAccountFiles == nil {
		return amcore.AccountFiles{}, errors.New("credential export unavailable")
	}
	return b.ExportAccountFiles(selector)
}

// ImportAccountFiles imports validated plaintext account files into the
// embedded backend in-process.
func (l *Library) ImportAccountFiles(parent context.Context, files amcore.AccountFiles, overwrite bool) (amcore.AccountInfo, error) {
	b := l.acquire()
	if b == nil {
		return amcore.AccountInfo{}, errors.New("embedded backend unavailable")
	}
	defer b.users.Done()
	if b.ImportAccountFiles == nil {
		return amcore.AccountInfo{}, errors.New("credential import unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	return b.ImportAccountFiles(ctx, files, overwrite)
}

// ResetLockedAccount removes confirmed credential files of a locked account on
// the embedded backend in-process so the user can sign in again.
func (l *Library) ResetLockedAccount(parent context.Context, selector string) error {
	b := l.acquire()
	if b == nil {
		return errors.New("embedded backend unavailable")
	}
	defer b.users.Done()
	if b.ResetLockedAccount == nil {
		return errors.New("locked account reset unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	return b.ResetLockedAccount(ctx, selector)
}

func (l *Library) localSongCredits(parent context.Context, t Track) Track {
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
	if len(t.ArtistCredits) == 0 && len(song.ArtistCredits) > 0 {
		t.ArtistCredits = song.ArtistCredits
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

func (l *Library) localSongMotion(parent context.Context, storefront, id string) string {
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

func (l *Library) localSongLyrics(parent context.Context, t Track, language string) ([]Line, error) {
	b := l.acquire()
	if b == nil {
		return nil, nil
	}
	defer b.users.Done()
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()
	var paths []string
	if b.Store != nil {
		if files, _, err := b.Store.CompletedPaths(ctx, []string{t.ID}); err == nil {
			paths = files[t.ID]
		}
	}
	var catalog func(context.Context, string) (string, error)
	if b.Pool != nil {
		target := normalizeTarget(t.Account, t.Storefront)
		if binding, _, err := b.Pool.BindPlayback(ctx, target.account, target.storefront); err == nil && binding != nil {
			catalog = func(ctx context.Context, song string) (string, error) {
				return binding.Lyrics(ctx, song, amcore.LyricsOptions{Language: language, Script: ampapi.DefaultLyricsScript})
			}
		}
	}
	return lyrics.ReadPlayback(ctx, t.ID, paths, language, catalog)
}

// Keep the exact SDK client selected at resolve time, including a transient
// session selected while clearing the resolver cache.
func bindStream(st *playback.Stream, client *http.Client) *playback.Stream {
	meta := *st
	if meta.Open == nil && meta.URL != "" {
		url := meta.URL
		meta.URL = ""
		meta.Open = func(ctx context.Context, h http.Header) (*http.Response, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return nil, err
			}
			req.Header = h
			return client.Do(req)
		}
	}
	return &meta
}

func (l *Library) bindLocal(ctx context.Context, cancel context.CancelFunc, session *boundSession, unique []string, start *Start, commands Controls) (func(), error) {
	b := l.acquire()
	if b == nil {
		return nil, errors.New("library unavailable")
	}
	stopBackend := context.AfterFunc(b.ctx, cancel)
	var stopOwner func() bool
	release := func() {
		if stopOwner != nil {
			stopOwner()
		}
		stopBackend()
		b.users.Done()
	}
	files, rates, err := b.Store.CompletedPaths(ctx, unique)
	if err != nil {
		release()
		return nil, err
	}
	start.Files, start.FileBitrates = files, rates
	var catalog func(context.Context, string) (string, error)
	owner, err := b.selectAccount(ctx, *start)
	if err != nil {
		release()
		return nil, err
	}
	session.ctx = b.ctx
	if owner != nil {
		stopOwner = context.AfterFunc(owner.ctx, cancel)
		if owner.binding.SupportsActivity() {
			session.record = func(e playerstate.Activity) { l.record(b, owner, e) }
		}
		session.ctx, session.scope = owner.ctx, owner.binding.Scope()
		session.resolve = func(ctx context.Context, req playback.Request, refresh bool) (*playback.Stream, error) {
			started := time.Now()
			s, err := b.session(ctx, owner, commands.BypassResolverCache != nil && commands.BypassResolverCache())
			if err != nil {
				return nil, err
			}
			if refresh {
				s.Invalidate(req)
			}
			st, err := s.Resolve(ctx, req)
			if err != nil {
				return nil, err
			}
			if l.Log != nil {
				l.Log.Debug("player resolve",
					"mode", "local",
					"resolve_ms", time.Since(started).Milliseconds(),
					"quality", sanitizeEnum(st.Quality),
					"requested_quality", sanitizeEnum(st.RequestedQuality),
					"fallback", sanitizeEnum(string(st.FallbackReason)),
					"codec", sanitizeEnum(st.Codec),
					"sample_rate", st.SampleRate,
					"bit_depth", st.BitDepth,
					"bitrate", st.BitRate,
					"ahead", req.Ahead,
					"refresh", refresh,
				)
			}
			return bindStream(st, s.HTTPClient()), nil
		}
		catalog = func(ctx context.Context, song string) (string, error) {
			return owner.binding.Lyrics(ctx, song, amcore.LyricsOptions{Language: commands.LyricLanguage, Script: ampapi.DefaultLyricsScript})
		}
	}
	session.newQueue = lyrics.NewQueue
	session.lookup = func(ctx context.Context, id, language string) ([]Line, error) {
		return lyrics.ReadPlayback(ctx, id, files[id], language, catalog)
	}
	return release, nil
}

func waitOutput(context.Context) error { return nil }
