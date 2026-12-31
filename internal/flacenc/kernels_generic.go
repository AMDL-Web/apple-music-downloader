//go:build (!amd64 && !arm64) || purego

package flacenc

func scanChannel(s []int32) (bool, int32) {
	return scanChannelPureGo(s)
}

func stereoDecorrelateAndScan(mid, side, l, r []int32) (int32, int32, int32, int32, bool, bool, bool, bool) {
	return stereoDecorrelateAndScanPureGo(mid, side, l, r)
}

func fixedAbsSums(s []int32, sums *[5]uint64) {
	fixedAbsSumsPureGo(s, sums)
}

func applyWindowI32ToF64(dst []float64, src []int32, win []float64) {
	applyWindowI32ToF64PureGo(dst, src, win)
}

func autocorrF64(autoc []float64, x []float64, maxLag int) {
	autocorrF64PureGo(autoc, x, maxLag)
}

func lpcResidualEncode(dst, src, coeffs []int32, shift int) {
	lpcResidualEncodePureGo(dst, src, coeffs, shift)
}

func riceFinestStats(res []int32) (uint64, uint64) {
	return riceFinestStatsPureGo(res)
}

func riceExactShifts4(res []int32, kLo int) (uint64, uint64, uint64, uint64) {
	return riceExactShifts4PureGo(res, kLo)
}

func writeRicePartition(dst []byte, res []int32, k uint, acc uint64, nbit uint) (int, uint64, uint) {
	return writeRicePartitionPureGo(dst, res, k, acc, nbit)
}

func packStereo16LE(dst []byte, l, r []int32) {
	packStereo16LEPureGo(dst, l, r)
}

func packStereo24LE(dst []byte, l, r []int32) {
	packStereo24LEPureGo(dst, l, r)
}
