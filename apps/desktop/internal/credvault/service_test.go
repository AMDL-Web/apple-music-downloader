package credvault

import "testing"

func TestServiceNameSelectsDevOrRelease(t *testing.T) {
	t.Setenv("MYGO_ENV", "")
	if got := ServiceName(); got != devService {
		t.Fatalf("ServiceName() in dev = %q, want %q", got, devService)
	}

	t.Setenv("MYGO_ENV", "production")
	if got := ServiceName(); got != releaseService {
		t.Fatalf("ServiceName() in production = %q, want %q", got, releaseService)
	}
}
