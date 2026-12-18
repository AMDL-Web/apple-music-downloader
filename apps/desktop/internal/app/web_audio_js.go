//go:build js

package app

import (
	"math"
	"sync"
	"syscall/js"
	"unsafe"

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

const amdlWorkletProcessorName = "amdl-pcm-processor"

// Inline AudioWorkletProcessor: lock-free planar Float32 chunk queue with
// fractional linear resampling (supporting 44.1/48/96/192 kHz on any
// AudioContext clock), ~5ms de-click micro-fade, exact playback clock,
// backpressure reporting, and clean end-of-stream draining.
const amdlWorkletSource = `
class AmdlPcmProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.chunks = [];
    this.bufferedSec = 0;
    this.phase = 0;
    this.prevSample = [0, 0];
    this.playing = false;
    this.eos = false;
    this.ended = false;
    this.starved = false;
    this.started = false;
    this.fadeGain = 0;
    this.fadeTarget = 0;
    this.fadeStep = 1 / 256;
    this.playedSec = 0;
    this.startAtTime = 0;
    this.reportCounter = 0;
    this.port.onmessage = (e) => {
      const m = e.data;
      if (!m || !m.type) return;
      if (m.type === "push" && m.planes && m.planes.length > 0) {
        const len = m.planes[0].length;
        const rate = m.srcRate > 0 ? m.srcRate : sampleRate;
        if (len > 0) {
          this.chunks.push({ planes: m.planes, length: len, srcRate: rate });
          this.bufferedSec += len / rate;
        }
      } else if (m.type === "play") {
        this.startAtTime = 0;
        this.playing = true;
        this.ended = false;
        this.fadeTarget = 1;
      } else if (m.type === "cue") {
        const seekSec = typeof m.seekSec === "number" && Number.isFinite(m.seekSec) ? m.seekSec : this.playedSec;
        if (seekSec > this.playedSec) {
          this.skipSec(seekSec - this.playedSec);
        }
        if (typeof m.playedSec === "number" && Number.isFinite(m.playedSec) && m.playedSec >= 0) {
          this.playedSec = m.playedSec;
        }
        this.ended = false;
        this.starved = false;
        this.started = false;
        if (m.play) {
          this.startAtTime = typeof m.startAtTime === "number" && Number.isFinite(m.startAtTime) ? m.startAtTime : 0;
          this.playing = true;
          this.fadeGain = 1;
          this.fadeTarget = 1;
        } else {
          this.startAtTime = 0;
          this.playing = false;
          this.fadeGain = 0;
          this.fadeTarget = 0;
        }
      } else if (m.type === "pause") {
        this.startAtTime = 0;
        this.fadeTarget = 0;
        this.started = false;
        this.starved = false;
      } else if (m.type === "eos") {
        this.eos = true;
      } else if (m.type === "reset") {
        this.chunks = [];
        this.bufferedSec = 0;
        this.phase = 0;
        this.prevSample = [0, 0];
        this.playing = false;
        this.eos = false;
        this.ended = false;
        this.starved = false;
        this.started = false;
        this.fadeGain = 0;
        this.fadeTarget = 0;
        this.startAtTime = 0;
        this.playedSec = typeof m.baseSec === "number" && Number.isFinite(m.baseSec) ? Math.max(0, m.baseSec) : 0;
      }
    };
  }

  skipSec(deltaSec) {
    if (!(deltaSec > 0)) return;
    let remSec = deltaSec;
    while (remSec > 0 && this.chunks.length > 0) {
      const head = this.chunks[0];
      const availSamples = head.length - this.phase;
      const availSec = availSamples / head.srcRate;
      if (remSec >= availSec) {
        remSec -= availSec;
        this.playedSec += availSec;
        this.bufferedSec = Math.max(0, this.bufferedSec - availSec);
        this.phase = 0;
        this.chunks.shift();
      } else {
        this.phase += remSec * head.srcRate;
        this.playedSec += remSec;
        this.bufferedSec = Math.max(0, this.bufferedSec - remSec);
        remSec = 0;
      }
    }
  }

  process(_inputs, outputs) {
    const out = outputs[0];
    if (!out || out.length === 0) return true;
    const frames = out[0].length;
    const outCh = out.length;

    if (!this.playing && this.fadeGain <= 0.0001) {
      for (let ch = 0; ch < outCh; ch++) out[ch].fill(0);
      return true;
    }

    let startOffset = 0;
    if (this.playing && this.startAtTime > 0) {
      const blockEnd = currentTime + frames / sampleRate;
      if (this.startAtTime >= blockEnd) {
        for (let ch = 0; ch < outCh; ch++) out[ch].fill(0);
        return true;
      }
      if (currentTime > this.startAtTime) {
        this.skipSec(currentTime - this.startAtTime);
        startOffset = 0;
      } else {
        startOffset = Math.max(0, Math.min(frames, Math.round((this.startAtTime - currentTime) * sampleRate)));
      }
      this.startAtTime = 0;
      if (startOffset > 0) {
        for (let ch = 0; ch < outCh; ch++) {
          for (let z = 0; z < startOffset; z++) out[ch][z] = 0;
        }
      }
    }

    let produced = 0;
    for (let i = startOffset; i < frames; i++) {
      let head = this.chunks[0];
      while (head && this.phase >= head.length) {
        const lastIdx = head.length - 1;
        for (let ch = 0; ch < outCh; ch++) {
          const p = head.planes[Math.min(ch, head.planes.length - 1)];
          this.prevSample[ch] = p[lastIdx] || 0;
        }
        this.phase -= head.length;
        this.bufferedSec = Math.max(0, this.bufferedSec - head.length / head.srcRate);
        this.chunks.shift();
        head = this.chunks[0];
      }
      if (!head) {
        for (let ch = 0; ch < outCh; ch++) out[ch][i] = 0;
        continue;
      }
      const idx = Math.floor(this.phase);
      const frac = this.phase - idx;
      const nextIdx = idx + 1;
      const nextChunk = nextIdx >= head.length ? this.chunks[1] : null;
      for (let ch = 0; ch < outCh; ch++) {
        const p = head.planes[Math.min(ch, head.planes.length - 1)];
        const s0 = p[idx] || 0;
        let s1 = s0;
        if (nextIdx < head.length) {
          s1 = p[nextIdx] || 0;
        } else if (nextChunk) {
          const np = nextChunk.planes[Math.min(ch, nextChunk.planes.length - 1)];
          s1 = np[0] || 0;
        }
        let v = s0 + (s1 - s0) * frac;
        if (this.fadeGain < this.fadeTarget) {
          this.fadeGain = Math.min(this.fadeTarget, this.fadeGain + this.fadeStep);
        } else if (this.fadeGain > this.fadeTarget) {
          this.fadeGain = Math.max(this.fadeTarget, this.fadeGain - this.fadeStep);
        }
        out[ch][i] = v * this.fadeGain;
      }
      const step = head.srcRate / sampleRate;
      this.phase += step;
      produced++;
      if (this.fadeTarget === 0 && this.fadeGain <= 0.0001) {
        this.playing = false;
        for (let j = i + 1; j < frames; j++) {
          for (let ch = 0; ch < outCh; ch++) out[ch][j] = 0;
        }
        break;
      }
    }

    const endCtxTime = currentTime + (startOffset + produced) / sampleRate;
    if (produced > 0) {
      this.playedSec += produced / sampleRate;
      // A pause still renders its fade-out. Acknowledge each start, resume
      // or refill only when the processor actually outputs playback audio.
      if (this.fadeTarget > 0 && (!this.started || this.starved)) {
        this.starved = false;
        this.started = true;
        this.port.postMessage({ type: "playing", playedSec: this.playedSec, bufferedSec: this.bufferedSec, ctxTime: endCtxTime });
      }
    }

    if (this.chunks.length === 0 && this.playing) {
      if (this.fadeTarget === 0) {
        // A fade that ran out of samples must not consume the next refill.
        this.fadeGain = 0;
        this.playing = false;
      } else if (this.eos && !this.ended) {
        this.ended = true;
        this.playing = false;
        this.port.postMessage({ type: "ended", playedSec: this.playedSec, bufferedSec: 0, ctxTime: endCtxTime });
      } else if (!this.eos && !this.starved) {
        this.starved = true;
        this.port.postMessage({ type: "waiting", playedSec: this.playedSec, bufferedSec: 0, ctxTime: endCtxTime });
      }
    }

    this.reportCounter++;
    if (this.reportCounter >= 12) {
      this.reportCounter = 0;
      const head = this.chunks[0];
      const remHead = head ? Math.max(0, (head.length - this.phase) / head.srcRate) : 0;
      let totalBuf = remHead;
      for (let k = 1; k < this.chunks.length; k++) {
        totalBuf += this.chunks[k].length / this.chunks[k].srcRate;
      }
      this.bufferedSec = totalBuf;
      this.port.postMessage({
        type: "clock",
        playedSec: this.playedSec,
        bufferedSec: totalBuf,
        ctxTime: endCtxTime,
        playing: this.playing && !this.starved,
      });
    }
    return true;
  }
}
registerProcessor("` + amdlWorkletProcessorName + `", AmdlPcmProcessor);
`

type pendingPCM struct {
	planes  []js.Value
	srcRate int
}

type slotMode int

const (
	slotModeMedia slotMode = iota
	slotModePCM
)

type audioSlot struct {
	index int
	gen   uint64
	mode  slotMode

	// HTMLMediaElement path (local .flac / AAC .m4a / Safari native ALAC)
	el        js.Value
	mediaSrc  js.Value
	mediaGain js.Value
	listeners []js.Func

	// AudioWorklet PCM path (direct Apple CDN HLS ALAC/AAC + local ALAC on non-Safari)
	worklet      js.Value
	workletGain  js.Value
	workletMsgFn js.Func
	pending      []pendingPCM
	wantPlay     bool
	pendingEOS   bool

	// Shared live playback telemetry (protected by engine.mu for safe cross-goroutine reads)
	playedSec      float64
	bufferedSec    float64
	clockPlayedSec float64
	clockCtxTime   float64
	clockValid     bool
	playing        bool
	ended          bool
	eosPushed      bool
	pcmWatch       func(bufferedSec float64, eos bool)
	preview        pcmTimelinePreview
}

// webAudioEngine manages two Web Audio playback slots supporting both
// HTMLMediaElement (<audio>) and AudioWorklet PCM streaming, with shared
// GainNode Sound Check, crossfade, synchronous user-gesture unlock, and setSinkId.
type webAudioEngine struct {
	mu                 sync.Mutex
	ctx                js.Value
	workletReady       bool
	workletLoading     bool
	workletFailed      bool
	workletBlobURL     string
	slots              [2]*audioSlot
	onEvent            func(audioEvent)
	supportsALAC       bool
	supportsSinkID     bool
	supportsCtxSinkID  bool
	supportsWebCodecs  bool
	sinkID             string
	closed             bool
	workletReadyWaiter []func()
	decimateScratch    []byte
	decimateMono       []float32
}

func newWebAudioEngine(onEvent func(audioEvent)) *webAudioEngine {
	e := &webAudioEngine{onEvent: onEvent}
	doc := js.Global().Get("document")
	for i := range e.slots {
		el := doc.Call("createElement", "audio")
		el.Set("preload", "auto")
		slot := &audioSlot{index: i, el: el}
		e.attachMediaListeners(slot)
		e.slots[i] = slot
	}
	if !e.slots[0].el.IsUndefined() && !e.slots[0].el.IsNull() {
		probe := e.slots[0].el.Call("canPlayType", `audio/mp4; codecs="alac"`).String()
		e.supportsALAC = probe == "probably" || probe == "maybe"
		e.supportsSinkID = e.slots[0].el.Get("setSinkId").Type() == js.TypeFunction
	}
	if acProto := audioContextCtor(); !acProto.IsUndefined() && !acProto.IsNull() {
		if proto := acProto.Get("prototype"); !proto.IsUndefined() && !proto.IsNull() {
			e.supportsCtxSinkID = proto.Get("setSinkId").Type() == js.TypeFunction
		}
	}
	if e.supportsCtxSinkID {
		e.supportsSinkID = true
	}
	e.supportsWebCodecs = js.Global().Get("AudioDecoder").Type() == js.TypeFunction &&
		js.Global().Get("EncodedAudioChunk").Type() == js.TypeFunction
	return e
}

func audioContextCtor() js.Value {
	ac := js.Global().Get("AudioContext")
	if ac.IsUndefined() || ac.IsNull() {
		ac = js.Global().Get("webkitAudioContext")
	}
	return ac
}

func (e *webAudioEngine) SupportsALAC() bool      { return e.supportsALAC }
func (e *webAudioEngine) SupportsSinkID() bool    { return e.supportsSinkID }
func (e *webAudioEngine) SupportsWebCodecs() bool { return e.supportsWebCodecs }

func (e *webAudioEngine) attachMediaListeners(slot *audioSlot) {
	bind := func(name string, kind audioEventKind) {
		fn := js.FuncOf(func(_ js.Value, _ []js.Value) any {
			if e.closed || e.onEvent == nil || slot.mode != slotModeMedia {
				return nil
			}
			e.onEvent(audioEvent{slot: slot.index, gen: slot.gen, kind: kind})
			return nil
		})
		slot.el.Call("addEventListener", name, fn)
		slot.listeners = append(slot.listeners, fn)
	}
	bind("loadedmetadata", audioEvtLoadedMeta)
	bind("playing", audioEvtPlaying)
	bind("pause", audioEvtPause)
	bind("waiting", audioEvtWaiting)
	bind("timeupdate", audioEvtTimeUpdate)
	bind("ended", audioEvtEnded)
	bind("error", audioEvtError)
}

// Unlock synchronously creates and resumes the AudioContext inside a browser
// user gesture, wires <audio> MediaElementSourceNodes, and kicks off
// AudioWorklet module registration.
func (e *webAudioEngine) Unlock() {
	if e.closed {
		return
	}
	if e.ctx.IsUndefined() || e.ctx.IsNull() {
		ctor := audioContextCtor()
		if !ctor.IsUndefined() && !ctor.IsNull() {
			ctx := ctor.New()
			e.ctx = ctx
			dest := ctx.Get("destination")
			for _, slot := range e.slots {
				src := ctx.Call("createMediaElementSource", slot.el)
				gain := ctx.Call("createGain")
				src.Call("connect", gain)
				gain.Call("connect", dest)
				slot.mediaSrc = src
				slot.mediaGain = gain

				wGain := ctx.Call("createGain")
				wGain.Call("connect", dest)
				slot.workletGain = wGain
			}
			if e.supportsCtxSinkID && e.sinkID != "" {
				_ = ctx.Call("setSinkId", e.sinkID)
			}
			e.ensureWorkletLoaded()
		}
	}
	if !e.ctx.IsUndefined() && !e.ctx.IsNull() {
		if e.ctx.Get("state").String() != "running" {
			_ = e.ctx.Call("resume")
		}
	}
}

func (e *webAudioEngine) ensureWorkletLoaded() {
	if e.workletReady || e.workletLoading || e.workletFailed || e.ctx.IsUndefined() || e.ctx.IsNull() {
		return
	}
	aw := e.ctx.Get("audioWorklet")
	if aw.IsUndefined() || aw.IsNull() {
		e.workletFailed = true
		return
	}
	e.workletLoading = true
	moduleURL := ""
	if meta := js.Global().Get("document").Call("querySelector", `meta[name="amdl-pcm-worklet"]`); !meta.IsNull() && !meta.IsUndefined() {
		if content := meta.Get("content").String(); content != "" && content != "{{WORKLET_JS_FILE}}" {
			moduleURL = js.Global().Get("URL").New(content, js.Global().Get("location").Get("href")).Get("href").String()
		}
	}
	if moduleURL == "" {
		blobParts := js.Global().Get("Array").New(amdlWorkletSource)
		blobOpts := js.Global().Get("Object").New()
		blobOpts.Set("type", "application/javascript")
		blob := js.Global().Get("Blob").New(blobParts, blobOpts)
		moduleURL = js.Global().Get("URL").Call("createObjectURL", blob).String()
		e.workletBlobURL = moduleURL
	}

	p := aw.Call("addModule", moduleURL)
	var onThen, onCatch js.Func
	onThen = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		defer onThen.Release()
		defer onCatch.Release()
		if e.closed {
			return nil
		}
		wnCtor := js.Global().Get("AudioWorkletNode")
		for _, slot := range e.slots {
			opts := js.Global().Get("Object").New()
			opts.Set("numberOfInputs", 0)
			opts.Set("numberOfOutputs", 1)
			outCh := js.Global().Get("Array").New(1)
			outCh.SetIndex(0, 2)
			opts.Set("outputChannelCount", outCh)
			node := wnCtor.New(e.ctx, amdlWorkletProcessorName, opts)
			node.Call("connect", slot.workletGain)
			slot.worklet = node
			e.attachWorkletPort(slot)
			if slot.mode == slotModePCM {
				e.flushPendingPCM(slot)
			}
		}
		e.workletReady = true
		e.workletLoading = false
		waiters := e.workletReadyWaiter
		e.workletReadyWaiter = nil
		for _, fn := range waiters {
			fn()
		}
		return nil
	})
	onCatch = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		defer onThen.Release()
		defer onCatch.Release()
		e.workletLoading = false
		e.workletFailed = true
		return nil
	})
	p.Call("then", onThen, onCatch)
}

