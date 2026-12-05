//go:build linux

package sysproc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseMemoryLimitValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
		want int64
		ok   bool
	}{
		{"512 MiB", "536870912\n", 512 << 20, true},
		{"2 GiB", "2147483648\n", 2 << 30, true},
		{"cgroup v2 max", "max\n", 0, false},
		{"empty", "   ", 0, false},
		{"below floor", "67108864\n", 0, false},
		{"cgroup v1 sentinel", "9223372036854771712\n", 0, false},
		{"invalid", "not-a-number", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseMemoryLimitValue(tc.raw)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("parseMemoryLimitValue(%q) = (%d, %v), want (%d, %v)", tc.raw, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestParseCgroupMemoryLimitFallsBackToSecondPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	v2 := filepath.Join(dir, "memory.max")
	v1 := filepath.Join(dir, "memory.limit_in_bytes")
	if err := os.WriteFile(v2, []byte("max\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v1, []byte("536870912\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := parseCgroupMemoryLimit(v2, v1)
	if !ok || got != 512<<20 {
		t.Fatalf("parseCgroupMemoryLimit = (%d, %v), want (%d, true)", got, ok, 512<<20)
	}
}
