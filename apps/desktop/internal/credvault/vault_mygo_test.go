//go:build !darwin && !js

package credvault

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/apptest"

	"amdl/internal/credstore"
)

// TestMain installs MyGo's in-memory fake desktop backend so every
// mygo.Secrets call stays isolated in process memory and never touches
// the host OS keyring or credential manager.
func TestMain(m *testing.M) {
	os.Exit(apptest.Run(m))
}

func TestNewVaultBindsCurrentServiceNameAndPlatformMode(t *testing.T) {
	wantMode := credstore.ModeLinuxSecretService
	if runtime.GOOS == "windows" {
		wantMode = credstore.ModeWindowsCredManager
	}

	t.Setenv("MYGO_ENV", "")
	devVault := New()
	if devVault == nil {
		t.Fatal("New() returned nil")
	}
	if got := devVault.Mode(); got != wantMode {
		t.Fatalf("Mode() = %q, want %q", got, wantMode)
	}
	scoped, ok := devVault.(credstore.VaultScopeProvider)
	if !ok {
		t.Fatalf("New() (%T) does not implement credstore.VaultScopeProvider", devVault)
	}
	if got := scoped.Scope(); got != devService {
		t.Fatalf("Scope() in dev = %q, want %q", got, devService)
	}

	t.Setenv("MYGO_ENV", "production")
	prodVault := New()
	if got := prodVault.(credstore.VaultScopeProvider).Scope(); got != releaseService {
		t.Fatalf("Scope() in production = %q, want %q", got, releaseService)
	}
}

func TestMyGoVaultLifecycleAndNoOverwrite(t *testing.T) {
	t.Parallel()
	v := &mygoVault{service: "credvault-test-" + t.Name()}
	const key = "credential-master-key-v1"
	t.Cleanup(func() { _ = v.Delete(key) })

	if _, err := v.Get(key); !errors.Is(err, credstore.ErrSecretNotFound) {
		t.Fatalf("Get missing key = %v, want credstore.ErrSecretNotFound", err)
	}

	// Binary KEK containing NUL and high bytes must survive verbatim.
	kek := make([]byte, 32)
	for i := range kek {
		kek[i] = byte(i * 8)
	}
	kek[0] = 0x00
	kek[31] = 0xff

	if err := v.Create(key, kek); err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	got, err := v.Get(key)
	if err != nil {
		t.Fatalf("Get after Create failed: %v", err)
	}
	if !bytes.Equal(got, kek) {
		t.Fatalf("Get returned %x, want %x", got, kek)
	}

	// Second Create must fail with ErrAlreadyExists without overwriting the KEK.
	replacement := bytes.Repeat([]byte{0xaa}, 32)
	if err := v.Create(key, replacement); !errors.Is(err, credstore.ErrAlreadyExists) {
		t.Fatalf("duplicate Create = %v, want credstore.ErrAlreadyExists", err)
	}
	stillThere, err := v.Get(key)
	if err != nil {
		t.Fatalf("Get after rejected Create failed: %v", err)
	}
	if !bytes.Equal(stillThere, kek) {
		t.Fatalf("duplicate Create overwrote secret: got %x, want %x", stillThere, kek)
	}

	// Delete removes the key, and deleting an already-missing key is idempotent.
	if err := v.Delete(key); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := v.Get(key); !errors.Is(err, credstore.ErrSecretNotFound) {
		t.Fatalf("Get after Delete = %v, want credstore.ErrSecretNotFound", err)
	}
	if err := v.Delete(key); err != nil {
		t.Fatalf("second Delete failed: %v", err)
	}
}

func TestMyGoVaultNamespaceIsolation(t *testing.T) {
	t.Parallel()
	va := &mygoVault{service: "credvault-iso-a-" + t.Name()}
	vb := &mygoVault{service: "credvault-iso-b-" + t.Name()}
	const key = "shared-key"
	t.Cleanup(func() {
		_ = va.Delete(key)
		_ = vb.Delete(key)
	})

	if err := va.Create(key, []byte("secret-a")); err != nil {
		t.Fatalf("va.Create: %v", err)
	}
	if _, err := vb.Get(key); !errors.Is(err, credstore.ErrSecretNotFound) {
		t.Fatalf("vb.Get saw va's key: %v", err)
	}
	if err := vb.Create(key, []byte("secret-b")); err != nil {
		t.Fatalf("vb.Create: %v", err)
	}
	if err := vb.Delete(key); err != nil {
		t.Fatalf("vb.Delete: %v", err)
	}
	got, err := va.Get(key)
	if err != nil || string(got) != "secret-a" {
		t.Fatalf("va.Get after vb.Delete = (%q, %v), want (%q, nil)", got, err, "secret-a")
	}
}

