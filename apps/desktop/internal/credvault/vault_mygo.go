//go:build !darwin && !js

package credvault

import (
	"errors"
	"runtime"

	"github.com/egoist/mygo"

	"amdl/internal/credstore"
)

type mygoVault struct {
	service string
}

// New returns a Vault backed by MyGo's OS secret store (Windows Credential
// Manager or Linux Secret Service).
func New() credstore.Vault {
	return &mygoVault{service: ServiceName()}
}

func (v *mygoVault) Mode() credstore.ProtectionMode {
	if runtime.GOOS == "windows" {
		return credstore.ModeWindowsCredManager
	}
	return credstore.ModeLinuxSecretService
}

func (v *mygoVault) Scope() string { return v.service }

func (v *mygoVault) Get(key string) ([]byte, error) {
	b, err := mygo.Secrets.Service(v.service).Get(key)
	if err != nil {
		return nil, mapMyGoSecretErr(err)
	}
	return b, nil
}

func (v *mygoVault) Create(key string, value []byte) error {
	// credstore holds its cross-process flock around Get -> Create; verify
	// existence before Set so we never silently overwrite an existing KEK.
	existing, err := v.Get(key)
	if err == nil {
		clear(existing)
		return credstore.ErrAlreadyExists
	}
	if !errors.Is(err, credstore.ErrSecretNotFound) {
		return err
	}
	if err := mygo.Secrets.Service(v.service).Set(key, value, mygo.SecretOptions{ThisDeviceOnly: true}); err != nil {
		return mapMyGoSecretErr(err)
	}
	return nil
}

func (v *mygoVault) Delete(key string) error {
	if err := mygo.Secrets.Service(v.service).Delete(key); err != nil {
		mapped := mapMyGoSecretErr(err)
		if errors.Is(mapped, credstore.ErrSecretNotFound) {
			return nil
		}
		return mapped
	}
	return nil
}

func mapMyGoSecretErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, mygo.ErrSecretNotFound):
		return credstore.ErrSecretNotFound
	case errors.Is(err, mygo.ErrSecretCanceled):
		return credstore.ErrSecretCanceled
	case errors.Is(err, mygo.ErrSecretInvalidated):
		return credstore.ErrSecretInvalidated
	default:
		return err
	}
}
