package credstore

import (
	"errors"
	"log/slog"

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
)

var (
	ErrSecretNotFound    = errors.New("credstore: secret not found")
	ErrAlreadyExists     = errors.New("credstore: secret already exists")
	ErrSecretCanceled    = errors.New("credstore: user canceled")
	ErrSecretInvalidated = errors.New("credstore: secret invalidated")

	errNotImplemented = errors.New("credstore: not implemented")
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
type Store struct{}

// Open resolves the credential protection mode (env key file / env key / OS
// vault / file_0600 fallback) under a cross-process lock in StateDir.
func Open(opts OpenOptions) (*Store, error) {
	return nil, errNotImplemented
}

// Codec returns an account.StorageCodec that seals/opens credentials when
// Encrypted is true, or detects and refuses encrypted envelopes when false.
func (s *Store) Codec() account.StorageCodec {
	return nil
}

// Status reports the active protection mode and any degradation reason.
func (s *Store) Status() Status {
	return Status{Mode: ModeFile0600}
}

// Close wipes any in-memory master key bytes.
func (s *Store) Close() error {
	return nil
}
