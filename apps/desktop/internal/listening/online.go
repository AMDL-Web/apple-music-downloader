//go:build !js

package listening

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/internal/wrapper"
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
	binding   *wrapper.PlaybackBinding
	dir       string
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

func (b *binding) selectionLocked(target playbackTarget) wrapper.PlaybackSelection {
	s := &b.online
	sel := b.Pool.SelectPlayback(target.account, target.storefront)
	if a := s.owner; a != nil {
		stale := a.ctx.Err() != nil || !a.binding.Matches(sel) ||
			(sel.Storefront != "" && a.binding.Scope().Storefront != sel.Storefront)
		if stale {
			s.revokeLocked()
		}
	}
	if s.owner != nil {
		s.target = target
	}
	if s.retry != nil {
		s.retry.Stop()
		s.retry = nil
	}
	if !sel.Retry.IsZero() && s.owner != nil {
		s.retry = time.AfterFunc(time.Until(sel.Retry), b.recheck)
	}
	return sel
}

func (b *binding) selectAccount(ctx context.Context, start Start) (*playbackOwner, error) {
	target := normalizeTarget(start.Account, start.Storefront)
	b.Pool.PreparePlayback(ctx, target.account, target.storefront)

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
	sel := b.selectionLocked(target)
	if a := s.owner; a != nil && a.dir != dir {
		if err := a.closeSessions(); err != nil {
			return nil, err
		}
		a.dir = dir
	}
	if s.owner != nil {
		return s.owner, nil
	}
	if !sel.Valid() {
		return nil, nil
	}
	bound, err := b.Pool.BindSelection(sel)
	if err != nil || bound == nil {
		return nil, err
	}
	ownerCtx, cancel := context.WithCancel(bound.Lifetime())
	s.target = target
	s.owner = &playbackOwner{
		ctx:     ownerCtx,
		cancel:  cancel,
		binding: bound,
		dir:     dir,
	}
	context.AfterFunc(ownerCtx, b.recheck)
	// A login or remote wrapper can be replaced between selection and binding.
	b.selectionLocked(target)
	if s.owner == nil {
		return nil, amsdk.ErrStaleAccount
	}
	return s.owner, nil
}

// selectStreamBinding resolves a local or remote playback binding for
// stream-inventory lookups without closing or disturbing an active playback queue.
func (b *binding) selectStreamBinding(ctx context.Context, t Track) (*wrapper.PlaybackBinding, *cdnhttp.EdgeTransport, error) {
	target := normalizeTarget(t.Account, t.Storefront)
	b.Pool.PreparePlayback(ctx, target.account, target.storefront)

	s := &b.online
	s.Lock()
	defer s.Unlock()
	if err := b.ctx.Err(); err != nil {
		return nil, nil, err
	}
	sel := b.Pool.SelectPlayback(target.account, target.storefront)
	if !sel.Valid() {
		return nil, nil, nil
	}
	if a := s.owner; a != nil && a.ctx.Err() == nil && a.binding.Matches(sel) {
		return a.binding, a.edge, nil
	}
	bound, err := b.Pool.BindSelection(sel)
	if err != nil {
		return nil, nil, err
	}
	return bound, nil, nil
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
			Playback: playback.Config{Scope: a.binding.Scope(), API: b.Pool.Manager().AMPClient(), Hints: b.Hints, CacheDir: dir},
			Helper:   amhelper.Config{Engine: a.binding.FairPlayEngine(), Cache: dir, CDNTransport: a.edge},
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
