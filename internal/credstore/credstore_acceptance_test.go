package credstore_test

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/account"

	"amdl/internal/config"
	"amdl/internal/credstore"
)

type fakeVault struct {
	mu      sync.Mutex
	mode    credstore.ProtectionMode
	items   map[string][]byte
	getErr  error
	gets    int
	creates int
}

func newFakeVault(mode credstore.ProtectionMode) *fakeVault {
	return &fakeVault{mode: mode, items: map[string][]byte{}}
}

func (v *fakeVault) Mode() credstore.ProtectionMode { return v.mode }

func (v *fakeVault) Get(key string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.gets++
	if v.getErr != nil {
		return nil, v.getErr
	}
	b, ok := v.items[key]
	if !ok {
		return nil, credstore.ErrSecretNotFound
	}
	return append([]byte(nil), b...), nil
}

func (v *fakeVault) Create(key string, value []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.creates++
	if _, exists := v.items[key]; exists {
		return credstore.ErrAlreadyExists
	}
	v.items[key] = append([]byte(nil), value...)
	return nil
}

func (v *fakeVault) Delete(key string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.items, key)
	return nil
}

func TestCredstoreAcceptanceVaultLifecycleAndEnvelope(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	v := newFakeVault(credstore.ModeKeychainDataProtection)

	s1, err := credstore.Open(credstore.OpenOptions{StateDir: dir, Vault: v})
	if err != nil {
		t.Fatalf("Open(first boot): %v", err)
	}
	st1 := s1.Status()
	if !st1.Encrypted || st1.Mode != credstore.ModeKeychainDataProtection {
		t.Fatalf("Status = %+v, want encrypted macos_keychain_data_protection", st1)
	}
	if v.creates != 1 {
		t.Fatalf("vault creates = %d, want 1", v.creates)
	}

	plaintext := []byte(`{"dsid":"12345","passwordToken":"SECRET_PT"}`)
	sealed, err := s1.Codec().Seal(account.PurposeSession, plaintext)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if !account.IsEncryptedEnvelope(sealed) {
		t.Fatalf("sealed bytes missing $amdl_enc envelope: %s", string(sealed))
	}
	if strings.Contains(string(sealed), "SECRET_PT") {
		t.Fatal("sealed bytes leaked plaintext secret")
	}
	_ = s1.Close()

	// Reopening with the same vault reuses the existing KEK (no second Create) and opens cleanly.
	s2, err := credstore.Open(credstore.OpenOptions{StateDir: dir, Vault: v})
	if err != nil {
		t.Fatalf("Open(reopen): %v", err)
	}
	defer s2.Close()
	if v.creates != 1 {
		t.Fatalf("reopen unexpectedly created new KEK (creates=%d)", v.creates)
	}
	opened, err := s2.Codec().Open(account.PurposeSession, sealed)
	if err != nil {
		t.Fatalf("Open(matching key): %v", err)
	}
	if !bytes.Equal(opened, plaintext) {
		t.Fatalf("opened = %q, want %q", opened, plaintext)
	}
	// Plaintext passes through Open transparently for migration compatibility.
	plainOut, err := s2.Codec().Open(account.PurposeSession, plaintext)
	if err != nil || !bytes.Equal(plainOut, plaintext) {
		t.Fatalf("Open(plaintext) = %q, err=%v", plainOut, err)
	}
	// Purpose swap must be rejected as corrupt (AAD mismatch).
	if _, err := s2.Codec().Open(account.PurposeDevice, sealed); !errors.Is(err, account.ErrCredentialCorrupt) {
		t.Fatalf("Open(wrong purpose) err = %v, want ErrCredentialCorrupt", err)
	}
	// Tampering ciphertext under matching key -> ErrCredentialCorrupt.
	var env map[string]any
	_ = json.Unmarshal(sealed, &env)
	ctRaw, _ := base64.StdEncoding.DecodeString(env["ct"].(string))
	ctRaw[0] ^= 0xFF
	env["ct"] = base64.StdEncoding.EncodeToString(ctRaw)
	tampered, _ := json.Marshal(env)
	if _, err := s2.Codec().Open(account.PurposeSession, tampered); !errors.Is(err, account.ErrCredentialCorrupt) {
		t.Fatalf("Open(tampered) err = %v, want ErrCredentialCorrupt", err)
	}

	// Opening with a different KEK -> ErrCredentialLocked.
	vOther := newFakeVault(credstore.ModeKeychainDataProtection)
	sOther, err := credstore.Open(credstore.OpenOptions{StateDir: t.TempDir(), Vault: vOther})
	if err != nil {
		t.Fatalf("Open(other vault): %v", err)
	}
	defer sOther.Close()
	if _, err := sOther.Codec().Open(account.PurposeSession, sealed); !errors.Is(err, account.ErrCredentialLocked) {
		t.Fatalf("Open(wrong key) err = %v, want ErrCredentialLocked", err)
	}

	// ErrUnsupported vault degrades cleanly to file_0600 while refusing existing encrypted envelopes as locked.
	vUnsup := newFakeVault(credstore.ModeLinuxSecretService)
	vUnsup.getErr = errors.ErrUnsupported
	sDeg, err := credstore.Open(credstore.OpenOptions{StateDir: t.TempDir(), Vault: vUnsup})
	if err != nil {
		t.Fatalf("Open(unsupported vault): %v", err)
	}
	defer sDeg.Close()
	if sDeg.Status().Encrypted || sDeg.Status().Mode != credstore.ModeFile0600 || sDeg.Status().DegradedReason == "" {
		t.Fatalf("degraded Status = %+v, want file_0600 with reason", sDeg.Status())
	}
	if _, err := sDeg.Codec().Open(account.PurposeSession, sealed); !errors.Is(err, account.ErrCredentialLocked) {
		t.Fatalf("degraded codec Open(encrypted) err = %v, want ErrCredentialLocked", err)
	}
}

