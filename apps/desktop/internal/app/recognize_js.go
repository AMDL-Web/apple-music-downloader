//go:build js

package app

import (
	"io"
	"os"
	"path/filepath"

	"github.com/SyngUp/amcore-hiro-go/recognize"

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

func (a *App) readRecognizePath(path string, done func(name string, data []byte, err string)) {
	if done == nil {
		return
	}
	go func() {
		fail := func(msg string) { a.post(func() { done("", nil, msg) }) }
		f, err := os.Open(path)
		if err != nil {
			fail(locales.CloudReadFailed())
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			fail(locales.CloudReadFailed())
			return
		}
		name := filepath.Base(path)
		if msg := validateRecognizeFile(name, info.Size()); msg != "" {
			fail(msg)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(f, recognize.MaxAudioFileBytes+1))
		if err != nil {
			fail(locales.CloudReadFailed())
			return
		}
		if len(raw) > recognize.MaxAudioFileBytes {
			fail(locales.RecognizeInvalidFile())
			return
		}
		a.post(func() { done(name, raw, "") })
	}()
}
