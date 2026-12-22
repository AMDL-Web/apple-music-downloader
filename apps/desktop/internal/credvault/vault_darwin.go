//go:build darwin && !ios

package credvault

import "amdl/internal/credstore"

// New returns the macOS strict Data Protection Keychain vault.
func New() credstore.Vault {
	return credstore.NewDarwinDataProtectionVault(ServiceName())
}
