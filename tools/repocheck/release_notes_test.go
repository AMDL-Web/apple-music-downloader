package repocheck

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestStructuredReleaseNotesStrictContract enforces that every curated release
// notes file newer than v2.7.0 in .github/release-notes/ passes the canonical
// structured schema linter (.github/scripts/lint-release-notes.mjs). Because
// tools/repocheck runs in both light and full CI jobs (as well as local
// make verify-changed), malformed release notes are blocked at PR time rather
// than failing during release publication.
func TestStructuredReleaseNotesStrictContract(t *testing.T) {
	t.Parallel()
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node is required to lint structured release notes: %v", err)
	}
	root := filepath.Join("..", "..")
	script := filepath.Join(root, ".github", "scripts", "lint-release-notes.mjs")
	notesDir := filepath.Join(root, ".github", "release-notes")
	cmd := exec.Command(nodeBin, script, "--dir", notesDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lint-release-notes.mjs failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
