package drm

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// RecheckAfterRefusal treats a title-specific refusal as a signal to
// revalidate, not proof of revocation. Use the normal verification path
// outside the player's critical path. At most one probe runs at a time.
func (s *Store) RecheckAfterRefusal(c Credential, err error) {
	var refusal ampapi.LicenseError
	if !errors.As(err, &refusal) || classifyLicenseError(err, 0).status != StatusRejected {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.closed || s.stop != nil || s.live == nil || !c.EffectiveUsable() ||
		!slices.Contains(s.creds, c) || now.Before(s.refresh[c.ID]) {
		return
	}
	if s.refresh == nil {
		s.refresh = make(map[string]time.Time)
	}
	s.refresh[c.ID] = now.Add(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	s.stop = cancel
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		defer cancel()
		parsed, live, loadErr := s.loadParsed(c.ID)
		var result verifyOutcome
		if loadErr == nil {
			result = s.probeCredentialLive(ctx, live, parsed)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.stop = nil
		if ctx.Err() != nil || !slices.Contains(s.creds, c) {
			return
		}
		if loadErr != nil {
			slog.Warn("cannot reload MV device for verification", "error", loadErr)
			return
		}
		if result.status != StatusVerified && result.status != StatusRejected {
			return
		}
		if _, err := s.applyOutcomeLocked(c.ID, result); err != nil {
			slog.Warn("cannot save MV verification", "error", err)
		}
	}()
}

func (s *Store) Close() {
	s.mu.Lock()
	s.closed = true
	s.loaded = nil
	if s.stop != nil {
		s.stop()
	}
	s.mu.Unlock()
	s.workers.Wait()
}
