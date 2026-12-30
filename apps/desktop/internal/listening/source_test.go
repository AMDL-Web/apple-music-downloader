package listening

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playerstate"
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
	aac := filepath.Join(dir, "aac.m4a")
	backup := filepath.Join(dir, "copy.m4a")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error", "-f", "lavfi",
		"-i", "anullsrc=r=44100:cl=stereo", "-t", "1", "-c:a", "alac", song,
		"-t", "1", "-c:a", "aac", "-b:a", "256k", aac,
		"-t", "1", "-c:a", "aac", "-b:a", "64k", backup).CombinedOutput(); err != nil {
		t.Fatalf("generate M4A: %v: %s", err, out)
	}
	bad := filepath.Join(dir, "broken.m4a")
	if err := os.WriteFile(bad, []byte("not audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"", "other-login"} {
		src := newSource(fixtureSession(scope, "123", "456"), Start{
			Cache: t.TempDir(),
			Files: map[string][]string{"123": {bad, song}, "456": {bad}},
		})
		engine := player.NewEngine(player.Events{}, player.WithAudioStore(src))
		engine.SetHTTPClient(src.HTTPClient())
		defer engine.Close()
		req := playback.Request{ID: "123", Kind: playback.KindCatalog, Ahead: true}
		for _, stream := range []playerstate.Stream{
			{}, {Level: "high", Policy: "stable"}, {Level: "hires", Policy: "strict", Atmos: "speakers"},
		} {
			req.Quality, req.Policy = stream.Rendition()
			h, err := engine.PrepareSong(t.Context(), t.Context(), src, "first", req)
			if err != nil {
				t.Fatalf("local ALAC lost precedence with %v, %q: %v", stream, scope, err)
			}
			h.Close()
		}
		req.ID = "456"
		if _, err := engine.PrepareSong(t.Context(), t.Context(), src, "second", req); !errors.Is(err, errNoAccount) {
			t.Fatalf("unreadable song should fall through to resolver, got %v", err)
		}
	}
	// Two occurrences of a song can resolve to different completed files.
	// Keep the first handle open while the next one falls back to a copy.
	src := newSource(fixtureSession("", "789"), Start{
		Files:        map[string][]string{"789": {bad, aac, backup}},
		FileBitrates: map[string]int{bad: 32000, aac: 256000, backup: 64000},
	})
	open := func() player.SignalPath {
		t.Helper()
		dl, info, ok := src.Lookup("789", "high")
		if !ok {
			t.Fatal("local AAC was not opened")
		}
		t.Cleanup(func() { dl.Close() })
		return player.SignalPath{
			TrackID: "789", Quality: info.Quality,
			Source:  player.Format{BitRate: info.BitRate},
			Decoded: player.Format{Codec: "aac"},
		}
	}
	current := open()
	// Simulate a drive going offline. Do not rename an open file on Windows.
	src.files["789"][1] = filepath.Join(dir, "unmounted", "aac.m4a")
	next := open()
	if a, b := signal(current).Bitrate, signal(next).Bitrate; a != 256000 || b != 64000 {
		t.Fatalf("next copy changed current bitrate: got %d and %d", a, b)
	}
}

func TestSourceSessionPreferenceCarriesToFollowingSongs(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to generate a local M4A")
	}
	dir := t.TempDir()
	song := filepath.Join(dir, "song.m4a")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "1", "-c:a", "alac", song).CombinedOutput(); err != nil {
		t.Fatalf("generate M4A: %v: %s", err, out)
	}
	src := newSource(fixtureSession("", "123", "456"), Start{
		Cache: t.TempDir(), Files: map[string][]string{"123": {song}, "456": {song}},
	})
	src.preference.Store(&streamOverride{sw: playerstate.StreamSwitch{Slot: playerstate.SlotAtmosEC3}})
	if _, _, ok := src.Lookup("456", "atmos-ec3"); ok {
		t.Fatal("inherited online quality did not bypass the following song's local file")
	}
	src.preference.Store(&streamOverride{sw: playerstate.StreamSwitch{Slot: playerstate.SlotLocal}})
	dl, _, ok := src.Lookup("456", "hires")
	if !ok {
		t.Fatal("inherited local quality did not apply to the following song")
	}
	dl.Close()
}

