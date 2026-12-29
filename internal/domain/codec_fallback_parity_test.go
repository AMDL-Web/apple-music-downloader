//go:build !js

package domain

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/playback"
)

// TestCodecFallbackJSMirrorMatchesPlayback compiles and executes the real
// codec_fallback_js.go mirror in an isolated stdlib-only temp module and
// verifies exact parity with github.com/SyngUp/amcore-hiro-go/playback across
// the full codec matrix so browser/Wasm and native builds cannot drift.
func TestCodecFallbackJSMirrorMatchesPlayback(t *testing.T) {
	t.Parallel()

	jsSrc, err := os.ReadFile("codec_fallback_js.go")
	if err != nil {
		t.Fatalf("read codec_fallback_js.go: %v", err)
	}
	rewritten := strings.Replace(string(jsSrc), "//go:build js", "", 1)
	rewritten = strings.Replace(rewritten, "package domain", "package main", 1)
	if !strings.Contains(rewritten, "package main") {
		t.Fatal("failed to rewrite codec_fallback_js.go package declaration")
	}

	codecs := []string{
		"",
		"  ",
		"alac",
		"ALAC",
		" alac ",
		"flac",
		"FLAC",
		"ec3",
		"ac3",
		"aac",
		"aac-classic",
		"he",
		"xhe",
		"aac-binaural",
		"aac-downmix",
		"he-binaural",
		"he-downmix",
		"aac-lc",
		"AAC-LC",
		"opus",
		"mp3",
		"unknown",
		" AtMoS ",
	}

	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte("module codecparity\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "mirror.go"), []byte(rewritten), 0o600); err != nil {
		t.Fatal(err)
	}

	codecsJSON, err := json.Marshal(codecs)
	if err != nil {
		t.Fatal(err)
	}
	driver := `package main

import (
	"encoding/json"
	"fmt"
	"os"
)

type output struct {
	Downgrades map[string]bool   ` + "`json:\"downgrades\"`" + `
	Names      map[string]string ` + "`json:\"names\"`" + `
}

func main() {
	var codecs []string
	if err := json.Unmarshal([]byte(` + "`" + string(codecsJSON) + "`" + `), &codecs); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	out := output{
		Downgrades: make(map[string]bool, len(codecs)*len(codecs)),
		Names:      make(map[string]string, len(codecs)),
	}
	for _, req := range codecs {
		out.Names[req] = codecDisplayName(req)
		for _, act := range codecs {
			out.Downgrades[req+"\x00"+act] = isCodecDowngrade(req, act)
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`
	if err := os.WriteFile(filepath.Join(tmpDir, "main.go"), []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(t.Context(), "go", "run", ".")
	cmd.Dir = tmpDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	rawOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run codec_fallback_js.go parity harness: %v\n%s", err, rawOut)
	}

	var got struct {
		Downgrades map[string]bool   `json:"downgrades"`
		Names      map[string]string `json:"names"`
	}
	if err := json.Unmarshal(rawOut, &got); err != nil {
		t.Fatalf("decode parity output: %v\n%s", err, rawOut)
	}

	for _, c := range codecs {
		wantName := playback.CodecDisplayName(c)
		if jsName := got.Names[c]; jsName != wantName {
			t.Errorf("codecDisplayName(%q): js=%q, playback=%q", c, jsName, wantName)
		}
		if nativeName := CodecDisplayName(c); nativeName != wantName {
			t.Errorf("domain.CodecDisplayName(%q) = %q, playback=%q", c, nativeName, wantName)
		}
		for _, act := range codecs {
			wantDowngrade := playback.IsCodecDowngrade(c, act)
			if jsDowngrade := got.Downgrades[c+"\x00"+act]; jsDowngrade != wantDowngrade {
				t.Errorf("isCodecDowngrade(%q, %q): js=%t, playback=%t", c, act, jsDowngrade, wantDowngrade)
			}
			if nativeDowngrade := isCodecDowngrade(c, act); nativeDowngrade != wantDowngrade {
				t.Errorf("domain.isCodecDowngrade(%q, %q) = %t, playback=%t", c, act, nativeDowngrade, wantDowngrade)
			}
		}
	}
}
