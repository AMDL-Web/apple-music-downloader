//go:build windows && (amd64 || arm64)

package app

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/recognize"
)

type winGUID struct {
	data1 uint32
	data2 uint16
	data3 uint16
	data4 [8]byte
}

type winWaveFormatExtensible struct {
	formatTag      uint16
	channels       uint16
	samplesPerSec  uint32
	avgBytesPerSec uint32
	blockAlign     uint16
	bitsPerSample  uint16
	size           uint16
	validBits      uint16
	channelMask    uint32
	subFormat      winGUID
}

var (
	winCLSIDMMDeviceEnumerator = winGUID{0xbcde0395, 0xe52f, 0x467c, [8]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}
	winIIDIMMDeviceEnumerator  = winGUID{0xa95664d2, 0x9614, 0x4f35, [8]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}}
	winIIDIAudioClient         = winGUID{0x1cb9ad4c, 0xdbfa, 0x4c32, [8]byte{0xb1, 0x78, 0xc2, 0xf5, 0x68, 0xa7, 0x03, 0xb2}}
	winIIDIAudioCaptureClient  = winGUID{0xc8adbd64, 0xe71e, 0x48a0, [8]byte{0xa4, 0xde, 0x18, 0x5c, 0x39, 0x5c, 0xd3, 0x17}}
	winSubtypePCM              = winGUID{0x00000001, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}

	winOle32               = syscall.NewLazyDLL("ole32.dll")
	winKernel32            = syscall.NewLazyDLL("kernel32.dll")
	winCoInitializeEx      = winOle32.NewProc("CoInitializeEx")
	winCoUninitialize      = winOle32.NewProc("CoUninitialize")
	winCoCreateInstance    = winOle32.NewProc("CoCreateInstance")
	winCreateEventW        = winKernel32.NewProc("CreateEventW")
	winSetEvent            = winKernel32.NewProc("SetEvent")
	winWaitForSingleObj    = winKernel32.NewProc("WaitForSingleObject")
	winWaitForMultipleObjs = winKernel32.NewProc("WaitForMultipleObjects")
	winCloseHandle         = winKernel32.NewProc("CloseHandle")
)

const (
	winCLSCTXAll               = 0x17
	winCOINITMultithreaded     = 0
	winERender                 = 0
	winECapture                = 1
	winEConsole                = 0
	winWaveFormatExtensibleTag = 0xfffe
	winSpeakerFrontCenter      = 0x4
	winShareModeShared         = 0
	winStreamFlagsLoopback     = 0x00020000
	winStreamFlagsEventCB      = 0x00040000
	winStreamFlagsAutoConvert  = 0x80000000
	winStreamFlagsSRCQuality   = 0x08000000
	winBufferFlagSilent        = 0x2
	winWaitObject0             = 0
	winWaitTimeout             = 0x00000102
)

//go:uintptrescapes
func winCOMCall(obj uintptr, index int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(*(*unsafe.Pointer)(unsafe.Pointer(&obj)))
	fn := *(*uintptr)(unsafe.Add(*(*unsafe.Pointer)(unsafe.Pointer(&vtbl)), index*int(unsafe.Sizeof(uintptr(0)))))
	var a [16]uintptr
	a[0] = obj
	n := copy(a[1:], args)
	r, _, _ := syscall.SyscallN(fn, a[:n+1]...)
	return r
}

func winFailed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

func winRelease(obj uintptr) {
	if obj != 0 {
		winCOMCall(obj, 2)
	}
}

func (a *App) canCaptureSystemAudio() bool { return true }

func (a *App) systemAudioIsTabOnly() bool { return false }

