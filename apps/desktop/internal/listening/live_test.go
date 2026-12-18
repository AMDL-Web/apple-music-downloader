//go:build !js

package listening

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/local"
	"amdl/internal/mvstream"
)

// Opt-in native smoke: a freshly built component and an isolated copy of
// an existing subscription. No login, provisioning, or library writes.
func TestLivePlayer(t *testing.T) {
	exe, account, id := os.Getenv("AMDL_PLAYER_EXE"), os.Getenv("AMDL_PLAYER_ACCOUNT"), os.Getenv("AMDL_PLAYER_SONG")
	if exe == "" || account == "" || id == "" {
		t.Skip("set AMDL_PLAYER_EXE, AMDL_PLAYER_ACCOUNT and AMDL_PLAYER_SONG for real output")
	}
	dirs := isolatedPlayerDirs(t, account)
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
	err = lib.Play(ctx, exe, Start{IDs: []string{id}, Cache: filepath.Join(dirs.Cache, "audio"), Volume: 0.01}, Controls{Commands: commands}, func(st Status) {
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

func isolatedPlayerDirs(t *testing.T, account string) local.Dirs {
	t.Helper()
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
	return dirs
}

// TestLiveEnhancedVideo exercises embedded and remote resolution against an
// isolated account. Only short windows are decoded, never a complete download.
func TestLiveEnhancedVideo(t *testing.T) {
	account, device, id := os.Getenv("AMDL_PLAYER_ACCOUNT"), os.Getenv("AMDL_PLAYER_DEVICE"), os.Getenv("AMDL_PLAYER_MV")
	if account == "" || device == "" || id == "" {
		t.Skip("set AMDL_PLAYER_ACCOUNT, AMDL_PLAYER_DEVICE and AMDL_PLAYER_MV for enhanced playback")
	}
	dirs := isolatedPlayerDirs(t, account)
	var lib Library
	b, err := (local.Backend{Dirs: dirs, AttachLocal: lib.Attach}).Start()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	c, err := client.New(b.Base)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(device)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ImportDRMCredential(ctx, filepath.Base(device), raw, false); err != nil {
		t.Fatal(err)
	}
	req := mvstream.Request{VideoID: id, Enhanced: true, Quality: "best"}
	rv, err := lib.ResolveVideo(ctx, req)
	if err != nil || rv.HLS == nil {
		t.Fatalf("embedded resolve: protocol=%s err=%v", rv.Protocol, err)
	}
	t.Logf("embedded: %s %s + %s, %v, tiers %v", rv.Quality, rv.HLS.Video.Codec, rv.HLS.Audio.Codec, rv.Duration, rv.Available)
	u, stop, err := StartHLSVideoLoopback(ctx, rv)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for _, start := range []string{"0", strconv.Itoa(int(rv.Duration.Seconds() / 2))} {
		cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-ss", start, "-i", u, "-map", "0:v:0", "-map", "0:a:0", "-t", "0.5", "-f", "null", "-")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("decode %s: %v: %s", start, err, out)
		}
		t.Logf("decoded at %s", start)
	}
	stop()
	if len(rv.Available) < 2 {
		return
	}
	if len(rv.Available) > 2 {
		req.Quality = rv.Available[1]
		mid, err := c.ResolvePlayerVideo(ctx, req)
		if err != nil || mid.Quality != req.Quality || !slices.Contains(mid.Available, rv.Quality) {
			t.Fatalf("remote switch: quality=%s tiers=%v err=%v", mid.Quality, mid.Available, err)
		}
		t.Logf("remote: %s %s, tiers %v", mid.Protocol, mid.Quality, mid.Available)
	}
	req.Quality = rv.Available[len(rv.Available)-1]
	res, err := c.ResolvePlayerVideo(ctx, req)
	if err != nil || res.HLS == nil || res.Quality != req.Quality || !slices.Contains(res.Available, rv.Quality) {
		t.Fatalf("remote switch: quality=%s tiers=%v err=%v", res.Quality, res.Available, err)
	}
	reader, err := mvstream.Open(ctx, nil, res.HLS)
	if err != nil {
		t.Fatal(err)
	}
	idx := reader.SegmentIndexForTime(rv.Duration / 2)
	for i := idx; i < min(idx+2, reader.SegmentCount()); i++ {
		v, a, err := reader.ReadSegmentPair(ctx, i, 1)
		if err != nil || len(v)+len(a) == 0 {
			t.Fatalf("segment %d: %v", i, err)
		}
	}
	t.Logf("remote: %s, resumed at timeline index %d, tiers %v", res.Quality, idx, res.Available)
}
