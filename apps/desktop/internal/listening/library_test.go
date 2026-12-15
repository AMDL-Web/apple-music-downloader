//go:build !js

package listening

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amsdk"
)

func TestBridgeRestrictsRoutesAndQueue(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	p := bridge{
		allowed: map[string]bool{"123": true},
		session: func() (*amsdk.Session, error) {
			calls.Add(1)
			return nil, errors.New("offline")
		},
	}
	base, closeBridge, err := p.listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer closeBridge()
	client := http.Client{Timeout: 3 * time.Second}
	root := base[:strings.LastIndexByte(base, '/')]
	for _, endpoint := range []string{root + "/resolve/123", base + "/token", base + "/accounts", base + "/resolve/456", base + "/audio/123", base + "/audio/456"} {
		res, err := client.Get(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound || calls.Load() != 0 {
			t.Fatal("an unauthorized request reached the session")
		}
	}
	res, err := client.Get(base + "/resolve/123")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || calls.Load() != 1 {
		t.Fatalf("authorized request: %s; session calls: %d", res.Status, calls.Load())
	}
}

func TestLocalSidecarBeforeCatalog(t *testing.T) {
	t.Parallel()
	name := filepath.Join(t.TempDir(), "album.01")
	paths := []string{name + ".m4a"}
	catalog := func(context.Context, string) (string, error) { return "[00:00.50]online", nil }
	if err := os.WriteFile(name+".lrc", []byte("[ar:artist]\n[00:02.00][00:01.25]<00:01.25>local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readLyrics(t.Context(), "123", paths, catalog); !slices.Equal(got, []Line{{1250 * time.Millisecond, "local"}, {2 * time.Second, "local"}}) {
		t.Fatalf("local sidecar: %v", got)
	}
	if err := os.Remove(name + ".lrc"); err != nil {
		t.Fatal(err)
	}
	if got := readLyrics(t.Context(), "123", paths, catalog); !slices.Equal(got, []Line{{500 * time.Millisecond, "online"}}) {
		t.Fatalf("catalog fallback: %v", got)
	}
}
