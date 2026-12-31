//go:build amd64 && !purego

package flacenc

import "golang.org/x/sys/cpu"

var hasCRC16PCLMUL = cpu.X86.HasPCLMULQDQ && cpu.X86.HasSSSE3

//go:noescape
func crc16PCLMULAsm(p *byte, n int) uint16

func checksum16Impl(p []byte) uint16 {
	n := len(p)
	if !hasCRC16PCLMUL || n < 64 {
		return checksum16PureGo(p)
	}
	aligned := n &^ 15
	c := crc16PCLMULAsm(&p[0], aligned)
	if aligned < n {
		c = checksum16Update(c, p[aligned:])
	}
	return c
}
