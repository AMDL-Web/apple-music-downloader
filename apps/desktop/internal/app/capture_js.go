//go:build js

package app

import (
	"net/url"
	"syscall/js"
)

// initialTuneOpen opens the Ctrl+Option+M motion debugger automatically when
// ?tune=1 is present in the browser URL.
func initialTuneOpen() bool {
	loc := js.Global().Get("location")
	if loc.IsUndefined() || loc.IsNull() {
		return false
	}
	search := loc.Get("search").String()
	if search == "" {
		return false
	}
	q, err := url.ParseQuery(search[1:])
	if err != nil {
		return false
	}
	v := q.Get("tune")
	return v == "1" || v == "true"
}
