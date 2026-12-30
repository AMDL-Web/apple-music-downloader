//go:build js

package shellcache

import (
	"errors"
	"syscall/js"
)

const browserStorageKey = "amdl:wasm:shellState"

// Load reads the persisted shell projection from browser localStorage,
// degrading cleanly to an empty State when storage is unavailable or corrupt.
func Load(_ string) State {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return State{Version: SchemaVersion}
	}
	v := storage.Call("getItem", browserStorageKey)
	if v.Type() != js.TypeString {
		return State{Version: SchemaVersion}
	}
	return Unmarshal([]byte(v.String()))
}

// Save persists st to browser localStorage within MaxStateBytes.
func Save(_ string, st State) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("browser storage unavailable")
		}
	}()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return nil
	}
	raw, merr := Marshal(st, MaxStateBytes)
	if merr != nil {
		return merr
	}
	storage.Call("setItem", browserStorageKey, string(raw))
	return nil
}
