package app

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"amdl/internal/cloudupload"
)

func TestAudioFilePickerLimits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		size     int64
		accepted bool
	}{
		{"track.M4A", cloudupload.MaxUploadFileBytes, true},
		{"track.mp3", 1, true},
		{"track.FlAc", 1, true},
		{"track.m4a", cloudupload.MaxUploadFileBytes + 1, false},
		{"track.mp3", 0, false},
		{"track.m4a.txt", 1, false},
	} {
		if got := validateAudioFile(tc.name, tc.size) == ""; got != tc.accepted {
			t.Errorf("%q (%d bytes) accepted=%t", tc.name, tc.size, got)
		}
	}
}

func TestScanAudioPathsFSRecursiveAlbumFolderAndCover(t *testing.T) {
	t.Parallel()
	albumDir := filepath.Join(t.TempDir(), "Here, the world!")
	disc1 := filepath.Join(albumDir, "Disc 1")
	macosx := filepath.Join(albumDir, "__MACOSX")
	for _, d := range []string{disc1, macosx} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	makeMP3 := func(title string) []byte {
		frameLen := len(title) + 1
		id3Len := 10 + frameLen
		hdr := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, byte(id3Len), 'T', 'I', 'T', '2', 0, 0, 0, byte(frameLen), 0, 0, 3}
		buf := append(hdr, []byte(title)...)
		payload := make([]byte, 834)
		copy(payload[0:], "\xff\xfb\x90\x00")
		copy(payload[417:], "\xff\xfb\x90\x00")
		return append(buf, payload...)
	}

	if err := os.WriteFile(filepath.Join(disc1, "01-sweet.mp3"), makeMP3("Sweet Escape"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(albumDir, "02-here.mp3"), makeMP3("Here, the world!"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Hidden AppleDouble, __MACOSX junk, companion log, and corrupt audio.
	if err := os.WriteFile(filepath.Join(albumDir, "._01-sweet.mp3"), makeMP3("Ghost"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(macosx, "01-sweet.mp3"), makeMP3("Ghost2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(albumDir, "rip.log"), []byte("log"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(albumDir, "broken.mp3"), []byte("not-mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	var cover bytes.Buffer
	if err := png.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 12, 12))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(albumDir, "cover.png"), cover.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	sel := scanAudioPathsFS([]string{albumDir}, false)
	if sel.Err != "" {
		t.Fatalf("unexpected err: %s", sel.Err)
	}
	if sel.FolderName != "Here, the world!" {
		t.Fatalf("FolderName = %q, want Here, the world!", sel.FolderName)
	}
	if len(sel.Files) != 2 {
		t.Fatalf("found %d files, want 2: %+v", len(sel.Files), sel.Files)
	}
	if sel.Skipped != 1 {
		t.Fatalf("Skipped = %d, want 1 (broken.mp3 only, ignoring rip.log/hidden)", sel.Skipped)
	}
	if len(sel.FolderCover) == 0 {
		t.Fatal("expected normalized cover.png to be captured")
	}
	for _, f := range sel.Files {
		if f.Path == "" || len(f.Data) != 0 || len(f.SHA256Hex) != 64 {
			t.Fatalf("native file should retain Path+SHA256 without keeping Data in RAM: %+v", f)
		}
	}
}