func (e *webAudioEngine) attachWorkletPort(slot *audioSlot) {
	port := slot.worklet.Get("port")
	fn := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if e.closed || slot.mode != slotModePCM || len(args) == 0 {
			return nil
		}
		data := args[0].Get("data")
		if data.IsUndefined() || data.IsNull() {
			return nil
		}
		typ := data.Get("type").String()
		played := data.Get("playedSec").Float()
		buffered := data.Get("bufferedSec").Float()
		ctxTimeVal := data.Get("ctxTime")
		hasCtxTime := ctxTimeVal.Type() == js.TypeNumber
		ctxTime := 0.0
		if hasCtxTime {
			ctxTime = ctxTimeVal.Float()
			if math.IsNaN(ctxTime) || math.IsInf(ctxTime, 0) || ctxTime <= 0 {
				hasCtxTime = false
			}
		}

		e.mu.Lock()
		if !math.IsNaN(played) && !math.IsInf(played, 0) && played >= 0 {
			slot.playedSec = played
		}
		if !math.IsNaN(buffered) && !math.IsInf(buffered, 0) && buffered >= 0 {
			slot.bufferedSec = buffered
		}
		switch typ {
		case "playing":
			slot.playing = true
			slot.ended = false
			if hasCtxTime {
				slot.clockPlayedSec = slot.playedSec
				slot.clockCtxTime = ctxTime
				slot.clockValid = true
			}
		case "waiting":
			slot.playing = false
			slot.clockValid = false
		case "ended":
			slot.playing = false
			slot.ended = true
			slot.clockValid = false
		case "clock":
			if data.Get("playing").Type() == js.TypeBoolean {
				slot.playing = data.Get("playing").Bool()
			}
			if slot.playing && hasCtxTime {
				slot.clockPlayedSec = slot.playedSec
				slot.clockCtxTime = ctxTime
				slot.clockValid = true
			} else if !slot.playing {
				slot.clockValid = false
			}
		}
		gen := slot.gen
		e.mu.Unlock()

		if e.onEvent == nil {
			return nil
		}
		switch typ {
		case "playing":
			e.onEvent(audioEvent{slot: slot.index, gen: gen, kind: audioEvtPlaying})
		case "waiting":
			e.onEvent(audioEvent{slot: slot.index, gen: gen, kind: audioEvtWaiting})
		case "ended":
			e.onEvent(audioEvent{slot: slot.index, gen: gen, kind: audioEvtEnded})
		case "clock":
			e.onEvent(audioEvent{slot: slot.index, gen: gen, kind: audioEvtTimeUpdate})
		}
		return nil
	})
	slot.workletMsgFn = fn
	port.Set("onmessage", fn)
}

