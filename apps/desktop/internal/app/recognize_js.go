//go:build js

package app

import (
	"math"
	"syscall/js"

	"amdl/apps/desktop/locales"
	"amdl/internal/recognize"
)

func (a *App) pickRecognizeFile(done func(name string, data []byte, err string)) {
	a.pickBinaryFile(
		".m4a,.mp3,.flac,.wav,.ogg,.opus,.aac,.mp4,.webm,.mov,audio/*,video/mp4,video/webm",
		locales.CloudReadFailed(),
		validateRecognizeFile,
		done,
	)
}

// decodeRecognizeAudio uses the browser's Web Audio decoder and an
// OfflineAudioContext to resample any browser-supported audio/video clip to
// 16 kHz mono PCM right on the client, avoiding large uploads. Callers fall
// back to server-side decoding when the browser does not support a codec (such
// as ALAC in Chromium).
func (a *App) decodeRecognizeAudio(name string, data []byte, done func(pcm []int16, err string)) {
	if done == nil {
		return
	}
	win := js.Global()
	audioCtxCtor := win.Get("AudioContext")
	if audioCtxCtor.IsUndefined() || audioCtxCtor.IsNull() {
		audioCtxCtor = win.Get("webkitAudioContext")
	}
	offlineCtor := win.Get("OfflineAudioContext")
	if offlineCtor.IsUndefined() || offlineCtor.IsNull() {
		offlineCtor = win.Get("webkitOfflineAudioContext")
	}
	if audioCtxCtor.IsUndefined() || audioCtxCtor.IsNull() || offlineCtor.IsUndefined() || offlineCtor.IsNull() {
		go a.post(func() { done(nil, "Web Audio unavailable") })
		return
	}

	u8 := win.Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(u8, data)
	ab := u8.Get("buffer").Call("slice", u8.Get("byteOffset"), u8.Get("byteOffset").Int()+len(data))

	ctx := audioCtxCtor.New()
	closeCtx := func() {
		if !ctx.IsUndefined() && !ctx.IsNull() && ctx.Get("close").Type() == js.TypeFunction {
			ctx.Call("close")
		}
	}

	var onDecoded, onDecodeErr js.Func
	onDecoded = js.FuncOf(func(_ js.Value, args []js.Value) any {
		onDecoded.Release()
		onDecodeErr.Release()
		closeCtx()
		if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() {
			go a.post(func() { done(nil, "empty decoded buffer") })
			return nil
		}
		audioBuf := args[0]
		dur := audioBuf.Get("duration").Float()
		if dur > 180 {
			dur = 180
		}
		targetFrames := int(math.Ceil(dur * float64(recognize.TargetSampleRate)))
		if targetFrames <= 0 {
			go a.post(func() { done(nil, "empty decoded audio") })
			return nil
		}

		offline := offlineCtor.New(1, targetFrames, recognize.TargetSampleRate)
		src := offline.Call("createBufferSource")
		src.Set("buffer", audioBuf)
		src.Call("connect", offline.Get("destination"))
		src.Call("start", 0)

		var onRendered, onRenderErr js.Func
		onRendered = js.FuncOf(func(_ js.Value, rArgs []js.Value) any {
			onRendered.Release()
			onRenderErr.Release()
			if len(rArgs) == 0 || rArgs[0].IsUndefined() || rArgs[0].IsNull() {
				go a.post(func() { done(nil, "resample failed") })
				return nil
			}
			f32 := rArgs[0].Call("getChannelData", 0)
			byteLen := f32.Get("byteLength").Int()
			rawBytes := make([]byte, byteLen)
			view := win.Get("Uint8Array").New(f32.Get("buffer"), f32.Get("byteOffset"), byteLen)
			js.CopyBytesToGo(rawBytes, view)

			n := byteLen / 4
			pcm := make([]int16, n)
			for i := range n {
				bits := uint32(rawBytes[i*4]) | uint32(rawBytes[i*4+1])<<8 | uint32(rawBytes[i*4+2])<<16 | uint32(rawBytes[i*4+3])<<24
				v := float64(math.Float32frombits(bits))
				if v > 1 {
					v = 1
				} else if v < -1 {
					v = -1
				}
				pcm[i] = int16(math.Round(v * 32767.0))
			}
			go a.post(func() { done(pcm, "") })
			return nil
		})
		onRenderErr = js.FuncOf(func(_ js.Value, rArgs []js.Value) any {
			onRendered.Release()
			onRenderErr.Release()
			msg := "resample failed"
			if len(rArgs) > 0 && !rArgs[0].IsUndefined() && !rArgs[0].IsNull() {
				msg = rArgs[0].Call("toString").String()
			}
			go a.post(func() { done(nil, msg) })
			return nil
		})
		offline.Call("startRendering").Call("then", onRendered, onRenderErr)
		return nil
	})
	onDecodeErr = js.FuncOf(func(_ js.Value, args []js.Value) any {
		onDecoded.Release()
		onDecodeErr.Release()
		closeCtx()
		// Fall back locally to the pure-Go decoders linked into Wasm (e.g.
		// ALAC in M4A, which Chromium's Web Audio does not decode natively).
		go func() {
			if pcm, err := decodeAudioClipTo16k(name, data); err == nil && len(pcm) > 0 {
				a.post(func() { done(pcm, "") })
				return
			}
			msg := errClientUnsupportedAudio.Error()
			if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
				if raw := args[0].Call("toString").String(); raw != "" {
					msg = raw
				}
			}
			a.post(func() { done(nil, msg) })
		}()
		return nil
	})
	ctx.Call("decodeAudioData", ab).Call("then", onDecoded, onDecodeErr)
}

func (a *App) readRecognizePath(_ string, done func(name string, data []byte, err string)) {
	if done != nil {
		go a.post(func() { done("", nil, locales.RecognizeInvalidFile()) })
	}
}
