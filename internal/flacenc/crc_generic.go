//go:build (!amd64 && !arm64) || purego

package flacenc

func checksum16Impl(p []byte) uint16 {
	return checksum16PureGo(p)
}