func (e *webAudioEngine) flushPendingPCM(slot *audioSlot) {
	if slot.worklet.IsUndefined() || slot.worklet.IsNull() {
		return
	}
	port := slot.worklet.Get("port")
	resetMsg := js.Global().Get("Object").New()
	resetMsg.Set("type", "reset")
	e.mu.Lock()
	baseSec := slot.playedSec
	e.mu.Unlock()
	resetMsg.Set("baseSec", baseSec)
	port.Call("postMessage", resetMsg)

	for _, item := range slot.pending {
		e.postPCMToWorklet(port, item.planes, item.srcRate)
	}
	slot.pending = nil
	if slot.pendingEOS {
		eosMsg := js.Global().Get("Object").New()
		eosMsg.Set("type", "eos")
		port.Call("postMessage", eosMsg)
	}
	if slot.wantPlay {
		playMsg := js.Global().Get("Object").New()
		playMsg.Set("type", "play")
		port.Call("postMessage", playMsg)
	}
}

func (e *webAudioEngine) postPCMToWorklet(port js.Value, planes []js.Value, srcRate int) {
	jsPlanes := js.Global().Get("Array").New(len(planes))
	transfer := js.Global().Get("Array").New(len(planes))
	for i, p := range planes {
		jsPlanes.SetIndex(i, p)
		transfer.SetIndex(i, p.Get("buffer"))
	}
	msg := js.Global().Get("Object").New()
	msg.Set("type", "push")
	msg.Set("planes", jsPlanes)
	msg.Set("srcRate", srcRate)
	port.Call("postMessage", msg, transfer)
}

