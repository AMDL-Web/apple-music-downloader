package app

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"amdl/apps/desktop/locales"
	"amdl/internal/cloudupload"
	"amdl/internal/themes"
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

func TestImageFilePickerSpecsAndBoundedRead(t *testing.T) {
	t.Parallel()
	wall := wallpaperImageSpec()
	cover := cloudCoverImageSpec()

	if wall.maxBytes != themes.MaxAssetBytes {
		t.Fatalf("wallpaper maxBytes=%d, want themes.MaxAssetBytes (%d)", wall.maxBytes, themes.MaxAssetBytes)
	}
	if !slices.Contains(wall.extensions, "webp") || !slices.Contains(wall.mimeTypes, "image/webp") {
		t.Fatalf("wallpaper spec must preserve WebP support: %+v", wall)
	}
	if wall.title != locales.SettingsThemeChooseImage() {
		t.Fatalf("wallpaper title=%q, want localized %q", wall.title, locales.SettingsThemeChooseImage())
	}

	if cover.maxBytes != cloudupload.MaxUploadArtworkBytes {
		t.Fatalf("cloud cover maxBytes=%d, want cloudupload.MaxUploadArtworkBytes (%d)", cover.maxBytes, cloudupload.MaxUploadArtworkBytes)
	}
	if slices.Contains(cover.extensions, "webp") || slices.Contains(cover.mimeTypes, "image/webp") {
		t.Fatalf("cloud cover spec must exclude WebP: %+v", cover)
	}
	if cover.title != locales.CloudChangeCover() || cover.invalid != locales.CloudInvalidCover() {
		t.Fatalf("cloud cover title/err mismatch: %+v", cover)
	}

	// Size validation across wallpaper (12 MiB) vs cloud cover (32 MiB) boundaries.
	if msg := validatePickedImageSize(0, cover); msg != locales.CloudInvalidCover() {
		t.Errorf("0-byte cover err=%q, want %q", msg, locales.CloudInvalidCover())
	}
	if msg := validatePickedImageSize(themes.MaxAssetBytes+1, wall); msg != locales.SettingsThemeInvalidImage() {
		t.Error("12 MiB + 1 wallpaper must fail")
	}
	if msg := validatePickedImageSize(themes.MaxAssetBytes+1, cover); msg != "" {
		t.Errorf("12 MiB + 1 cloud cover must succeed (backend allows 32 MiB), got %q", msg)
	}
	if msg := validatePickedImageSize(cloudupload.MaxUploadArtworkBytes, cover); msg != "" {
		t.Errorf("32 MiB cloud cover must succeed, got %q", msg)
	}
	if msg := validatePickedImageSize(cloudupload.MaxUploadArtworkBytes+1, cover); msg != locales.CloudInvalidCover() {
		t.Errorf("32 MiB + 1 cloud cover err=%q, want %q", msg, locales.CloudInvalidCover())
	}

	// Bounded native read: valid PNG succeeds; empty & oversized sparse files fail cleanly without reading past limit.
	dir := t.TempDir()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	validPath := filepath.Join(dir, "ok.png")
	if err := os.WriteFile(validPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	name, ct, raw, errMsg := readPickedImageFile(validPath, cover)
	if errMsg != "" || name != "ok.png" || ct != "image/png" || len(raw) != buf.Len() {
		t.Fatalf("valid read = (%q, %q, %d, %q)", name, ct, len(raw), errMsg)
	}

	emptyPath := filepath.Join(dir, "empty.png")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, msg := readPickedImageFile(emptyPath, cover); msg != locales.CloudInvalidCover() {
		t.Errorf("empty cover err=%q, want %q", msg, locales.CloudInvalidCover())
	}

	overWall := filepath.Join(dir, "13m.png")
	f13, err := os.Create(overWall)
	if err != nil {
		t.Fatal(err)
	}
	_ = f13.Truncate(themes.MaxAssetBytes + 1)
	_ = f13.Close()
	if _, _, _, msg := readPickedImageFile(overWall, wall); msg != wall.invalid {
		t.Errorf("13 MiB wallpaper err=%q, want %q", msg, wall.invalid)
	}

	overCover := filepath.Join(dir, "33m.png")
	f33, err := os.Create(overCover)
	if err != nil {
		t.Fatal(err)
	}
	_ = f33.Truncate(cloudupload.MaxUploadArtworkBytes + 1)
	_ = f33.Close()
	if _, _, _, msg := readPickedImageFile(overCover, cover); msg != locales.CloudInvalidCover() {
		t.Errorf("33 MiB cover err=%q, want %q", msg, locales.CloudInvalidCover())
	}
}
