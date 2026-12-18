//go:build js

package app

import (
	"context"
	"syscall/js"
	"testing"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	appui "amdl/apps/desktop/internal/ui"
)

func TestBrowserLyricsReadyAtShuffledSelection(t *testing.T) {
	t.Parallel()
	p := appui.NewPlayback(true)
	a := &App{view: &appui.App{Player: p}, store: store.New(nil, nil)}
	s := &webSession{queue: []listening.Track{{ID: "1"}, {ID: "2"}, {ID: "3"}}}
	s.order.Order = []int{0, 2, 1}
	a.player.session = s
	p.Begin(s.queue, listening.Start{})
	a.pushWebPlayerStatus(true)
	var calls int
	s.lyrics = listening.NewLyricQueue(t.Context(), func(_ context.Context, id, _ string) ([]listening.Line, error) {
		calls++
		return []listening.Line{{Text: id}}, nil
	})
	a.schedulePrefetch(s)
	s.lyrics.Wait()
	if calls != 1 || p.Lines.Peek() != nil {
		t.Fatal("expected one speculative read without changing the playing lyrics")
	}
	s.displayIndex++
	a.pushWebPlayerStatus(false)
	a.fetchLyrics(s, "3")
	if lines := p.Lines.Peek(); len(lines) != 1 || lines[0].Text != "3" || calls != 1 {
		t.Fatalf("lyrics not installed with the track: %v, calls=%d", lines, calls)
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
