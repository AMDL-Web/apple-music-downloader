package mvstream

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
			ck, err := kc.Load(t.Context(), "k1", func(context.Context) (CachedKey, error) {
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
	fresh, err := kc.Load(t.Context(), "k1", func(context.Context) (CachedKey, error) {
		t.Fatal("cache miss for k1")
		return CachedKey{}, nil
	})
	if err != nil || !bytes.Equal(fresh.Key, []byte{1, 2, 3, 4}) || !bytes.Equal(fresh.IV, []byte{9, 8}) {
		t.Fatalf("cached entry corrupted: key=%v iv=%v err=%v", fresh.Key, fresh.IV, err)
	}

	// Failed fetches must not be cached.
	boom := errors.New("license transient error")
	if _, err := kc.Load(t.Context(), "k2", func(context.Context) (CachedKey, error) {
		return CachedKey{}, boom
	}); !errors.Is(err, boom) {
		t.Fatalf("expected error %v, got %v", boom, err)
	}
	got, err := kc.Load(t.Context(), "k2", func(context.Context) (CachedKey, error) {
		return CachedKey{Key: []byte{5, 6}}, nil
	})
	if err != nil || !bytes.Equal(got.Key, []byte{5, 6}) {
		t.Fatalf("retry after failed fetch got key=%v err=%v", got.Key, err)
	}
}

func TestKeyCacheWaiterCancellationIsolation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var kc KeyCache

		ctx1, cancel1 := context.WithCancel(t.Context())
		defer cancel1()

		started := make(chan struct{})
		release := make(chan struct{})

		err1Ch := make(chan error, 1)
		go func() {
			_, err := kc.Load(ctx1, "shared", func(workCtx context.Context) (CachedKey, error) {
				close(started)
				select {
				case <-release:
					return CachedKey{Key: []byte{7, 8, 9}}, nil
				case <-workCtx.Done():
					return CachedKey{}, workCtx.Err()
				}
			})
			err1Ch <- err
		}()

		<-started

		type res2 struct {
			key CachedKey
			err error
		}
		res2Ch := make(chan res2, 1)
		go func() {
			k, err := kc.Load(t.Context(), "shared", func(context.Context) (CachedKey, error) {
				return CachedKey{}, errors.New("unexpected duplicate fetch")
			})
			res2Ch <- res2{key: k, err: err}
		}()

		synctest.Wait()
		cancel1()
		if err := <-err1Ch; !errors.Is(err, context.Canceled) {
			t.Fatalf("caller 1 err = %v, want context.Canceled", err)
		}
		close(release)
		r2 := <-res2Ch
		if r2.err != nil || !bytes.Equal(r2.key.Key, []byte{7, 8, 9}) {
			t.Fatalf("caller 2 failed after caller 1 canceled: key=%v err=%v", r2.key.Key, r2.err)
		}
	})
}
