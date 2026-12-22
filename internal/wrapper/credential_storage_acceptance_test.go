package wrapper_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/account"

	"amdl/internal/credstore"
	"amdl/internal/wrapper"
	"amdl/internal/wrapper/wrappertest"
)

func openTestCredStore(t *testing.T, keyByte byte) *credstore.Store {
	t.Helper()
	keyPath := filepath.Join(t.TempDir(), "kek.hex")
	key := bytes.Repeat([]byte{keyByte}, 32)
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(key)), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Env:      []string{"AMDL_CREDENTIALS_KEY_FILE=" + keyPath},
	})
	if err != nil {
		t.Fatalf("credstore.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestWrapperAcceptanceCredentialProtectionLockedAndExportImport(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	wrappertest.SeedAccount(t, stateDir, "jp-acct", "alice@example.com", "143462-1,31", "5001", "MUT_5001")

	csA := openTestCredStore(t, 0xA1)
	csB := openTestCredStore(t, 0xB2)
	protA := csA.Status()
	protB := csB.Status()

	// Open with key A -> migrates plaintext account and reports protection status.
	c1, err := wrapper.Open(stateDir, wrapper.OpenOptions{
		KeyCacheDir:          t.TempDir(),
		StorageCodec:         csA.Codec(),
		CredentialProtection: &protA,
	})
	if err != nil {
		t.Fatalf("wrapper.Open(keyA): %v", err)
	}
	st1, err := c1.Status(t.Context())
	if err != nil {
		t.Fatalf("Status(keyA): %v", err)
	}
	if st1.CredentialProtection == nil || !st1.CredentialProtection.Encrypted || st1.CredentialProtection.Mode != credstore.ModeEnvKey {
		t.Fatalf("CredentialProtection = %+v, want encrypted env_key", st1.CredentialProtection)
	}
	if !st1.LoggedIn || len(st1.Instances) != 1 || st1.Instances[0].Locked || !st1.Instances[0].Ready {
		t.Fatalf("Status(keyA) = %+v, want 1 ready unlocked instance", st1)
	}

	// Verify disk files are sealed.
	acctDir := filepath.Join(stateDir, "accounts", "jp-acct")
	if raw, err := os.ReadFile(filepath.Join(acctDir, "session.json")); err != nil || !account.IsEncryptedEnvelope(raw) {
		t.Fatalf("session.json not encrypted on disk: err=%v", err)
	}

	// Export plaintext files from unlocked account.
	exported, err := c1.ExportAccountFiles("jp-acct")
	if err != nil {
		t.Fatalf("ExportAccountFiles: %v", err)
	}
	if account.IsEncryptedEnvelope(exported.DeviceJSON) || account.IsEncryptedEnvelope(exported.SessionJSON) {
		t.Fatal("ExportAccountFiles returned ciphertext instead of plaintext")
	}
	_ = c1.Close()

	// Reopen with wrong key B -> account must be Locked (NOT NeedsLogin, NOT LoggedIn).
	cLocked, err := wrapper.Open(stateDir, wrapper.OpenOptions{
		KeyCacheDir:          t.TempDir(),
		StorageCodec:         csB.Codec(),
		CredentialProtection: &protB,
	})
	if err != nil {
		t.Fatalf("wrapper.Open(keyB): %v", err)
	}
	stLocked, err := cLocked.Status(t.Context())
	if err != nil {
		t.Fatalf("Status(keyB): %v", err)
	}
	if stLocked.LoggedIn {
		t.Fatal("Status.LoggedIn = true when only account is locked, want false")
	}
	if len(stLocked.Instances) != 1 || !stLocked.Instances[0].Locked || stLocked.Instances[0].NeedsLogin || stLocked.Instances[0].Ready {
		t.Fatalf("locked instance = %+v, want Locked=true NeedsLogin=false Ready=false", stLocked.Instances)
	}
	if _, err := cLocked.ExportAccountFiles("jp-acct"); !errors.Is(err, wrapper.ErrCredentialLocked) {
		t.Fatalf("ExportAccountFiles(locked) err = %v, want ErrCredentialLocked", err)
	}
	if err := cLocked.ResetLockedAccount("jp-acct"); err != nil {
		t.Fatalf("ResetLockedAccount: %v", err)
	}
	stAfterReset, err := cLocked.Status(t.Context())
	if err != nil || len(stAfterReset.Instances) != 0 {
		t.Fatalf("Status after ResetLockedAccount = %+v, err=%v", stAfterReset, err)
	}

	// Import exported bundle into cLocked (under key B) -> seals under key B and hot-loads.
	imported, err := cLocked.ImportAccountFiles(t.Context(), exported, false)
	if err != nil {
		t.Fatalf("ImportAccountFiles: %v", err)
	}
	if imported.DSID != "5001" || !imported.Ready || imported.Locked {
		t.Fatalf("imported AccountInfo = %+v", imported)
	}
	if _, err := cLocked.ImportAccountFiles(t.Context(), exported, false); !errors.Is(err, wrapper.ErrAccountExists) {
		t.Fatalf("duplicate ImportAccountFiles(overwrite=false) err = %v, want ErrAccountExists", err)
	}
	if _, err := cLocked.ImportAccountFiles(t.Context(), exported, true); err != nil {
		t.Fatalf("duplicate ImportAccountFiles(overwrite=true): %v", err)
	}
	_ = cLocked.Close()
}
