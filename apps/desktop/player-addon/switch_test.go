//go:build !js

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playeripc"
)

func TestSwitchStreamPreservesTransport(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to generate local renditions")
	}
	dir := t.TempDir()
	alac, flac := filepath.Join(dir, "song.m4a"), filepath.Join(dir, "copy.flac")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "30", "-c:a", "alac", alac,
		"-t", "30", "-c:a", "flac", flac).CombinedOutput(); err != nil {
		t.Fatalf("generate renditions: %v: %s", err, out)
	}
	fi, err := os.Stat(flac)
	if err != nil {
		t.Fatal(err)
	}
	// Hold back the incoming stream while the old decoder must still play.
	allow := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("level") == playeripc.SlotHigh:
			<-r.Context().Done()
		case r.URL.Query().Get("level") == playeripc.SlotEfficient:
			w.WriteHeader(http.StatusNotAcceptable)
		case r.URL.Path == "/resolve/123":
			select {
			case <-allow:
			case <-r.Context().Done():
				return
			}
			json.NewEncoder(w).Encode(playback.Stream{Type: "flac", Codec: "flac", Quality: playeripc.SlotLossless, Size: fi.Size()})
		default:
			http.ServeFile(w, r, flac)
		}
	}))
	defer server.Close()
	host, addon := net.Pipe()
	if err := host.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer addon.Close()
		done <- run(addon, addon)
	}()
	defer func() {
		host.Close() // May interrupt a status write as well as the command reader.
		if err := <-done; err != nil && !errors.Is(err, io.ErrClosedPipe) {
			t.Error(err)
		}
	}()
	enc, dec := json.NewEncoder(host), json.NewDecoder(host)
	send := func(v any) {
		t.Helper()
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(match func(playeripc.Status) bool) playeripc.Status {
		t.Helper()
		for {
			var st playeripc.Status
			if err := dec.Decode(&st); err != nil {
				t.Fatal(err)
			}
			if st.Failure != "" {
				t.Fatalf("playback failed: %+v", st)
			}
			if st.SwitchFailure != "" && !match(st) {
				t.Fatalf("unexpected switch failure: %+v", st)
			}
			if match(st) {
				return st
			}
		}
	}
	var switchID uint64
	selectStream := func(slot string) {
		switchID++
		send(playeripc.Command{Action: "switchStream", StreamSwitch: &playeripc.StreamSwitch{Slot: slot}, SwitchID: switchID})
	}
	wait(func(st playeripc.Status) bool { return st.Protocol == playeripc.Protocol })
	send(playeripc.Start{IDs: []string{"123"}, Files: map[string][]string{"123": {alac}}, Cache: t.TempDir(), Base: server.URL})
	wait(func(st playeripc.Status) bool { return st.Playing })
	send(playeripc.Command{Action: "seek", Value: 12})
	wait(func(st playeripc.Status) bool { return st.Position >= 12*time.Second })
	selectStream(playeripc.SlotLossless)
	before := wait(func(st playeripc.Status) bool { return st.Switching })
	if before.Loading || !before.Playing || before.Codec != "alac" {
		t.Fatalf("old stream stopped before replacement resolved: %+v", before)
	}
	wait(func(st playeripc.Status) bool { return st.Position > before.Position })
	close(allow)
	switched := wait(func(st playeripc.Status) bool {
		return st.SwitchID == switchID && !st.Switching && st.Codec == "flac" && !st.Loading
	})
	if !switched.Playing || switched.Position < 11*time.Second {
		t.Fatalf("playing switch restarted: %+v", switched)
	}

	send(playeripc.Command{Action: "pause"})
	paused := wait(func(st playeripc.Status) bool { return !st.Playing && !st.Loading })
	selectStream(playeripc.SlotHigh)
	loading := wait(func(st playeripc.Status) bool { return st.Switching })
	if loading.Playing || loading.Loading || loading.Position < 11*time.Second || loading.Duration != paused.Duration {
		t.Fatalf("lost progress during switch: %+v", loading)
	}
	send(playeripc.Command{Action: "seek", Value: 18})
	selectStream(playeripc.SlotLocal)
	switched = wait(func(st playeripc.Status) bool {
		return st.SwitchID == switchID && !st.Switching && st.Codec == "alac" && !st.Loading
	})
	if switched.Playing || switched.Position < 17*time.Second || switched.Position > 19*time.Second {
		t.Fatalf("superseding switch lost paused seek: %+v", switched)
	}

	selectStream(playeripc.SlotHigh)
	wait(func(st playeripc.Status) bool { return st.Switching })
	send(playeripc.Command{Action: "playAt", Value: 0})
	restarted := wait(func(st playeripc.Status) bool { return !st.Loading && !st.Switching })
	if !restarted.Playing || restarted.Position >= time.Second {
		t.Fatalf("explicit replay inherited pending switch: %+v", restarted)
	}
	selectStream(playeripc.SlotEfficient)
	failed := wait(func(st playeripc.Status) bool { return st.SwitchFailure != "" })
	if failed.SwitchFailure != "quality" || !failed.Playing || failed.Codec != "alac" {
		t.Fatalf("failed switch interrupted playback: %+v", failed)
	}
}