// BeginPCM resets slot into AudioWorklet PCM streaming mode starting at baseSec.
func (e *webAudioEngine) BeginPCM(idx int, baseSec, volume, loudnessGain float64, autoplay bool) uint64 {
	e.Unlock()
	slot := e.slots[idx]
	// Silence media element if this slot previously played via <audio>.
	slot.el.Call("pause")
	if slot.el.Get("src").String() != "" {
		slot.el.Call("removeAttribute", "src")
		slot.el.Call("load")
	}

	e.mu.Lock()
	slot.gen++
	gen := slot.gen
	slot.mode = slotModePCM
	slot.playedSec = max(0, baseSec)
	slot.bufferedSec = 0
	slot.clockPlayedSec = 0
	slot.clockCtxTime = 0
	slot.clockValid = false
	slot.playing = false
	slot.ended = false
	slot.eosPushed = false
	slot.pcmWatch = nil
	slot.preview.reset(baseSec)
	slot.pending = nil
	slot.wantPlay = autoplay
	slot.pendingEOS = false
	e.mu.Unlock()

	e.setGainNode(slot.workletGain, volume*loudnessGain, 0)
	if !slot.worklet.IsUndefined() && !slot.worklet.IsNull() {
		port := slot.worklet.Get("port")
		resetMsg := js.Global().Get("Object").New()
		resetMsg.Set("type", "reset")
		resetMsg.Set("baseSec", max(0, baseSec))
		port.Call("postMessage", resetMsg)
		if autoplay {
			playMsg := js.Global().Get("Object").New()
			playMsg.Set("type", "play")
			port.Call("postMessage", playMsg)
		}
	}
	return gen
}

