//go:build js

package app

import (
	"errors"
	"strings"
	"sync"
	"syscall/js"

	"amdl/apps/desktop/internal/listening"
)

const (
	browserPlayerStateKey      = "amdl:wasm:playerState"
	browserPlayerStateMaxBytes = 1 << 20
)

type playerLifecycleHooks struct {
	hookMu sync.Mutex
	unhook func()
}

func playerStateMaxBytes() int { return browserPlayerStateMaxBytes }

func browserPlayerStateKeyFor(scope string) string {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return browserPlayerStateKey
	}
	return browserPlayerStateKey + ":" + scope
}

func readBrowserStorageKey(key string) []byte {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return nil
	}
	v := storage.Call("getItem", key)
	if v.Type() != js.TypeString {
		return nil
	}
	return []byte(v.String())
}

func writeBrowserStorageKey(key string, data []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("browser storage unavailable")
		}
	}()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return nil
	}
	storage.Call("setItem", key, string(data))
	return nil
}

func loadPlayerStateRaw(_ string) []byte {
	return readBrowserStorageKey(browserPlayerStateKey)
}

func loadScopedPlayerStateRaw(_ string, scope string, allowLegacyFallback bool) []byte {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return loadPlayerStateRaw("")
	}
	if raw := readBrowserStorageKey(browserPlayerStateKeyFor(scope)); len(raw) > 0 {
		return raw
	}
	if !allowLegacyFallback {
		return nil
	}
	raw := loadPlayerStateRaw("")
	if len(raw) == 0 {
		return nil
	}
	snap, ok := listening.UnmarshalSnapshot(raw)
	if !ok {
		return nil
	}
	if snap.Scope != "" && snap.Scope != scope {
		return nil
	}
	return raw
}

func savePlayerStateRaw(_ string, data []byte) error {
	return writeBrowserStorageKey(browserPlayerStateKey, data)
}

func saveScopedPlayerStateRaw(_ string, scope string, data []byte) error {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return savePlayerStateRaw("", data)
	}
	return writeBrowserStorageKey(browserPlayerStateKeyFor(scope), data)
}

func (h *playerLifecycleHooks) install(flush func()) {
	h.hookMu.Lock()
	if h.unhook != nil {
		h.hookMu.Unlock()
		return
	}
	h.hookMu.Unlock()

	win := js.Global().Get("window")
	doc := js.Global().Get("document")
	if (win.IsUndefined() || win.IsNull()) && (doc.IsUndefined() || doc.IsNull()) {
		return
	}
	onFlush := js.FuncOf(func(js.Value, []js.Value) any {
		flush()
		return nil
	})
	onVisibility := js.FuncOf(func(js.Value, []js.Value) any {
		if !doc.IsUndefined() && !doc.IsNull() && doc.Get("visibilityState").String() == "hidden" {
			flush()
		}
		return nil
	})
	if !win.IsUndefined() && !win.IsNull() {
		win.Call("addEventListener", "pagehide", onFlush)
		win.Call("addEventListener", "beforeunload", onFlush)
	}
	if !doc.IsUndefined() && !doc.IsNull() {
		doc.Call("addEventListener", "visibilitychange", onVisibility)
	}
	cleanup := func() {
		defer func() { _ = recover() }()
		if !win.IsUndefined() && !win.IsNull() {
			win.Call("removeEventListener", "pagehide", onFlush)
			win.Call("removeEventListener", "beforeunload", onFlush)
		}
		if !doc.IsUndefined() && !doc.IsNull() {
			doc.Call("removeEventListener", "visibilitychange", onVisibility)
		}
		onFlush.Release()
		onVisibility.Release()
	}
	h.hookMu.Lock()
	if h.unhook == nil {
		h.unhook = cleanup
		cleanup = nil
	}
	h.hookMu.Unlock()
	if cleanup != nil {
		cleanup()
	}
}

func (h *playerLifecycleHooks) remove() {
	h.hookMu.Lock()
	unhook := h.unhook
	h.unhook = nil
	h.hookMu.Unlock()
	if unhook != nil {
		unhook()
	}
}
