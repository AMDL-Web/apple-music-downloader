//go:build !unix && !windows

package wrapperhost

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
)

// InstanceID returns the canonical UUIDv5 instance identifier for username.
func InstanceID(username string) string {
	h := sha1.New()
	h.Write(make([]byte, 16))
	h.Write([]byte(username))
	b := h.Sum(nil)[:16]
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	s := hex.EncodeToString(b)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

type nativeHubHandle struct{}

func (*nativeHubHandle) Done() <-chan struct{} { return nil }
func (*nativeHubHandle) Exited() bool          { return true }
func (*nativeHubHandle) Stop()                 {}

func startNativeHub(string, string, int, io.Writer, func()) (*nativeHubHandle, error) {
	return nil, errors.New("native-lite hub is not supported on this platform")
}