func TestPrepareDownloadedFLACOffline(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to generate a local FLAC")
	}
	dir := t.TempDir()
	flacPath := filepath.Join(dir, "song.flac")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error", "-f", "lavfi",
		"-i", "sine=frequency=440:sample_rate=96000:duration=1", "-ac", "2",
		"-c:a", "flac", "-sample_fmt", "s32", "-bits_per_raw_sample", "24",
		"-metadata", "REPLAYGAIN_TRACK_GAIN=-7.50 dB",
		"-metadata", "REPLAYGAIN_TRACK_PEAK=0.950000",
		flacPath).CombinedOutput(); err != nil {
		t.Fatalf("generate FLAC: %v: %s", err, out)
	}
	badFLAC := filepath.Join(dir, "broken.flac")
	if err := os.WriteFile(badFLAC, []byte("fLaCnot-a-valid-stream"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"", "other-login"} {
		src := newSource(fixtureSession(scope, "123", "456"), Start{
			Cache: t.TempDir(),
			Files: map[string][]string{"123": {badFLAC, flacPath}, "456": {badFLAC}},
		})
		engine := player.NewEngine(player.Events{}, player.WithAudioStore(src))
		engine.SetHTTPClient(src.HTTPClient())
		defer engine.Close()
		req := playback.Request{ID: "123", Kind: playback.KindCatalog, Ahead: true}
		for _, stream := range []playerstate.Stream{
			{}, {Level: "high", Policy: "stable"}, {Level: "hires", Policy: "strict", Atmos: "speakers"},
		} {
			req.Quality, req.Policy = stream.Rendition()
			h, err := engine.PrepareSong(t.Context(), t.Context(), src, "first", req)
			if err != nil {
				t.Fatalf("local FLAC lost precedence with %v, %q: %v", stream, scope, err)
			}
			if h.Format.Codec != "flac" || h.Format.SampleRate != 96000 || h.Format.BitDepth != 24 {
				h.Close()
				t.Fatalf("unexpected local FLAC format: %+v", h.Format)
			}
			if math.Abs(h.Info.Gain-(-5.50)) > 1e-6 || math.Abs(h.Info.Peak-0.95) > 1e-6 {
				h.Close()
				t.Fatalf("unexpected local FLAC ReplayGain->SoundCheck: gain=%v peak=%v", h.Info.Gain, h.Info.Peak)
			}
			h.Close()
		}
		req.ID = "456"
		if _, err := engine.PrepareSong(t.Context(), t.Context(), src, "second", req); !errors.Is(err, errNoAccount) {
			t.Fatalf("corrupt FLAC should fall through to resolver, got %v", err)
		}
	}
}

func fillAudio(t *testing.T, src *source, key, quality string, rate int) {
	t.Helper()
	open := func(context.Context, http.Header) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("audio")), ContentLength: 5}, nil
	}
	st := &player.StreamInfo{Quality: quality, BitRate: rate, Size: 5}
	dl := src.Download(t.Context(), key, st.Quality, st, player.DownloadOptions{Open: open})
	defer dl.Close()
	until := time.Now().Add(3 * time.Second)
	for !dl.Done() && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if !dl.Done() || dl.Err() != nil {
		t.Fatalf("cache fill: %v", dl.Err())
	}
}

func TestBitrateFollowsOpenedRenditionAcrossQueues(t *testing.T) {
	t.Parallel()
	start := Start{Cache: t.TempDir()}
	src := newSource(fixtureSession("account", "123"), start)
	key := playback.ScopedID("account", "123")
	fillAudio(t, src, key, "high", 256000)
	fillAudio(t, src, key, "efficient", 64000)

	replay := newSource(fixtureSession("account", "123"), start)
	dl, info, ok := replay.Lookup(key, "high")
	if !ok {
		t.Fatal("expected cache hit")
	}
	dl.Close()
	if info.BitRate != 256000 {
		t.Fatalf("cached high rendition BitRate = %d, want 256000", info.BitRate)
	}
	path := player.SignalPath{
		TrackID: "123", Quality: info.Quality,
		Source:  player.Format{BitRate: info.BitRate},
		Decoded: player.Format{Codec: "aac"},
	}
	if got := signal(path).Bitrate; got != 256000 {
		t.Fatalf("bitrate lost on cache replay: %d", got)
	}
	dlEff, infoEff, ok := replay.Lookup(key, "efficient")
	if !ok {
		t.Fatal("expected efficient cache hit")
	}
	dlEff.Close()
	if infoEff.BitRate != 64000 {
		t.Fatalf("cached efficient rendition BitRate = %d, want 64000", infoEff.BitRate)
	}
	path.Decoded.Codec = "alac"
	if signal(path).Bitrate != 0 {
		t.Fatal("AAC bitrate leaked onto non-AAC codec")
	}
}

