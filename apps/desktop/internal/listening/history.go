//go:build !js

package listening

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/apps/desktop/internal/playeripc"
)

// Nil means opted out. Only a real start binds the reporter to an account.
// Keep one worker across queues so a stop cannot overtake the next start.
type playHistory struct {
	owner    *playbackOwner
	remote   *remoteBinding
	cancel   context.CancelFunc
	events   chan playeripc.Activity
	done     chan struct{}
	draining bool // protected by Library.mu, still revocable during normal shutdown
}

func (l *Library) SetListeningHistory(on bool) {
	l.mu.Lock()
	rb := l.remote
	if !on {
		l.stopHistoryLocked()
	} else if l.history == nil {
		l.history = &playHistory{}
	}
	l.mu.Unlock()
	if !on && rb != nil && rb.client != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = rb.client.RevokePlayerActivity(ctx)
		}()
	}
}

func (l *Library) stopHistoryLocked() {
	if h := l.history; h != nil && h.cancel != nil {
		h.cancel()
	}
	l.history = nil
}

// FinishHistory is for normal app exit only. Give the component time to send
// EndExited, then drain the SDK while its account is still available. Opt-out
// and revocation always cancel instead of draining.
func (l *Library) FinishHistory(ctx context.Context, playerDone <-chan struct{}) {
	if playerDone != nil {
		select {
		case <-playerDone:
		case <-ctx.Done():
			l.SetListeningHistory(false)
			return
		}
	}
	l.mu.Lock()
	h := l.history
	if h == nil || (h.owner == nil && h.remote == nil) {
		l.mu.Unlock()
		return
	}
	if !h.draining {
		h.draining = true
		close(h.events)
	}
	l.mu.Unlock()
	select {
	case <-h.done:
	case <-ctx.Done():
	}
	h.cancel()
	l.mu.Lock()
	if l.history == h {
		l.history = nil
	}
	l.mu.Unlock()
}

func (l *Library) record(b *binding, owner *playbackOwner, e playeripc.Activity) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.history == nil || l.history.draining || l.b != b || owner.ctx.Err() != nil {
		return
	}
	if l.history.owner != owner {
		if e.Kind != "start" {
			return
		}
		l.stopHistoryLocked()
		l.startHistoryLocked(b, owner)
	}
	select {
	case l.history.events <- e:
	default:
		// Never hold up audio status during a stalled account lookup, or
		// pair a later stop with a start from the interrupted sequence.
		l.stopHistoryLocked()
		l.history = &playHistory{}
		if l.Log != nil {
			l.Log.Warn("player history unavailable", "stage", "busy")
		}
	}
}

func (l *Library) startHistoryLocked(b *binding, owner *playbackOwner) {
	ctx, cancel := context.WithCancel(owner.ctx)
	h := &playHistory{owner: owner, cancel: cancel, events: make(chan playeripc.Activity, 32), done: make(chan struct{})}
	l.history = h
	b.users.Go(func() {
		defer close(h.done)
		defer cancel()
		// Session.Reporter shares the streaming lifetime. History needs a
		// shorter, revocable lifetime even while the same song keeps playing.
		r := historyReporter(ctx, activity.Config{
			MediaUserToken: func(context.Context) (string, error) {
				token, err := owner.account.MediaUserToken(ctx, owner.scope.AccountID, false)
				return token.MusicToken, err
			},
			DeveloperToken: func(context.Context) (string, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				return b.Pool.Manager().AMPClient().DeveloperToken(ctx)
			},
			Storefront: func(context.Context) (string, error) {
				return owner.scope.Storefront, ctx.Err()
			},
			OnError: func(error) {
				if l.Log != nil && ctx.Err() == nil {
					l.Log.Warn("player history unavailable", "stage", "report")
				}
			},
		})
		runHistory(ctx, h.events, r)
		l.mu.Lock()
		if l.history == h && !h.draining {
			l.history = &playHistory{}
		}
		l.mu.Unlock()
	})
}

func runHistory(ctx context.Context, events <-chan playeripc.Activity, r *activity.Reporter) {
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-events:
			if ctx.Err() != nil {
				return
			}
			if !ok {
				r.Flush(time.Second)
				return
			}
			switch e.Kind {
			case "start":
				song := activity.Song{
					ID:        e.ID,
					Duration:  e.Duration,
					Container: activityContainer(e.Origin),
					Mode:      activity.Mode{Shuffle: e.Shuffle, Repeat: e.Repeat},
				}
				r.Start(song, e.Position, e.Resumed)
			case "end":
				r.End(e.ID, e.Position, e.Reason, e.Duration)
			case "seek":
				r.Seek(e.ID, e.From, e.Position, e.Duration)
			}
		}
	}
}

func activityContainer(o Origin) activity.Container {
	switch o.Kind {
	case OriginAlbum:
		if o.ID == "" {
			return activity.Container{}
		}
		return activity.AlbumContainer(o.ID)
	case OriginPlaylist:
		if o.ID == "" && o.CatalogID == "" {
			return activity.Container{}
		}
		return activity.PlaylistContainer(o.ID, o.CatalogID, o.Version)
	case OriginStation:
		if o.ID == "" {
			return activity.Container{}
		}
		return activity.StationContainer(o.ID)
	case OriginArtist:
		return activity.Container{Type: activity.ContainerArtist}
	default:
		return activity.Container{}
	}
}

func historyReporter(ctx context.Context, cfg activity.Config) *activity.Reporter {
	cfg.Enabled = func() bool { return ctx.Err() == nil }
	cfg.HTTPClient = &http.Client{
		Transport: historyTransport{ctx}, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return activity.New(cfg)
}

// The SDK drains accepted events asynchronously. Check consent again at
// dispatch and cancel pending I/O without affecting the audio transport.
type historyTransport struct{ consent context.Context }

func (t historyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := t.consent.Err(); err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(t.consent, cancel)
	finish := func() { stop(); cancel() }
	res, err := http.DefaultTransport.RoundTrip(r.WithContext(ctx))
	if err != nil {
		finish()
		return nil, err
	}
	res.Body = &historyBody{res.Body, finish}
	return res, nil
}

type historyBody struct {
	io.ReadCloser
	finish func()
}

func (b *historyBody) Close() error {
	defer b.finish()
	return b.ReadCloser.Close()
}
