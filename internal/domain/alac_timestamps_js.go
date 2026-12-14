//go:build js

package domain

import "fmt"

// formatALACDamageTimestamps mirrors amcore-hiro-go/mp4.(*ALACRepairReport).Timestamps
// without importing amcore-hiro-go/mp4 (and transitively mp4ff) into js/wasm
// browser bundles.
func formatALACDamageTimestamps(frameIndices []int, samplesPerFrame uint32, sampleRate, limit int) []string {
	if sampleRate <= 0 || len(frameIndices) == 0 {
		return nil
	}
	spf := int64(samplesPerFrame)
	if spf <= 0 {
		spf = 4096
	}
	n := len(frameIndices)
	if limit > 0 && n > limit {
		n = limit
	}
	out := make([]string, 0, n)
	for _, idx := range frameIndices[:n] {
		if idx <= 0 {
			continue
		}
		tenths := (int64(idx)*spf*10 + int64(sampleRate)/2) / int64(sampleRate)
		mins := tenths / 600
		secs := (tenths % 600) / 10
		frac := tenths % 10
		out = append(out, fmt.Sprintf("%d:%02d.%d", mins, secs, frac))
	}
	return out
}
