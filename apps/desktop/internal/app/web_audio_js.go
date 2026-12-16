//go:build js

package app

import (
	"math"
	"syscall/js"

	"amdl/apps/desktop/internal/playeripc"
)

type audioEventKind int

const (
	audioEvtLoadedMeta audioEventKind = iota
	audioEvtPlaying
	audioEvtPause
	audioEvtWaiting
	audioEvtTimeUpdate
	audioEvtEnded
	audioEvtError
)

type audioEvent struct {
	slot int
	gen  uint64
	kind audioEventKind
}

type audioSlot struct {
	el    js.Value
	src   js.Value
	gain  js.Value
	gen   uint64
	funcs []js.Func
}

// webAudioEngine drives two HTMLAudioElements routed through a shared Web
// Audio AudioContext so browser playback supports Sound Check loudness gain,
// crossfade transitions, de-clicked fades, and optional output routing via
// setSinkId. When Web Audio is unavailable it falls back transparently to
// HTMLAudioElement.volume.
type webAudioEngine struct {
	ctx            js.Value
	slots          [2]*audioSlot
	alacSupported  bool
	supportsSinkID bool
	sinkID         string
	onEvent        func(audioEvent)
	closed         bool
}

func newWebAudioEngine(onEvent func(audioEvent)) *webAudioEngine {
	e := &webAudioEngine{onEvent: onEvent}
	for i := range e.slots {
		e.slots[i] = e.createSlot(i)
	}
	e.alacSupported = probeBrowserALAC(e.slots[0].el)
	e.supportsSinkID = probeBrowserSinkID(e.slots[0].el)
	return e
}

func probeBrowserALAC(audio js.Value) bool {
	if audio.IsUndefined() || audio.IsNull() || audio.Get("canPlayType").Type() != js.TypeFunction {
		return false
	}
	res := audio.Call("canPlayType", `audio/mp4; codecs="alac"`).String()
	return res == "probably" || res == "maybe"
}

func probeBrowserSinkID(audio js.Value) bool {
	if audio.IsUndefined() || audio.IsNull() || audio.Get("setSinkId").Type() != js.TypeFunction {
		return false
	}
	nav := js.Global().Get("navigator")
	if nav.IsUndefined() || nav.IsNull() {
		return false
	}
	md := nav.Get("mediaDevices")
	if md.IsUndefined() || md.IsNull() {
		return false
	}
	return md.Get("enumerateDevices").Type() == js.TypeFunction
}

func (e *webAudioEngine) ALACSupported() bool  { return e.alacSupported }
func (e *webAudioEngine) SupportsSinkID() bool { return e.supportsSinkID }

func (e *webAudioEngine) createSlot(idx int) *audioSlot {
	doc := js.Global().Get("document")
	var el js.Value
	if !doc.IsUndefined() && !doc.IsNull() {
		el = doc.Call("createElement", "audio")
	} else {
		el = js.Global().Get("Audio").New()
	}
	el.Set("preload", "auto")
	el.Set("playsInline", true)
	slot := &audioSlot{el: el}

	bind := func(name string, kind audioEventKind) {
		fn := js.FuncOf(func(_ js.Value, _ []js.Value) any {
			if e.closed || e.onEvent == nil {
				return nil
			}
			e.onEvent(audioEvent{slot: idx, gen: slot.gen, kind: kind})
			return nil
		})
		el.Call("addEventListener", name, fn)
		slot.funcs = append(slot.funcs, fn)
	}
	bind("loadedmetadata", audioEvtLoadedMeta)
	bind("playing", audioEvtPlaying)
	bind("pause", audioEvtPause)
	bind("waiting", audioEvtWaiting)
	bind("timeupdate", audioEvtTimeUpdate)
	bind("ended", audioEvtEnded)
	bind("error", audioEvtError)
	return slot
}

// Unlock must be called synchronously inside a user gesture handler (click or
// keydown) so browsers grant autoplay permission and resume AudioContext.
func (e *webAudioEngine) Unlock() {
	if e.closed {
		return
	}
	e.ensureAudioContext()
	if !e.ctx.IsUndefined() && !e.ctx.IsNull() {
		if e.ctx.Get("state").String() == "suspended" {
			p := e.ctx.Call("resume")
			ignorePromiseRejection(p)
		}
	}
}

