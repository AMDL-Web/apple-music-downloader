//go:build !js

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playeripc"
)

// Exercise the SDK's actual cache probe and decoder without opening a device.
func TestPrepareDownloadedSongOffline(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to generate a local M4A")
	}
	dir := t.TempDir()
	song := filepath.Join(dir, "song.m4a")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error", "-f", "lavfi",
		"-i", "anullsrc=r=44100:cl=stereo", "-t", "1", "-c:a", "alac", song).CombinedOutput(); err != nil {
		t.Fatalf("generate M4A: %v: %s", err, out)
	}
	bad := filepath.Join(dir, "broken.m4a")
	if err := os.WriteFile(bad, []byte("not audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"", "other-login"} {
		src := newSource(t.Context(), playeripc.Start{
			Scope: scope, Cache: t.TempDir(),
			Files: map[string][]string{"123": {bad, song}, "456": {bad}},
		})
		engine := player.NewEngine(player.Events{}, player.WithAudioStore(src))
		engine.SetHTTPClient(src.HTTPClient())
		defer engine.Close()
		req := playback.Request{ID: "123", Quality: "lossless", Kind: playback.KindCatalog, Ahead: true}
		h, err := engine.PrepareSong(t.Context(), t.Context(), src, "first", req)
		if err != nil {
			t.Fatal(err)
		}
		h.Close()
		req.ID = "456"
		if _, err := engine.PrepareSong(t.Context(), t.Context(), src, "second", req); !errors.Is(err, errNoAccount) {
			t.Fatalf("unreadable song should fall through to resolver, got %v", err)
		}
	}
}
