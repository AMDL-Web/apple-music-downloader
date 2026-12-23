package listening

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/playerrpc"
)

type playbackTarget struct {
	account    string
	storefront string
}

func normalizeTarget(account, storefront string) playbackTarget {
	return playbackTarget{
		account:    strings.TrimSpace(account),
		storefront: strings.ToLower(strings.TrimSpace(storefront)),
	}
}

// Library binds a queue to one backend. The backend outlives the queue;
// replacing it revokes all outstanding playback and catalog operations.
type Library struct {
	localLibrary
	Log     *slog.Logger
	mu      sync.Mutex
	remote  *remoteBinding
	history *playHistory
}

// SongCredits fills missing links from the exact song relationship. The
// catalog coalesces this metadata read with the optional artwork lookup.
func (l *Library) SongCredits(parent context.Context, t Track) Track {
	if rb := l.acquireRemote(); rb != nil {
		ctx, release := rb.catalogRequest(parent)
		defer release()
		return RemoteSongCredits(ctx, rb.player, t)
	}
	return l.localSongCredits(parent, t)
}

// SongMotion shares the backend's catalog cache and cancellation scope.
// An unavailable video must leave playback and the still cover untouched.
func (l *Library) SongMotion(parent context.Context, storefront, id string) string {
	if rb := l.acquireRemote(); rb != nil {
		ctx, release := rb.catalogRequest(parent)
		defer release()
		return RemoteSongMotion(ctx, rb.player, storefront, id)
	}
	return l.localSongMotion(parent, storefront, id)
}

// TrackStreams returns the concrete playable streams for t: in standalone
// mode, playable local downloads on disk followed by the song's live Apple
// Music HLS variants; in remote mode, the remote server's online stream list.
func (l *Library) TrackStreams(parent context.Context, t Track) ([]playerstate.TrackStream, error) {
	if rb := l.acquireRemote(); rb != nil {
		ctx, release := rb.catalogRequest(parent)
		defer release()
		return RemoteStreams(ctx, rb.player, t)
	}
	return l.localTrackStreams(parent, t)
}

func isPlayableSongID(id string) bool {
	return ampapi.IsCatalogID(id) || ampapi.IsLibrarySongID(id)
}

// SongLyrics fetches lyrics for a single track without starting a playback
// session, used when expanding a restored paused track.
func (l *Library) SongLyrics(parent context.Context, t Track, language string) ([]Line, error) {
	if !isPlayableSongID(t.ID) {
		return nil, nil
	}
	if rb := l.acquireRemote(); rb != nil {
		ctx, release := rb.catalogRequest(parent)
		defer release()
		return RemoteSongLyrics(ctx, rb.player, t, language)
	}
	return l.localSongLyrics(parent, t, language)
}

// Play blocks off the UI thread until stop, sign-out, backend shutdown or
// app exit. A queue of local songs needs neither a login nor a helper.
func (l *Library) Play(parent context.Context, start Start, commands Controls, report func(Status), lines func(string, []Line)) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	session := &boundSession{log: l.Log, allowed: make(map[string]bool, len(start.IDs))}
	unique := make([]string, 0, len(start.IDs))
	for _, id := range start.IDs {
		if !isPlayableSongID(id) {
			return errors.New("invalid song ID")
		}
		if !session.allowed[id] {
			unique = append(unique, id)
			session.allowed[id] = true
		}
	}
	// Host-only facts are never inherited from UI state or another binding.
	start.Files, start.FileBitrates = nil, nil
	if rb := l.acquireRemote(); rb != nil {
		defer rb.users.Done()
		defer context.AfterFunc(rb.ctx, cancel)()
		if err := waitOutput(ctx); err != nil {
			return err
		}
		target := normalizeTarget(start.Account, start.Storefront)
		session.ctx = rb.ctx
		session.scope = playback.Scope{AccountID: rb.scope, Storefront: target.storefront}
		session.resolve = func(ctx context.Context, req playback.Request, refresh bool) (*playback.Stream, error) {
			return rb.resolve(ctx, target, req, refresh)
		}
		session.lookup = func(ctx context.Context, songID, language string) ([]Line, error) {
			return rb.player.Lyrics(ctx, playerrpc.LyricsRequest{
				SongID: songID, Account: target.account, Storefront: target.storefront, Language: language,
			})
		}
		session.newQueue = lyrics.NewRemoteQueue
		session.record = func(e playerstate.Activity) {
			e.Account = target.account
			e.Storefront = target.storefront
			l.recordRemoteActivity(rb, e)
		}
	} else {
		release, err := l.bindLocal(ctx, cancel, session, unique, &start, commands)
		if err != nil {
			return err
		}
		defer release()
	}

	follow, wait := followLyrics(ctx, session.allowed, commands.LyricLanguage, session.newQueue, session.lookup, lines)
	defer func() { cancel(); wait() }()
	return execute(ctx, session, l.Log, start, commands, func(st Status) {
		if e := st.Activity; e != nil {
			if session.record != nil && session.allowed[e.ID] && ampapi.IsCatalogID(e.ID) {
				ev := *e
				ev.Origin = start.Origin
				session.record(ev)
			}
			return
		}
		report(st)
		if lines != nil && session.allowed[st.ID] {
			follow(st)
		}
	})
}

