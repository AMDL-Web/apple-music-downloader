//go:build linux && !android

package app

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/recognize"
)

const (
	paSampleS16LE  int32 = 3
	paStreamRecord int32 = 2
)

type paSampleSpec struct {
	format   int32
	rate     uint32
	channels uint8
	_        [3]byte
}

type paBufferAttr struct {
	maxLength uint32
	tLength   uint32
	preBuf    uint32
	minReq    uint32
	fragSize  uint32
}

var (
	micPulseOnce sync.Once
	micPulseErr  error

	paMicNew      func(server, name *byte, dir int32, dev, streamName *byte, ss *paSampleSpec, cmap, attr unsafe.Pointer, errCode *int32) uintptr
	paMicRead     func(s uintptr, data unsafe.Pointer, n uintptr, errCode *int32) int32
	paMicFree     func(s uintptr)
	paMicStrerror func(code int32) string
)

func loadPulseMic() error {
	micPulseOnce.Do(func() {
		lib, err := purego.Dlopen("libpulse-simple.so.0", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			micPulseErr = fmt.Errorf("audio capture unavailable (libpulse-simple.so.0 not found): %w", err)
			return
		}
		purego.RegisterLibFunc(&paMicNew, lib, "pa_simple_new")
		purego.RegisterLibFunc(&paMicRead, lib, "pa_simple_read")
		purego.RegisterLibFunc(&paMicFree, lib, "pa_simple_free")
		purego.RegisterLibFunc(&paMicStrerror, lib, "pa_strerror")
	})
	return micPulseErr
}

func cstrBytes(s string) *byte {
	b := append([]byte(s), 0)
	return &b[0]
}

func (a *App) canCaptureSystemAudio() bool {
	return loadPulseMic() == nil
}

func (a *App) systemAudioIsTabOnly() bool { return false }

func (a *App) startAudioCapture(source appui.AudioCaptureSource, onChunk func(pcm []int16, level float32), onError func(msg string)) (func(), error) {
	if err := loadPulseMic(); err != nil {
		return nil, err
	}
	const chunkSamples = recognize.TargetSampleRate / 20 // 50 ms = 800 samples
	const chunkBytes = chunkSamples * 2

	spec := paSampleSpec{
		format:   paSampleS16LE,
		rate:     recognize.TargetSampleRate,
		channels: 1,
	}
	attr := paBufferAttr{
		maxLength: ^uint32(0),
		tLength:   ^uint32(0),
		preBuf:    ^uint32(0),
		minReq:    ^uint32(0),
		fragSize:  chunkBytes,
	}
	var (
		devPtr     *byte
		streamName = "Song Recognition"
	)
	if source == appui.AudioCaptureSystem {
		// PipeWire and PulseAudio 15+ route @DEFAULT_MONITOR@ to the active
		// default output sink's loopback monitor without extra permissions.
		devPtr = cstrBytes("@DEFAULT_MONITOR@")
		streamName = "System Audio Recognition"
	}

	var errCode int32
	appC := cstrBytes("AMDL")
	streamC := cstrBytes(streamName)
	handle := paMicNew(nil, appC, paStreamRecord, devPtr, streamC, &spec, nil, unsafe.Pointer(&attr), &errCode)
	if handle == 0 {
		msg := paMicStrerror(errCode)
		if msg == "" {
			msg = fmt.Sprintf("pulse error %d", errCode)
		}
		if source == appui.AudioCaptureSystem {
			return nil, errors.New("system audio capture failed: " + msg)
		}
		return nil, errors.New("microphone open failed: " + msg)
	}

	var stopped atomic.Bool
	done := make(chan struct{})
	var closeOnce sync.Once
	stop := func() {
		closeOnce.Do(func() {
			stopped.Store(true)
			<-done
		})
	}

	go func() {
		defer close(done)
		defer paMicFree(handle)
		raw := make([]byte, chunkBytes)
		for !stopped.Load() {
			var code int32
			if rc := paMicRead(handle, unsafe.Pointer(&raw[0]), uintptr(len(raw)), &code); rc < 0 {
				if !stopped.Load() && onError != nil {
					msg := paMicStrerror(code)
					if msg == "" {
						msg = fmt.Sprintf("pulse read error %d", code)
					}
					a.post(func() { onError(msg) })
				}
				return
			}
			if stopped.Load() {
				return
			}
			pcm := make([]int16, chunkSamples)
			for i := range chunkSamples {
				pcm[i] = int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
			}
			lvl := pcmLevel(pcm)
			if onChunk != nil {
				a.post(func() {
					if !stopped.Load() {
						onChunk(pcm, lvl)
					}
				})
			}
		}
	}()

	return stop, nil
}
