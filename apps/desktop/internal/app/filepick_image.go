package app

import (
	"io"
	"net/http"
	"os"
	"path/filepath"

	"amdl/apps/desktop/locales"
	"amdl/internal/themes"
)

type imagePickSpec struct {
	title      string
	filterName string
	extensions []string
	mimeTypes  []string
	maxBytes   int64
	invalid    string
}

func wallpaperImageSpec() imagePickSpec {
	return imagePickSpec{
		title:      locales.SettingsThemeChooseImage(),
		filterName: "PNG, JPEG, WebP",
		extensions: []string{"png", "jpg", "jpeg", "webp"},
		mimeTypes:  []string{"image/png", "image/jpeg", "image/webp"},
		maxBytes:   themes.MaxAssetBytes,
		invalid:    locales.SettingsThemeInvalidImage(),
	}
}

func cloudCoverImageSpec() imagePickSpec {
	return imagePickSpec{
		title:      locales.CloudChangeCover(),
		filterName: "JPEG, PNG",
		extensions: []string{"png", "jpg", "jpeg"},
		mimeTypes:  []string{"image/png", "image/jpeg"},
		maxBytes:   maxFolderCoverBytes,
		invalid:    locales.CloudInvalidCover(),
	}
}

func validatePickedImageSize(size int64, spec imagePickSpec) string {
	if size <= 0 || size > spec.maxBytes {
		return spec.invalid
	}
	return ""
}

// readPickedImageFile validates the file size before reading and caps the read
// to spec.maxBytes so oversized images are rejected without unbounded RAM use.
func readPickedImageFile(path string, spec imagePickSpec) (name, contentType string, raw []byte, errMsg string) {
	info, err := os.Stat(path)
	if err != nil {
		return "", "", nil, err.Error()
	}
	if !info.Mode().IsRegular() {
		return "", "", nil, spec.invalid
	}
	if msg := validatePickedImageSize(info.Size(), spec); msg != "" {
		return "", "", nil, msg
	}
	f, err := os.Open(path)
	if err != nil {
		return "", "", nil, err.Error()
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, spec.maxBytes+1))
	if err != nil {
		return "", "", nil, err.Error()
	}
	if msg := validatePickedImageSize(int64(len(buf)), spec); msg != "" {
		return "", "", nil, msg
	}
	return filepath.Base(path), http.DetectContentType(buf), buf, ""
}