func (a *App) startAudioCapture(source appui.AudioCaptureSource, onChunk func(pcm []int16, level float32), onError func(msg string)) (func(), error) {
	isLoopback := source == appui.AudioCaptureSystem
	ready := make(chan error, 1)
	done := make(chan struct{})
	var stopped atomic.Bool

	stopEv, _, err := winCreateEventW.Call(0, 1, 0, 0)
	if stopEv == 0 {
		return nil, fmt.Errorf("audio capture init failed (CreateEvent): %v", err)
	}

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			stopped.Store(true)
			winSetEvent.Call(stopEv)
			<-done
			winCloseHandle.Call(stopEv)
		})
	}

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)

		hr, _, _ := winCoInitializeEx.Call(0, winCOINITMultithreaded)
		if winFailed(hr) {
			ready <- fmt.Errorf("WASAPI CoInitializeEx failed (0x%08x)", uint32(hr))
			return
		}
		defer winCoUninitialize.Call()

		var enumerator, dev, client, capture, dataEv uintptr
		defer func() {
			if client != 0 {
				winCOMCall(client, 11) // Stop
			}
			winRelease(capture)
			winRelease(client)
			winRelease(dev)
			winRelease(enumerator)
			if dataEv != 0 {
				winCloseHandle.Call(dataEv)
			}
		}()

		if hr, _, _ := winCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&winCLSIDMMDeviceEnumerator)), 0, winCLSCTXAll,
			uintptr(unsafe.Pointer(&winIIDIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enumerator)),
		); winFailed(hr) {
			ready <- fmt.Errorf("WASAPI enumerator failed (0x%08x)", uint32(hr))
			return
		}

		dataFlow := uintptr(winECapture)
		if isLoopback {
			dataFlow = winERender
		}
		if hr := winCOMCall(enumerator, 4, dataFlow, winEConsole, uintptr(unsafe.Pointer(&dev))); winFailed(hr) {
			if uint32(hr) == 0x80070490 {
				if isLoopback {
					ready <- errors.New("no system audio output device found")
				} else {
					ready <- errors.New("no microphone input device found")
				}
				return
			}
			ready <- fmt.Errorf("audio device unavailable (0x%08x)", uint32(hr))
			return
		}
		if hr := winCOMCall(dev, 3, uintptr(unsafe.Pointer(&winIIDIAudioClient)), winCLSCTXAll, 0, uintptr(unsafe.Pointer(&client))); winFailed(hr) {
			ready <- fmt.Errorf("audio client activation failed (0x%08x)", uint32(hr))
			return
		}

		wf := winWaveFormatExtensible{
			formatTag:      winWaveFormatExtensibleTag,
			channels:       1,
			samplesPerSec:  recognize.TargetSampleRate,
			avgBytesPerSec: recognize.TargetSampleRate * 2,
			blockAlign:     2,
			bitsPerSample:  16,
			size:           22,
			validBits:      16,
			channelMask:    winSpeakerFrontCenter,
			subFormat:      winSubtypePCM,
		}
		const bufDuration = 2_000_000 // 200 ms in 100ns units
		flags := uintptr(winStreamFlagsAutoConvert | winStreamFlagsSRCQuality)
		if isLoopback {
			// Loopback uses timer polling rather than EVENTCALLBACK so drivers
			// never reject the combination and silent outputs do not stall stop.
			flags |= winStreamFlagsLoopback
		} else {
			flags |= winStreamFlagsEventCB
		}
		if hr := winCOMCall(client, 3, winShareModeShared, flags, bufDuration, 0, uintptr(unsafe.Pointer(&wf)), 0); winFailed(hr) {
			ready <- fmt.Errorf("WASAPI initialize failed (0x%08x)", uint32(hr))
			return
		}
		if hr := winCOMCall(client, 14, uintptr(unsafe.Pointer(&winIIDIAudioCaptureClient)), uintptr(unsafe.Pointer(&capture))); winFailed(hr) {
			ready <- fmt.Errorf("WASAPI capture service failed (0x%08x)", uint32(hr))
			return
		}

		if !isLoopback {
			ev, _, evErr := winCreateEventW.Call(0, 0, 0, 0)
			if ev == 0 {
				ready <- fmt.Errorf("microphone event failed: %v", evErr)
				return
			}
			dataEv = ev
			if hr := winCOMCall(client, 13, dataEv); winFailed(hr) {
				ready <- fmt.Errorf("microphone event bind failed (0x%08x)", uint32(hr))
				return
			}
		}
		if hr := winCOMCall(client, 10); winFailed(hr) {
			ready <- fmt.Errorf("WASAPI start failed (0x%08x)", uint32(hr))
			return
		}
		ready <- nil

		handles := [2]uintptr{stopEv, dataEv}
		for !stopped.Load() {
			if isLoopback {
				waitRes, _, _ := winWaitForSingleObj.Call(stopEv, 25)
				if waitRes == winWaitObject0 || stopped.Load() {
					return
				}
			} else {
				waitRes, _, _ := winWaitForMultipleObjs.Call(2, uintptr(unsafe.Pointer(&handles[0])), 0, 200)
				if waitRes == winWaitObject0 || stopped.Load() {
					return
				}
				if waitRes != winWaitObject0+1 && waitRes != winWaitTimeout {
					if !stopped.Load() && onError != nil {
						a.post(func() { onError("microphone wait failed") })
					}
					return
				}
			}

			for !stopped.Load() {
				var packetFrames uint32
				if hr := winCOMCall(capture, 5, uintptr(unsafe.Pointer(&packetFrames))); winFailed(hr) {
					if !stopped.Load() && onError != nil {
						a.post(func() { onError(fmt.Sprintf("audio device disconnected (0x%08x)", uint32(hr))) })
					}
					return
				}
				if packetFrames == 0 {
					break
				}
				var dataPtr uintptr
				var numFrames, bufFlags uint32
				if hr := winCOMCall(capture, 3, uintptr(unsafe.Pointer(&dataPtr)), uintptr(unsafe.Pointer(&numFrames)), uintptr(unsafe.Pointer(&bufFlags)), 0, 0); winFailed(hr) {
					if !stopped.Load() && onError != nil {
						a.post(func() { onError(fmt.Sprintf("audio read failed (0x%08x)", uint32(hr))) })
					}
					return
				}
				pcm := make([]int16, numFrames)
				if bufFlags&winBufferFlagSilent == 0 && dataPtr != 0 && numFrames > 0 {
					raw := unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&dataPtr))), int(numFrames)*2)
					for i := range int(numFrames) {
						pcm[i] = int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
					}
				}
				winCOMCall(capture, 4, uintptr(numFrames))
				if len(pcm) > 0 && onChunk != nil {
					lvl := pcmLevel(pcm)
					a.post(func() {
						if !stopped.Load() {
							onChunk(pcm, lvl)
						}
					})
				}
			}
		}
	}()

	if initErr := <-ready; initErr != nil {
		stop()
		return nil, initErr
	}
	return stop, nil
}