func TestEmptyCacheDoesNotUseWorkingDirectory(t *testing.T) {
	// Deliberately put a valid cache in the process working directory.
	dir := t.TempDir()
	t.Chdir(dir)
	session := fixtureSession("account", "123")
	key := playback.ScopedID("account", "123")
	disk := newSource(session, Start{Cache: dir})
	fillAudio(t, disk, key, "high", 256000)
	memory := newSource(session, Start{})
	if dl, _, ok := memory.Lookup(key, "high"); ok {
		dl.Close()
		t.Fatal("empty cache path read a file from the working directory")
	}
	if d, err := Inspect(t.Context(), "", "clear", playerstate.AudioPreferences{}); err != nil || d.CacheError || d.CacheBytes != 0 {
		t.Fatalf("memory-only inspection: %+v, %v", d, err)
	}
	if dl, _, ok := disk.Lookup(key, "high"); !ok {
		t.Fatal("clearing a memory-only cache removed a file in the working directory")
	} else {
		dl.Close()
	}
	fillAudio(t, memory, key, "hires", 0)
	if dl, _, ok := disk.Lookup(key, "hires"); ok {
		dl.Close()
		t.Fatal("empty cache path persisted a download")
	}
}

func TestResolveRetriesOnlyTheStaleRendition(t *testing.T) {
	t.Parallel()
	req := playback.Request{ID: "10", Quality: "hires", Policy: playback.QualityPolicy{Mode: playback.Strict}}
	session := fixtureSession("account", req.ID)
	session.resolve = func(_ context.Context, got playback.Request, refresh bool) (*playback.Stream, error) {
		if got.Quality == "high" {
			if refresh {
				t.Error("earlier lossless retry leaked into the next song")
			}
			return &playback.Stream{}, nil
		}
		if !refresh || got.ID != req.ID || got.Quality != req.Quality || got.Policy != req.Policy {
			t.Error("lost refresh or policy when retrying an unavailable tier")
		}
		return nil, playback.ErrQualityUnavailable
	}
	src := newSource(session, Start{})
	src.Invalidate(req)
	if _, err := src.Resolve(t.Context(), playback.Request{ID: req.ID, Quality: "high"}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Resolve(t.Context(), req); !errors.Is(err, playback.ErrQualityUnavailable) || playbackFailure(err) != "quality" {
		t.Fatalf("strict tier failure was not reported: %v", err)
	}
}

func TestStreamOverrideBypassesLocalAndSelectsExactCopy(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to generate local M4A copies")
	}
	dir := t.TempDir()
	alacPath := filepath.Join(dir, "alac.m4a")
	aacPath := filepath.Join(dir, "aac.m4a")
	if out, err := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-loglevel", "error", "-f", "lavfi",
		"-i", "anullsrc=r=44100:cl=stereo", "-t", "1", "-c:a", "alac", alacPath,
		"-t", "1", "-c:a", "aac", "-b:a", "256k", aacPath).CombinedOutput(); err != nil {
		t.Fatalf("generate M4A: %v: %s", err, out)
	}
	src := newSource(fixtureSession("", "123"), Start{
		Cache:        t.TempDir(),
		Files:        map[string][]string{"123": {alacPath, aacPath}},
		FileBitrates: map[string]int{aacPath: 256000},
	})
	// Explicit online override must bypass local files.
	src.override.Store(&streamOverride{song: "123", sw: playerstate.StreamSwitch{Slot: playerstate.SlotHigh}})
	if _, _, ok := src.Lookup("123", "high"); ok {
		t.Fatal("online override still returned local downloaded copy")
	}
	// Explicit local copy #1 must open copy #1 and report LocalIndex=1.
	src.override.Store(&streamOverride{song: "123", sw: playerstate.StreamSwitch{Slot: playerstate.SlotLocal, LocalIndex: 1}})
	dl, info, ok := src.Lookup("123", "high")
	if !ok {
		t.Fatal("local copy #1 not opened")
	}
	defer dl.Close()
	sig := signal(player.SignalPath{
		TrackID: "123", Quality: info.Quality,
		Source:  player.Format{BitRate: info.BitRate},
		Decoded: player.Format{Codec: "aac"},
	})
	if sig.Quality != localQuality || sig.LocalIndex != 1 || sig.Bitrate != 256000 {
		t.Fatalf("local copy #1 signal = %+v, want local index 1 @ 256kbps", sig)
	}
}