func TestCredstoreAcceptanceEnvKeyFileAndFailFast(t *testing.T) {
	t.Parallel()
	keyBytes := bytes.Repeat([]byte{0x42}, 32)
	keyDir := t.TempDir()
	keyPath := filepath.Join(keyDir, "kek.hex")
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(keyBytes)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Valid key file activates ModeEnvKey without touching OS vault.
	v := newFakeVault(credstore.ModeKeychainDataProtection)
	st, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Vault:    v,
		Env:      []string{"AMDL_CREDENTIALS_KEY_FILE=" + keyPath},
	})
	if err != nil {
		t.Fatalf("Open(valid key file): %v", err)
	}
	defer st.Close()
	if !st.Status().Encrypted || st.Status().Mode != credstore.ModeEnvKey {
		t.Fatalf("Status = %+v, want encrypted env_key", st.Status())
	}
	if v.gets != 0 || v.creates != 0 {
		t.Fatalf("OS vault was touched when AMDL_CREDENTIALS_KEY_FILE was configured: gets=%d creates=%d", v.gets, v.creates)
	}

	// Missing key file must fail fast (never fall back to plaintext or OS vault).
	if _, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Vault:    v,
		Env:      []string{"AMDL_CREDENTIALS_KEY_FILE=" + filepath.Join(keyDir, "does-not-exist")},
	}); err == nil {
		t.Fatal("Open(missing key file) succeeded, want fail-fast error")
	}

	// Invalid key length must fail fast.
	badKeyPath := filepath.Join(keyDir, "short.hex")
	_ = os.WriteFile(badKeyPath, []byte("deadbeef"), 0o600)
	if _, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Env:      []string{"AMDL_CREDENTIALS_KEY_FILE=" + badKeyPath},
	}); err == nil {
		t.Fatal("Open(short key file) succeeded, want fail-fast error")
	}

	// AMDL_CREDENTIAL_STORAGE=file explicitly disables vault.
	sFile, err := credstore.Open(credstore.OpenOptions{
		StateDir: t.TempDir(),
		Vault:    v,
		Env:      []string{"AMDL_CREDENTIAL_STORAGE=file"},
	})
	if err != nil {
		t.Fatalf("Open(storage=file): %v", err)
	}
	defer sFile.Close()
	if sFile.Status().Encrypted || sFile.Status().Mode != credstore.ModeFile0600 {
		t.Fatalf("Status(storage=file) = %+v, want file_0600", sFile.Status())
	}

	// Env vars must be registered in config.UnreadEnv with zero warnings.
	unknown := config.UnreadEnv([]string{
		"AMDL_CREDENTIALS_KEY_FILE=" + keyPath,
		"AMDL_CREDENTIALS_KEY=" + base64.StdEncoding.EncodeToString(keyBytes),
		"AMDL_CREDENTIAL_STORAGE=file",
	})
	if len(unknown) != 0 {
		t.Fatalf("UnreadEnv reported credential vars as unknown: %v", unknown)
	}
}

