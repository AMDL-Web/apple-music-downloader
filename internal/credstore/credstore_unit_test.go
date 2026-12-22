package credstore

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/account"
)

type stubVault struct {
	mu        sync.Mutex
	mode      ProtectionMode
	items     map[string][]byte
	getFn     func(key string) ([]byte, error)
	createFn  func(key string, value []byte) error
	gets      int
	creates   int
	deletes   int
}

func newStubVault(mode ProtectionMode) *stubVault {
	return &stubVault{mode: mode, items: map[string][]byte{}}
}

func (v *stubVault) Mode() ProtectionMode { return v.mode }

func (v *stubVault) Get(key string) ([]byte, error) {
	v.mu.Lock()
	v.gets++
	fn := v.getFn
	b, ok := v.items[key]
	v.mu.Unlock()
	if fn != nil {
		return fn(key)
	}
	if !ok {
		return nil, ErrSecretNotFound
	}
	return append([]byte(nil), b...), nil
}

func (v *stubVault) Create(key string, value []byte) error {
	v.mu.Lock()
	v.creates++
	fn := v.createFn
	if fn == nil {
		if _, exists := v.items[key]; exists {
			v.mu.Unlock()
			return ErrAlreadyExists
		}
		v.items[key] = append([]byte(nil), value...)
	}
	v.mu.Unlock()
	if fn != nil {
		return fn(key, value)
	}
	return nil
}

func (v *stubVault) Delete(key string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.deletes++
	delete(v.items, key)
	return nil
}

