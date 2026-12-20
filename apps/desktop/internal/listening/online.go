//go:build !js

package listening

import (
	"context"
	"errors"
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
	owner  *playbackOwner
	target playbackTarget
	retry  *time.Timer
}

type playbackOwner struct {
	ctx       context.Context
	cancel    context.CancelFunc
	scope     playback.Scope
	dir       string
	account   *amcore.PlaybackAccount
	session   *amsdk.Session
	transient *amsdk.Session // new resolutions after a live clear or opt-out
	edge      *cdnhttp.EdgeTransport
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
		_ = old.closeSessions()
		if old.edge != nil {
			old.edge.CloseIdleConnections()
		}
	}
}

// Called with onlineSource locked. Dropping cache state should not
// invalidate the account or interrupt the last history event.
func (a *playbackOwner) closeSessions() error {
	if a == nil {
		return nil
	}
	var err error
	if a.session != nil {
		err = a.session.Close()
		a.session = nil
	}
	if a.transient != nil {
		err = errors.Join(err, a.transient.Close())
		a.transient = nil
	}
	return err
}

// Refresh eligibility without binding a replacement. Only Play may do that.
func (b *binding) recheck() {
	b.videoRevision.Add(1)
	b.online.Lock()
	defer b.online.Unlock()
	if b.online.owner != nil {
		b.selectionLocked(b.online.target)
	}
}

func (b *binding) selectionLocked(target playbackTarget) string {
	s := &b.online
	id, retry := b.Pool.LocalPlaybackAccountFor(target.account, target.storefront)
	if a := s.owner; a != nil && (a.ctx.Err() != nil || a.scope.AccountID != id) {
		s.revokeLocked()
	}
	if s.owner != nil {
		s.target = target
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
	target := normalizeTarget(start.Account, start.Storefront)
	id := b.selectionLocked(target)
	if a := s.owner; a != nil && a.dir != dir {
		if err := a.closeSessions(); err != nil {
			return nil, err
		}
		a.dir = dir
	}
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
	s.target = target
	s.owner = &playbackOwner{
		ctx: ctx, cancel: cancel, account: account, dir: dir,
		scope: playback.Scope{AccountID: id, Storefront: info.Region},
	}
	context.AfterFunc(ctx, b.recheck)
	// A login can be replaced between selection and BindPlayback.
	b.selectionLocked(target)
	if s.owner == nil {
		return nil, amsdk.ErrStaleAccount
	}
	return s.owner, nil
}

// selectStreamAccount resolves a PlaybackAccount for stream-inventory lookups
// without closing or disturbing an active playback queue's session.
func (b *binding) selectStreamAccount(t Track) (*amcore.PlaybackAccount, string, *cdnhttp.EdgeTransport, error) {
	s := &b.online
	s.Lock()
	defer s.Unlock()
	if err := b.ctx.Err(); err != nil {
		return nil, "", nil, err
	}
	target := normalizeTarget(t.Account, t.Storefront)
	id, _ := b.Pool.LocalPlaybackAccountFor(target.account, target.storefront)
	if id == "" {
		return nil, "", nil, nil
	}
	if a := s.owner; a != nil && a.ctx.Err() == nil && a.scope.AccountID == id {
		return a.account, a.scope.Storefront, a.edge, nil
	}
	mgr := b.Pool.Manager()
	if mgr == nil {
		return nil, "", nil, nil
	}
	account, err := mgr.BindPlayback(id)
	if err != nil {
		return nil, "", nil, err
	}
	info, err := account.Info()
	if err != nil {
		return nil, "", nil, err
	}
	return account, info.Region, nil, nil
}

// Only resolving an online track needs the SDK session. A live opt-out
// redirects new resolutions to memory while the old helper serves any
// already open streams until the queue closes.
func (b *binding) session(ctx context.Context, a *playbackOwner, bypassDisk bool) (*amsdk.Session, error) {
	s := &b.online
	s.Lock()
	defer s.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.owner != a || a.ctx.Err() != nil || b.ctx.Err() != nil {
		return nil, amsdk.ErrStaleAccount
	}
	target, dir := &a.session, a.dir
	if bypassDisk && dir != "" {
		target, dir = &a.transient, ""
	}
	if *target == nil {
		if a.edge == nil && b.NewPlaybackTransport != nil {
			a.edge = b.NewPlaybackTransport()
		}
		sess, err := amsdk.NewSession(amsdk.SessionConfig{
			Playback: playback.Config{Scope: a.scope, API: b.Pool.Manager().AMPClient(), Hints: b.Hints, CacheDir: dir},
			Helper:   amhelper.Config{Engine: a.account, Cache: dir, CDNTransport: a.edge},
		})
		if err != nil {
			return nil, err
		}
		*target = sess
	}
	return *target, nil
}

// ClearResolverCache runs between queues, after the player has closed. An
// SDK session must stop publishing plans before its files can be removed.
func (l *Library) ClearResolverCache(cache string) error {
	if b := l.acquire(); b != nil {
		defer b.users.Done()
		b.online.Lock()
		defer b.online.Unlock()
		if err := b.online.owner.closeSessions(); err != nil {
			return err
		}
	}
	if cache == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(cache, "resolver"))
}
