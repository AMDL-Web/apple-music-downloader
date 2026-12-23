package app

import (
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
