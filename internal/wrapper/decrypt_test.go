package wrapper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"amdl/internal/config"

	amwrapper "github.com/AMDL-Web/amcore-go/wrapper"
)

func TestDecryptFragmentReusesTemplatesAcrossSessions(t *testing.T) {
	t.Parallel()
	const key = "skd://itunes.apple.com/p1/c6"
	keys := &fakeWrapper{xor: map[string]int{key: 0x5a}}
	c := newTestClient(t, keys)

	aligned := []byte("0123456789abcdef0123456789abcdef")
	unaligned := []byte("0123456789abcdef0123456789abcdefTAIL!")
	for _, adamID := range []string{"101", "101", "202"} {
		session, err := c.NewDecryptSession(context.Background(), adamID)
		if err != nil {
			t.Fatal(err)
		}
		samples := [][]byte{encrypt(aligned, 0x5a), encrypt(unaligned, 0x5a)}
		got, err := session.DecryptFragment(key, samples)
		if err != nil {
			t.Fatalf("DecryptFragment: %v", err)
		}
		if string(got[0]) != string(aligned) || string(got[1]) != string(unaligned) {
			t.Fatalf("plaintext = %q, %q; want %q, %q", got[0], got[1], aligned, unaligned)
		}
		if err := session.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if n := keys.callCount(key); n != 1 {
		t.Fatalf("/key calls = %d, want 1 for one key across three sessions", n)
	}
}

func TestKeyAndInvalidateKey(t *testing.T) {
	t.Parallel()
	const key = "skd://itunes.apple.com/p1/c6"
	var calls atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		writeReply(w, 0, "SUCCESS", map[string]any{"xor": int(n)})
	}))

	ctx := context.Background()
	plain := []byte("0123456789abcdef")

	dec1, err := c.Key(ctx, "101", key)
	if err != nil {
		t.Fatalf("Key 1: %v", err)
	}
	buf := encrypt(plain, 1)
	dec1.DecryptSample(buf)
	if !bytes.Equal(buf, plain) {
		t.Fatalf("decrypted 1 = %q, want %q", buf, plain)
	}

	// Second call hits the cache without contacting the wrapper.
	if _, err := c.Key(ctx, "101", key); err != nil {
		t.Fatalf("Key 2: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("/key calls before invalidate = %d, want 1", got)
	}

	// InvalidateKey evicts the entry so the next Key fetches a fresh template.
	c.InvalidateKey(key)
	dec2, err := c.Key(ctx, "101", key)
	if err != nil {
		t.Fatalf("Key 3: %v", err)
	}
	buf = encrypt(plain, 2)
	dec2.DecryptSample(buf)
	if !bytes.Equal(buf, plain) {
		t.Fatalf("decrypted 2 = %q, want %q", buf, plain)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("/key calls after invalidate = %d, want 2", got)
	}
}

// A track's keys fetched ahead by PrepareKeys are what its decrypt session
// uses: the session sends no /key of its own.
func TestPrepareKeysWarmsTheSessionsTemplates(t *testing.T) {
	t.Parallel()
	const key = "skd://itunes.apple.com/p1/c6"
	keys := &fakeWrapper{xor: map[string]int{key: 0x5a, amwrapper.PrefetchKeyURI: 0x11}}
	c := newTestClient(t, keys)

	if err := c.PrepareKeys(context.Background(), "101", []string{amwrapper.PrefetchKeyURI, key, "", key}); err != nil {
		t.Fatalf("PrepareKeys: %v", err)
	}
	session, _ := c.NewDecryptSession(context.Background(), "101")
	plain := []byte("0123456789abcdef")
	for k, x := range map[string]byte{amwrapper.PrefetchKeyURI: 0x11, key: 0x5a} {
		got, err := session.DecryptFragment(k, [][]byte{encrypt(plain, x)})
		if err != nil || string(got[0]) != string(plain) {
			t.Fatalf("DecryptFragment(%s) = %q, %v", k, got, err)
		}
	}
	for _, k := range []string{amwrapper.PrefetchKeyURI, key} {
		if n := keys.callCount(k); n != 1 {
			t.Fatalf("/key calls for %s = %d, want 1", k, n)
		}
	}
	if err := c.PrepareKeys(context.Background(), "101", []string{key, "skd://unknown"}); err == nil {
		t.Fatal("PrepareKeys with a key the wrapper refuses returned nil")
	}
}

