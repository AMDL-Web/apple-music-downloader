//go:build js

package listening

import (
	"net/http"

	"amdl/internal/browsernet"
)

func defaultPreviewTransport() http.RoundTripper {
	return browsernet.DirectMediaTransport()
}
