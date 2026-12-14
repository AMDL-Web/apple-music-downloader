//go:build js

package updater

import "net/http"

func newUpdateTransport() http.RoundTripper {
	return http.DefaultTransport
}
