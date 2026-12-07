//go:build amd64 && !purego

package media

import "testing"

func TestAC3CRC16AMD64Paths(t *testing.T) {
	t.Parallel()
	t.Run("pclmul", func(t *testing.T) {
		t.Parallel()
		if !ac3CRC16UsePCLMUL {
			t.Skip("CPU lacks PCLMULQDQ+SSSE3")
		}
		assertAC3CRC16MatchesRef(t, "ac3CRC16PCLMUL", ac3CRC16PCLMUL, 16)
	})
	t.Run("vpclmul", func(t *testing.T) {
		t.Parallel()
		if !ac3CRC16UseVPCLMUL {
			t.Skip("CPU lacks AVX-512 VPCLMULQDQ+BW+VL")
		}
		assertAC3CRC16MatchesRef(t, "ac3CRC16VPCLMUL", ac3CRC16VPCLMUL, 64)
	})
}

func BenchmarkAC3CRC16PCLMUL(b *testing.B) {
	if !ac3CRC16UsePCLMUL {
		b.Skip("CPU lacks PCLMULQDQ+SSSE3")
	}
	benchAC3CRC16Impl(b, ac3CRC16PCLMUL, 16)
}

func BenchmarkAC3CRC16VPCLMUL(b *testing.B) {
	if !ac3CRC16UseVPCLMUL {
		b.Skip("CPU lacks AVX-512 VPCLMULQDQ+BW+VL")
	}
	benchAC3CRC16Impl(b, ac3CRC16VPCLMUL, 64)
}
