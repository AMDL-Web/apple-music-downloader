//go:build js

package app

import (
	"amdl/apps/desktop/locales"
)

func (a *App) pickRecognizeFile(done func(name string, data []byte, err string)) {
	a.pickBinaryFile(
		".m4a,.mp3,.flac,.wav,.ogg,.opus,.aac,.mp4,.webm,.mov,audio/*,video/mp4,video/webm",
		locales.CloudReadFailed(),
		validateRecognizeFile,
		done,
	)
}

func (a *App) readRecognizePath(_ string, done func(name string, data []byte, err string)) {
	if done != nil {
		go a.post(func() { done("", nil, locales.RecognizeInvalidFile()) })
	}
}
