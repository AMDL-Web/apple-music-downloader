package app

import (
	"path/filepath"
	"strings"

	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

func validateAudioFile(name string, size int64) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".m4a", ".mp3", ".flac":
		if size > 0 && size <= domain.MaxCloudUploadFileBytes {
			return ""
		}
	}
	return locales.CloudInvalidFile()
}