// The built-in parser decrypts Temari's public golden sample (track
// 1720704575, MIT) from a /key reply shaped like wrapper-lite's, whose data
// object also carries adamId, keyUri and contentKey.
func TestBuiltInParserDecryptsTheGoldenSample(t *testing.T) {
	t.Parallel()
	read := func(ext string) []byte {
		b, err := os.ReadFile(filepath.Join("..", "fairplay", "testdata", "track_1720704575_s1."+ext))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var data map[string]any
	if err := json.Unmarshal(read("json"), &data); err != nil {
		t.Fatal(err)
	}
	const key = "skd://itunes.apple.com/p1720704575/c6"
	data["adamId"], data["keyUri"], data["contentKey"] = "1720704575", key, "00"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeReply(w, 0, "SUCCESS", data)
	}))
	defer srv.Close()
	c, err := NewClient(config.WrapperConfig{Address: srv.URL, TimeoutSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	dec, err := c.Key(context.Background(), "1720704575", key)
	if err != nil {
		t.Fatalf("Key: %v", err)
	}
	sample := read("ct")
	dec.DecryptSample(sample)
	if !bytes.Equal(sample, read("pt")) {
		t.Fatal("plaintext differs from the golden plaintext")
	}
}

func TestDecryptFragmentRejectsAFragmentWithoutKey(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, &fakeWrapper{xor: map[string]int{}})
	session, _ := c.NewDecryptSession(context.Background(), "1")
	if out, err := session.DecryptFragment("", nil); out != nil || err != nil {
		t.Fatalf("empty fragment = (%v, %v), want (nil, nil)", out, err)
	}
	if _, err := session.DecryptFragment("", [][]byte{make([]byte, 16)}); err == nil {
		t.Fatal("DecryptFragment accepted a fragment with no key URI")
	}
}

func TestPrefetchKeyIsFetchedOnceForAdamIDZero(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var adamIDs sync.Map
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		adamIDs.Store(r.URL.Query().Get("adamId"), true)
		writeReply(w, 0, "SUCCESS", map[string]any{"xor": 7})
	}), amwrapper.WithTemplateCacheSize(1))

	// Fill the one-entry cache with other keys; the prefetch template stays pinned.
	for _, key := range []string{amwrapper.PrefetchKeyURI, "skd://a", "skd://b", amwrapper.PrefetchKeyURI} {
		if _, err := c.Key(context.Background(), "1", key); err != nil {
			t.Fatal(err)
		}
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("/key calls = %d, want 3: the prefetch key once, then skd://a and skd://b", n)
	}
	var got []string
	adamIDs.Range(func(k, _ any) bool { got = append(got, k.(string)); return true })
	if _, ok := adamIDs.Load("0"); !ok || len(got) != 2 {
		t.Fatalf("adamIds sent = %v, want 0 for the prefetch key and 1 for the others", got)
	}
}

