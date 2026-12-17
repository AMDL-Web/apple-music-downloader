package webplayer

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/internal/browsernet"
)

type playHistory struct {
	owner  *playbackOwner
	cancel context.CancelFunc
	events chan ActivityEvent
	done   chan struct{}
}

func (s *Service) stopHistoryLocked() {
	if h := s.history; h != nil && h.cancel != nil {
		h.cancel()
	}
	s.history = nil
}

// RevokeActivity cancels any queued or in-flight listening history reports
// immediately when the browser user disables Listening History.
func (s *Service) RevokeActivity() {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.stopHistoryLocked()
}

// RecordActivity queues a discrete listening history event for the currently
// bound Apple Music playback account.
func (s *Service) RecordActivity(e ActivityEvent) {
	if e.SongID == "" {
		return
	}
	owner, err := s.selectAccount()
	if err != nil || owner == nil || owner.ctx.Err() != nil {
		return
	}
	s.histMu.Lock()
	defer s.histMu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	if s.history == nil || s.history.owner != owner {
		if e.Kind != "start" {
			return
		}
		s.stopHistoryLocked()
		s.startHistoryLocked(owner)
	}
	select {
	case s.history.events <- e:
	default:
		s.stopHistoryLocked()
		if s.cfg.Logger != nil {
			s.cfg.Logger.Warn("webplayer history unavailable", "stage", "busy")
		}
	}
}

func (s *Service) startHistoryLocked(owner *playbackOwner) {
	ctx, cancel := context.WithCancel(owner.ctx)
	h := &playHistory{
		owner:  owner,
		cancel: cancel,
		events: make(chan ActivityEvent, 32),
		done:   make(chan struct{}),
	}
	s.history = h
	go func() {
		defer close(h.done)
		defer cancel()
		r := historyReporter(ctx, activity.Config{
			MediaUserToken: func(context.Context) (string, error) {
				token, err := owner.account.MediaUserToken(ctx, owner.scope.AccountID, false)
				return token.MusicToken, err
			},
			DeveloperToken: func(context.Context) (string, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				return s.cfg.Pool.Manager().AMPClient().DeveloperToken(ctx)
			},
			Storefront: func(context.Context) (string, error) {
				return owner.scope.Storefront, ctx.Err()
			},
			OnError: func(error) {
				if s.cfg.Logger != nil && ctx.Err() == nil {
					s.cfg.Logger.Warn("webplayer history unavailable", "stage", "report")
				}
			},
		})
		runHistory(ctx, h.events, r)
	}()
}

func runHistory(ctx context.Context, events <-chan ActivityEvent, r *activity.Reporter) {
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
			pos := time.Duration(e.PositionMS) * time.Millisecond
			dur := time.Duration(e.DurationMS) * time.Millisecond
			switch e.Kind {
			case "start":
				song := activity.Song{
					ID:        e.SongID,
					Duration:  dur,
					Container: activityContainer(e.Container),
					Mode:      activity.Mode{Shuffle: e.Shuffle, Repeat: e.Repeat},
				}
				r.Start(song, pos, e.Resumed)
			case "end":
				r.End(e.SongID, pos, e.Reason, dur)
			case "seek":
				r.Seek(e.SongID, time.Duration(e.FromMS)*time.Millisecond, pos, dur)
			}
		}
	}
}

func activityContainer(c *ActivityContainer) activity.Container {
	if c == nil {
		return activity.Container{}
	}
	switch c.Kind {
	case "album":
		if c.ID == "" {
			return activity.Container{}
		}
		return activity.AlbumContainer(c.ID)
	case "playlist":
		if c.ID == "" && c.CatalogID == "" {
			return activity.Container{}
		}
		return activity.PlaylistContainer(c.ID, c.CatalogID, c.Version)
	case "station":
		if c.ID == "" {
			return activity.Container{}
		}
		return activity.StationContainer(c.ID)
	case "artist":
		return activity.Container{Type: activity.ContainerArtist}
	default:
		return activity.Container{}
	}
}

func historyReporter(ctx context.Context, cfg activity.Config) *activity.Reporter {
	cfg.Enabled = func() bool { return ctx.Err() == nil }
	cfg.HTTPClient = &http.Client{
		Transport: historyTransport{ctx},
		Timeout:   15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return activity.New(cfg)
}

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
	res, err := browsernet.ControlOrDefaultRoundTripper().RoundTrip(r.WithContext(ctx))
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