func (e *webAudioEngine) ensureAudioContext() {
	if !e.ctx.IsUndefined() && !e.ctx.IsNull() {
		return
	}
	defer func() { _ = recover() }()
	ctor := js.Global().Get("AudioContext")
	if ctor.IsUndefined() {
		ctor = js.Global().Get("webkitAudioContext")
	}
	if ctor.IsUndefined() {
		return
	}
	ctx := ctor.New()
	if ctx.IsUndefined() || ctx.IsNull() {
		return
	}
	e.ctx = ctx
	for _, slot := range e.slots {
		src := ctx.Call("createMediaElementSource", slot.el)
		gain := ctx.Call("createGain")
		src.Call("connect", gain)
		gain.Call("connect", ctx.Get("destination"))
		slot.src = src
		slot.gain = gain
	}
}

func (e *webAudioEngine) Load(idx int, url string, volume, loudnessGain float64, autoplay bool) uint64 {
	slot := e.slots[idx]
	slot.gen++
	gen := slot.gen
	e.setSlotGain(slot, volume*loudnessGain, 0)
	slot.el.Call("pause")
	slot.el.Set("src", url)
	slot.el.Call("load")
	if e.supportsSinkID && e.sinkID != "" {
		e.applySlotSink(slot, e.sinkID, nil)
	}
	if autoplay {
		e.playSlot(idx, gen)
	}
	return gen
}

func (e *webAudioEngine) playSlot(idx int, gen uint64) {
	slot := e.slots[idx]
	e.Unlock()
	p := slot.el.Call("play")
	if p.IsUndefined() || p.IsNull() || p.Get("catch").Type() != js.TypeFunction {
		return
	}
	var onCatch js.Func
	onCatch = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer onCatch.Release()
		if e.closed || slot.gen != gen || e.onEvent == nil {
			return nil
		}
		// AbortError happens routinely when rapidly skipping tracks; ignore it.
		if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
			if args[0].Get("name").String() == "AbortError" {
				return nil
			}
		}
		e.onEvent(audioEvent{slot: idx, gen: gen, kind: audioEvtError})
		return nil
	})
	p.Call("catch", onCatch)
}

func (e *webAudioEngine) Pause(idx int) {
	slot := e.slots[idx]
	slot.el.Call("pause")
}

func (e *webAudioEngine) Resume(idx int) {
	slot := e.slots[idx]
	e.playSlot(idx, slot.gen)
}

func (e *webAudioEngine) Seek(idx int, seconds float64) {
	if seconds < 0 || math.IsNaN(seconds) {
		seconds = 0
	}
	slot := e.slots[idx]
	dur := e.Duration(idx)
	if dur > 0 && seconds > dur {
		seconds = dur
	}
	defer func() { _ = recover() }()
	slot.el.Set("currentTime", seconds)
}

func (e *webAudioEngine) SetGain(idx int, volume, loudnessGain float64) {
	e.setSlotGain(e.slots[idx], volume*loudnessGain, 0.015)
}

func (e *webAudioEngine) setSlotGain(slot *audioSlot, linear, rampSec float64) {
	if math.IsNaN(linear) || linear < 0 {
		linear = 0
	}
	if !slot.gain.IsUndefined() && !slot.gain.IsNull() && !e.ctx.IsUndefined() && !e.ctx.IsNull() {
		now := e.ctx.Get("currentTime").Float()
		param := slot.gain.Get("gain")
		param.Call("cancelScheduledValues", now)
		if rampSec > 0 {
			param.Call("setValueAtTime", param.Get("value").Float(), now)
			param.Call("linearRampToValueAtTime", linear, now+rampSec)
		} else {
			param.Call("setValueAtTime", linear, now)
		}
		slot.el.Set("volume", 1.0)
		return
	}
	slot.el.Set("volume", clampUnit(linear))
}

func (e *webAudioEngine) Crossfade(fromIdx, toIdx int, durationSec, volume, toLoudnessGain float64) {
	from, to := e.slots[fromIdx], e.slots[toIdx]
	target := volume * toLoudnessGain
	if durationSec <= 0 || from.gain.IsUndefined() || to.gain.IsUndefined() || e.ctx.IsUndefined() {
		e.StopSlot(fromIdx)
		e.setSlotGain(to, target, 0)
		e.playSlot(toIdx, to.gen)
		return
	}
	now := e.ctx.Get("currentTime").Float()
	fg := from.gain.Get("gain")
	fg.Call("cancelScheduledValues", now)
	fg.Call("setValueAtTime", fg.Get("value").Float(), now)
	fg.Call("linearRampToValueAtTime", 0.0, now+durationSec)

	tg := to.gain.Get("gain")
	tg.Call("cancelScheduledValues", now)
	tg.Call("setValueAtTime", 0.0001, now)
	tg.Call("linearRampToValueAtTime", target, now+durationSec)
	e.playSlot(toIdx, to.gen)
}

