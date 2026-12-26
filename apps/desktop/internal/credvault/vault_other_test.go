//go:build js || ios

package credvault

import "testing"

func TestNewReturnsNilWithoutDesktopVault(t *testing.T) {
	t.Parallel()
	if got := New(); got != nil {
		t.Fatalf("New() = %v, want nil on js/ios", got)
	}
}
