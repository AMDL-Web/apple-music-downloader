//go:build !js && !darwin && !(linux && !android) && !(windows && (amd64 || arm64))

package app

import "errors"

func (a *App) startMicCapture(_ func(pcm []int16, level float32), _ func(msg string)) (func(), error) {
	return nil, errors.New("microphone capture is not supported on this platform")
}
