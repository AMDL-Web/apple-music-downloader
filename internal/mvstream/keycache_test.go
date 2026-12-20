package mvstream

import (
	"bytes"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestKeyCacheSingleflightCloneAndNoErrorCache(t *testing.T) {
	t.Parallel()
	var kc KeyCache

	var calls atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 4)

	var wg sync.WaitGroup
	results := make([][]byte, 4)
	for i := range results {
		idx := i
		wg.Go(func() {
			ck, err := kc.Load(t.Context(), "k1", func() (CachedKey, error) {
				calls.Add(1)
				started <- struct{}{}
				<-gate
				return CachedKey{Key: []byte{1, 2, 3, 4}, IV: []byte{9, 8}}, nil
			})
			if err != nil {
				t.Errorf("caller %d err: %v", idx, err)
				return
			}
			results[idx] = ck.Key
		})
	}

	<-started
	close(gate)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("singleflight calls = %d, want 1", calls.Load())
	}
	// Mutating a returned slice must not corrupt cached entries.
	results[0][0] = 99
	fresh, err := kc.Load(t.Context(), "k1", func() (CachedKey, error) {
		t.Fatal("cache miss for k1")
		return CachedKey{}, nil
	})
	if err != nil || !bytes.Equal(fresh.Key, []byte{1, 2, 3, 4}) || !bytes.Equal(fresh.IV, []byte{9, 8}) {
		t.Fatalf("cached entry corrupted: key=%v iv=%v err=%v", fresh.Key, fresh.IV, err)
	}

	// Failed fetches must not be cached.
	boom := errors.New("license transient error")
	if _, err := kc.Load(t.Context(), "k2", func() (CachedKey, error) {
		return CachedKey{}, boom
	}); !errors.Is(err, boom) {
		t.Fatalf("expected error %v, got %v", boom, err)
	}
	got, err := kc.Load(t.Context(), "k2", func() (CachedKey, error) {
		return CachedKey{Key: []byte{5, 6}}, nil
	})
	if err != nil || !bytes.Equal(got.Key, []byte{5, 6}) {
		t.Fatalf("retry after failed fetch got key=%v err=%v", got.Key, err)
	}
}