func TestEnvelopeEdgeCasesAndCloseWipe(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0x5A}, 32)
	s, err := Open(OpenOptions{
		StateDir: t.TempDir(),
		Env:      []string{"AMDL_CREDENTIALS_KEY=" + hex.EncodeToString(key)},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	plain := []byte(`{"dsid":"42"}`)
	sealed1, err := s.Codec().Seal(account.PurposeSession, plain)
	if err != nil {
		t.Fatalf("Seal 1: %v", err)
	}
	sealed2, err := s.Codec().Seal(account.PurposeSession, plain)
	if err != nil {
		t.Fatalf("Seal 2: %v", err)
	}
	if bytes.Equal(sealed1, sealed2) {
		t.Fatal("two Seal calls produced identical ciphertext (nonce reuse)")
	}

	var env1 aeadEnvelope
	if err := json.Unmarshal(sealed1, &env1); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if env1.Version == nil || *env1.Version != 1 || env1.Alg != "aes-256-gcm" || env1.Kid != deriveKID(key) {
		t.Fatalf("unexpected envelope header: %+v", env1)
	}

	for name, bad := range map[string][]byte{
		"unknown version": []byte(`{"$amdl_enc":2,"alg":"aes-256-gcm","kid":"0123456789abcdef","nonce":"AAAAAAAAAAAAAAAA","ct":"AAAAAAAAAAAAAAAAAAAAAA=="}`),
		"bad alg":         []byte(`{"$amdl_enc":1,"alg":"chacha20","kid":"0123456789abcdef","nonce":"AAAAAAAAAAAAAAAA","ct":"AAAAAAAAAAAAAAAAAAAAAA=="}`),
		"missing kid":     []byte(`{"$amdl_enc":1,"alg":"aes-256-gcm","kid":"","nonce":"AAAAAAAAAAAAAAAA","ct":"AAAAAAAAAAAAAAAAAAAAAA=="}`),
		"short nonce":     []byte(`{"$amdl_enc":1,"alg":"aes-256-gcm","kid":"0123456789abcdef","nonce":"AAAA","ct":"AAAAAAAAAAAAAAAAAAAAAA=="}`),
		"short ct":        []byte(`{"$amdl_enc":1,"alg":"aes-256-gcm","kid":"0123456789abcdef","nonce":"AAAAAAAAAAAAAAAA","ct":"AAAA"}`),
		"string version":  []byte(`{"$amdl_enc":"1","alg":"aes-256-gcm","kid":"0123456789abcdef","nonce":"AAAAAAAAAAAAAAAA","ct":"AAAAAAAAAAAAAAAAAAAAAA=="}`),
	} {
		if _, err := s.Codec().Open(account.PurposeSession, bad); !errors.Is(err, account.ErrCredentialCorrupt) {
			t.Errorf("%s: Open err = %v, want ErrCredentialCorrupt", name, err)
		}
	}

	// Verify Close wipes KEK slice in-place and locks further Open/Seal calls.
	kekRef := s.kek
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for i, b := range kekRef {
		if b != 0 {
			t.Fatalf("Close did not wipe KEK byte %d (got 0x%02x)", i, b)
		}
	}
	if _, err := s.Codec().Open(account.PurposeSession, sealed1); !errors.Is(err, account.ErrCredentialLocked) {
		t.Fatalf("Open after Close err = %v, want ErrCredentialLocked", err)
	}
	if _, err := s.Codec().Seal(account.PurposeSession, plain); !errors.Is(err, account.ErrCredentialLocked) {
		t.Fatalf("Seal after Close err = %v, want ErrCredentialLocked", err)
	}
}

func TestEnvKeyFormatsConflictsAndPermWarning(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0x33}, 32)

	// 1. Raw 32-byte key file + base64 key file + base64 env key.
	rawPath := filepath.Join(t.TempDir(), "raw.key")
	if err := os.WriteFile(rawPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	sRaw, err := Open(OpenOptions{StateDir: t.TempDir(), Env: []string{"AMDL_CREDENTIALS_KEY_FILE=" + rawPath}})
	if err != nil {
		t.Fatalf("Open(raw 32B file): %v", err)
	}
	defer sRaw.Close()

	b64Path := filepath.Join(t.TempDir(), "b64.key")
	if err := os.WriteFile(b64Path, []byte("  "+base64.StdEncoding.EncodeToString(key)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sB64, err := Open(OpenOptions{StateDir: t.TempDir(), Env: []string{"AMDL_CREDENTIALS_KEY_FILE=" + b64Path}})
	if err != nil {
		t.Fatalf("Open(b64 file): %v", err)
	}
	defer sB64.Close()

	sEnv, err := Open(OpenOptions{StateDir: t.TempDir(), Env: []string{"AMDL_CREDENTIALS_KEY=" + base64.StdEncoding.EncodeToString(key)}})
	if err != nil {
		t.Fatalf("Open(b64 env): %v", err)
	}
	defer sEnv.Close()

	// All three must derive the exact same KID and decrypt each other.
	sealed, err := sRaw.Codec().Seal(account.PurposeDevice, []byte(`{"guid":"1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sB64.Codec().Open(account.PurposeDevice, sealed); err != nil {
		t.Fatalf("b64 file store failed to open raw file ciphertext: %v", err)
	}
	if _, err := sEnv.Codec().Open(account.PurposeDevice, sealed); err != nil {
		t.Fatalf("b64 env store failed to open raw file ciphertext: %v", err)
	}

	// 2. Conflicting env combinations must fail fast.
	for name, env := range map[string][]string{
		"key_file + key":         {"AMDL_CREDENTIALS_KEY_FILE=" + rawPath, "AMDL_CREDENTIALS_KEY=" + hex.EncodeToString(key)},
		"storage=file + key":     {"AMDL_CREDENTIAL_STORAGE=file", "AMDL_CREDENTIALS_KEY=" + hex.EncodeToString(key)},
		"storage=file + file":    {"AMDL_CREDENTIAL_STORAGE=file", "AMDL_CREDENTIALS_KEY_FILE=" + rawPath},
		"unknown storage":        {"AMDL_CREDENTIAL_STORAGE=magic"},
		"invalid env key length": {"AMDL_CREDENTIALS_KEY=deadbeef"},
	} {
		if _, err := Open(OpenOptions{StateDir: t.TempDir(), Env: env}); err == nil {
			t.Errorf("%s: Open succeeded, want fail-fast error", name)
		}
	}

	// 3. Broad file mode warning on Unix.
	if runtime.GOOS != "windows" {
		broadPath := filepath.Join(t.TempDir(), "broad.key")
		if err := os.WriteFile(broadPath, key, 0o644); err != nil {
			t.Fatal(err)
		}
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		sBroad, err := Open(OpenOptions{
			StateDir: t.TempDir(),
			Env:      []string{"AMDL_CREDENTIALS_KEY_FILE=" + broadPath},
			Logger:   logger,
		})
		if err != nil {
			t.Fatalf("Open(broad perm): %v", err)
		}
		_ = sBroad.Close()
		if !strings.Contains(logBuf.String(), "0600") {
			t.Errorf("expected broad permission warning, got log: %q", logBuf.String())
		}
	}
}

func TestVaultDegradationNeverOverwritesAndHandlesCreateRace(t *testing.T) {
	t.Parallel()

	// 1. Create returning ErrAlreadyExists must re-Get instead of failing or overwriting.
	winnerKEK := bytes.Repeat([]byte{0x77}, 32)
	vRace := newStubVault(ModeLinuxSecretService)
	calls := 0
	vRace.getFn = func(key string) ([]byte, error) {
		calls++
		if calls == 1 {
			return nil, ErrSecretNotFound
		}
		return append([]byte(nil), winnerKEK...), nil
	}
	vRace.createFn = func(key string, value []byte) error {
		return ErrAlreadyExists
	}
	sRace, err := Open(OpenOptions{StateDir: t.TempDir(), Vault: vRace})
	if err != nil {
		t.Fatalf("Open(race): %v", err)
	}
	defer sRace.Close()
	if !sRace.Status().Encrypted || sRace.Status().Mode != ModeLinuxSecretService {
		t.Fatalf("Status(race) = %+v, want encrypted linux_secret_service", sRace.Status())
	}
	if sRace.kid != deriveKID(winnerKEK) {
		t.Fatalf("race store did not adopt winning KEK")
	}

	// 2. Non-NotFound errors or invalid KEK length must NEVER call Create.
	cases := []struct {
		name       string
		getFn      func(string) ([]byte, error)
		wantReason string
	}{
		{"unsupported", func(string) ([]byte, error) { return nil, errors.ErrUnsupported }, "vault_unsupported"},
		{"canceled", func(string) ([]byte, error) { return nil, ErrSecretCanceled }, "vault_canceled"},
		{"invalidated", func(string) ([]byte, error) { return nil, ErrSecretInvalidated }, "vault_invalidated"},
		{"transient", func(string) ([]byte, error) { return nil, errors.New("dbus timeout") }, "vault_unavailable"},
		{"invalid_len", func(string) ([]byte, error) { return []byte("short"), nil }, "vault_invalid_key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := newStubVault(ModeWindowsCredManager)
			v.getFn = tc.getFn
			s, err := Open(OpenOptions{StateDir: t.TempDir(), Vault: v})
			if err != nil {
				t.Fatalf("Open(%s): %v", tc.name, err)
			}
			defer s.Close()
			st := s.Status()
			if st.Encrypted || st.Mode != ModeFile0600 || st.DegradedReason != tc.wantReason {
				t.Fatalf("Status = %+v, want file_0600 reason=%q", st, tc.wantReason)
			}
			if v.creates != 0 {
				t.Fatalf("vault.Create called %d times on %s, must be 0", v.creates, tc.name)
			}
		})
	}
}
