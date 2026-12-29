//go:build !js

package listening

import (
	"net/http"

	"github.com/egoist/mygo/netproxy"
)

func defaultPreviewTransport() http.RoundTripper {
	return netproxy.Transport()
}
