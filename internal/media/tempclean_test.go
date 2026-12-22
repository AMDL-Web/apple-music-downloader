package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanupStaleTempRemovesOnlyDownloaderArtifacts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Downloader scratch artifacts (files and ffmpeg working dirs) that a crash
	// could have left behind.
	stale := []string{"raw-abc.mp4", "dec-xyz.mp4", "flat-1.m4a", "motion-42.mp4", ".mp4tag-shell-999"}
	staleDirs := []string{"fix-9", "check-2"}
	// Unrelated content and resumable checkpoints must survive. Recovered jobs
	// need the latter after startup cleanup has run.
	keep := []string{"keep.txt", "config.yaml", "MyAlbum.m4a", "resume-abc.mp4", "resume-abc.mp4.json"}
	keepDirs := []string{"resume-job-abc"}

	for _, name := range append(append([]string{}, stale...), keep...) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range staleDirs {
		if err := os.MkdirAll(filepath.Join(dir, name, "inner"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range keepDirs {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	CleanupStaleTemp(dir, nil)

	for _, name := range append(append([]string{}, stale...), staleDirs...) {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("stale artifact %q not removed (err=%v)", name, err)
		}
	}
	for _, name := range keep {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("unrelated file %q was removed: %v", name, err)
		}
	}
	for _, name := range keepDirs {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("resumable directory %q was removed: %v", name, err)
		}
	}
}

// A startup sweep keeps non-empty checkpoints of live owners and removes both
// stale owners and empty live owner directories.
func TestCleanupStaleResumeKeepsLiveOwners(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	liveWithFile := resumeOwnerDir(dir, "album:1")
	liveEmpty := resumeOwnerDir(dir, "album:3")
	gone := resumeOwnerDir(dir, "album:2")
	for _, d := range []string{liveWithFile, liveEmpty, gone} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{liveWithFile, gone} {
		if err := os.WriteFile(filepath.Join(d, "resume-track.mp4"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate an orphaned detached trash folder left behind if the process
	// crashed between DetachRecordArtifacts and os.RemoveAll.
	orphanedOwner := resumeOwnerDir(dir, "album:4")
	if err := os.MkdirAll(orphanedOwner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanedOwner, "resume-track.mp4"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cleanup := detachResumeOwner(dir, "album:4"); cleanup == nil {
		t.Fatal("detachResumeOwner returned nil for existing directory")
	}

	CleanupStaleResume(dir, []string{"album:1", "album:3"}, nil)
	if _, err := os.Stat(filepath.Join(liveWithFile, "resume-track.mp4")); err != nil {
		t.Errorf("a live record's checkpoints went: %v", err)
	}
	if _, err := os.Stat(liveEmpty); !os.IsNotExist(err) {
		t.Errorf("an empty live owner folder stayed: %v", err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Errorf("a deleted or completed record's checkpoints stay: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(liveWithFile) {
		t.Errorf("remaining temp entries = %v, want only live owner %q", entries, filepath.Base(liveWithFile))
	}
}
