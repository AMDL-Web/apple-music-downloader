//go:build purego || (!amd64 && !arm64)

package media

func ac3CRC16(data []byte) uint16 {
	return ac3CRC16Generic(data)
}
