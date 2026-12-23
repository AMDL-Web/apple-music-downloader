//go:build js

package recognize

import (
	"context"
	"errors"
)

// MaxAudioFileBytes bounds uploaded audio clips for recognition (64 MiB).
const MaxAudioFileBytes = 64 << 20

// ErrUnsupportedAudioFormat reports an audio container/codec that could not be decoded.
var ErrUnsupportedAudioFormat = errors.New("recognize: unsupported audio format")

// DecodeTo16kMono is unsupported in pure Wasm; browser callers decode via Web Audio
// and submit generated signatures directly.
func DecodeTo16kMono(_ context.Context, _ string, _ []byte) ([]int16, error) {
	return nil, ErrUnsupportedAudioFormat
}
