//go:build arm64 && !purego

package media

import "golang.org/x/sys/cpu"

var ac3CRC16UsePMULL = cpu.ARM64.HasPMULL

// Precondition: len(data) >= 16.
//
//go:noescape
func ac3CRC16PMULL(data []byte) uint16

func ac3CRC16(data []byte) uint16 {
	if len(data) >= 16 && ac3CRC16UsePMULL {
		return ac3CRC16PMULL(data)
	}
	return ac3CRC16Generic(data)
}
