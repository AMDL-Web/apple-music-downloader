//go:build !js

package listening

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/local"
)

// Opt-in native smoke: a freshly built component and an isolated copy of
// an existing subscription. No login, provisioning, or library writes.
func TestLivePlayer(t *testing.T) {
	exe, account, id := os.Getenv("AMDL_PLAYER_EXE"), os.Getenv("AMDL_PLAYER_ACCOUNT"), os.Getenv("AMDL_PLAYER_SONG")
	if exe == "" || account == "" || id == "" {
		t.Skip("set AMDL_PLAYER_EXE, AMDL_PLAYER_ACCOUNT and AMDL_PLAYER_SONG for real output")
	}
	dir := t.TempDir()
	dirs := local.Dirs{Data: filepath.Join(dir, "data"), Cache: filepath.Join(dir, "cache"), Music: filepath.Join(dir, "music")}
	dest := filepath.Join(dirs.AccountsDir(), "accounts", "test")
	if err := os.MkdirAll(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"session.json", "device.json"} {
		raw, err := os.ReadFile(filepath.Join(account, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var lib Library
	b, err := (local.Backend{Dirs: dirs, AttachLocal: lib.Attach}).Start()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	commands := make(chan Command, 4)
	step := 0
	lyrics := make(chan int, 1)
	err = lib.Play(ctx, exe, Start{IDs: []string{id}, Cache: filepath.Join(dir, "audio"), Volume: 0.01}, Controls{Commands: commands}, func(st Status) {
		if st.Failure != "" {
			t.Errorf("play: %s", st.Failure)
			cancel()
			return
		}
		switch step {
		case 0:
			if st.Playing && st.Position > 250*time.Millisecond {
				t.Logf("%s: output at %v / %v", st.Codec, st.Position, st.Duration)
				commands <- Command{Action: "pause"}
				step++
			}
		case 1:
			if !st.Playing {
				commands <- Command{Action: "seek", Value: 3}
				commands <- Command{Action: "resume"}
				step++
			}
		case 2:
			if st.Playing && st.Position > 3*time.Second {
				select {
				case n := <-lyrics:
					t.Logf("after seek: %v; lyrics: %d lines", st.Position, n)
					step++
					cancel()
				default:
				}
			}
		}
	}, func(_ string, lines []Line) { lyrics <- len(lines) })
	if step != 3 {
		t.Fatalf("stopped at step %d: %v", step, err)
	}
}
