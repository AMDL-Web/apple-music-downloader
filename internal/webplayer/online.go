package webplayer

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

type onlineSource struct {
	sync.Mutex
	owner *playbackOwner
	retry *time.Timer
}

type playbackOwner struct {
	ctx       context.Context
	cancel    context.CancelFunc
	scope     playback.Scope
	dir       string
	account   *amcore.PlaybackAccount
	session   *amsdk.Session
	transient *amsdk.Session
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

func (s *Service) recheckAccount() {
	s.online.Lock()
	defer s.online.Unlock()
	if s.online.owner != nil {
		s.selectionLocked()
	}
}

func (s *Service) selectionLocked() string {
	if s.cfg.Pool == nil {
		return ""
	}
	o := &s.online
	id, retry := s.cfg.Pool.LocalPlaybackAccount()
	if a := o.owner; a != nil && (a.ctx.Err() != nil || a.scope.AccountID != id) {
		o.revokeLocked()
	}
	if o.retry != nil {
		o.retry.Stop()
		o.retry = nil
	}
	if !retry.IsZero() && o.owner != nil {
		o.retry = time.AfterFunc(time.Until(retry), s.recheckAccount)
	}
	return id
}

func (s *Service) selectAccount() (*playbackOwner, error) {
	if s.cfg.Pool == nil {
		return nil, nil
	}
	o := &s.online
	o.Lock()
	defer o.Unlock()
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	var dir string
	if s.cfg.CacheDir != "" && s.cache.limitBytes.Load() > 0 {
		dir = filepath.Join(s.cfg.CacheDir, "resolver")
	}
	id := s.selectionLocked()
	if a := o.owner; a != nil && a.dir != dir {
		if err := a.closeSessions(); err != nil {
			return nil, err
		}
		a.dir = dir
	}
	if o.owner != nil || id == "" {
		return o.owner, nil
	}
	mgr := s.cfg.Pool.Manager()
	if mgr == nil {
		return nil, nil
	}
	account, err := mgr.BindPlayback(id)
	if err != nil {
		return nil, err
	}
	info, err := account.Info()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(account.Lifetime())
	o.owner = &playbackOwner{
		ctx: ctx, cancel: cancel, account: account, dir: dir,
		scope: playback.Scope{AccountID: id, Storefront: info.Region},
	}
	context.AfterFunc(ctx, s.recheckAccount)
	s.selectionLocked()
	if o.owner == nil {
		return nil, amsdk.ErrStaleAccount
	}
	return o.owner, nil
}

func (s *Service) sessionFor(ctx context.Context, a *playbackOwner, bypassDisk bool) (*amsdk.Session, error) {
	o := &s.online
	o.Lock()
	defer o.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.owner != a || a.ctx.Err() != nil || s.ctx.Err() != nil {
		return nil, amsdk.ErrStaleAccount
	}
	target, dir := &a.session, a.dir
	if bypassDisk && dir != "" {
		target, dir = &a.transient, ""
	}
	if *target == nil {
		if a.edge == nil && s.cfg.NewPlaybackTransport != nil {
			a.edge = s.cfg.NewPlaybackTransport()
		}
		sess, err := amsdk.NewSession(amsdk.SessionConfig{
			Playback: playback.Config{
				Scope:    a.scope,
				API:      s.cfg.Pool.Manager().AMPClient(),
				Hints:    s.cfg.Hints,
				CacheDir: dir,
			},
			Helper: amhelper.Config{
				Engine:       a.account,
				Cache:        dir,
				CDNTransport: a.edge,
			},
		})
		if err != nil {
			return nil, err
		}
		*target = sess
	}
	return *target, nil
}

func (s *Service) clearResolverCache() error {
	s.online.Lock()
	err := s.online.owner.closeSessions()
	s.online.Unlock()
	if err != nil {
		return err
	}
	if s.cfg.CacheDir == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(s.cfg.CacheDir, "resolver"))
}
