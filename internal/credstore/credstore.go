package credstore

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/SyngUp/amcore-hiro-go/account"
)

// ProtectionMode describes how account credentials on disk are protected.
type ProtectionMode string

const (
	ModeKeychainDataProtection ProtectionMode = "macos_keychain_data_protection"
	ModeWindowsCredManager     ProtectionMode = "windows_credential_manager"
	ModeLinuxSecretService     ProtectionMode = "linux_secret_service"
	ModeEnvKey                 ProtectionMode = "env_key"
	ModeFile0600               ProtectionMode = "file_0600"

	DefaultKeyName = "credential-master-key-v1"

	envelopeVersion = 1
	envelopeAlg     = "aes-256-gcm"
	kekSize         = 32
	nonceSize       = 12
	gcmTagSize      = 16
	kidPrefix       = "amdl:kid:v1:"
	aadPrefix       = "amdl:cred:v1"

	envCredentialsKeyFile = "AMDL_CREDENTIALS_KEY_FILE"
	envCredentialsKey     = "AMDL_CREDENTIALS_KEY"
	envCredentialStorage  = "AMDL_CREDENTIAL_STORAGE"
)

var (
	ErrSecretNotFound    = errors.New("credstore: secret not found")
	ErrAlreadyExists     = errors.New("credstore: secret already exists")
	ErrSecretCanceled    = errors.New("credstore: user canceled")
	ErrSecretInvalidated = errors.New("credstore: secret invalidated")
)

// Status describes the active credential protection posture for UI and APIs.
type Status struct {
	Mode           ProtectionMode `json:"mode"`
	Encrypted      bool           `json:"encrypted"`
	DegradedReason string         `json:"degraded_reason,omitempty"`
}

// Vault abstracts an OS credential store holding the 32-byte master key (KEK).
type Vault interface {
	Mode() ProtectionMode
	Get(key string) ([]byte, error)
	// Create stores value only if key does not already exist, returning
	// ErrAlreadyExists when another writer created it first.
	Create(key string, value []byte) error
	Delete(key string) error
}

// OpenOptions configures [Open].
type OpenOptions struct {
	StateDir     string
	Vault        Vault
	KeyName      string
	Env          []string
	DisableVault bool
	Logger       *slog.Logger
}

// Store holds an initialized credential protection posture and StorageCodec.
type Store struct {
	mu     sync.RWMutex
	status Status
	kek    []byte
	kid    string
	aead   cipher.AEAD
	closed bool
}

type aeadEnvelope struct {
	Version *int   `json:"$amdl_enc"`
	Alg     string `json:"alg"`
	Kid     string `json:"kid"`
	Nonce   string `json:"nonce"`
	CT      string `json:"ct"`
}

// Open resolves the credential protection mode (env key file / env key / OS
// vault / file_0600 fallback) under a cross-process lock in StateDir.
func Open(opts OpenOptions) (*Store, error) {
	keyFile, keyVal, storage := parseCredentialEnv(opts.Env)

	if keyFile != "" && keyVal != "" {
		return nil, fmt.Errorf("credstore: %s and %s cannot both be set", envCredentialsKeyFile, envCredentialsKey)
	}
	if storage != "" {
		if storage != "file" {
			return nil, fmt.Errorf("credstore: unsupported %s value %q (supported: file)", envCredentialStorage, storage)
		}
		if keyFile != "" || keyVal != "" {
			return nil, fmt.Errorf("credstore: %s=file cannot be combined with %s or %s", envCredentialStorage, envCredentialsKeyFile, envCredentialsKey)
		}
		return &Store{status: Status{Mode: ModeFile0600}}, nil
	}
	if keyFile != "" {
		kek, err := loadKeyFile(keyFile, opts.Logger)
		if err != nil {
			return nil, err
		}
		return newEncryptedStore(ModeEnvKey, kek)
	}
	if keyVal != "" {
		kek, err := parseEncodedKey(keyVal)
		if err != nil {
			return nil, fmt.Errorf("credstore: invalid %s: %w", envCredentialsKey, err)
		}
		return newEncryptedStore(ModeEnvKey, kek)
	}
	if opts.DisableVault || opts.Vault == nil {
		return &Store{status: Status{Mode: ModeFile0600}}, nil
	}

	return openWithVault(opts)
}

