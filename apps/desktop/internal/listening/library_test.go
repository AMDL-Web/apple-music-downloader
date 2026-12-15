//go:build !js

package listening

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amsdk"
)

func TestLyricsResumeAfterFailedSkip(t *testing.T) {
	t.Parallel()
	var workers sync.WaitGroup
	var seen []string
	follow := followLyrics(t.Context(), &workers, nil, func(context.Context, string) (string, error) {
		return "[00:01.00]line", nil
	}, func(id string, lines []Line) {
		if len(lines) > 0 {
			seen = append(seen, id)
		}
	})
	for _, st := range []Status{{ID: "1"}, {ID: "1", Playing: true}, {ID: "2", Loading: true}, {ID: "2", Failure: "play"}, {ID: "1"}} {
		follow(st)
		workers.Wait()
	}
	if !reflect.DeepEqual(seen, []string{"1", "1"}) {
		t.Fatalf("expected lyrics again after failed skip, got %v", seen)
	}
}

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
	if got := readLyrics(t.Context(), "123", paths, catalog); !reflect.DeepEqual(got, []Line{{At: 1250 * time.Millisecond, Text: "local"}, {At: 2 * time.Second, Text: "local"}}) {
		t.Fatalf("local sidecar: %v", got)
	}
	if err := os.Remove(name + ".lrc"); err != nil {
		t.Fatal(err)
	}
	if got := readLyrics(t.Context(), "123", paths, catalog); !reflect.DeepEqual(got, []Line{{At: 500 * time.Millisecond, Text: "online"}}) {
		t.Fatalf("catalog fallback: %v", got)
	}
}

func TestEnhancedSidecarKeepsOnlyRealWordTimes(t *testing.T) {
	t.Parallel()
	lines := parseLyrics("[00:01.00]<00:01.00>星<00:01.27>空<00:02.10>\n[00:03.00]夜\n[00:04.00]<00:04.00>空<00:04.25>港")
	if len(lines) != 3 || !lines[0].Sung || len(lines[0].Words) != 2 || lines[0].Words[1].Start != 1270*time.Millisecond || lines[0].End != 2100*time.Millisecond || lines[1].Sung || lines[2].Sung {
		t.Fatalf("sidecar timing: %+v", lines)
	}
}

func TestBridgeLogsFailureClassOnly(t *testing.T) {
	t.Parallel()
	var log strings.Builder
	b := bridge{log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	b.failure("audio", context.Canceled)
	if log.Len() != 0 {
		t.Fatalf("regular cancellation recorded as a failure: %s", log.String())
	}
	b.failure("resolve", errors.Join(context.DeadlineExceeded, errors.New("private stream URL")))
	if s := log.String(); !strings.Contains(s, "stage=resolve") || !strings.Contains(s, "reason=timeout") || strings.Contains(s, "private") {
		t.Fatalf("unexpected diagnostics: %s", s)
	}
}

func TestPlayerMotionReadStopsWithEmbeddedBackend(t *testing.T) {
	t.Parallel()
	var lib Library
	entered, left := make(chan struct{}), make(chan struct{})
	release := lib.Attach(nil, nil, func(ctx context.Context, _, _ string) (string, error) {
		close(entered)
		<-ctx.Done()
		close(left)
		return "", ctx.Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan string, 1)
	go func() { result <- lib.SongMotion(ctx, "jp", "123") }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("motion read did not start")
	}
	release()
	select {
	case <-left:
	default:
		t.Fatal("backend released while its catalog was still in use")
	}
	if <-result != "" || ctx.Err() != nil {
		t.Fatal("read outlived the backend")
	}
	if lib.SongMotion(ctx, "jp", "124") != "" {
		t.Fatal("detached library still served motion")
	}
}
