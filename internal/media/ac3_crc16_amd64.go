//go:build amd64 && !purego

package media

import "golang.org/x/sys/cpu"

var (
	ac3CRC16UseVPCLMUL = cpu.X86.HasAVX512VPCLMULQDQ && cpu.X86.HasAVX512BW && cpu.X86.HasAVX512VL
	ac3CRC16UsePCLMUL  = cpu.X86.HasPCLMULQDQ && cpu.X86.HasSSSE3
)

// Precondition: len(data) >= 16.
//
//go:noescape
func ac3CRC16PCLMUL(data []byte) uint16

// Precondition: len(data) >= 64.
//
//go:noescape
func ac3CRC16VPCLMUL(data []byte) uint16

func ac3CRC16(data []byte) uint16 {
	n := len(data)
	if n >= 16 {
		if n >= 256 && ac3CRC16UseVPCLMUL {
			return ac3CRC16VPCLMUL(data)
		}
		if ac3CRC16UsePCLMUL {
			return ac3CRC16PCLMUL(data)
		}
	}
	return ac3CRC16Generic(data)
}
