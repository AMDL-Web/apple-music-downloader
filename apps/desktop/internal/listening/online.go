//go:build !js

package listening

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

// The queue owns its loopback capability. Only the embedded backend can
// retain an SDK session, tied to a particular login, across queue changes.
type onlineSource struct {
	sync.Mutex
	owner *playbackOwner
	retry *time.Timer
}

type playbackOwner struct {
	ctx     context.Context
	cancel  context.CancelFunc
	scope   playback.Scope
	dir     string
	account *amcore.PlaybackAccount
	session *amsdk.Session
	edge    *cdnhttp.EdgeTransport
}

func (s *onlineSource) close() {
	s.Lock()
	defer s.Unlock()
	s.revokeLocked()
}

func (s *onlineSource) revokeLocked() {
	if s.retry != nil {
		s.retry.Stop()
		s.retry = nil
	}
	if old := s.owner; old != nil {
		s.owner = nil
		old.cancel()
		if old.session != nil {
			_ = old.session.Close()
		}
		if old.edge != nil {
			old.edge.CloseIdleConnections()
		}
	}
}

// Refresh eligibility without binding a replacement. Only Play may do that.
func (b *binding) recheck() {
	b.online.Lock()
	defer b.online.Unlock()
	if b.online.owner != nil {
		b.selectionLocked()
	}
}

func (b *binding) selectionLocked() string {
	s := &b.online
	id, retry := b.Pool.LocalPlaybackAccount()
	if a := s.owner; a != nil && (a.ctx.Err() != nil || a.scope.AccountID != id) {
		s.revokeLocked()
	}
	if s.retry != nil {
		s.retry.Stop()
		s.retry = nil
	}
	if !retry.IsZero() && s.owner != nil {
		s.retry = time.AfterFunc(time.Until(retry), b.recheck)
	}
	return id
}

func (b *binding) selectAccount(start Start) (*playbackOwner, error) {
	s := &b.online
	s.Lock()
	defer s.Unlock()
	if err := b.ctx.Err(); err != nil {
		return nil, err
	}
	var dir string
	if start.Cache != "" && start.CacheBytes() > 0 {
		dir = filepath.Join(start.Cache, "resolver")
	}
	if s.owner != nil && s.owner.dir != dir {
		s.revokeLocked()
	}
	id := b.selectionLocked()
	if s.owner != nil || id == "" {
		return s.owner, nil
	}
	account, err := b.Pool.Manager().BindPlayback(id)
	if err != nil {
		return nil, err
	}
	info, err := account.Info()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(account.Lifetime())
	s.owner = &playbackOwner{
		ctx: ctx, cancel: cancel, account: account, dir: dir,
		scope: playback.Scope{AccountID: id, Storefront: info.Region},
	}
	context.AfterFunc(ctx, b.recheck)
	// A login can be replaced between selection and BindPlayback.
	b.selectionLocked()
	if s.owner == nil {
		return nil, amsdk.ErrStaleAccount
	}
	return s.owner, nil
}

// Only a request to the private streaming bridge needs the helper. A queue
// served entirely from downloads does not open it or touch the network.
func (b *binding) session(ctx context.Context, a *playbackOwner) (*amsdk.Session, error) {
	s := &b.online
	s.Lock()
	defer s.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.owner != a || a.ctx.Err() != nil || b.ctx.Err() != nil {
		return nil, amsdk.ErrStaleAccount
	}
	if a.session == nil {
		if a.edge == nil && b.NewPlaybackTransport != nil {
			a.edge = b.NewPlaybackTransport()
		}
		sess, err := amsdk.NewSession(amsdk.SessionConfig{
			Playback: playback.Config{Scope: a.scope, API: b.Pool.Manager().AMPClient(), Hints: b.Hints, CacheDir: a.dir},
			Helper:   amhelper.Config{Engine: a.account, Cache: a.dir, CDNTransport: a.edge},
		})
		if err != nil {
			return nil, err
		}
		a.session = sess
	}
	return a.session, nil
}

// ReleasePlayer drains any session before uninstall removes its cache.
func (l *Library) ReleasePlayer() {
	if b := l.acquire(); b != nil {
		defer b.users.Done()
		b.online.close()
	}
}

// ClearResolverCache runs between queues, after the child has closed. An
// SDK session must stop publishing plans before its files can be removed.
func (l *Library) ClearResolverCache(cache string) error {
	if l != nil {
		l.ReleasePlayer()
	}
	if cache == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(cache, "resolver"))
}
