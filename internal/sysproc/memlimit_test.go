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

func TestProcessCgroupMemoryLimit(t *testing.T) {
	t.Parallel()
	const (
		v1 = "memory.limit_in_bytes"
		v2 = "memory.max"
	)
	for _, tc := range []struct {
		name, membership string
		files            map[string]string
		want             int64
	}{
		{"systemd scope", "0::/user.slice/app.slice/test.scope\n", map[string]string{
			v2: "max", "user.slice/app.slice/test.scope/" + v2: "536870912\n",
		}, 512 << 20},
		{"stricter parent", "0::/service/tasks/child", map[string]string{
			v2: "4294967296", "service/" + v2: "268435456", "service/tasks/" + v2: "max", "service/tasks/child/" + v2: "536870912",
		}, 256 << 20},
		{"missing leaf and invalid parent", "0::/a/b/c", map[string]string{
			v2: "68719476736", "a/" + v2: "broken", "a/b/" + v2: "67108864",
		}, 64 << 30},
		{"v1 combined controllers", "4:cpu:/other\n2:cpuacct,memory,devices:/a/b\n", map[string]string{
			"memory/" + v1: "9223372036854771712", "memory/a/" + v1: "134217728", "memory/a/b/" + v1: "536870912",
		}, 128 << 20},
		{"v1 combined mount without memory symlink", "2:cpuacct,memory,devices:/a/b", map[string]string{
			"cpuacct,memory,devices/a/" + v1: "268435456", "cpuacct,memory,devices/a/b/" + v1: "536870912",
		}, 256 << 20},
		{"v1 combined mount root", "2:memory,devices:/", map[string]string{
			"memory,devices/" + v1: "536870912",
		}, 512 << 20},
		{"unsafe controller names", "2:bad/path,memory:/x\n3:bad\\path,memory:/x\n4:bad..name,memory:/x", map[string]string{
			"bad/path,memory/x/" + v1: "268435456", "bad\\path,memory/x/" + v1: "268435456", "bad..name,memory/x/" + v1: "268435456",
		}, 0},
		{"hybrid unified mount", "3:memory:/legacy\n0::/service/scope", map[string]string{
			"memory/legacy/" + v1: "1073741824", "unified/service/" + v2: "268435456", "unified/service/scope/" + v2: "536870912",
		}, 256 << 20},
		{"unified root", "0::/", map[string]string{"unified/" + v2: "536870912"}, 512 << 20},
		{"hybrid and colon in path", "3:memory:/container:name\n0::/v2\n", map[string]string{
			"memory/container:name/" + v1: "536870912", "v2/" + v2: "1073741824",
		}, 512 << 20},
		{"namespace root", "0::/\n", map[string]string{v2: "536870912"}, 512 << 20},
		{"proc unavailable", "", map[string]string{"memory/" + v1: "536870912"}, 512 << 20},
		{"root stricter", "0::/x", map[string]string{v2: "536870912", "x/" + v2: "1073741824"}, 512 << 20},
		{"unbounded", "0::/a\n1:memory:/b", map[string]string{
			"a/" + v2: "max", "memory/b/" + v1: "68719476737",
		}, 0},
		{"malformed or unrelated", "invalid\n3:memoryextra:/a\n7::/a\n0::a\n0::/../outside\n", map[string]string{
			"a/" + v2: "268435456", "memory/a/" + v1: "268435456", "../outside/" + v2: "268435456",
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			root, proc := filepath.Join(dir, "cgroup"), filepath.Join(dir, "self.cgroup")
			if tc.membership != "" {
				if err := os.WriteFile(proc, []byte(tc.membership), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for path, value := range tc.files {
				p := filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got, ok := cgroupMemoryLimitAt(proc, root); got != tc.want || ok != (tc.want > 0) {
				t.Fatalf("memory limit = (%d, %v), want %d", got, ok, tc.want)
			}
		})
	}
}

func BenchmarkCgroupMemoryLimit(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		CgroupMemoryLimit()
	}
}
