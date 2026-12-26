package ids

import (
	"strings"
	"sync"
	"testing"
)

func isLowerHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func TestNewIDFormat(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"job", "item", ""} {
		id := NewID(prefix)
		wantPrefix := prefix + "_"
		if !strings.HasPrefix(id, wantPrefix) {
			t.Fatalf("NewID(%q) = %q, missing prefix %q", prefix, id, wantPrefix)
		}
		suffix := strings.TrimPrefix(id, wantPrefix)
		if !isLowerHex32(suffix) {
			t.Fatalf("NewID(%q) suffix = %q, want 32 lowercase hex digits", prefix, suffix)
		}
		if suffix == strings.Repeat("0", 32) {
			t.Fatalf("NewID(%q) produced all-zero suffix", prefix)
		}
	}
}

func TestNewIDUniquenessAndConcurrency(t *testing.T) {
	t.Parallel()
	const (
		workers   = 8
		perWorker = 200
	)
	results := make([][]string, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			batch := make([]string, perWorker)
			for i := range perWorker {
				batch[i] = NewID("job")
			}
			results[idx] = batch
		}(w)
	}
	wg.Wait()

	seen := make(map[string]struct{}, workers*perWorker)
	for _, batch := range results {
		for _, id := range batch {
			if !strings.HasPrefix(id, "job_") || !isLowerHex32(strings.TrimPrefix(id, "job_")) {
				t.Fatalf("malformed concurrent ID %q", id)
			}
			if _, dup := seen[id]; dup {
				t.Fatalf("duplicate ID generated: %q", id)
			}
			seen[id] = struct{}{}
		}
	}
}
