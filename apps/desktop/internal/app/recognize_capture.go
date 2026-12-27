package app

import (
	"sync"
	"sync/atomic"

	"github.com/SyngUp/amcore-hiro-go/player/audio"

	appui "amdl/apps/desktop/internal/ui"
)

func (a *App) canCaptureSystemAudio() bool { return audio.CanCaptureSystemAudio() }

func (a *App) systemAudioIsTabOnly() bool { return audio.SystemAudioIsTabOnly() }

func (a *App) startAudioCapture(source appui.AudioCaptureSource, onChunk func(appui.AudioCaptureChunk), onError func(msg string)) (func(), error) {
	src := audio.CaptureMic
	if source == appui.AudioCaptureSystem {
		src = audio.CaptureSystem
	}

	var (
		stopped  atomic.Bool
		stopOnce sync.Once
		doneCh   = make(chan struct{})
		chunks   = make(chan audio.CaptureChunk, 64)
	)
	if onChunk != nil {
		go func() {
			for {
				select {
				case <-doneCh:
					return
				case c := <-chunks:
					if stopped.Load() {
						return
					}
					a.post(func() {
						if !stopped.Load() {
							onChunk(c)
						}
					})
				}
			}
		}()
	}

	stopCapture, err := audio.StartCapture(audio.CaptureOptions{
		Source:  src,
		AppName: "AMDL",
		OnTimedChunk: func(c audio.CaptureChunk) {
			if stopped.Load() || onChunk == nil {
				return
			}
			select {
			case chunks <- c:
			default:
			}
		},
		OnError: func(err error) {
			if stopped.Load() || onError == nil || err == nil {
				return
			}
			msg := err.Error()
			go a.post(func() {
				if !stopped.Load() {
					onError(msg)
				}
			})
		},
	})
	if err != nil {
		stopped.Store(true)
		close(doneCh)
		return nil, err
	}
	return func() {
		stopOnce.Do(func() {
			stopped.Store(true)
			close(doneCh)
			stopCapture()
		})
	}, nil
}
