package mvstream

import (
	"context"
	"errors"
	"testing"
)

func TestManifestCancellationAndRetry(t *testing.T) {
	t.Parallel()
	var m Manifest[int]
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := m.Load(ctx, "mv", func() (int, error) {
			close(started)
			<-ctx.Done()
			return 1, nil
		})
		first <- err
	}()
	<-started
	canceled, stop := context.WithCancel(t.Context())
	stop()
	if _, err := m.Load(canceled, "mv", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	cancel()
	value, err := m.Load(t.Context(), "mv", func() (int, error) { return 2, nil })
	if !errors.Is(<-first, context.Canceled) || err != nil || value != 2 {
		t.Fatalf("canceled fill poisoned next request: %d %v", value, err)
	}
}

func TestStartupOnlyReusesCompleteMatchingResponses(t *testing.T) {
	t.Parallel()
	var cache Startup
	calls := 0
	read := func(url string, offset, length int64) byte {
		b, err := cache.Read(t.Context(), url, ByteRange{Offset: offset, Length: length}, func() ([]byte, error) {
			calls++
			return []byte{byte(calls)}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		got := b[0]
		b[0] = 99
		return got
	}
	for range 2 {
		if read("a", 0, 1) != 1 {
			t.Fatal("shared mutated bytes or failed to reuse a complete range")
		}
	}
	if read("b", 0, 1) != 2 || read("a", 1, 1) != 3 {
		t.Fatal("shared a mismatched range")
	}
	partial := read("a", 1, 2)
	if read("a", 1, 2) == partial {
		t.Fatal("reused an incomplete response")
	}
}

func TestCatalogAndKeyCacheInvalidate(t *testing.T) {
	t.Parallel()
	var cat Catalog
	var masterCalls int
	for range 2 {
		if _, err := cat.Master.Load(t.Context(), "mv1", func() (MasterData, error) {
			masterCalls++
			return MasterData{KeyServerURL: "https://example.invalid"}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if masterCalls != 1 {
		t.Fatalf("masterCalls before invalidate = %d, want 1", masterCalls)
	}
	cat.Invalidate()
	if _, err := cat.Master.Load(t.Context(), "mv1", func() (MasterData, error) {
		masterCalls++
		return MasterData{KeyServerURL: "https://example.invalid/fresh"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if masterCalls != 2 {
		t.Fatalf("masterCalls after invalidate = %d, want 2", masterCalls)
	}

	var kc KeyCache
	var keyCalls int
	loadKey := func() {
		t.Helper()
		if _, err := kc.Load(t.Context(), "k1", func() (CachedKey, error) {
			keyCalls++
			return CachedKey{Key: []byte{1, 2, 3}}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	loadKey()
	loadKey()
	if keyCalls != 1 {
		t.Fatalf("keyCalls before invalidate = %d, want 1", keyCalls)
	}
	kc.Invalidate()
	loadKey()
	if keyCalls != 2 {
		t.Fatalf("keyCalls after invalidate = %d, want 2", keyCalls)
	}
}
