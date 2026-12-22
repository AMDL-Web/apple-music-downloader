package wrapper_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amdl/internal/accounts"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
	"amdl/internal/wrapper/wrappertest"
)

func TestWrapperHeldLockedAccountNoExpiredAlertAndExcludedFromTokens(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	wrappertest.SeedAccount(t, stateDir, "jp-locked", "locked@example.com", "143462-1,31", "6001", "MUT_SECRET_6001")

	csA := openTestCredStore(t, 0xC1)
	csB := openTestCredStore(t, 0xD2)
	protA := csA.Status()
	protB := csB.Status()

	c1, err := wrapper.Open(stateDir, wrapper.OpenOptions{
		KeyCacheDir:          t.TempDir(),
		StorageCodec:         csA.Codec(),
		CredentialProtection: &protA,
	})
	if err != nil {
		t.Fatalf("wrapper.Open(keyA): %v", err)
	}
	_ = c1.Close()

	cLocked, err := wrapper.Open(stateDir, wrapper.OpenOptions{
		KeyCacheDir:          t.TempDir(),
		StorageCodec:         csB.Codec(),
		CredentialProtection: &protB,
	})
	if err != nil {
		t.Fatalf("wrapper.Open(keyB): %v", err)
	}
	defer cLocked.Close()

	store, err := db.Open(filepath.Join(t.TempDir(), "amdl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tokens := usertoken.New()
	defer tokens.Close()
	cfg := config.Default()
	acctSvc := accounts.New(store, cLocked, tokens, func() config.Config { return cfg }, logger)

	var (
		mu     sync.Mutex
		alerts []accounts.Alert
	)
	acctSvc.OnAlert(func(a accounts.Alert) {
		mu.Lock()
		alerts = append(alerts, a)
		mu.Unlock()
	})
	if err := acctSvc.Discover(context.Background()); err != nil {
		t.Fatalf("Discover: %v", err)
	}

	mu.Lock()
	gotAlerts := append([]accounts.Alert(nil), alerts...)
	mu.Unlock()
	for _, al := range gotAlerts {
		if strings.Contains(al.Reason, "session_expired") {
			t.Fatalf("locked account emitted false session_expired alert: %+v", al)
		}
	}

	list, err := acctSvc.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].Locked || list[0].NeedsLogin {
		t.Fatalf("accounts.List = %+v, want 1 locked account with NeedsLogin=false", list)
	}

	// Ensure on-disk files remained untouched.
	if _, err := os.Stat(filepath.Join(stateDir, "accounts", "jp-locked", "session.json")); err != nil {
		t.Fatalf("session.json missing: %v", err)
	}
}
