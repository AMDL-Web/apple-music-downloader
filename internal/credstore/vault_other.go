//go:build !darwin || ios

package credstore

import "errors"

type unsupportedDarwinVault struct{}

// NewDarwinDataProtectionVault returns an unsupported stub on non-macOS builds.
func NewDarwinDataProtectionVault(string) Vault {
	return unsupportedDarwinVault{}
}

func (unsupportedDarwinVault) Mode() ProtectionMode        { return ModeKeychainDataProtection }
func (unsupportedDarwinVault) Get(string) ([]byte, error)  { return nil, errors.ErrUnsupported }
func (unsupportedDarwinVault) Create(string, []byte) error { return errors.ErrUnsupported }
func (unsupportedDarwinVault) Delete(string) error         { return errors.ErrUnsupported }
