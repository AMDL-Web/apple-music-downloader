//go:build !js

package browserturn

import "context"

// Yield has no work to do outside the browser.
func Yield(context.Context) {}