// PushPCMPlanar copies Go float32 planar buffers into JS Float32Arrays and
// enqueues them on slot's AudioWorkletNode.
func (e *webAudioEngine) PushPCMPlanar(idx int, gen uint64, planes [][]float32, srcRate int) bool {
	if len(planes) == 0 || len(planes[0]) == 0 {
		return true
	}
	e.mu.Lock()
	slot := e.slots[idx]
	if e.closed || slot.mode != slotModePCM || slot.gen != gen {
		e.mu.Unlock()
		return false
	}
	jsPlanes := make([]js.Value, len(planes))
	for ch, p := range planes {
		arr := js.Global().Get("Float32Array").New(len(p))
		// Copy Go []float32 bytes directly into the Float32Array's Uint8Array view.
		byteSlice := unsafe.Slice((*byte)(unsafe.Pointer(&p[0])), len(p)*4)
		u8 := js.Global().Get("Uint8Array").New(arr.Get("buffer"), arr.Get("byteOffset"), arr.Get("byteLength"))
		js.CopyBytesToJS(u8, byteSlice)
		jsPlanes[ch] = arr
	}
	slot.bufferedSec += float64(len(planes[0])) / float64(max(1, srcRate))
	slot.preview.appendPlanar(planes, srcRate)
	bufNow := slot.bufferedSec
	eosNow := slot.eosPushed
	watch := slot.pcmWatch
	ready := !slot.worklet.IsUndefined() && !slot.worklet.IsNull()
	if !ready {
		slot.pending = append(slot.pending, pendingPCM{planes: jsPlanes, srcRate: srcRate})
	}
	e.mu.Unlock()

	if ready {
		e.postPCMToWorklet(slot.worklet.Get("port"), jsPlanes, srcRate)
	}
	if watch != nil {
		watch(bufNow, eosNow)
	}
	return true
}

// decimateJSPlanes4k copies channel 0 of a JS Float32Array PCM frame into Go
// (typically 1024-2048 floats = 4-8 KB) and appends it to slot's 4 kHz preview
// without using Function/eval (keeping strict CSP compatibility).
func (e *webAudioEngine) appendJSPlanesPreview(p *pcmTimelinePreview, jsPlanes []js.Value, frames, srcRate int) {
	if len(jsPlanes) == 0 || frames <= 0 || srcRate <= 0 {
		return
	}
	byteLen := frames * 4
	if cap(e.decimateScratch) < byteLen {
		e.decimateScratch = make([]byte, byteLen)
	}
	raw := e.decimateScratch[:byteLen]
	arr := jsPlanes[0]
	u8 := js.Global().Get("Uint8Array").New(arr.Get("buffer"), arr.Get("byteOffset"), byteLen)
	js.CopyBytesToGo(raw, u8)

	if cap(e.decimateMono) < frames {
		e.decimateMono = make([]float32, frames)
	}
	mono := e.decimateMono[:frames]
	// On little-endian wasm32, Float32Array bytes map directly to float32.
	for i := range frames {
		off := i * 4
		bits := uint32(raw[off]) | uint32(raw[off+1])<<8 | uint32(raw[off+2])<<16 | uint32(raw[off+3])<<24
		mono[i] = math.Float32frombits(bits)
	}
	if len(jsPlanes) > 1 {
		arrR := jsPlanes[1]
		u8R := js.Global().Get("Uint8Array").New(arrR.Get("buffer"), arrR.Get("byteOffset"), byteLen)
		js.CopyBytesToGo(raw, u8R)
		for i := range frames {
			off := i * 4
			bits := uint32(raw[off]) | uint32(raw[off+1])<<8 | uint32(raw[off+2])<<16 | uint32(raw[off+3])<<24
			mono[i] = 0.5 * (mono[i] + math.Float32frombits(bits))
		}
	}
	p.appendPlanar([][]float32{mono}, srcRate)
}

// PushPCMJS enqueues already-allocated JS Float32Array planes (e.g. from
// WebCodecs AudioDecoder) directly onto slot's AudioWorkletNode.
func (e *webAudioEngine) PushPCMJS(idx int, gen uint64, jsPlanes []js.Value, frames, srcRate int) bool {
	if len(jsPlanes) == 0 || frames <= 0 {
		return true
	}
	e.mu.Lock()
	slot := e.slots[idx]
	if e.closed || slot.mode != slotModePCM || slot.gen != gen {
		e.mu.Unlock()
		return false
	}
	e.appendJSPlanesPreview(&slot.preview, jsPlanes, frames, srcRate)
	slot.bufferedSec += float64(frames) / float64(max(1, srcRate))
	bufNow := slot.bufferedSec
	eosNow := slot.eosPushed
	watch := slot.pcmWatch
	ready := !slot.worklet.IsUndefined() && !slot.worklet.IsNull()
	if !ready {
		slot.pending = append(slot.pending, pendingPCM{planes: jsPlanes, srcRate: srcRate})
	}
	e.mu.Unlock()

	if ready {
		e.postPCMToWorklet(slot.worklet.Get("port"), jsPlanes, srcRate)
	}
	if watch != nil {
		watch(bufNow, eosNow)
	}
	return true
}

// MarkEOS tells slot's AudioWorkletNode that all samples have been pushed.
func (e *webAudioEngine) MarkEOS(idx int, gen uint64) {
	e.mu.Lock()
	slot := e.slots[idx]
	if e.closed || slot.mode != slotModePCM || slot.gen != gen {
		e.mu.Unlock()
		return
	}
	slot.eosPushed = true
	bufNow := slot.bufferedSec
	watch := slot.pcmWatch
	ready := !slot.worklet.IsUndefined() && !slot.worklet.IsNull()
	if !ready {
		slot.pendingEOS = true
	}
	e.mu.Unlock()
	if ready {
		msg := js.Global().Get("Object").New()
		msg.Set("type", "eos")
		slot.worklet.Get("port").Call("postMessage", msg)
	}
	if watch != nil {
		watch(bufNow, true)
	}
}

// WatchPCMBuffer registers a callback fired whenever PCM chunks or EOS arrive
// on (idx, gen). Passing nil clears the watcher.
func (e *webAudioEngine) WatchPCMBuffer(idx int, gen uint64, fn func(bufferedSec float64, eos bool)) {
	e.mu.Lock()
	slot := e.slots[idx]
	if e.closed || slot.mode != slotModePCM || slot.gen != gen {
		e.mu.Unlock()
		return
	}
	slot.pcmWatch = fn
	bufNow := slot.bufferedSec
	eosNow := slot.eosPushed
	e.mu.Unlock()
	if fn != nil && (bufNow > 0 || eosNow) {
		fn(bufNow, eosNow)
	}
}