func TestCredstoreAcceptanceBundleZipAndRawFiles(t *testing.T) {
	t.Parallel()
	orig := amcore.AccountFiles{
		DeviceJSON:   []byte(`{"guid":"AABBCCDDEEFF","state":{"profile":1}}`),
		SessionJSON:  []byte(`{"dsid":"1001","passwordToken":"PT_ZIP"}`),
		IdentityJSON: []byte(`{"username":"alice@example.com"}`),
	}
	zipBytes, err := credstore.PackAccountBundle(orig)
	if err != nil {
		t.Fatalf("PackAccountBundle: %v", err)
	}
	got, err := credstore.UnpackAccountBundleZip(zipBytes)
	if err != nil {
		t.Fatalf("UnpackAccountBundleZip: %v", err)
	}
	if !bytes.Equal(got.DeviceJSON, orig.DeviceJSON) || !bytes.Equal(got.SessionJSON, orig.SessionJSON) || !bytes.Equal(got.IdentityJSON, orig.IdentityJSON) {
		t.Fatalf("roundtrip mismatch: got=%+v", got)
	}

	// Single nested folder with store.json alias must unpack cleanly.
	var nestedBuf bytes.Buffer
	zw := zip.NewWriter(&nestedBuf)
	for name, body := range map[string][]byte{
		"my-account/device.json": orig.DeviceJSON,
		"my-account/store.json":  orig.SessionJSON,
	} {
		w, _ := zw.Create(name)
		_, _ = w.Write(body)
	}
	_ = zw.Close()
	gotNested, err := credstore.UnpackAccountBundleZip(nestedBuf.Bytes())
	if err != nil {
		t.Fatalf("UnpackAccountBundleZip(nested store.json): %v", err)
	}
	if !bytes.Equal(gotNested.SessionJSON, orig.SessionJSON) {
		t.Fatalf("nested store.json mismatch")
	}

	// Raw multi-file paths must unpack cleanly.
	rawDir := t.TempDir()
	devPath := filepath.Join(rawDir, "device.json")
	sessPath := filepath.Join(rawDir, "session.json")
	_ = os.WriteFile(devPath, orig.DeviceJSON, 0o600)
	_ = os.WriteFile(sessPath, orig.SessionJSON, 0o600)
	gotRaw, err := credstore.UnpackAccountBundlePaths([]string{devPath, sessPath})
	if err != nil {
		t.Fatalf("UnpackAccountBundlePaths(raw): %v", err)
	}
	if !bytes.Equal(gotRaw.DeviceJSON, orig.DeviceJSON) || !bytes.Equal(gotRaw.SessionJSON, orig.SessionJSON) {
		t.Fatal("raw paths unpack mismatch")
	}

	// Zip Slip must be rejected.
	var slipBuf bytes.Buffer
	zwSlip := zip.NewWriter(&slipBuf)
	w, _ := zwSlip.Create("../device.json")
	_, _ = w.Write(orig.DeviceJSON)
	w2, _ := zwSlip.Create("session.json")
	_, _ = w2.Write(orig.SessionJSON)
	_ = zwSlip.Close()
	if _, err := credstore.UnpackAccountBundleZip(slipBuf.Bytes()); err == nil {
		t.Fatal("UnpackAccountBundleZip accepted Zip Slip traversal path")
	}
}