func TestMyGoVaultValidationAndErrorPropagation(t *testing.T) {
	t.Parallel()
	v := &mygoVault{service: "credvault-err-" + t.Name()}

	for _, badKey := range []string{"", "bad\x00key"} {
		if _, err := v.Get(badKey); err == nil || errors.Is(err, credstore.ErrSecretNotFound) {
			t.Errorf("Get(%q) = %v, want validation error (not ErrSecretNotFound)", badKey, err)
		}
		if err := v.Create(badKey, []byte("val")); err == nil || errors.Is(err, credstore.ErrAlreadyExists) {
			t.Errorf("Create(%q) = %v, want validation error", badKey, err)
		}
		// Delete must only swallow ErrSecretNotFound, not invalid-key errors.
		if err := v.Delete(badKey); err == nil {
			t.Errorf("Delete(%q) = nil, want validation error", badKey)
		}
	}

	// Oversized secret passes Get (ErrSecretNotFound) and fails on Set; key stays absent.
	const oversizeKey = "oversize-key"
	t.Cleanup(func() { _ = v.Delete(oversizeKey) })
	oversize := make([]byte, mygo.MaxSecretSize+1)
	if err := v.Create(oversizeKey, oversize); err == nil {
		t.Fatalf("Create with %d bytes succeeded, want error", len(oversize))
	}
	if _, err := v.Get(oversizeKey); !errors.Is(err, credstore.ErrSecretNotFound) {
		t.Fatalf("Get after rejected oversize Create = %v, want ErrSecretNotFound", err)
	}
}

func TestMapMyGoSecretErr(t *testing.T) {
	t.Parallel()
	custom := errors.New("backend locked")
	cases := []struct {
		name string
		in   error
		want error
	}{
		{name: "nil", in: nil, want: nil},
		{name: "not_found", in: mygo.ErrSecretNotFound, want: credstore.ErrSecretNotFound},
		{name: "not_found_wrapped", in: fmt.Errorf("wrap: %w", mygo.ErrSecretNotFound), want: credstore.ErrSecretNotFound},
		{name: "canceled", in: mygo.ErrSecretCanceled, want: credstore.ErrSecretCanceled},
		{name: "canceled_wrapped", in: fmt.Errorf("wrap: %w", mygo.ErrSecretCanceled), want: credstore.ErrSecretCanceled},
		{name: "invalidated", in: mygo.ErrSecretInvalidated, want: credstore.ErrSecretInvalidated},
		{name: "invalidated_wrapped", in: fmt.Errorf("wrap: %w", mygo.ErrSecretInvalidated), want: credstore.ErrSecretInvalidated},
		{name: "unsupported_passthrough", in: errors.ErrUnsupported, want: errors.ErrUnsupported},
		{name: "custom_passthrough", in: custom, want: custom},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := mapMyGoSecretErr(tc.in)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("mapMyGoSecretErr(nil) = %v, want nil", got)
				}
				return
			}
			if !errors.Is(got, tc.want) {
				t.Fatalf("mapMyGoSecretErr(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestMyGoVaultIntegratesWithCredstoreOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	v := &mygoVault{service: "credvault-credstore-" + t.Name()}
	const keyName = "test-kek-v1"
	t.Cleanup(func() { _ = v.Delete(keyName) })

	store1, err := credstore.Open(credstore.OpenOptions{
		StateDir: dir,
		Vault:    v,
		KeyName:  keyName,
		Env:      []string{},
	})
	if err != nil {
		t.Fatalf("first credstore.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = store1.Close() })

	status := store1.Status()
	if !status.Encrypted || status.Mode != v.Mode() {
		t.Fatalf("Status() = %+v, want Encrypted=true Mode=%q", status, v.Mode())
	}

	plaintext := []byte(`{"media_user_token":"secret-token"}`)
	sealed, err := store1.Codec().Seal("session.json", plaintext)
	if err != nil {
		t.Fatalf("Seal failed: %v", err)
	}
	if bytes.Contains(sealed, []byte("secret-token")) {
		t.Fatal("sealed payload leaked plaintext token")
	}

	// Reopening against the same vault must reuse the persisted KEK and decrypt.
	store2, err := credstore.Open(credstore.OpenOptions{
		StateDir: dir,
		Vault:    v,
		KeyName:  keyName,
		Env:      []string{},
	})
	if err != nil {
		t.Fatalf("second credstore.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })

	opened, err := store2.Codec().Open("session.json", sealed)
	if err != nil {
		t.Fatalf("Open with reopened store failed: %v", err)
	}
	if !bytes.Equal(opened, plaintext) {
		t.Fatalf("Open returned %q, want %q", opened, plaintext)
	}
}

func TestMyGoVaultConcurrentAccess(t *testing.T) {
	t.Parallel()
	v := &mygoVault{service: "credvault-race-" + t.Name()}

	const workers = 8
	var wg sync.WaitGroup
	for i := range workers {
		key := fmt.Sprintf("worker-%d", i)
		val := []byte(fmt.Sprintf("value-%d", i))
		t.Cleanup(func() { _ = v.Delete(key) })
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				if err := v.Create(key, val); err != nil {
					t.Errorf("Create(%q): %v", key, err)
					return
				}
				got, err := v.Get(key)
				if err != nil || !bytes.Equal(got, val) {
					t.Errorf("Get(%q) = (%q, %v), want (%q, nil)", key, got, err, val)
					return
				}
				if err := v.Delete(key); err != nil {
					t.Errorf("Delete(%q): %v", key, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
