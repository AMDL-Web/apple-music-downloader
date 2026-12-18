package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the actual linker, worker, imports and Go execution. A synthetic
// copy of today's section layout would miss incompatibilities on Go upgrades.
func TestPrepareLinkedUI(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	guest := filepath.Join(t.TempDir(), "guest.wasm")
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags=-w", "-o", guest, "./testdata/guest.go")
	build.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("link: %v\n%s", err, b)
	}
	src, err := os.ReadFile(guest)
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(src)
	out, ok := prepareUI(src)
	if !ok || !bytes.Equal(src, original) {
		t.Fatal("failed to prepare a copy of the linked module")
	}
	for _, bad := range [][]byte{nil, src[:7], src[:len(src)/2], src[:len(src)-1],
		append(bytes.Clone(src), 8, 1, 0), // no startup code allowed
		bytes.Replace(src, []byte("gojs"), []byte("test"), 1),
		out, // already processed and stripped
	} {
		if _, ok := prepareUI(bad); ok {
			t.Fatal("accepted incompatible link format")
		}
	}
	if err := os.WriteFile(guest, out, 0600); err != nil {
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required to execute the js/wasm test module")
	}
	goroot, err := goEnv("GOROOT")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, node, "testdata/run.cjs", goroot, guest)
	if b, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(b)) != "新しい曲 SIDE A recovered" {
		t.Fatalf("compiled application: %v\n%s", err, b)
	}
}
