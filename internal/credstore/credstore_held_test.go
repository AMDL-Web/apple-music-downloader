package credstore_test

import (
	"archive/zip"
	"bytes"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/account"

	"amdl/internal/credstore"
)

func TestCredstoreHeldConcurrentFirstBootKEKCreation(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	v := newFakeVault(credstore.ModeWindowsCredManager)

	const workers = 8
	stores := make([]*credstore.Store, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			stores[i], errs[i] = credstore.Open(credstore.OpenOptions{
				StateDir: stateDir,
				Vault:    v,
			})
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d Open: %v", i, err)
		}
		defer stores[i].Close()
		if !stores[i].Status().Encrypted {
			t.Fatalf("worker %d not encrypted: %+v", i, stores[i].Status())
		}
	}

	plain := []byte(`{"dsid":"9001","passwordToken":"PT_CONC"}`)
	sealed, err := stores[0].Codec().Seal(account.PurposeSession, plain)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	for i := 1; i < workers; i++ {
		got, err := stores[i].Codec().Open(account.PurposeSession, sealed)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("worker %d could not open worker 0 ciphertext (KEK divergence): err=%v", i, err)
		}
	}
}

func TestCredstoreHeldVaultErrorsNeverClobberOrCreateNewKEK(t *testing.T) {
	t.Parallel()
	// Pre-create a valid sealed envelope under a real store.
	vRef := newFakeVault(credstore.ModeKeychainDataProtection)
	sRef, err := credstore.Open(credstore.OpenOptions{StateDir: t.TempDir(), Vault: vRef})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sRef.Codec().Seal(account.PurposeSession, []byte(`{"dsid":"1"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = sRef.Close()

	cases := []struct {
		name      string
		getErr    error
		badSecret []byte
	}{
		{"canceled", credstore.ErrSecretCanceled, nil},
		{"invalidated", credstore.ErrSecretInvalidated, nil},
		{"transient", errors.New("dbus timeout"), nil},
		{"short_16b", nil, bytes.Repeat([]byte{0x01}, 16)},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := newFakeVault(credstore.ModeLinuxSecretService)
			v.getErr = tc.getErr
			if tc.badSecret != nil {
				v.items[credstore.DefaultKeyName] = tc.badSecret
			}
			st, err := credstore.Open(credstore.OpenOptions{StateDir: t.TempDir(), Vault: v})
			if err != nil {
				t.Fatalf("Open(%s): %v", tc.name, err)
			}
			defer st.Close()
			if v.creates != 0 {
				t.Fatalf("Open(%s) called Vault.Create (%d times) instead of preserving vault state", tc.name, v.creates)
			}
			if st.Status().Encrypted || st.Status().Mode != credstore.ModeFile0600 || st.Status().DegradedReason == "" {
				t.Fatalf("Status(%s) = %+v, want degraded file_0600", tc.name, st.Status())
			}
			if _, err := st.Codec().Open(account.PurposeSession, sealed); !errors.Is(err, account.ErrCredentialLocked) {
				t.Fatalf("Open(encrypted) under %s err = %v, want ErrCredentialLocked", tc.name, err)
			}
		})
	}
}

func TestCredstoreHeldExplicitEnvFailFastConflictsAndLoosePermWarn(t *testing.T) {
	t.Parallel()
	// Pre-populate a healthy OS vault; explicit broken key file MUST still fail fast.
	v := newFakeVault(credstore.ModeKeychainDataProtection)
	_ = v.Create(credstore.DefaultKeyName, bytes.Repeat([]byte{0x11}, 32))

	if _, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Vault:    v,
		Env:      []string{"AMDL_CREDENTIALS_KEY_FILE=/nonexistent/path/kek"},
	}); err == nil {
		t.Fatal("missing explicit key file fell back to OS vault")
	}

	// Conflicting env vars must fail fast.
	keyHex := hex.EncodeToString(bytes.Repeat([]byte{0x22}, 32))
	keyPath := filepath.Join(t.TempDir(), "loose.hex")
	if err := os.WriteFile(keyPath, []byte(keyHex), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Env: []string{
			"AMDL_CREDENTIALS_KEY_FILE=" + keyPath,
			"AMDL_CREDENTIALS_KEY=" + keyHex,
		},
	}); err == nil {
		t.Fatal("conflicting KEY_FILE and KEY succeeded, want error")
	}
	if _, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Env: []string{
			"AMDL_CREDENTIAL_STORAGE=file",
			"AMDL_CREDENTIALS_KEY=" + keyHex,
		},
	}); err == nil {
		t.Fatal("conflicting STORAGE=file and KEY succeeded, want error")
	}

	// Loose 0644 permission on key file succeeds AND logs a warning on Unix.
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	st, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Env:      []string{"AMDL_CREDENTIALS_KEY_FILE=" + keyPath},
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("Open(0644 key file): %v", err)
	}
	defer st.Close()
	if runtime.GOOS != "windows" && !strings.Contains(strings.ToLower(logBuf.String()), "perm") && !strings.Contains(logBuf.String(), "0600") {
		t.Fatalf("expected loose-permission warning log, got: %q", logBuf.String())
	}
}

func TestCredstoreHeldBundleAdversarialZipCases(t *testing.T) {
	t.Parallel()
	validDev := []byte(`{"guid":"AABBCCDDEEFF"}`)
	validSess := []byte(`{"dsid":"1001","passwordToken":"PT"}`)

	t.Run("zip_bomb_decompressed_limit", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w1, _ := zw.Create("device.json")
		_, _ = w1.Write(bytes.Repeat([]byte{' '}, credstore.MaxBundleFileBytes+1024))
		w2, _ := zw.Create("session.json")
		_, _ = w2.Write(validSess)
		_ = zw.Close()
		if _, err := credstore.UnpackAccountBundleZip(buf.Bytes()); err == nil {
			t.Fatal("accepted oversized decompressed entry")
		}
	})

	t.Run("duplicate_logical_filename", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, p := range []string{"a/device.json", "b/device.json", "a/session.json"} {
			w, _ := zw.Create(p)
			_, _ = w.Write(validDev)
		}
		_ = zw.Close()
		if _, err := credstore.UnpackAccountBundleZip(buf.Bytes()); err == nil {
			t.Fatal("accepted duplicate device.json entries")
		}
	})

	t.Run("ambiguous_session_and_store_json", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, body := range map[string][]byte{
			"device.json":  validDev,
			"session.json": validSess,
			"store.json":   validSess,
		} {
			w, _ := zw.Create(name)
			_, _ = w.Write(body)
		}
		_ = zw.Close()
		if _, err := credstore.UnpackAccountBundleZip(buf.Bytes()); err == nil {
			t.Fatal("accepted ambiguous ZIP containing both session.json and store.json")
		}
	})

	t.Run("symlink_entry_rejected", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		hdr := &zip.FileHeader{Name: "device.json"}
		hdr.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(hdr)
		_, _ = w.Write([]byte("/etc/passwd"))
		w2, _ := zw.Create("session.json")
		_, _ = w2.Write(validSess)
		_ = zw.Close()
		if _, err := credstore.UnpackAccountBundleZip(buf.Bytes()); err == nil {
			t.Fatal("accepted symlink entry inside ZIP")
		}
	})

	t.Run("too_many_entries_rejected", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w1, _ := zw.Create("device.json")
		_, _ = w1.Write(validDev)
		w2, _ := zw.Create("session.json")
		_, _ = w2.Write(validSess)
		for i := 0; i < credstore.MaxBundleEntries; i++ {
			w, _ := zw.Create("extra" + string(rune('a'+i)) + ".txt")
			_, _ = w.Write([]byte("x"))
		}
		_ = zw.Close()
		if _, err := credstore.UnpackAccountBundleZip(buf.Bytes()); err == nil {
			t.Fatal("accepted ZIP exceeding MaxBundleEntries")
		}
	})
}
