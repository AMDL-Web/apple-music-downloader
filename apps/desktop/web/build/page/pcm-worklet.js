// Same-origin AudioWorkletProcessor for AMDL Wasm playback.
// Consumes planar Float32 PCM chunks produced by Go Wasm (pure-Go ALAC decoder
// or WebCodecs AAC AudioDecoder), performs click-free linear resampling when
// track sampleRate differs from AudioContext.sampleRate, applies a ~5ms
// de-click micro-fade on play/pause, and reports exact playback clock +
// backpressure buffer depth back to Go.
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
          if (this.starved && this.playing) {
            this.starved = false;
            this.port.postMessage({ type: "playing", playedSec: this.playedSec, bufferedSec: this.bufferedSec, ctxTime: currentTime });
          }
        }
      } else if (m.type === "play") {
        this.startAtTime = 0;
        this.playing = true;
        this.ended = false;
        this.fadeTarget = 1;
        if (this.chunks.length > 0 && !this.started) {
          this.started = true;
          this.port.postMessage({ type: "playing", playedSec: this.playedSec, bufferedSec: this.bufferedSec, ctxTime: currentTime });
        }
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
        if (m.play) {
          this.startAtTime = typeof m.startAtTime === "number" && Number.isFinite(m.startAtTime) ? m.startAtTime : 0;
          this.playing = true;
          // External GainNode owns the micro-crossfade ramp; keep unity gain here.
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
        // Message arrived after the scheduled swap instant: advance past the
        // missed interval so phase stays locked to the shared clock with no echo.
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
        const v = s0 + (s1 - s0) * frac;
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
      if (!this.started) {
        this.started = true;
        this.port.postMessage({ type: "playing", playedSec: this.playedSec, bufferedSec: this.bufferedSec, ctxTime: endCtxTime });
      }
    }

    if (this.chunks.length === 0 && this.playing) {
      if (this.eos && !this.ended) {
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

registerProcessor("amdl-pcm-processor", AmdlPcmProcessor);
