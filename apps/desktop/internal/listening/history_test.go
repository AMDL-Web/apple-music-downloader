//go:build !js

package listening

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/apps/desktop/internal/playeripc"
)

func TestListeningHistoryConsentAndAccountLifetime(t *testing.T) {
	t.Parallel()
	l, b, detach, opened := offlineLibrary(t)
	owner, err := b.selectAccount(Start{})
	if err != nil || owner == nil {
		t.Fatalf("choose account: %v", err)
	}
	start := playeripc.Activity{Kind: "start", ID: "123"}
	seek := playeripc.Activity{Kind: "seek", ID: "123"}
	// Block session creation until consent is revoked. This also exercises
	// back pressure without depending on the speed of any external service.
	func() {
		b.online.Lock()
		defer b.online.Unlock()
		l.record(b, owner, start)
		if l.history != nil {
			t.Fatal("history enabled by default")
		}
		l.SetListeningHistory(true)
		l.record(b, owner, seek)
		if l.history.owner != nil {
			t.Fatal("seek opened a session for a song started before opt-in")
		}
		l.record(b, owner, start)
		first := l.history
		if first.owner != owner {
			t.Fatal("play failed to bind history to its account")
		}
		l.SetListeningHistory(false)
		l.record(b, owner, start)
		if l.history != nil {
			t.Fatal("late start reopened history after opt-out")
		}

		l.SetListeningHistory(true)
		l.record(b, owner, start)
		second := l.history
		for range cap(second.events) + 1 {
			l.record(b, owner, seek)
		}
		if l.history.owner != nil {
			t.Fatal("overloaded sender retained an incomplete play")
		}
		l.record(b, owner, start)
		if l.history.owner != owner || l.history == second {
			t.Fatal("new play did not recover from overload")
		}
		b.online.revokeLocked()
		l.record(b, owner, start)
	}()
	b.users.Wait()
	detach()
	if l.history != nil || opened.Load() != 0 {
		t.Fatalf("revoked work survived detach, sessions=%d", opened.Load())
	}
}

// Exercise our dispatch through the real reporter with a loopback destination.
// The SDK owns the payload format. No Apple account is involved.
func TestListeningHistoryDispatch(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	offline := func(context.Context) (string, error) { return "test", nil }
	r := activity.New(activity.Config{Endpoint: srv.URL, HTTPClient: srv.Client(), DeveloperToken: offline, MediaUserToken: offline})
	events := make(chan playeripc.Activity, 5)
	start := playeripc.Activity{Kind: "start", ID: "123", Duration: time.Minute}
	events <- playeripc.Activity{Kind: "seek", ID: "123"}
	events <- start
	events <- start
	events <- playeripc.Activity{Kind: "seek", ID: "123", From: time.Second, Position: 5 * time.Second}
	events <- playeripc.Activity{Kind: "end", ID: "123", Position: 10 * time.Second, Reason: activity.EndExited}
	close(events)
	opened := 0
	runHistory(t.Context(), events, func() (*activity.Reporter, error) {
		opened++
		if opened == 1 {
			return nil, errors.New("unavailable")
		}
		return r, nil
	}, nil)
	r.Flush(3 * time.Second)
	if opened != 2 || posts.Load() != 4 {
		t.Fatalf("expected retry on next play, a start, both ends of the seek and a stop, opens=%d posts=%d", opened, posts.Load())
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelled := make(chan playeripc.Activity, 1)
	cancelled <- start
	close(cancelled)
	runHistory(ctx, cancelled, func() (*activity.Reporter, error) { cancel(); return r, nil }, nil)
	r.Flush(3 * time.Second)
	if posts.Load() != 4 {
		t.Fatal("opt-out during account lookup reported a new play")
	}
}
