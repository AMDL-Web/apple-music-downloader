//go:build arm64 && !purego

package flacenc

import "golang.org/x/sys/cpu"

var hasCRC16PMULL = cpu.ARM64.HasPMULL

//go:noescape
func crc16PMULLAsm(p *byte, n int) uint16

func checksum16Impl(p []byte) uint16 {
	n := len(p)
	if !hasCRC16PMULL || n < 64 {
		return checksum16PureGo(p)
	}
	aligned := n &^ 15
	c := crc16PMULLAsm(&p[0], aligned)
	if aligned < n {
		c = checksum16Update(c, p[aligned:])
	}
	return c
}
