//go:build darwin

package app

import (
	"encoding/binary"
	"fmt"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/recognize"
)

const (
	aqFormatLinearPCM           uint32 = 0x6C70636D // 'lpcm'
	aqFormatFlagIsSignedInteger uint32 = 1 << 2
	aqFormatFlagIsPacked        uint32 = 1 << 3
	aqMicBuffers                       = 4
	aqMicChunkSamples                  = recognize.TargetSampleRate / 20 // 50 ms
	aqMicChunkBytes                    = aqMicChunkSamples * 2
)

type aqMicASBD struct {
	sampleRate       float64
	formatID         uint32
	formatFlags      uint32
	bytesPerPacket   uint32
	framesPerPacket  uint32
	bytesPerFrame    uint32
	channelsPerFrame uint32
	bitsPerChannel   uint32
	reserved         uint32
}

type aqMicBuffer struct {
	audioDataBytesCapacity uint32
	audioData              unsafe.Pointer
	audioDataByteSize      uint32
	userData               uintptr
	packetDescCapacity     uint32
	packetDescs            uintptr
	packetDescCount        uint32
}

var (
	aqMicOnce sync.Once
	aqMicErr  error

	aqMicNewInput       func(format *aqMicASBD, callback, user, runLoop, runLoopMode uintptr, flags uint32, out *uintptr) int32
	aqMicAllocateBuffer func(q uintptr, size uint32, out **aqMicBuffer) int32
	aqMicEnqueueBuffer  func(q uintptr, b *aqMicBuffer, n uint32, descs uintptr) int32
	aqMicStart          func(q uintptr, at uintptr) int32
	aqMicStop           func(q uintptr, immediate bool) int32
	aqMicDispose        func(q uintptr, immediate bool) int32

	aqMicCallback uintptr
	aqMicActive   atomic.Pointer[aqMicSession]
)

type aqMicSession struct {
	q       uintptr
	bufs    []*aqMicBuffer
	stopped atomic.Bool
	post    func(func())
	onChunk func(pcm []int16, level float32)
}

func loadDarwinMic() error {
	aqMicOnce.Do(func() {
		lib, err := purego.Dlopen("/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			aqMicErr = fmt.Errorf("microphone unavailable (AudioToolbox): %w", err)
			return
		}
		purego.RegisterLibFunc(&aqMicNewInput, lib, "AudioQueueNewInput")
		purego.RegisterLibFunc(&aqMicAllocateBuffer, lib, "AudioQueueAllocateBuffer")
		purego.RegisterLibFunc(&aqMicEnqueueBuffer, lib, "AudioQueueEnqueueBuffer")
		purego.RegisterLibFunc(&aqMicStart, lib, "AudioQueueStart")
		purego.RegisterLibFunc(&aqMicStop, lib, "AudioQueueStop")
		purego.RegisterLibFunc(&aqMicDispose, lib, "AudioQueueDispose")

		aqMicCallback = purego.NewCallback(func(user, q, bufPtr, startTime, numPackets, packetDescs uintptr) {
			sess := aqMicActive.Load()
			if sess == nil || sess.q != q || sess.stopped.Load() {
				return
			}
			var matched *aqMicBuffer
			for _, b := range sess.bufs {
				if uintptr(unsafe.Pointer(b)) == bufPtr {
					matched = b
					break
				}
			}
			if matched == nil {
				return
			}
			byteLen := int(matched.audioDataByteSize)
			if byteLen >= 2 && matched.audioData != nil {
				raw := unsafe.Slice((*byte)(matched.audioData), byteLen)
				n := byteLen / 2
				pcm := make([]int16, n)
				for i := range n {
					pcm[i] = int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
				}
				lvl := pcmLevel(pcm)
				if sess.onChunk != nil {
					sess.post(func() {
						if !sess.stopped.Load() {
							sess.onChunk(pcm, lvl)
						}
					})
				}
			}
			if !sess.stopped.Load() {
				aqMicEnqueueBuffer(q, matched, 0, 0)
			}
		})
	})
	return aqMicErr
}

func (a *App) systemAudioIsTabOnly() bool { return false }

func (a *App) startAudioCapture(source appui.AudioCaptureSource, onChunk func(pcm []int16, level float32), onError func(msg string)) (func(), error) {
	if source == appui.AudioCaptureSystem {
		return a.startDarwinSystemAudioTap(onChunk, onError)
	}
	return a.startDarwinMicCapture(onChunk)
}

func (a *App) startDarwinMicCapture(onChunk func(pcm []int16, level float32)) (func(), error) {
	if err := loadDarwinMic(); err != nil {
		return nil, err
	}
	asbd := aqMicASBD{
		sampleRate:       float64(recognize.TargetSampleRate),
		formatID:         aqFormatLinearPCM,
		formatFlags:      aqFormatFlagIsSignedInteger | aqFormatFlagIsPacked,
		bytesPerPacket:   2,
		framesPerPacket:  1,
		bytesPerFrame:    2,
		channelsPerFrame: 1,
		bitsPerChannel:   16,
	}
	var q uintptr
	if status := aqMicNewInput(&asbd, aqMicCallback, 0, 0, 0, 0, &q); status != 0 || q == 0 {
		return nil, fmt.Errorf("microphone unavailable (AudioQueueNewInput status %d)", status)
	}

	sess := &aqMicSession{
		q:       q,
		bufs:    make([]*aqMicBuffer, 0, aqMicBuffers),
		post:    a.post,
		onChunk: onChunk,
	}
	for range aqMicBuffers {
		var buf *aqMicBuffer
		if status := aqMicAllocateBuffer(q, aqMicChunkBytes, &buf); status != 0 || buf == nil {
			aqMicDispose(q, true)
			return nil, fmt.Errorf("microphone buffer allocation failed (status %d)", status)
		}
		if status := aqMicEnqueueBuffer(q, buf, 0, 0); status != 0 {
			aqMicDispose(q, true)
			return nil, fmt.Errorf("microphone buffer enqueue failed (status %d)", status)
		}
		sess.bufs = append(sess.bufs, buf)
	}

	aqMicActive.Store(sess)
	if status := aqMicStart(q, 0); status != 0 {
		aqMicActive.CompareAndSwap(sess, nil)
		aqMicDispose(q, true)
		return nil, fmt.Errorf("microphone start failed (check macOS microphone permission, status %d)", status)
	}

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			sess.stopped.Store(true)
			aqMicActive.CompareAndSwap(sess, nil)
			aqMicStop(q, true)
			aqMicDispose(q, true)
		})
	}
	return stop, nil
}