func TestKeyTemplateRetries(t *testing.T) {
	t.Parallel()
	ok := func(w http.ResponseWriter) { writeReply(w, 0, "SUCCESS", map[string]any{"xor": 1}) }
	tests := []struct {
		name      string
		fail      func(w http.ResponseWriter)
		failures  int
		wantCalls int
		wantErr   bool
		wantCode  int
	}{
		{
			name: "handler exception after a token refresh",
			fail: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusInternalServerError)
				writeReply(w, 500, "internal error", nil)
			},
			failures: 2, wantCalls: 3,
		},
		{
			name:     "proxy error page",
			fail:     func(w http.ResponseWriter) { http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway) },
			failures: 1, wantCalls: 2,
		},
		{
			name:     "template not captured",
			fail:     func(w http.ResponseWriter) { writeReply(w, 0, "SUCCESS", map[string]any{"contentKey": "x"}) },
			failures: 1, wantCalls: 2,
		},
		{
			name:     "bad request is not retried",
			fail:     func(w http.ResponseWriter) { writeReply(w, 400, "invalid uri for adamId", nil) },
			failures: 99, wantCalls: 1, wantErr: true, wantCode: 400,
		},
		{
			name: "gives up after every retry",
			fail: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusInternalServerError)
				writeReply(w, 500, "internal error", nil)
			},
			failures: 99, wantCalls: 4, wantErr: true, wantCode: 500,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if int(calls.Add(1)) <= tt.failures {
					tt.fail(w)
					return
				}
				ok(w)
			}))
			_, err := c.Key(context.Background(), "1", "skd://k")
			if got := int(calls.Load()); got != tt.wantCalls {
				t.Fatalf("/key calls = %d, want %d", got, tt.wantCalls)
			}
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("Key: %v", err)
				}
				return
			}
			var reply *ReplyError
			if !errors.As(err, &reply) || reply.Code != tt.wantCode || !errors.Is(err, ErrWrapperResponse) {
				t.Fatalf("error = %v, want a ReplyError with code %d wrapping ErrWrapperResponse", err, tt.wantCode)
			}
		})
	}
}

func TestFailedTemplateFetchIsNotCached(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			writeReply(w, 400, "missing uri", nil)
			return
		}
		writeReply(w, 0, "SUCCESS", map[string]any{"xor": 1})
	}))
	if _, err := c.Key(context.Background(), "1", "skd://k"); err == nil {
		t.Fatal("first Key succeeded, want the 400 reply")
	}
	if _, err := c.Key(context.Background(), "1", "skd://k"); err != nil {
		t.Fatalf("second Key: %v", err)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("/key calls = %d, want 2", n)
	}
}

func TestTemplateCacheEvictsTheLeastRecentlyUsedKey(t *testing.T) {
	t.Parallel()
	keys := &fakeWrapper{xor: map[string]int{"skd://a": 1, "skd://b": 2, "skd://c": 3}}
	c := newTestClient(t, keys, amwrapper.WithTemplateCacheSize(2))
	for _, key := range []string{"skd://a", "skd://b", "skd://a", "skd://c", "skd://a", "skd://b"} {
		if _, err := c.Key(context.Background(), "1", key); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]int{"skd://a": keys.callCount("skd://a"), "skd://b": keys.callCount("skd://b"), "skd://c": keys.callCount("skd://c")}
	want := map[string]int{"skd://a": 1, "skd://b": 2, "skd://c": 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("/key calls = %v, want %v (b evicted when c arrived)", got, want)
	}
}

