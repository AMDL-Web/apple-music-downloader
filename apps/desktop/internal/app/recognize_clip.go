package app

import (
	"path/filepath"
	"strings"

	"amdl/apps/desktop/locales"
	"amdl/internal/recognize"
)

func validateRecognizeFile(name string, size int64) string {
	if size <= 0 || size > recognize.MaxAudioFileBytes {
		return locales.RecognizeInvalidFile()
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".m4a", ".mp3", ".flac", ".wav", ".ogg", ".opus", ".aac", ".mp4", ".webm", ".mov":
		return ""
	default:
		return locales.RecognizeInvalidFile()
	}
}
