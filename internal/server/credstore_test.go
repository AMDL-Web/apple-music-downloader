package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/credstore"
	"amdl/internal/wrapper"
	"amdl/internal/wrapper/wrappertest"
)

type memVault struct {
	mu    sync.Mutex
	mode  credstore.ProtectionMode
	items map[string][]byte
}

func (v *memVault) Mode() credstore.ProtectionMode { return v.mode }
func (v *memVault) Get(k string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	b, ok := v.items[k]
	if !ok {
		return nil, credstore.ErrSecretNotFound
	}
	return append([]byte(nil), b...), nil
}
func (v *memVault) Create(k string, val []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, ok := v.items[k]; ok {
		return credstore.ErrAlreadyExists
	}
	v.items[k] = append([]byte(nil), val...)
	return nil
}
func (v *memVault) Delete(k string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.items, k)
	return nil
}

func TestRunFailsFastOnInvalidCredentialsKeyFile(t *testing.T) {
	// Not t.Parallel(): mutates process env via t.Setenv.
	t.Setenv("AMDL_CREDENTIALS_KEY_FILE", filepath.Join(t.TempDir(), "missing.key"))

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	err := Run(ctx, Options{
		DatabasePath: filepath.Join(t.TempDir(), "amdl.db"),
		AccountsDir:  filepath.Join(t.TempDir(), "accounts"),
		InProcOnly:   true,
		LogOutput:    io.Discard,
		OnHandler:    func(http.Handler) {},
	})
	if err == nil {
		t.Fatal("Run succeeded with missing AMDL_CREDENTIALS_KEY_FILE, want fail-fast error")
	}
}

func TestRunLocalLibraryCredentialExportImportAndReset(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	accountsDir := filepath.Join(dir, "accounts")
	wrappertest.SeedAccount(t, accountsDir, "jp-acct", "alice@example.com", "143462-1,31", "5001", "MUT_5001")

	vaultA := &memVault{mode: credstore.ModeLinuxSecretService, items: map[string][]byte{}}
	vaultB := &memVault{mode: credstore.ModeLinuxSecretService, items: map[string][]byte{}}

	startServer := func(v credstore.Vault) (http.Handler, LocalLibrary, func()) {
		ctx, cancel := context.WithCancel(t.Context())
		handlerCh := make(chan http.Handler, 1)
		libCh := make(chan LocalLibrary, 1)
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, Options{
				DatabasePath:    filepath.Join(dir, "amdl.db"),
				AccountsDir:     accountsDir,
				CredentialVault: v,
				InProcOnly:      true,
				LogOutput:       io.Discard,
				OnHandler: func(h http.Handler) {
					if h != nil {
						select {
						case handlerCh <- h:
						default:
						}
					}
				},
				AttachLocal: func(lib LocalLibrary) func() {
					libCh <- lib
					return func() {}
				},
			})
		}()
		var h http.Handler
		var lib LocalLibrary
		select {
		case h = <-handlerCh:
		case err := <-done:
			cancel()
			t.Fatalf("server exited before ready: %v", err)
		case <-time.After(10 * time.Second):
			cancel()
			t.Fatal("timed out waiting for handler")
		}
		select {
		case lib = <-libCh:
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatal("timed out waiting for LocalLibrary")
		}
		stop := func() {
			cancel()
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Fatalf("server shutdown error: %v", err)
			}
		}
		return h, lib, stop
	}

	// 1. Start with vaultA -> wrapper/status reports encrypted protection and ExportAccountFiles works.
	h1, lib1, stop1 := startServer(vaultA)
	rec := httptest.NewRecorder()
	h1.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/wrapper/status", nil))
	if rec.Code != http.StatusOK {
		stop1()
		t.Fatalf("GET /api/v1/wrapper/status = %d: %s", rec.Code, rec.Body.String())
	}
	var wst client.WrapperStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &wst); err != nil {
		stop1()
		t.Fatal(err)
	}
	if wst.CredentialProtection == nil || !wst.CredentialProtection.Encrypted || wst.CredentialProtection.Mode != string(credstore.ModeLinuxSecretService) {
		stop1()
		t.Fatalf("CredentialProtection = %+v, want encrypted linux_secret_service", wst.CredentialProtection)
	}
	exported, err := lib1.ExportAccountFiles("jp-acct")
	if err != nil {
		stop1()
		t.Fatalf("ExportAccountFiles: %v", err)
	}
	if len(bytes.TrimSpace(exported.DeviceJSON)) == 0 || len(bytes.TrimSpace(exported.SessionJSON)) == 0 {
		stop1()
		t.Fatal("ExportAccountFiles returned empty files")
	}
	stop1()

	// 2. Restart with vaultB (different KEK) -> account is locked, ResetLockedAccount clears it, ImportAccountFiles restores it.
	h2, lib2, stop2 := startServer(vaultB)
	defer stop2()

	if _, err := lib2.ExportAccountFiles("jp-acct"); !errors.Is(err, wrapper.ErrCredentialLocked) {
		t.Fatalf("ExportAccountFiles(locked) err = %v, want ErrCredentialLocked", err)
	}
	if err := lib2.ResetLockedAccount(t.Context(), "jp-acct"); err != nil {
		t.Fatalf("ResetLockedAccount: %v", err)
	}
	info, err := lib2.ImportAccountFiles(t.Context(), exported, false)
	if err != nil {
		t.Fatalf("ImportAccountFiles: %v", err)
	}
	if info.DSID != "5001" || info.Locked || !info.Ready {
		t.Fatalf("imported info = %+v", info)
	}

	// Synchronous discovery must have immediately exposed the imported account over /api/v1/accounts.
	recAcct := httptest.NewRecorder()
	h2.ServeHTTP(recAcct, httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil))
	if recAcct.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/accounts = %d: %s", recAcct.Code, recAcct.Body.String())
	}
	var al client.AccountList
	if err := json.Unmarshal(recAcct.Body.Bytes(), &al); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, a := range al.Accounts {
		if a.ID == info.ID && a.State == client.AccountActive && !a.Locked {
			found = true
		}
	}
	if !found {
		t.Fatalf("imported account %q not immediately active & unlocked in GET /api/v1/accounts: %+v", info.ID, al.Accounts)
	}
}
