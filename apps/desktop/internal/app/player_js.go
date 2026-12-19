//go:build js

package app

import (
	"syscall/js"

	"github.com/SyngUp/amcore-hiro-go/player/audio"
)

func playerOutputSelectable() bool { return audio.BrowserSinkSupported() }

func unlockPlayer() error {
	// Keep AudioContext creation/resume on the user gesture's JS stack.
	return audio.UnlockBrowser(playerWorkletURL())
}

func playerWorkletURL() string {
	doc := js.Global().Get("document")
	if !doc.Truthy() {
		return ""
	}
	meta := doc.Call("querySelector", `meta[name="amdl-pcm-worklet"]`)
	if !meta.Truthy() {
		return ""
	}
	content := meta.Get("content").String()
	if content == "" || content == "{{WORKLET_JS_FILE}}" {
		return ""
	}
	return js.Global().Get("URL").New(content, doc.Get("baseURI")).Get("href").String()
}

func closePlayerOutput(wait <-chan struct{}) {
	// A queue canceled by the last server switch can still own the output.
	if wait != nil {
		<-wait
	}
	audio.CloseBrowser()
}
