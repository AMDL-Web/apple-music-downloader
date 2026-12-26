package store

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// HookTest is the last test of one webhook.
type HookTest struct {
	seq     uint64
	Running bool
	client.HookTest
	At time.Time
}

// The empty name owns the master switch. Independent entries may be
// edited concurrently, but a list read must not undo any of those edits.
func (s *Store) beginHookWrite(name string) uint64 {
	if s.hookWrites == nil {
		s.hookWrites = make(map[string]uint64)
	}
	s.hookRevision++
	s.hookWrites[name] = s.hookRevision
	return s.hookRevision
}

func (s *Store) finishHookWrite(name string, seq uint64) bool {
	if s.hookWrites[name] != seq {
		return false
	}
	delete(s.hookWrites, name)
	return true
}

// WatchHookRuns subscribes the sidebar without loading other settings.
func (s *Store) WatchHookRuns() {
	sv := &s.Server
	if !s.Config.Restarting && len(s.hookWrites) == 0 && (sv.Hooks == nil && sv.HooksErr == "" || sv.dirtyDomains&DomainHooks != 0) {
		s.fetchServerDomains(DomainHooks, false)
	}
}

// RefreshHooks triggers an immediate re-read of hooks from the backend.
func (s *Store) RefreshHooks() {
	s.refreshServerDomains(DomainHooks)
}

// SetHooksEnabled sets hooks.yaml's master switch.
func (s *Store) SetHooksEnabled(on bool) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	if h := s.Server.Hooks; h != nil {
		h.Enabled = on
		s.markDirty(DirtyHooks | DirtyServer)
	}
	seq := s.beginHookWrite("")
	go func() {
		h, err := c.SetHooksEnabled(ctx, on)
		s.postIf(ctx, func() {
			if !s.finishHookWrite("", seq) {
				return
			}
			if err != nil {
				s.setNotice(locales.StoreHooksDidNotChange(Reason(err)), true)
				s.refreshServer()
				return
			}
			// Publish the acknowledgement without replacing entries that
			// may have been edited independently while the PUT was out.
			if current := s.Server.Hooks; current != nil {
				h.Entries = current.Entries
				h.ActiveRuns = current.ActiveRuns
			}
			s.Server.Hooks = &h
			s.Server.HooksErr = ""
			s.markDirty(DirtyHooks | DirtyServer)
		})
	}()
}

// FetchHooksNow performs an immediate authoritative GET /api/v1/hooks read and
// invokes done on the UI thread with the fresh snapshot or an error reason.
// Used as a pre-save conflict check so delayed or blocked SSE events cannot
// allow stale editors to silently overwrite or resurrect webhooks.
func (s *Store) FetchHooksNow(done func(*client.Hooks, string)) {
	c, ctx := s.client, s.ctx
	if c == nil {
		if done != nil {
			done(nil, locales.StoreNotConnected())
		}
		return
	}
	go func() {
		h, err := c.Hooks(ctx)
		s.postIf(ctx, func() {
			if err != nil {
				if done != nil {
					done(nil, Reason(err))
				}
				return
			}
			cp := h
			s.Server.Hooks = &cp
			s.Server.HooksErr = ""
			s.Server.FailedDomains &^= DomainHooks
			s.markDirty(DirtyHooks | DirtyServer)
			if done != nil {
				done(&cp, "")
			}
		})
	}()
}

// PutHook writes the webhook name, then calls done on the UI thread with
// the backend's reason when it refused, "" when it took the write.
func (s *Store) PutHook(name string, w client.HookWrite, done func(reason string)) {
	s.PutHookWithOptions(name, w, client.PutHookOptions{}, func(reason string, _ string) {
		if done != nil {
			done(reason)
		}
	})
}

// PutHookEx writes the webhook name with optional create-only semantics.
func (s *Store) PutHookEx(name string, w client.HookWrite, createOnly bool, done func(reason string, alreadyExists bool)) {
	s.PutHookWithOptions(name, w, client.PutHookOptions{CreateOnly: createOnly}, func(reason string, conflictKind string) {
		if done != nil {
			done(reason, conflictKind == "exists")
		}
	})
}

