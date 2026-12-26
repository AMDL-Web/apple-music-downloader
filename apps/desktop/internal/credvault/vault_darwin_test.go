//go:build darwin && !ios

package credvault

import (
	"testing"

	"amdl/internal/credstore"
)

func TestNewReturnsDarwinDataProtectionVault(t *testing.T) {
	t.Setenv("MYGO_ENV", "")
	devVault := New()
	if devVault == nil {
		t.Fatal("New() returned nil on darwin")
	}
	if got := devVault.Mode(); got != credstore.ModeKeychainDataProtection {
		t.Fatalf("Mode() = %q, want %q", got, credstore.ModeKeychainDataProtection)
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
