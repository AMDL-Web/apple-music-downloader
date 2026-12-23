//go:build !js

package browsernet

import "net/http"

// SetEnabled is a no-op on native platforms.
func SetEnabled(bool) {}

// Enabled always returns false on native platforms.
func Enabled() bool { return false }

// SetWispURL is a no-op on native platforms.
func SetWispURL(string) {}

// WispURL returns DefaultWispURL on native platforms.
func WispURL() string { return DefaultWispURL }

// ControlTransport returns nil on native platforms so standard OS networking is used.
func ControlTransport(int) *http.Transport { return nil }

// ControlOrDefaultRoundTripper returns http.DefaultTransport on native platforms.
func ControlOrDefaultRoundTripper() http.RoundTripper { return http.DefaultTransport }

// MediaRoundTripper returns nil on native platforms.
func MediaRoundTripper() http.RoundTripper { return nil }

// PlaylistRoundTripper returns nil on native platforms so standard OS networking is used.
func PlaylistRoundTripper(int) http.RoundTripper { return nil }

// DirectMediaTransport uses the default HTTP client on native platforms.
func DirectMediaTransport() http.RoundTripper { return nil }