// AudioTime returns the current AudioContext.currentTime in seconds, or 0 if
// the AudioContext is not active yet.
func (e *webAudioEngine) AudioTime() float64 {
	if e.ctx.IsUndefined() || e.ctx.IsNull() {
		return 0
	}
	t := e.ctx.Get("currentTime").Float()
	if math.IsNaN(t) || math.IsInf(t, 0) || t < 0 {
		return 0
	}
	return t
}

// ExactPositionAt projects slot idx's playback position to targetCtxTime on the
// shared AudioContext timeline for tight dual-slot alignment.
func (e *webAudioEngine) ExactPositionAt(idx int, targetCtxTime float64) float64 {
	slot := e.slots[idx]
	if slot.mode == slotModePCM {
		e.mu.Lock()
		v := exactPlaybackPosition(slot.playedSec, slot.clockPlayedSec, slot.clockCtxTime, targetCtxTime, slot.clockValid, slot.playing)
		e.mu.Unlock()
		return v
	}
	pos := e.Position(idx)
	now := e.AudioTime()
	if now > 0 && targetCtxTime > now && !slot.el.Get("paused").Bool() {
		pos += targetCtxTime - now
	}
	return pos
}

// CuePausedPCM advances a staged paused PCM slot to seekSec and applies its
// steady-state gain so resuming starts immediately without extra buffering.
func (e *webAudioEngine) CuePausedPCM(idx int, gen uint64, seekSec, volume, loudnessGain float64) bool {
	slot := e.slots[idx]
	e.mu.Lock()
	if e.closed || slot.mode != slotModePCM || slot.gen != gen {
		e.mu.Unlock()
		return false
	}
	slot.pcmWatch = nil
	slot.wantPlay = false
	slot.playing = false
	slot.clockValid = false
	if seekSec > slot.playedSec {
		slot.playedSec = seekSec
	}
	ready := !slot.worklet.IsUndefined() && !slot.worklet.IsNull()
	e.mu.Unlock()

	e.setGainNode(slot.workletGain, volume*loudnessGain, 0)
	if ready {
		msg := js.Global().Get("Object").New()
		msg.Set("type", "cue")
		msg.Set("seekSec", max(0, seekSec))
		msg.Set("play", false)
		slot.worklet.Get("port").Call("postMessage", msg)
	}
	return true
}

// SeamlessSwapPCM schedules a sample-quantum-aligned micro-crossfade from
// fromIdx to a pre-buffered PCM slot (toIdx, toGen) at AudioContext.currentTime
// + leadSec. When alignMaster is true (e.g. stereo <-> Dolby Atmos), it
// cross-correlates the 4 kHz slot previews to compensate per-master offsets.
func (e *webAudioEngine) SeamlessSwapPCM(fromIdx, toIdx int, toGen uint64, fadeSec, leadSec, volume, toLoudnessGain float64, alignMaster bool) (float64, bool) {
	if e.closed || e.ctx.IsUndefined() || e.ctx.IsNull() {
		return 0, false
	}
	from, to := e.slots[fromIdx], e.slots[toIdx]
	fromGain := from.mediaGain
	if from.mode == slotModePCM {
		fromGain = from.workletGain
	}
	toGain := to.workletGain
	if fromGain.IsUndefined() || fromGain.IsNull() || toGain.IsUndefined() || toGain.IsNull() || to.worklet.IsUndefined() || to.worklet.IsNull() {
		return 0, false
	}

	now := e.AudioTime()
	tSwap := now + max(0.01, leadSec)
	swapTrackSec := e.ExactPositionAt(fromIdx, tSwap)

	e.mu.Lock()
	if e.closed || to.mode != slotModePCM || to.gen != toGen {
		e.mu.Unlock()
		return swapTrackSec, false
	}
	toBase := to.playedSec
	toBuf := to.bufferedSec
	toEOS := to.eosPushed
	cueSeekSec := swapTrackSec
	masterDelta := 0.0
	if alignMaster {
		if delta, _, matched := estimateMasterOffset(&from.preview, &to.preview, swapTrackSec, atmosMaxAlignLagSec); matched {
			cand := swapTrackSec + delta
			if cand >= toBase && canCommitSeamlessSwap(toBase, toBuf, cand, toEOS) {
				cueSeekSec = cand
				masterDelta = delta
			}
		}
	}
	if !canCommitSeamlessSwap(toBase, toBuf, cueSeekSec, toEOS) {
		e.mu.Unlock()
		return swapTrackSec, false
	}
	to.pcmWatch = nil
	to.wantPlay = true
	to.clockValid = false
	if cueSeekSec > toBase {
		to.bufferedSec = max(0, to.bufferedSec-(cueSeekSec-toBase))
	}
	to.playedSec = swapTrackSec
	if masterDelta != 0 {
		to.preview.shiftTimeline(-masterDelta)
	}
	e.mu.Unlock()

	msg := js.Global().Get("Object").New()
	msg.Set("type", "cue")
	msg.Set("seekSec", max(0, cueSeekSec))
	msg.Set("playedSec", max(0, swapTrackSec))
	msg.Set("startAtTime", tSwap)
	msg.Set("play", true)
	to.worklet.Get("port").Call("postMessage", msg)

	target := clampUnit(volume) * toLoudnessGain
	if math.IsNaN(target) || target < 0 {
		target = 0
	}
	fg := fromGain.Get("gain")
	curFrom := fg.Get("value").Float()
	fg.Call("cancelScheduledValues", now)
	fg.Call("setValueAtTime", curFrom, now)
	fg.Call("setValueAtTime", curFrom, tSwap)
	fg.Call("linearRampToValueAtTime", 0.0, tSwap+max(0.005, fadeSec))

	tg := toGain.Get("gain")
	tg.Call("cancelScheduledValues", now)
	tg.Call("setValueAtTime", 0.0, now)
	tg.Call("setValueAtTime", 0.0, tSwap)
	tg.Call("linearRampToValueAtTime", target, tSwap+max(0.005, fadeSec))
	return swapTrackSec, true
}

