//go:build !js

package listening

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/internal/config"
	"amdl/internal/server"
	"amdl/internal/wrapper"
	"amdl/internal/wrapper/wrappertest"
)

func offlineLibrary(t *testing.T) (*Library, *binding, func(), *atomic.Int32) {
	t.Helper()
	dir := t.TempDir()
	wrappertest.SeedAccount(t, dir, "first", "first@example.test", "143462-1,31", "10001", "")
	wrappertest.SeedAccount(t, dir, "second", "second@example.test", "143462-1,31", "10002", "")
	pool, err := wrapper.Open(dir, wrapper.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetAccountOrder([]string{"first", "second"})
	l := &Library{}
	var opened atomic.Int32
	detach := sync.OnceFunc(l.Attach(server.LocalLibrary{Pool: pool, Hints: playback.NewHintStore(), NewPlaybackTransport: func() *cdnhttp.EdgeTransport {
		opened.Add(1)
		return cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{})
	}}))
	t.Cleanup(detach)
	return l, l.b, detach, &opened
}

func TestOnlineSessionLivesAcrossQueuesButNotAccountChanges(t *testing.T) {
	t.Parallel()
	_, b, detach, opened := offlineLibrary(t)
	start := Start{Cache: t.TempDir()}
	if b.online.owner != nil {
		t.Fatal("attach bound a login")
	}
	owner, err := b.selectAccount(t.Context(), start)
	if err != nil || owner == nil || owner.binding.Scope().AccountID != "first" {
		t.Fatalf("first login: %v", err)
	}
	if opened.Load() != 0 || owner.session != nil {
		t.Fatal("a queue without a stream request opened the helper")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	// Simultaneous opens at a queue boundary must share just one helper.
	for range 8 {
		wg.Go(func() {
			if _, err := b.session(ctx, owner, false); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	first := owner.session
	if first == nil || opened.Load() != 1 {
		t.Fatalf("opened %d transports", opened.Load())
	}
	cancel()
	again, err := b.selectAccount(t.Context(), start)
	if err != nil || again != owner {
		t.Fatalf("queue switch discarded the login: %v", err)
	}
	if got, err := b.session(t.Context(), again, false); err != nil || got != first || !got.Ready() {
		t.Fatalf("second queue did not reuse the helper: %v", err)
	}
	b.Pool.SetSchedulingExcluded([]string{"first"})
	if owner.ctx.Err() == nil || first.Ready() {
		t.Fatal("disabled account still playing")
	}
	if _, err := b.session(t.Context(), owner, false); !errors.Is(err, amsdk.ErrStaleAccount) {
		t.Fatalf("revoked queue regained access: %v", err)
	}
	if opened.Load() != 1 {
		t.Fatal("rebinding started without a play request")
	}
	second, err := b.selectAccount(t.Context(), start)
	if err != nil || second == nil || second.binding.Scope().AccountID != "second" {
		t.Fatalf("second login: %v", err)
	}
	s, err := b.session(t.Context(), second, false)
	if err != nil || s == first {
		t.Fatalf("second login session: %v", err)
	}
	b.Pool.SetSchedulingExcluded(nil)
	if second.ctx.Err() == nil || s.Ready() {
		t.Fatal("demoted login retained its session")
	}
	restored, err := b.selectAccount(t.Context(), start)
	if err != nil || restored == nil {
		t.Fatal(err)
	}
	s, err = b.session(t.Context(), restored, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Pool.Manager().RemoveAccount("first"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-restored.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("logout kept the queue alive")
	}
	if s.Ready() {
		t.Fatal("signed-out session is still ready")
	}
	last, err := b.selectAccount(t.Context(), start)
	if err != nil || last == nil {
		t.Fatal(err)
	}
	s, err = b.session(t.Context(), last, false)
	if err != nil {
		t.Fatal(err)
	}
	detach()
	if s.Ready() || last.ctx.Err() == nil {
		t.Fatal("backend restart left session open")
	}
	if _, err := b.selectAccount(t.Context(), start); !errors.Is(err, context.Canceled) {
		t.Fatalf("detached backend rebound: %v", err)
	}
}

func TestOnlineSessionHonorsDiskOptOutAcrossQueues(t *testing.T) {
	t.Parallel()
	lib, b, _, _ := offlineLibrary(t)
	start := Start{Cache: t.TempDir()}
	open := func() *amsdk.Session {
		t.Helper()
		owner, err := b.selectAccount(t.Context(), start)
		if err != nil || owner == nil {
			t.Fatal(err)
		}
		s, err := b.session(t.Context(), owner, false)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := open()
	first.NoteAudio("123", []string{"lossless"})
	dir := filepath.Join(start.Cache, "resolver")
	if _, err := os.Stat(first.Scope().Dir(dir)); err != nil {
		t.Fatalf("missing account-scoped metadata: %v", err)
	}
	start.CacheMiB = -1
	second := open()
	if first.Ready() || second == first {
		t.Fatal("cache opt-out reused a session with an active disk writer")
	}
	if err := lib.ClearResolverCache(start.Cache); err != nil {
		t.Fatal(err)
	}
	if second.Ready() {
		t.Fatal("clearing the cache left a writer alive")
	}
	open().NoteAudio("456", []string{"lossless"})
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("disk cache recreated while disabled")
	}
}

func TestOnlineDetachFencesFirstOpen(t *testing.T) {
	t.Parallel()
	lib, b, detach, _ := offlineLibrary(t)
	owner, err := b.selectAccount(t.Context(), Start{})
	if err != nil || owner == nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			active := lib.acquire()
			if active == nil {
				return
			}
			defer active.users.Done()
			<-start
			if _, err := active.session(t.Context(), owner, false); err != nil && !errors.Is(err, amsdk.ErrStaleAccount) {
				t.Errorf("open raced with detach: %v", err)
			}
		})
	}
	close(start)
	detach()
	wg.Wait()
	if owner.ctx.Err() == nil || owner.session != nil && owner.session.Ready() {
		t.Fatal("open published a live session after detach")
	}
	if active := lib.acquire(); active != nil {
		active.users.Done()
		t.Fatal("detached library still available")
	}
}

func TestOnlineCacheOptOutDuringQueue(t *testing.T) {
	t.Parallel()
	lib, b, _, opened := offlineLibrary(t)
	start := Start{Cache: t.TempDir()}
	owner, err := b.selectAccount(t.Context(), start)
	if err != nil || owner == nil {
		t.Fatal(err)
	}
	current, err := b.session(t.Context(), owner, false)
	if err != nil {
		t.Fatal(err)
	}
	current.NoteAudio("123", []string{"lossless"})
	dir := filepath.Join(start.Cache, "resolver")
	if _, err := os.Stat(current.Scope().Dir(dir)); err != nil {
		t.Fatal(err)
	}
	// Remove the test files so any subsequent write is visible.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	next, err := b.session(t.Context(), owner, true)
	if err != nil {
		t.Fatal(err)
	}
	next.NoteAudio("456", []string{"lossless"})
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("next track wrote metadata after disk cache was disabled")
	}
	again, err := b.session(t.Context(), owner, true)
	if err != nil || again != next || opened.Load() != 1 || !current.Ready() {
		t.Fatalf("queue interrupted or transport recreated: %v", err)
	}
	if err := lib.ClearResolverCache(start.Cache); err != nil {
		t.Fatal(err)
	}
	if current.Ready() || next.Ready() || owner.ctx.Err() != nil {
		t.Fatal("cache cleanup must close both resolvers without revoking the account")
	}
}

func TestOnlineSessionFollowsStorefrontAndAccount(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	wrappertest.SeedAccount(t, dir, "cn-default", "cn@example.test", "143465-1,31", "10001", "")
	wrappertest.SeedAccount(t, dir, "jp-library", "jp@example.test", "143462-1,31", "10002", "")
	pool, err := wrapper.Open(dir, wrapper.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetAccountOrder([]string{"cn-default", "jp-library"})

	l := &Library{}
	detach := sync.OnceFunc(l.Attach(server.LocalLibrary{Pool: pool, Hints: playback.NewHintStore()}))
	t.Cleanup(detach)
	b := l.b

	// Default CN is active first.
	cnOwner, err := b.selectAccount(t.Context(), Start{Cache: t.TempDir()})
	if err != nil || cnOwner == nil || cnOwner.binding.Scope().AccountID != "cn-default" {
		t.Fatalf("default owner = %+v, err=%v", cnOwner, err)
	}

	// Playing a JP album selects the JP account without disabling CN.
	jpStart := Start{Cache: t.TempDir(), Storefront: "jp"}
	jpOwner, err := b.selectAccount(t.Context(), jpStart)
	if err != nil || jpOwner == nil || jpOwner.binding.Scope().AccountID != "jp-library" || jpOwner.binding.Scope().Storefront != "jp" {
		t.Fatalf("jp owner = %+v, err=%v", jpOwner, err)
	}
	jpSess, err := b.session(t.Context(), jpOwner, false)
	if err != nil || !jpSess.Ready() {
		t.Fatalf("jp session = %v, err=%v", jpSess, err)
	}

	// Unrelated scheduling changes on CN do not revoke an active JP playback owner.
	pool.SetSchedulingExcluded([]string{"cn-default"})
	if jpOwner.ctx.Err() != nil || !jpSess.Ready() {
		t.Fatal("disabling unrelated cn account interrupted jp playback")
	}
	pool.SetSchedulingExcluded(nil)
	if jpOwner.ctx.Err() != nil || !jpSess.Ready() {
		t.Fatal("re-enabling cn default account interrupted jp playback")
	}

	// Stream inventory lookup for the active JP track reuses the JP binding without closing jpSess.
	streamBinding, _, err := b.selectStreamBinding(t.Context(), Track{ID: "123456", Storefront: "jp"})
	if err != nil || streamBinding != jpOwner.binding || streamBinding.Scope().Storefront != "jp" {
		t.Fatalf("stream binding = %v, err=%v", streamBinding, err)
	}
	if !jpSess.Ready() {
		t.Fatal("selectStreamBinding closed the active playback session")
	}

	// Disabling the JP account itself immediately revokes the JP owner.
	pool.SetSchedulingExcluded([]string{"jp-library"})
	if jpOwner.ctx.Err() == nil || jpSess.Ready() {
		t.Fatal("disabling jp account left jp playback alive")
	}
}

func TestRemoteWrapperFallbackAndLocalTakeover(t *testing.T) {
	t.Parallel()
	pool, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: "https://remote.example"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	l := &Library{}
	detach := sync.OnceFunc(l.Attach(server.LocalLibrary{Pool: pool, Hints: playback.NewHintStore()}))
	t.Cleanup(detach)
	b := l.b

	remoteOwner, err := b.selectAccount(t.Context(), Start{Cache: t.TempDir(), Storefront: "jp"})
	if err != nil || remoteOwner == nil || !remoteOwner.binding.IsRemote() || remoteOwner.binding.Scope().Storefront != "jp" {
		t.Fatalf("remote owner = %+v, err=%v", remoteOwner, err)
	}
	if remoteOwner.binding.FairPlayEngine() == nil {
		t.Fatal("expected non-nil FairPlayEngine for remote binding")
	}
	sess, err := b.session(t.Context(), remoteOwner, false)
	if err != nil || !sess.Ready() {
		t.Fatalf("remote session = %v, err=%v", sess, err)
	}

	streamBinding, _, err := b.selectStreamBinding(t.Context(), Track{ID: "123456", Storefront: "jp"})
	if err != nil || streamBinding != remoteOwner.binding || streamBinding.Scope().Storefront != "jp" {
		t.Fatalf("remote stream binding = %v, err=%v", streamBinding, err)
	}

	// Disabling the remote wrapper immediately revokes the owner and session.
	if err := pool.ConfigureRemote(config.WrapperConfig{Enabled: false, Address: "https://remote.example"}); err != nil {
		t.Fatal(err)
	}
	if remoteOwner.ctx.Err() == nil || sess.Ready() {
		t.Fatal("disabling remote wrapper left remote playback alive")
	}
}

func TestHybridPlaybackRoutesCoveredStorefrontToRemote(t *testing.T) {
	t.Parallel()
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "msg": "SUCCESS",
			"data": map[string]any{"ready": true, "regions": []string{"jp"}},
		})
	}))
	defer rw.Close()

	dir := t.TempDir()
	wrappertest.SeedAccount(t, dir, "cn-default", "cn@example.test", "143465-1,31", "10001", "")
	pool, err := wrapper.Open(dir, wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: rw.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	l := &Library{}
	detach := sync.OnceFunc(l.Attach(server.LocalLibrary{Pool: pool, Hints: playback.NewHintStore()}))
	t.Cleanup(detach)
	b := l.b

	jpOwner, err := b.selectAccount(t.Context(), Start{Cache: t.TempDir(), Storefront: "jp"})
	if err != nil || jpOwner == nil || !jpOwner.binding.IsRemote() || jpOwner.binding.Scope().Storefront != "jp" {
		t.Fatalf("hybrid jp owner = %+v, err=%v", jpOwner, err)
	}
	cnOwner, err := b.selectAccount(t.Context(), Start{Cache: t.TempDir(), Storefront: "cn"})
	if err != nil || cnOwner == nil || cnOwner.binding.IsRemote() || cnOwner.binding.Scope().AccountID != "cn-default" {
		t.Fatalf("hybrid cn owner = %+v, err=%v", cnOwner, err)
	}
}