func openWithVault(opts OpenOptions) (*Store, error) {
	unlock, err := acquireStoreLock(opts.StateDir)
	if err != nil {
		if opts.Logger != nil {
			opts.Logger.Warn("credential store lock unavailable; degrading to file_0600", "error", err)
		}
		return &Store{status: Status{Mode: ModeFile0600, DegradedReason: "vault_unavailable"}}, nil
	}
	defer unlock()

	keyName := strings.TrimSpace(opts.KeyName)
	if keyName == "" {
		keyName = DefaultKeyName
	}

	kek, err := opts.Vault.Get(keyName)
	if err == nil {
		if len(kek) != kekSize {
			clear(kek)
			if opts.Logger != nil {
				opts.Logger.Warn("credential vault returned key with unexpected length; degrading to file_0600", "length", len(kek))
			}
			return &Store{status: Status{Mode: ModeFile0600, DegradedReason: "vault_invalid_key"}}, nil
		}
		return newEncryptedStore(opts.Vault.Mode(), kek)
	}

	if !errors.Is(err, ErrSecretNotFound) {
		reason := vaultDegradedReason(err)
		if opts.Logger != nil {
			opts.Logger.Warn("credential vault unavailable; degrading to file_0600", "reason", reason, "error", err)
		}
		return &Store{status: Status{Mode: ModeFile0600, DegradedReason: reason}}, nil
	}

	newKEK := make([]byte, kekSize)
	if _, err := rand.Read(newKEK); err != nil {
		clear(newKEK)
		return nil, fmt.Errorf("credstore: generate master key: %w", err)
	}
	createErr := opts.Vault.Create(keyName, newKEK)
	if createErr == nil {
		return newEncryptedStore(opts.Vault.Mode(), newKEK)
	}
	clear(newKEK)

	if errors.Is(createErr, ErrAlreadyExists) {
		kek, getErr := opts.Vault.Get(keyName)
		if getErr != nil {
			reason := vaultDegradedReason(getErr)
			if opts.Logger != nil {
				opts.Logger.Warn("credential vault re-read failed after race; degrading to file_0600", "reason", reason, "error", getErr)
			}
			return &Store{status: Status{Mode: ModeFile0600, DegradedReason: reason}}, nil
		}
		if len(kek) != kekSize {
			clear(kek)
			if opts.Logger != nil {
				opts.Logger.Warn("credential vault re-read returned key with unexpected length; degrading to file_0600", "length", len(kek))
			}
			return &Store{status: Status{Mode: ModeFile0600, DegradedReason: "vault_invalid_key"}}, nil
		}
		return newEncryptedStore(opts.Vault.Mode(), kek)
	}

	reason := vaultDegradedReason(createErr)
	if opts.Logger != nil {
		opts.Logger.Warn("credential vault create failed; degrading to file_0600", "reason", reason, "error", createErr)
	}
	return &Store{status: Status{Mode: ModeFile0600, DegradedReason: reason}}, nil
}

func vaultDegradedReason(err error) string {
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return "vault_unsupported"
	case errors.Is(err, ErrSecretCanceled):
		return "vault_canceled"
	case errors.Is(err, ErrSecretInvalidated):
		return "vault_invalidated"
	default:
		return "vault_unavailable"
	}
}

func newEncryptedStore(mode ProtectionMode, kek []byte) (*Store, error) {
	if len(kek) != kekSize {
		clear(kek)
		return nil, fmt.Errorf("credstore: master key must be %d bytes", kekSize)
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		clear(kek)
		return nil, fmt.Errorf("credstore: init aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		clear(kek)
		return nil, fmt.Errorf("credstore: init aes-gcm: %w", err)
	}
	stored := append([]byte(nil), kek...)
	clear(kek)
	return &Store{
		status: Status{Mode: mode, Encrypted: true},
		kek:    stored,
		kid:    deriveKID(stored),
		aead:   aead,
	}, nil
}

func deriveKID(kek []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(kidPrefix))
	_, _ = h.Write(kek)
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

func buildAAD(purpose, kid string) []byte {
	b := make([]byte, 0, len(aadPrefix)+1+len(purpose)+1+len(kid))
	b = append(b, aadPrefix...)
	b = append(b, 0)
	b = append(b, purpose...)
	b = append(b, 0)
	b = append(b, kid...)
	return b
}

func parseCredentialEnv(environ []string) (keyFile, keyVal, storage string) {
	ci := runtime.GOOS == "windows"
	for _, kv := range environ {
		name, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if ci {
			name = strings.ToUpper(name)
		}
		switch name {
		case envCredentialsKeyFile:
			keyFile = strings.TrimSpace(val)
		case envCredentialsKey:
			keyVal = strings.TrimSpace(val)
		case envCredentialStorage:
			storage = strings.ToLower(strings.TrimSpace(val))
		}
	}
	return keyFile, keyVal, storage
}

func loadKeyFile(path string, logger *slog.Logger) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("credstore: stat %s: %w", envCredentialsKeyFile, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("credstore: %s points to a directory", envCredentialsKeyFile)
	}
	warnInsecureKeyFilePerm(info.Mode(), path, logger)

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("credstore: read %s: %w", envCredentialsKeyFile, err)
	}
	defer clear(raw)
	if len(raw) == kekSize {
		return bytes.Clone(raw), nil
	}
	kek, err := parseEncodedKey(string(raw))
	if err != nil {
		return nil, fmt.Errorf("credstore: invalid %s: %w", envCredentialsKeyFile, err)
	}
	return kek, nil
}

func parseEncodedKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("key is empty")
	}
	if len(s) == kekSize*2 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == kekSize {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == kekSize {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(b) == kekSize {
		return b, nil
	}
	return nil, fmt.Errorf("expected 32 raw bytes, 64-char hex, or base64 encoding of 32 bytes")
}

func acquireStoreLock(stateDir string) (func(), error) {
	dir := strings.TrimSpace(stateDir)
	if dir == "" {
		return func() {}, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "credstore.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFileExclusive(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = unlockFile(f)
		_ = f.Close()
	}, nil
}

// Codec returns an account.StorageCodec that seals/opens credentials when
// Encrypted is true, or detects and refuses encrypted envelopes when false.
func (s *Store) Codec() account.StorageCodec {
	if s == nil {
		return nil
	}
	return &storeCodec{store: s}
}

// Status reports the active protection mode and any degradation reason.
func (s *Store) Status() Status {
	if s == nil {
		return Status{Mode: ModeFile0600}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

// Close wipes any in-memory master key bytes.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.kek)
	s.kek = nil
	s.aead = nil
	s.closed = true
	return nil
}

type storeCodec struct {
	store *Store
}

func (c *storeCodec) Seal(purpose string, plaintext []byte) ([]byte, error) {
	s := c.store
	s.mu.RLock()
	encrypted := s.status.Encrypted
	closed := s.closed
	aead := s.aead
	kid := s.kid
	s.mu.RUnlock()

	if !encrypted {
		return bytes.Clone(plaintext), nil
	}
	if closed || aead == nil {
		return nil, fmt.Errorf("%w: credential store is closed", account.ErrCredentialLocked)
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("credstore: generate nonce: %w", err)
	}
	aad := buildAAD(purpose, kid)
	ct := aead.Seal(nil, nonce, plaintext, aad)
	ver := envelopeVersion
	out, err := json.Marshal(aeadEnvelope{
		Version: &ver,
		Alg:     envelopeAlg,
		Kid:     kid,
		Nonce:   base64.StdEncoding.EncodeToString(nonce),
		CT:      base64.StdEncoding.EncodeToString(ct),
	})
	if err != nil {
		return nil, fmt.Errorf("credstore: marshal envelope: %w", err)
	}
	return out, nil
}

func (c *storeCodec) Open(purpose string, raw []byte) ([]byte, error) {
	if !account.IsEncryptedEnvelope(raw) {
		return bytes.Clone(raw), nil
	}

	var env aeadEnvelope
	if err := json.Unmarshal(bytes.TrimSpace(raw), &env); err != nil {
		return nil, fmt.Errorf("%w: malformed envelope: %v", account.ErrCredentialCorrupt, err)
	}
	if env.Version == nil || *env.Version != envelopeVersion {
		return nil, fmt.Errorf("%w: unsupported envelope version", account.ErrCredentialCorrupt)
	}
	if env.Alg != envelopeAlg {
		return nil, fmt.Errorf("%w: unsupported algorithm %q", account.ErrCredentialCorrupt, env.Alg)
	}
	if env.Kid == "" {
		return nil, fmt.Errorf("%w: missing key id", account.ErrCredentialCorrupt)
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil || len(nonce) != nonceSize {
		return nil, fmt.Errorf("%w: invalid nonce", account.ErrCredentialCorrupt)
	}
	ct, err := base64.StdEncoding.DecodeString(env.CT)
	if err != nil || len(ct) < gcmTagSize {
		return nil, fmt.Errorf("%w: invalid ciphertext", account.ErrCredentialCorrupt)
	}

	s := c.store
	s.mu.RLock()
	encrypted := s.status.Encrypted
	closed := s.closed
	aead := s.aead
	kid := s.kid
	s.mu.RUnlock()

	if !encrypted || closed || aead == nil {
		return nil, fmt.Errorf("%w: credential key unavailable", account.ErrCredentialLocked)
	}
	if env.Kid != kid {
		return nil, fmt.Errorf("%w: credential key mismatch", account.ErrCredentialLocked)
	}

	plain, err := aead.Open(nil, nonce, ct, buildAAD(purpose, env.Kid))
	if err != nil {
		return nil, fmt.Errorf("%w: authentication failed", account.ErrCredentialCorrupt)
	}
	return plain, nil
}