// BufferedSec returns the currently queued PCM duration on a PCM slot.
func (e *webAudioEngine) BufferedSec(idx int, gen uint64) float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	slot := e.slots[idx]
	if slot.mode != slotModePCM || slot.gen != gen {
		return 0
	}
	return slot.bufferedSec
}

// Load loads a local HTTP media URL onto an <audio> HTMLMediaElement slot.
func (e *webAudioEngine) Load(idx int, url string, volume, loudnessGain float64, autoplay bool) uint64 {
	e.Unlock()
	slot := e.slots[idx]
	e.resetWorkletSlot(slot)

	e.mu.Lock()
	slot.gen++
	gen := slot.gen
	slot.mode = slotModeMedia
	slot.playedSec = 0
	slot.bufferedSec = 0
	slot.clockPlayedSec = 0
	slot.clockCtxTime = 0
	slot.clockValid = false
	slot.playing = false
	slot.ended = false
	slot.eosPushed = false
	slot.pcmWatch = nil
	e.mu.Unlock()

	e.setSlotGain(slot, volume*loudnessGain, 0)
	slot.el.Set("src", url)
	slot.el.Call("load")
	if e.supportsSinkID && !e.supportsCtxSinkID && e.sinkID != "" {
		e.applyMediaElementSink(slot, e.sinkID, nil)
	}
	if autoplay {
		e.playMediaSlot(idx, gen)
	}
	return gen
}

func (e *webAudioEngine) resetWorkletSlot(slot *audioSlot) {
	if !slot.worklet.IsUndefined() && !slot.worklet.IsNull() {
		msg := js.Global().Get("Object").New()
		msg.Set("type", "reset")
		msg.Set("baseSec", 0)
		slot.worklet.Get("port").Call("postMessage", msg)
	}
	slot.pending = nil
	slot.wantPlay = false
	slot.pendingEOS = false
}

func (e *webAudioEngine) playMediaSlot(idx int, gen uint64) {
	slot := e.slots[idx]
	e.Unlock()
	p := slot.el.Call("play")
	if p.IsUndefined() || p.IsNull() || p.Get("catch").Type() != js.TypeFunction {
		return
	}
	var onCatch js.Func
	onCatch = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer onCatch.Release()
		if e.closed || slot.gen != gen || slot.mode != slotModeMedia || e.onEvent == nil {
			return nil
		}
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
	if slot.mode == slotModePCM {
		e.mu.Lock()
		slot.wantPlay = false
		slot.playing = false
		slot.clockValid = false
		e.mu.Unlock()
		if !slot.worklet.IsUndefined() && !slot.worklet.IsNull() {
			msg := js.Global().Get("Object").New()
			msg.Set("type", "pause")
			slot.worklet.Get("port").Call("postMessage", msg)
		}
		return
	}
	slot.el.Call("pause")
}

func (e *webAudioEngine) Resume(idx int) {
	e.Unlock()
	slot := e.slots[idx]
	if slot.mode == slotModePCM {
		e.mu.Lock()
		slot.wantPlay = true
		e.mu.Unlock()
		if !slot.worklet.IsUndefined() && !slot.worklet.IsNull() {
			msg := js.Global().Get("Object").New()
			msg.Set("type", "play")
			slot.worklet.Get("port").Call("postMessage", msg)
		}
		return
	}
	e.playMediaSlot(idx, slot.gen)
}

func (e *webAudioEngine) SeekMedia(idx int, seconds float64) {
	if seconds < 0 || math.IsNaN(seconds) {
		seconds = 0
	}
	slot := e.slots[idx]
	if slot.mode != slotModeMedia {
		return
	}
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
	if slot.mode == slotModePCM {
		e.setGainNode(slot.workletGain, linear, rampSec)
		return
	}
	if e.setGainNode(slot.mediaGain, linear, rampSec) {
		slot.el.Set("volume", 1.0)
		return
	}
	slot.el.Set("volume", clampUnit(linear))
}

func (e *webAudioEngine) setGainNode(node js.Value, linear, rampSec float64) bool {
	if math.IsNaN(linear) || linear < 0 {
		linear = 0
	}
	if node.IsUndefined() || node.IsNull() || e.ctx.IsUndefined() || e.ctx.IsNull() {
		return false
	}
	now := e.ctx.Get("currentTime").Float()
	param := node.Get("gain")
	param.Call("cancelScheduledValues", now)
	if rampSec > 0 {
		param.Call("setValueAtTime", param.Get("value").Float(), now)
		param.Call("linearRampToValueAtTime", linear, now+rampSec)
	} else {
		param.Call("setValueAtTime", linear, now)
	}
	return true
}

func (e *webAudioEngine) Crossfade(fromIdx, toIdx int, durationSec, volume, toLoudnessGain float64) {
	from, to := e.slots[fromIdx], e.slots[toIdx]
	target := volume * toLoudnessGain
	fromGain := from.mediaGain
	if from.mode == slotModePCM {
		fromGain = from.workletGain
	}
	toGain := to.mediaGain
	if to.mode == slotModePCM {
		toGain = to.workletGain
	}
	if durationSec <= 0 || fromGain.IsUndefined() || toGain.IsUndefined() || e.ctx.IsUndefined() {
		e.StopSlot(fromIdx)
		e.setSlotGain(to, target, 0)
		e.Resume(toIdx)
		return
	}
	now := e.ctx.Get("currentTime").Float()
	fg := fromGain.Get("gain")
	fg.Call("cancelScheduledValues", now)
	fg.Call("setValueAtTime", fg.Get("value").Float(), now)
	fg.Call("linearRampToValueAtTime", 0.0, now+durationSec)

	tg := toGain.Get("gain")
	tg.Call("cancelScheduledValues", now)
	tg.Call("setValueAtTime", 0.0, now)
	tg.Call("linearRampToValueAtTime", target, now+durationSec)
	e.Resume(toIdx)
}

