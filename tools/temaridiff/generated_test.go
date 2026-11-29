package temaridiff

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amdl/tools/temaridiff/internal/transpile"
)

// TestRoundsGenUpToDate fails when the Temari version in go.mod no longer
// translates to amcore-go's committed fairplay/rounds_gen.go, for example
// after a dependency bump changed upstream's rounds_gen.rs or a hand-ported
// helper.
func TestRoundsGenUpToDate(t *testing.T) {
	src, version, err := transpile.Source()
	if err != nil {
		t.Fatal(err)
	}
	want, err := transpile.File(src, version)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/AMDL-Web/amcore-go").CombinedOutput()
	if err != nil {
		t.Fatalf("locate github.com/AMDL-Web/amcore-go: %v: %s", err, strings.TrimSpace(string(out)))
	}
	roundsPath := filepath.Join(strings.TrimSpace(string(out)), "fairplay", "rounds_gen.go")
	got, err := os.ReadFile(roundsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is not the translation of Temari %s; regenerate fairplay/rounds_gen.go in github.com/AMDL-Web/amcore-go", roundsPath, version)
	}
}
