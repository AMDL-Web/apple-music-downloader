package applelibrary

import (
	"context"
	"log/slog"
	"testing"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
)

func TestLateRefreshCannotRestoreDeletedOrDisabledEngines(t *testing.T) {
	t.Parallel()
	kept := domain.Account{ID: "kept", Enabled: true, AppleLibrary: true, State: domain.AccountActive}
	removed := domain.Account{ID: "removed", Enabled: true, AppleLibrary: true, State: domain.AccountActive}
	disabled := kept
	disabled.Enabled = false

	// The earlier list is already read when an account change publishes a
	// newer snapshot. Resume that read only after the change has landed.
	started, release := make(chan struct{}), make(chan struct{})
	list := accountsFunc(func(context.Context) ([]domain.Account, error) {
		select {
		case <-started:
			return []domain.Account{disabled}, nil
		default:
			close(started)
			<-release
			return []domain.Account{kept, removed}, nil
		}
	})
	set := NewSet(config.NewStore(config.Default()), usertoken.New(), nil, nil, list, slog.Default())
	done := make(chan struct{})
	go func() {
		defer close(done)
		set.Refresh(t.Context())
	}()
	<-started
	set.Refresh(t.Context())
	close(release)
	<-done
	if set.engines["removed"] != nil {
		t.Error("stale account list recreated a deleted engine")
	}
	if e := set.engines["kept"]; e == nil || e.isEnabled() {
		t.Error("stale account list re-enabled sync")
	}
}