func (e *webAudioEngine) StopSlot(idx int) {
	slot := e.slots[idx]
	slot.gen++
	slot.el.Call("pause")
	slot.el.Call("removeAttribute", "src")
	slot.el.Call("load")
}

func (e *webAudioEngine) StopAll() {
	for i := range e.slots {
		e.StopSlot(i)
	}
}

func (e *webAudioEngine) Position(idx int) float64 {
	v := e.slots[idx].el.Get("currentTime").Float()
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

func (e *webAudioEngine) Duration(idx int) float64 {
	v := e.slots[idx].el.Get("duration").Float()
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	return v
}

func (e *webAudioEngine) SeekableEnd(idx int) float64 {
	sk := e.slots[idx].el.Get("seekable")
	if sk.IsUndefined() || sk.IsNull() {
		return 0
	}
	n := sk.Get("length").Int()
	if n <= 0 {
		return 0
	}
	v := sk.Call("end", n-1).Float()
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

func (e *webAudioEngine) Paused(idx int) bool {
	return e.slots[idx].el.Get("paused").Bool()
}

func (e *webAudioEngine) Ended(idx int) bool {
	return e.slots[idx].el.Get("ended").Bool()
}

func (e *webAudioEngine) ReadyState(idx int) int {
	return e.slots[idx].el.Get("readyState").Int()
}

func (e *webAudioEngine) SetSinkID(deviceID string, done func(ok bool)) {
	e.sinkID = deviceID
	if !e.supportsSinkID {
		if done != nil {
			done(deviceID == "")
		}
		return
	}
	remaining := len(e.slots)
	allOK := true
	for _, slot := range e.slots {
		e.applySlotSink(slot, deviceID, func(ok bool) {
			if !ok {
				allOK = false
			}
			remaining--
			if remaining == 0 && done != nil {
				done(allOK)
			}
		})
	}
}

func (e *webAudioEngine) applySlotSink(slot *audioSlot, deviceID string, done func(bool)) {
	p := slot.el.Call("setSinkId", deviceID)
	if p.IsUndefined() || p.IsNull() || p.Get("then").Type() != js.TypeFunction {
		if done != nil {
			done(true)
		}
		return
	}
	var onOK, onErr js.Func
	onOK = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		onOK.Release()
		onErr.Release()
		if done != nil {
			done(true)
		}
		return nil
	})
	onErr = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		onOK.Release()
		onErr.Release()
		if done != nil {
			done(false)
		}
		return nil
	})
	p.Call("then", onOK, onErr)
}

func (e *webAudioEngine) EnumerateOutputs(done func(devices []playeripc.Device, err bool)) {
	if !e.supportsSinkID {
		done(nil, false)
		return
	}
	nav := js.Global().Get("navigator")
	p := nav.Get("mediaDevices").Call("enumerateDevices")
	if p.IsUndefined() || p.IsNull() || p.Get("then").Type() != js.TypeFunction {
		done(nil, true)
		return
	}
	var onOK, onErr js.Func
	onOK = js.FuncOf(func(_ js.Value, args []js.Value) any {
		onOK.Release()
		onErr.Release()
		var out []playeripc.Device
		if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
			n := args[0].Length()
			for i := range n {
				item := args[0].Index(i)
				if item.Get("kind").String() != "audiooutput" {
					continue
				}
				id := item.Get("deviceId").String()
				name := item.Get("label").String()
				if id == "" || id == "default" || id == "communications" || name == "" {
					continue
				}
				out = append(out, playeripc.Device{ID: id, Name: name})
			}
		}
		done(out, false)
		return nil
	})
	onErr = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		onOK.Release()
		onErr.Release()
		done(nil, true)
		return nil
	})
	p.Call("then", onOK, onErr)
}

func (e *webAudioEngine) Close() {
	if e.closed {
		return
	}
	e.closed = true
	e.StopAll()
	for _, slot := range e.slots {
		for _, fn := range slot.funcs {
			fn.Release()
		}
		slot.funcs = nil
	}
	if !e.ctx.IsUndefined() && !e.ctx.IsNull() {
		ignorePromiseRejection(e.ctx.Call("close"))
		e.ctx = js.Undefined()
	}
}

func ignorePromiseRejection(p js.Value) {
	if p.IsUndefined() || p.IsNull() || p.Get("catch").Type() != js.TypeFunction {
		return
	}
	var fn js.Func
	fn = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		fn.Release()
		return nil
	})
	p.Call("catch", fn)
}
