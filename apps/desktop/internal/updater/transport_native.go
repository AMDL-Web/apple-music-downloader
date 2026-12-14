//go:build !js

package updater

import (
	"net/http"

	"github.com/egoist/mygo/netproxy"
)

func newUpdateTransport() http.RoundTripper {
	t := netproxy.Transport().Clone()
	t.ResponseHeaderTimeout = checkTimeout
	return t
}
