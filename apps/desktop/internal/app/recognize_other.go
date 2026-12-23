//go:build !js

package app

import (
	"io"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/locales"
	"amdl/internal/recognize"
)

func (a *App) pickRecognizeFile(done func(name string, data []byte, err string)) {
	if done == nil {
		return
	}
	title := locales.RecognizePickFile()
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.win,
			Title:  title,
			Filters: []mygo.FileFilter{{
				Name:       "Audio & Video Clips",
				Extensions: []string{"m4a", "mp3", "flac", "wav", "ogg", "opus", "aac", "mp4", "webm", "mov"},
				MIMETypes:  []string{"audio/*", "video/mp4", "video/webm"},
			}},
		})
		if err != nil {
			a.post(func() { done("", nil, err.Error()) })
			return
		}
		if len(paths) == 0 {
			return
		}
		a.readRecognizePathSync(paths[0], done)
	}()
}

func (a *App) readRecognizePath(path string, done func(name string, data []byte, err string)) {
	if done == nil {
		return
	}
	go a.readRecognizePathSync(path, done)
}

func (a *App) readRecognizePathSync(path string, done func(name string, data []byte, err string)) {
	fail := func(msg string) { a.post(func() { done("", nil, msg) }) }
	f, err := os.Open(path)
	if err != nil {
		fail(err.Error())
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		fail(err.Error())
		return
	}
	name := filepath.Base(path)
	if msg := validateRecognizeFile(name, info.Size()); msg != "" {
		fail(msg)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(f, recognize.MaxAudioFileBytes+1))
	if err != nil {
		fail(err.Error())
		return
	}
	if len(raw) > recognize.MaxAudioFileBytes {
		fail(locales.RecognizeInvalidFile())
		return
	}
	a.post(func() { done(name, raw, "") })
}

func (a *App) decodeRecognizeAudio(_ string, _ []byte, done func(pcm []int16, err string)) {
	// Native desktop uploads clips directly to POST /api/v1/recognize/file so
	// both embedded and remote server modes share one decoding path.
	if done != nil {
		go a.post(func() { done(nil, "use server decode") })
	}
}