func (e *webAudioEngine) StopSlot(idx int) {
	slot := e.slots[idx]
	e.mu.Lock()
	slot.gen++
	slot.playing = false
	slot.ended = false
	slot.eosPushed = false
	slot.pcmWatch = nil
	slot.preview.reset(0)
	slot.bufferedSec = 0
	slot.playedSec = 0
	slot.clockPlayedSec = 0
	slot.clockCtxTime = 0
	slot.clockValid = false
	slot.wantPlay = false
	slot.pendingEOS = false
	slot.pending = nil
	e.mu.Unlock()

	e.resetWorkletSlot(slot)
	slot.el.Call("pause")
	if slot.el.Get("src").String() != "" {
		slot.el.Call("removeAttribute", "src")
		slot.el.Call("load")
	}
}

func (e *webAudioEngine) StopAll() {
	for i := range e.slots {
		e.StopSlot(i)
	}
}

func (e *webAudioEngine) Position(idx int) float64 {
	slot := e.slots[idx]
	if slot.mode == slotModePCM {
		e.mu.Lock()
		v := slot.playedSec
		e.mu.Unlock()
		return v
	}
	v := slot.el.Get("currentTime").Float()
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

func (e *webAudioEngine) Duration(idx int) float64 {
	slot := e.slots[idx]
	if slot.mode == slotModePCM {
		return 0
	}
	v := slot.el.Get("duration").Float()
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	return v
}

func (e *webAudioEngine) Ended(idx int) bool {
	slot := e.slots[idx]
	if slot.mode == slotModePCM {
		e.mu.Lock()
		v := slot.ended
		e.mu.Unlock()
		return v
	}
	return slot.el.Get("ended").Bool()
}

func (e *webAudioEngine) SetSinkID(deviceID string, done func(ok bool)) {
	e.sinkID = deviceID
	if !e.supportsSinkID {
		if done != nil {
			done(deviceID == "")
		}
		return
	}
	if e.supportsCtxSinkID && !e.ctx.IsUndefined() && !e.ctx.IsNull() {
		p := e.ctx.Call("setSinkId", deviceID)
		if p.IsUndefined() || p.IsNull() || p.Get("then").Type() != js.TypeFunction {
			if done != nil {
				done(true)
			}
			return
		}
		var onOK, onErr js.Func
		onOK = js.FuncOf(func(_ js.Value, _ []js.Value) any {
			defer onOK.Release()
			defer onErr.Release()
			if done != nil {
				done(true)
			}
			return nil
		})
		onErr = js.FuncOf(func(_ js.Value, _ []js.Value) any {
			defer onOK.Release()
			defer onErr.Release()
			if done != nil {
				done(false)
			}
			return nil
		})
		p.Call("then", onOK, onErr)
		return
	}
	remaining := len(e.slots)
	allOK := true
	for _, slot := range e.slots {
		e.applyMediaElementSink(slot, deviceID, func(ok bool) {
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

func (e *webAudioEngine) applyMediaElementSink(slot *audioSlot, deviceID string, done func(bool)) {
	if slot.el.Get("setSinkId").Type() != js.TypeFunction {
		if done != nil {
			done(deviceID == "")
		}
		return
	}
	p := slot.el.Call("setSinkId", deviceID)
	if p.IsUndefined() || p.IsNull() || p.Get("then").Type() != js.TypeFunction {
		if done != nil {
			done(true)
		}
		return
	}
	var onOK, onErr js.Func
	onOK = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		defer onOK.Release()
		defer onErr.Release()
		if done != nil {
			done(true)
		}
		return nil
	})
	onErr = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		defer onOK.Release()
		defer onErr.Release()
		if done != nil {
			done(false)
		}
		return nil
	})
	p.Call("then", onOK, onErr)
}

// EnumerateOutputDevices queries navigator.mediaDevices.enumerateDevices()
// when audio output routing is available.
func (e *webAudioEngine) EnumerateOutputDevices(done func([]playeripc.Device)) {
	if !e.supportsSinkID {
		done(nil)
		return
	}
	nav := js.Global().Get("navigator")
	if nav.IsUndefined() || nav.IsNull() {
		done(nil)
		return
	}
	md := nav.Get("mediaDevices")
	if md.IsUndefined() || md.IsNull() || md.Get("enumerateDevices").Type() != js.TypeFunction {
		done(nil)
		return
	}
	p := md.Call("enumerateDevices")
	var onOK, onErr js.Func
	onOK = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer onOK.Release()
		defer onErr.Release()
		if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() {
			done(nil)
			return nil
		}
		list := args[0]
		n := list.Get("length").Int()
		var out []playeripc.Device
		for i := range n {
			d := list.Index(i)
			if d.Get("kind").String() != "audiooutput" {
				continue
			}
			id := d.Get("deviceId").String()
			if id == "" || id == "default" || id == "communications" {
				continue
			}
			label := d.Get("label").String()
			if label == "" {
				label = id
			}
			out = append(out, playeripc.Device{ID: id, Name: label})
		}
		done(out)
		return nil
	})
	onErr = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		defer onOK.Release()
		defer onErr.Release()
		done(nil)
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
		for _, fn := range slot.listeners {
			fn.Release()
		}
		slot.listeners = nil
		if !slot.worklet.IsUndefined() && !slot.worklet.IsNull() {
			slot.worklet.Get("port").Set("onmessage", js.Null())
			slot.workletMsgFn.Release()
		}
	}
	if e.workletBlobURL != "" {
		js.Global().Get("URL").Call("revokeObjectURL", e.workletBlobURL)
		e.workletBlobURL = ""
	}
	if !e.ctx.IsUndefined() && !e.ctx.IsNull() {
		_ = e.ctx.Call("close")
		e.ctx = js.Undefined()
	}
}