func TestStatusKeyEpochClearsTemplates(t *testing.T) {
	t.Parallel()
	const key = "skd://itunes.apple.com/p1/c6"
	var (
		mu       sync.Mutex
		keyEpoch uint64 = 1
		xorVal          = 0x5a
		keyCalls        = map[string]int{}
	)
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/status":
			writeReply(w, 0, "SUCCESS", map[string]any{
				"regions":  []string{"cn"},
				"keyEpoch": keyEpoch,
			})
		case "/key":
			uri := r.URL.Query().Get("uri")
			keyCalls[uri]++
			writeReply(w, 0, "SUCCESS", map[string]any{"xor": xorVal})
		default:
			http.NotFound(w, r)
		}
	}))

	ctx := context.Background()
	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("initial Status: %v", err)
	}
	if err := c.PrepareKeys(ctx, "101", []string{amwrapper.PrefetchKeyURI, key}); err != nil {
		t.Fatalf("PrepareKeys: %v", err)
	}
	// Same keyEpoch leaves both normal and pinned prefetch templates cached.
	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("repeat Status: %v", err)
	}
	if err := c.PrepareKeys(ctx, "101", []string{amwrapper.PrefetchKeyURI, key}); err != nil {
		t.Fatalf("PrepareKeys after same epoch: %v", err)
	}
	mu.Lock()
	if keyCalls[key] != 1 || keyCalls[amwrapper.PrefetchKeyURI] != 1 {
		t.Fatalf("unexpected refetch on unchanged epoch: %v", keyCalls)
	}
	// Rotate keyEpoch and key value; Status must clear the template cache.
	keyEpoch = 2
	xorVal = 0x33
	mu.Unlock()

	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("rotated Status: %v", err)
	}
	plain := []byte("0123456789abcdef")
	for _, k := range []string{amwrapper.PrefetchKeyURI, key} {
		dec, err := c.Key(ctx, "101", k)
		if err != nil {
			t.Fatalf("Key(%s) after rotation: %v", k, err)
		}
		got := encrypt(plain, 0x33)
		dec.DecryptSample(got)
		if string(got) != string(plain) {
			t.Fatalf("Key(%s) = %q, want %q", k, got, plain)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if keyCalls[key] != 2 || keyCalls[amwrapper.PrefetchKeyURI] != 2 {
		t.Fatalf("keyCalls after rotation = %v, want 2 for each key", keyCalls)
	}
}

func TestStatusInstanceKeyEpochClearsTemplates(t *testing.T) {
	t.Parallel()
	const key = "skd://itunes.apple.com/p2/c6"
	var (
		mu        sync.Mutex
		instances = []map[string]any{
			{"id": "acct-a", "region": "cn", "ready": true, "keyEpoch": 1},
			{"id": "acct-b", "region": "us", "ready": true, "keyEpoch": 1},
		}
		keyCalls int
	)
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/status":
			writeReply(w, 0, "SUCCESS", map[string]any{
				"regions":     []string{"cn", "us"},
				"clientCount": len(instances),
				"ready":       true,
				"instances":   instances,
			})
		case "/key":
			keyCalls++
			writeReply(w, 0, "SUCCESS", map[string]any{"xor": 0x11})
		default:
			http.NotFound(w, r)
		}
	}))

	ctx := context.Background()
	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("Status 1: %v", err)
	}
	if err := c.PrepareKeys(ctx, "101", []string{key}); err != nil {
		t.Fatalf("PrepareKeys 1: %v", err)
	}
	// Bumping one instance's keyEpoch invalidates the cache.
	mu.Lock()
	instances = []map[string]any{
		{"id": "acct-a", "region": "cn", "ready": true, "keyEpoch": 2},
	}
	mu.Unlock()
	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("Status 2: %v", err)
	}
	if err := c.PrepareKeys(ctx, "101", []string{key}); err != nil {
		t.Fatalf("PrepareKeys 2: %v", err)
	}
	mu.Lock()
	gotCalls := keyCalls
	mu.Unlock()
	if gotCalls != 2 {
		t.Fatalf("/key calls = %d, want 2 after instance keyEpoch bump", gotCalls)
	}
}

func TestClearTemplatesWhileFetchInFlight(t *testing.T) {
	t.Parallel()
	const key = "skd://itunes.apple.com/p3/c6"
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			<-release
		}
		writeReply(w, 0, "SUCCESS", map[string]any{"xor": int(n)})
	}))

	plain := []byte("0123456789abcdef")
	done := make(chan error, 1)
	go func() {
		dec, err := c.Key(context.Background(), "101", key)
		if err != nil {
			done <- err
			return
		}
		out := encrypt(plain, 1)
		dec.DecryptSample(out)
		if string(out) != string(plain) {
			done <- fmt.Errorf("first plaintext = %q, want %q", out, plain)
			return
		}
		done <- nil
	}()
	<-started
	c.ClearTemplates()
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("in-flight caller failed: %v", err)
	}
	// The stale in-flight result must not have been inserted into the cleared cache.
	dec, err := c.Key(context.Background(), "101", key)
	if err != nil {
		t.Fatalf("second Key: %v", err)
	}
	out := encrypt(plain, 2)
	dec.DecryptSample(out)
	if string(out) != string(plain) {
		t.Fatalf("second plaintext = %q, want %q", out, plain)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("/key calls = %d, want 2", got)
	}
}
