package store

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/demo"
	"amdl/internal/themes"
)

func TestThemesSyncAcrossTwoClientsViaSSE(t *testing.T) {
	t.Parallel()
	b := demo.New(func() time.Time { return time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC) })
	c1, err := client.NewWith(demo.Address, b.Transport())
	if err != nil {
		t.Fatal(err)
	}
	c2, err := client.NewWith(demo.Address, b.Transport())
	if err != nil {
		t.Fatal(err)
	}

	ch1 := make(chan func(), 128)
	ch2 := make(chan func(), 128)
	s1 := New(func(fn func()) { ch1 <- fn }, nil)
	s2 := New(func(fn func()) { ch2 <- fn }, nil)
	t.Cleanup(func() {
		s1.Connect(nil)
		s2.Connect(nil)
	})
	s1.Connect(c1)
	s2.Connect(c2)

	drainUntil := func(cond func() bool) {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for !cond() {
			select {
			case fn := <-ch1:
				fn()
			case fn := <-ch2:
				fn()
			case <-deadline:
				t.Fatal("timed out waiting for multi-client theme sync")
			}
		}
	}

	drainUntil(func() bool { return s1.Themes.Loaded && s2.Themes.Loaded && s2.Conn.Phase == client.Live })

	// Save & activate a custom theme on Client 1.
	saved := false
	s1.SaveCustomTheme(themes.Theme{
		Version: themes.SchemaVersion,
		ID:      "neon-sync",
		Name:    "Neon Sync",
		Dark: &themes.Colors{
			Ground:  "#0c1018",
			Surface: "#141b28",
			Fg:      "#edf2fc",
			Muted:   "#98a4bc",
			Accent:  "#38bdf8",
		},
	}, true, func(_ themes.Theme, err error) {
		if err != nil {
			t.Errorf("SaveCustomTheme failed: %v", err)
		}
		saved = true
	})

	drainUntil(func() bool {
		return saved && s2.Themes.Active.ThemeID == "neon-sync" && s2.Themes.CustomTheme("neon-sync") != nil
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// SaveCustomTheme with activate=true must snapshot Themes.Active on the UI
// thread before spawning its goroutine so concurrent LoadThemes responses
// (e.g. triggered by the backend's SSE themes_changed event after PUT) never
// race with SaveCustomTheme reading the current selection.
func TestSaveCustomThemeActivateDoesNotRaceWithLoadThemes(t *testing.T) {
	t.Parallel()
	b := demo.New(func() time.Time { return time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC) })
	base := b.Transport()

	var (
		mu         sync.Mutex
		gateActive bool
		putReady   chan struct{}
		getReady   chan struct{}
		release    chan struct{}
	)
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		active := gateActive
		pr, gr, rel := putReady, getReady, release
		mu.Unlock()
		if !active {
			return resp, nil
		}
		if req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/api/v1/themes/") && req.URL.Path != "/api/v1/themes/active" {
			select {
			case pr <- struct{}{}:
			default:
			}
			<-rel
		} else if req.Method == http.MethodGet && req.URL.Path == "/api/v1/themes" {
			select {
			case gr <- struct{}{}:
			default:
			}
			<-rel
		}
		return resp, nil
	})

	c, err := client.NewWith(demo.Address, rt)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan func(), 128)
	s := New(func(fn func()) { ch <- fn }, nil)
	t.Cleanup(func() { s.Connect(nil) })
	s.Connect(c)

	drainUntil := func(cond func() bool) {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for !cond() {
			select {
			case fn := <-ch:
				fn()
			case <-deadline:
				t.Fatal("timed out waiting for theme operation")
			}
		}
	}
	drainUntil(func() bool { return s.Themes.Loaded })

	pr, gr, rel := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	mu.Lock()
	putReady, getReady, release = pr, gr, rel
	gateActive = true
	mu.Unlock()

	saved := false
	s.SaveCustomTheme(themes.Theme{
		Version: themes.SchemaVersion,
		ID:      "race-check",
		Name:    "Race Check",
		Dark: &themes.Colors{
			Ground:  "#0c1018",
			Surface: "#141b28",
			Fg:      "#edf2fc",
			Muted:   "#98a4bc",
			Accent:  "#38bdf8",
		},
	}, true, func(_ themes.Theme, err error) {
		if err != nil {
			t.Errorf("SaveCustomTheme failed: %v", err)
		}
		saved = true
	})
	s.LoadThemes()

	select {
	case <-pr:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for PUT /api/v1/themes/race-check")
	}
	select {
	case <-gr:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for GET /api/v1/themes")
	}

	// Unblock both HTTP responses simultaneously so SaveCustomTheme's goroutine
	// and LoadThemes' UI-thread callback execute concurrently.
	mu.Lock()
	gateActive = false
	mu.Unlock()
	close(rel)

	drainUntil(func() bool { return saved && !s.Themes.Loading && s.Themes.Active.ThemeID == "race-check" })
}