// A boundSession never owns a listener or a global URL->stream table. Each
// resolved opener retains its own source even across same-song switches.
type boundSession struct {
	ctx      context.Context
	scope    playback.Scope
	log      *slog.Logger
	allowed  map[string]bool
	resolve  func(context.Context, playback.Request, bool) (*playback.Stream, error)
	refresh  sync.Map
	lookup   lyrics.Lookup
	newQueue lyricQueueFactory
	record   func(playerstate.Activity)
}

type rendition struct {
	id, quality string
	policy      playback.QualityPolicy
}

func (s *boundSession) Ready() bool              { return s.ctx.Err() == nil }
func (s *boundSession) Done() <-chan struct{}    { return s.ctx.Done() }
func (s *boundSession) Scope() playback.Scope    { return s.scope }
func (s *boundSession) HTTPClient() *http.Client { return http.DefaultClient }
func (s *boundSession) Invalidate(req playback.Request) {
	if s.allowed[req.ID] {
		s.refresh.Store(rendition{req.ID, req.Quality, req.Policy}, true)
	}
}
func (s *boundSession) Resolve(ctx context.Context, req playback.Request) (*playback.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.Ready() {
		return nil, amsdk.ErrStaleAccount
	}
	if !s.allowed[req.ID] {
		return nil, errors.New("song outside current queue")
	}
	if s.resolve == nil {
		return nil, errNoAccount
	}
	if ampapi.IsLibrarySongID(req.ID) {
		req.Kind = playback.KindUpload
	} else {
		req.Kind = playback.KindCatalog
	}
	_, refresh := s.refresh.LoadAndDelete(rendition{req.ID, req.Quality, req.Policy})
	st, err := s.resolve(ctx, req, refresh)
	if err != nil {
		s.failure("resolve", err)
		return nil, err
	}
	if !s.Ready() {
		return nil, amsdk.ErrStaleAccount
	}
	return st, nil
}

// Classify failures without logging request data.
func (p *boundSession) failure(stage string, err error) {
	if p.log == nil || errors.Is(err, context.Canceled) {
		return
	}
	d := playback.Diagnose(err)
	p.log.Debug("player source", "stage", stage, "reason", d.Code, "status", d.Status, "retryable", d.Retryable, "region", d.Region)
}

type lyricQueueFactory func(context.Context, lyrics.Lookup, func()) *lyrics.Queue

// The session reports the successor its engine actually admitted.
func followLyrics(ctx context.Context, allowed map[string]bool, language string, newQueue lyricQueueFactory, lookup lyrics.Lookup, lines func(string, []Line)) (func(Status), func()) {
	if lines == nil {
		return nil, func() {}
	}
	var q *lyrics.Queue
	q = newQueue(ctx, lookup, func() {
		id, got, _ := q.Current()
		if got != nil {
			lines(id, got)
		}
	})
	return func(st Status) {
		if st.Failure != "" {
			q.Update(lyrics.Playback{})
			return
		}
		state := lyrics.Playback{SongID: st.ID, Language: language, Loading: st.Loading}
		if allowed[st.PrefetchID] {
			state.AheadID = st.PrefetchID
		}
		if hit := q.Update(state); hit != nil {
			lines(st.ID, hit)
		}
	}, q.Wait
}
