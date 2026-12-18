//go:build js

package app

import (
	"context"
	"math"
	"sync/atomic"
	"syscall/js"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/lyrics"

	"amdl/apps/desktop/internal/listening"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/client"
)

func TestBrowserLyricsReadyAtShuffledSelection(t *testing.T) {
	t.Parallel()
	p := appui.NewPlayback(true)
	a := &App{view: &appui.App{Player: p}}
	s := &webSession{activeLoaded: true, queue: []listening.Track{{ID: "1", Duration: time.Minute}, {ID: "2"}, {ID: "3"}}}
	s.order.Order = []int{0, 2, 1}
	s.ctx = t.Context()
	requests := make(chan client.PlayerResolveRequest, 2)
	stopped := make(chan struct{}, 2)
	s.resolve = func(ctx context.Context, req client.PlayerResolveRequest) (client.PlayerResolveResponse, error) {
		requests <- req
		<-ctx.Done()
		stopped <- struct{}{}
		return client.PlayerResolveResponse{}, ctx.Err()
	}
	a.player.session = s
	slot := &audioSlot{mode: slotModePCM, playedSec: 20, bufferedSec: 9}
	a.player.engine = &webAudioEngine{slots: [2]*audioSlot{slot, nil}}
	var calls atomic.Int32
	s.lyrics = lyrics.NewRemoteQueue(t.Context(), func(_ context.Context, id, _ string) ([]listening.Line, error) {
		calls.Add(1)
		return []listening.Line{{Text: id}}, nil
	}, nil)
	p.Begin(s.queue, listening.Start{})
	a.pushWebPlayerStatus(true)
	s.lyrics.Wait()
	if calls.Load() != 1 || s.prefetch != nil {
		t.Fatal("prefetched before the buffer watermark")
	}
	slot.bufferedSec = 10
	a.pushWebPlayerStatus(false)
	a.pushWebPlayerStatus(false)
	select {
	case req := <-requests:
		if !req.Ahead || req.SongID != "3" {
			t.Fatalf("wrong speculative audio request: %+v", req)
		}
	case <-time.After(time.Second):
		t.Fatal("audio and lyric lookahead not admitted together")
	}
	s.lyrics.Wait()
	if calls.Load() != 2 || p.Lines.Peek() != nil {
		t.Fatal("expected one speculative read without changing the playing lyrics")
	}
	s.displayIndex++
	s.activeLoaded = false
	a.pushWebPlayerStatus(false)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("previous speculative resolve not canceled")
	}
	s.lyrics.Wait()
	if lines := p.Lines.Peek(); len(lines) != 1 || lines[0].Text != "3" || calls.Load() != 2 {
		t.Fatalf("lyrics not installed with the track: %v, calls=%d", lines, calls.Load())
	}
}

func TestBrowserPCMSwapOffsetsCueNotPlaybackClock(t *testing.T) {
	t.Parallel()
	node := js.Global().Get("Function").New(`
		return {
			gain: { value: 1, cancelScheduledValues() {}, setValueAtTime() {}, linearRampToValueAtTime() {} },
			port: { postMessage(msg) { if (msg.type === "cue") this.cue = msg; } }
		};
	`)
	from := &audioSlot{mode: slotModePCM, workletGain: node.Invoke(), playing: true,
		clockValid: true, clockPlayedSec: .5, clockCtxTime: 10}
	to := &audioSlot{mode: slotModePCM, workletGain: node.Invoke(), worklet: node.Invoke()}
	e := &webAudioEngine{ctx: js.ValueOf(map[string]any{"currentTime": 10}), slots: [2]*audioSlot{from, to}}

	// The same transient arrives 60ms later, only on the right channel of
	// a WebCodecs view whose first sample is not at byte zero.
	const rate = 48000
	mono := make([]float32, rate)
	mono[28800] = 1
	e.PushPCMPlanar(0, 0, [][]float32{mono}, rate)
	left := js.Global().Get("Float32Array").New(rate)
	right := js.Global().Get("Float32Array").New(rate+48).Call("subarray", 48)
	right.SetIndex(31680, 1)
	e.PushPCMJS(1, 0, []js.Value{left, right}, rate, rate)
	if _, ok := e.SeamlessSwapPCM(0, 1, 0, .035, .08, 1, 1, true); !ok {
		t.Fatal("buffered PCM swap rejected")
	}
	cue := to.worklet.Get("port").Get("cue")
	seek, played := cue.Get("seekSec").Float(), cue.Get("playedSec").Float()
	if math.Abs(seek-.64) > 1e-6 || math.Abs(played-.58) > 1e-6 || to.playedSec != played {
		t.Fatalf("cue seek=%v played=%v slot=%v, want 0.64 on the 0.58 clock", seek, played, to.playedSec)
	}
}

// Run the shipped processor and both sides of its message port without
// requiring an audio device: GOOS=js GOARCH=wasm go test -exec=go_js_wasm_exec.
func TestBrowserPCMResumeUpdatesTransport(t *testing.T) {
	t.Parallel()
	worklet := js.Global().Get("Function").New(`
		const sampleRate = 48000, port = {};
		let currentTime = 0, processor;
		class AudioWorkletProcessor {
			port = { postMessage: data => port.onmessage({data}) };
		}
		function registerProcessor(name, Processor) { processor = new Processor(); }
		` + amdlWorkletSource + `
		port.postMessage = data => processor.port.onmessage({data});
		return {port, push(n) {
			port.postMessage({type:"push", planes:[new Float32Array(n).fill(.5)]});
		}, render() {
			const out = new Float32Array(128);
			processor.process([], [[out]]);
			currentTime += out.length / sampleRate;
			return out[127];
		}};
	`).Invoke()
	p := appui.NewPlayback(true)
	a := &App{view: &appui.App{Player: p}}
	s := &webSession{activeLoaded: true, queue: []listening.Track{{ID: "1"}}}
	s.order.Reorder(1, 0, false)
	a.player.session = s
	slot := &audioSlot{mode: slotModePCM, worklet: worklet}
	e := &webAudioEngine{onEvent: a.handleAudioEvent}
	a.player.engine, e.slots[0] = e, slot
	e.attachWorkletPort(slot)
	defer slot.workletMsgFn.Release()
	p.Send = a.sendPlayer
	p.Begin(s.queue, listening.Start{})
	a.pushWebPlayerStatus(false)
	worklet.Call("push", 3*256)
	for i := range 3 {
		p.Resume()
		if sample := worklet.Call("render").Float(); sample == 0 || !p.Playing() {
			t.Fatalf("play %d: PCM sample %v, transport playing=%v", i+1, sample, p.Playing())
		}
		p.Pause()
		worklet.Call("render")
		if sample := worklet.Call("render").Float(); sample != 0 || p.Playing() {
			t.Fatalf("pause %d: PCM sample %v, transport playing=%v", i+1, sample, p.Playing())
		}
	}
	// Resume without buffered samples, then refill. The worklet must
	// acknowledge the new start, not the preceding pause's fade-out.
	p.Resume()
	worklet.Call("render")
	if !p.State.Peek().Loading {
		t.Fatal("empty worklet should wait for data")
	}
	worklet.Call("push", 512)
	worklet.Call("render")
	if st := p.State.Peek(); !st.Playing || st.Loading {
		t.Fatal("refilling did not restore playback")
	}
	p.Pause()
	a.handleAudioEvent(audioEvent{kind: audioEvtPlaying})
	if p.Playing() {
		t.Fatal("a delayed playing event overrode pause")
	}
}
