package store

import (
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