// PutHookWithOptions writes the webhook name with conditional HTTP concurrency
// options (CreateOnly -> If-None-Match: *, IfMatch -> If-Match: "<rev>").
// conflictKind is "exists" (409 hook_exists), "conflict" (409 hook_conflict),
// "deleted" (404 hook_not_found on If-Match), or "".
func (s *Store) PutHookWithOptions(name string, w client.HookWrite, opts client.PutHookOptions, done func(reason string, conflictKind string)) {
	c, ctx := s.client, s.ctx
	if c == nil {
		if done != nil {
			done(locales.StoreNotConnected(), "")
		}
		return
	}
	seq := s.beginHookWrite(name)
	go func() {
		e, err := c.PutHookWithOptions(ctx, name, w, opts)
		s.postIf(ctx, func() {
			if !s.finishHookWrite(name, seq) {
				if done != nil {
					done(ErrSaveSuperseded, "")
				}
				return
			}
			if err != nil {
				conflictKind := ""
				var apiErr *client.APIError
				if errors.As(err, &apiErr) {
					switch {
					case opts.CreateOnly && apiErr.Status == http.StatusConflict && apiErr.Code == "hook_exists":
						conflictKind = "exists"
					case opts.IfMatch != "" && apiErr.Status == http.StatusConflict && apiErr.Code == "hook_conflict":
						conflictKind = "conflict"
					case opts.IfMatch != "" && apiErr.Status == http.StatusNotFound && apiErr.Code == "hook_not_found":
						conflictKind = "deleted"
					}
				}
				if done != nil {
					done(Reason(err), conflictKind)
				}
				return
			}
			h := s.Server.Hooks
			if h == nil {
				h = &client.Hooks{}
				s.Server.Hooks = h
			}
			s.Server.HooksErr = ""
			if i := slices.IndexFunc(h.Entries, func(x client.HookEntry) bool { return x.Name == name }); i >= 0 {
				h.Entries[i] = e
			} else {
				h.Entries = append(h.Entries, e)
			}
			s.markDirty(DirtyHooks | DirtyServer)
			if done != nil {
				done("", "")
			}
		})
	}()
}

// SwitchHook turns the webhook name on or off, shown at once.
func (s *Store) SwitchHook(name string, on bool) {
	if h := s.Server.Hooks; h != nil {
		if i := slices.IndexFunc(h.Entries, func(x client.HookEntry) bool { return x.Name == name }); i >= 0 {
			h.Entries[i].Enabled = on
			s.markDirty(DirtyHooks | DirtyServer)
		}
	}
	s.PutHook(name, client.HookWrite{Enabled: &on}, func(reason string) {
		if reason != "" && reason != ErrSaveSuperseded {
			s.setNotice(locales.StoreHookDidNotChange(name, reason), true)
			s.refreshServer()
		}
	})
}

// DeleteHook removes the webhook name.
func (s *Store) DeleteHook(name string) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	seq := s.beginHookWrite(name)
	go func() {
		err := c.DeleteHook(ctx, name)
		s.postIf(ctx, func() {
			if !s.finishHookWrite(name, seq) {
				return
			}
			if err != nil {
				s.setNotice(locales.StoreHookNotDeleted(name, Reason(err)), true)
				return
			}
			if h := s.Server.Hooks; h != nil {
				h.Entries = slices.DeleteFunc(h.Entries, func(x client.HookEntry) bool { return x.Name == name })
			}
			s.Server.HooksErr = ""
			delete(s.HookTests, name)
			s.markDirty(DirtyHooks | DirtyServer)
			s.setNotice(locales.StoreDeletedItem(name), false)
		})
	}()
}

// TestHook sends the webhook name once; HookTests holds the outcome.
func (s *Store) TestHook(name string) {
	c, ctx := s.client, s.ctx
	if c == nil || s.HookTests[name].Running {
		return
	}
	if s.HookTests == nil {
		s.HookTests = map[string]HookTest{}
	}
	s.requestSeq++
	seq := s.requestSeq
	s.HookTests[name] = HookTest{seq: seq, Running: true, At: s.now()}
	s.markDirty(DirtyHooks)
	go func() {
		// The backend bounds the send itself (up to 120 s); leave headroom for the answer.
		wait, cancel := context.WithTimeout(ctx, client.HookActionWait)
		defer cancel()
		r, err := c.TestHook(wait, name)
		if err != nil {
			r = client.HookTest{Error: Reason(err)}
		}
		s.postIf(ctx, func() {
			if s.HookTests[name].seq != seq {
				return
			}
			s.HookTests[name] = HookTest{HookTest: r, At: s.now()}
			s.markDirty(DirtyHooks)
			if !r.Succeeded {
				// The row has room for the start of the reason only.
				s.setNotice(locales.StoreHookTestFailed(name, r.Error), true)
			}
		})
	}()
}
