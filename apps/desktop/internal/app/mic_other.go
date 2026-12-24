//go:build !js && !darwin && !(linux && !android) && !(windows && (amd64 || arm64))

package app

import (
	"errors"

	appui "amdl/apps/desktop/internal/ui"
)

func (a *App) canCaptureSystemAudio() bool { return false }

func (a *App) systemAudioIsTabOnly() bool { return false }

func (a *App) startAudioCapture(_ appui.AudioCaptureSource, _ func(pcm []int16, level float32), _ func(msg string)) (func(), error) {
	return nil, errors.New("live audio capture is not supported on this platform")
}
