//go:build arm64 && !purego

package media

import "testing"

func TestAC3CRC16ARM64PMULL(t *testing.T) {
	t.Parallel()
	if !ac3CRC16UsePMULL {
		t.Skip("CPU lacks ARM64 PMULL")
	}
	assertAC3CRC16MatchesRef(t, "ac3CRC16PMULL", ac3CRC16PMULL, 16)
}

func BenchmarkAC3CRC16PMULL(b *testing.B) {
	if !ac3CRC16UsePMULL {
		b.Skip("CPU lacks ARM64 PMULL")
	}
	benchAC3CRC16Impl(b, ac3CRC16PMULL, 16)
}