// A stale GET /api/v1/themes response captured before SaveCustomTheme activated
// a custom theme must not overwrite Themes.Active when it arrives on the UI
// thread after SaveCustomTheme's completion callback (even without SSE).
func TestStaleLoadThemesDoesNotOverwriteSaveCustomThemeActivation(t *testing.T) {
	t.Parallel()
	b := demo.New(func() time.Time { return time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC) })
	base := b.Transport()

	var (
		mu          sync.Mutex
		gateGet     bool
		getCaptured chan struct{}
		releaseGet  chan struct{}
	)
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		hold := gateGet && req.Method == http.MethodGet && req.URL.Path == "/api/v1/themes"
		capCh, relCh := getCaptured, releaseGet
		if hold {
			gateGet = false
		}
		mu.Unlock()
		if hold {
			close(capCh)
			<-relCh
		}
		return resp, nil
	})

	c, err := client.NewWith(demo.Address, rt)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan func(), 128)
	s := New(func(fn func()) { ch <- fn }, nil)
	t.Cleanup(func() { s.Connect(nil) })
	s.Connect(c)

	drainUntil := func(cond func() bool) {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for !cond() {
			select {
			case fn := <-ch:
				fn()
			case <-deadline:
				t.Fatal("timed out waiting for theme operation")
			}
		}
	}
	drainUntil(func() bool { return s.Themes.Loaded })

	capCh, relCh := make(chan struct{}), make(chan struct{})
	mu.Lock()
	getCaptured, releaseGet = capCh, relCh
	gateGet = true
	mu.Unlock()

	// Start LoadThemes so it captures the pre-activation snapshot ("default"),
	// then hold its response while SaveCustomTheme activates "stale-guard".
	s.LoadThemes()
	select {
	case <-capCh:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for GET /api/v1/themes")
	}

	saved := false
	s.SaveCustomTheme(themes.Theme{
		Version: themes.SchemaVersion,
		ID:      "stale-guard",
		Name:    "Stale Guard",
		Dark: &themes.Colors{
			Ground:  "#0c1018",
			Surface: "#141b28",
			Fg:      "#edf2fc",
			Muted:   "#98a4bc",
			Accent:  "#38bdf8",
		},
	}, true, func(_ themes.Theme, err error) {
		if err != nil {
			t.Errorf("SaveCustomTheme failed: %v", err)
		}
		saved = true
	})
	drainUntil(func() bool { return saved && s.Themes.Active.ThemeID == "stale-guard" })

	// Release the stale GET response after SaveCustomTheme already settled.
	close(relCh)
	drainUntil(func() bool { return !s.Themes.Loading })
	if got := s.Themes.Active.ThemeID; got != "stale-guard" {
		t.Fatalf("stale LoadThemes overwrote active theme: got %q, want %q", got, "stale-guard")
	}
}
