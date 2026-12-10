//go:build js

package app

import (
	"net/url"
	"syscall/js"
)

// initialDemoUpgradeScenario reads ?upgrade=<scenario> from the browser URL in
// WASM builds, returning "" when omitted so the default public demo opens on
// the normal Queue screen.
func initialDemoUpgradeScenario() string {
	loc := js.Global().Get("location")
	if loc.IsUndefined() || loc.IsNull() {
		return ""
	}
	search := loc.Get("search").String()
	if search != "" {
		if q, err := url.ParseQuery(search[1:]); err == nil {
			if sc := q.Get("upgrade"); sc != "" {
				return sc
			}
		}
	}
	return ""
}
