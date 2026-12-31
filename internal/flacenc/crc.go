package flacenc

var (
	crc8Table   [256]uint8
	crc16Table  [256]uint16
	crc16Table8 [8][256]uint16
)

func init() {
	for i := range 256 {
		c8 := uint8(i)
		for range 8 {
			if c8&0x80 != 0 {
				c8 = (c8 << 1) ^ 0x07
			} else {
				c8 <<= 1
			}
		}
		crc8Table[i] = c8

		c16 := uint16(i) << 8
		for range 8 {
			if c16&0x8000 != 0 {
				c16 = (c16 << 1) ^ 0x8005
			} else {
				c16 <<= 1
			}
		}
		crc16Table[i] = c16
		crc16Table8[0][i] = c16
	}
	for t := 1; t < 8; t++ {
		for i := range 256 {
			prev := crc16Table8[t-1][i]
			crc16Table8[t][i] = (prev << 8) ^ crc16Table[byte(prev>>8)]
		}
	}
}

// Checksum8 computes the RFC 9639 frame-header CRC-8 (poly 0x07, init 0).
func Checksum8(p []byte) uint8 {
	var c uint8
	for _, b := range p {
		c = crc8Table[c^b]
	}
	return c
}

// checksum16PureGo computes the RFC 9639 frame-footer CRC-16 (poly 0x8005,
// init 0, MSB-first) using an 8-byte slicing-by-8 lookup table.
func checksum16PureGo(p []byte) uint16 {
	var c uint16
	n := len(p)
	i := 0
	for ; i+8 <= n; i += 8 {
		c = crc16Table8[7][byte(c>>8)^p[i]] ^
			crc16Table8[6][byte(c)^p[i+1]] ^
			crc16Table8[5][p[i+2]] ^
			crc16Table8[4][p[i+3]] ^
			crc16Table8[3][p[i+4]] ^
			crc16Table8[2][p[i+5]] ^
			crc16Table8[1][p[i+6]] ^
			crc16Table8[0][p[i+7]]
	}
	for ; i < n; i++ {
		c = (c << 8) ^ crc16Table[byte(c>>8)^p[i]]
	}
	return c
}

// checksum16Tail folds a short tail (0..63 bytes) onto an existing CRC-16.
func checksum16Update(c uint16, p []byte) uint16 {
	for _, b := range p {
		c = (c << 8) ^ crc16Table[byte(c>>8)^b]
	}
	return c
}

// Checksum16 computes the RFC 9639 frame-footer CRC-16 (poly 0x8005, init 0,
// MSB-first), using PCLMULQDQ on amd64, PMULL on arm64, or slice-by-8 fallback.
func Checksum16(p []byte) uint16 {
	return checksum16Impl(p)
}
