package media

// ac3CRC16Table holds the Slicing-by-8 lookup tables for ETSI TS 102 366 CRC-16
// (polynomial x^16 + x^15 + x^2 + 1 = 0x8005, MSB-first, initial remainder 0x0000).
// ac3CRC16Table[0] is the standard single-byte table; ac3CRC16Table[k][b] equals
// ac3CRC16([]byte{b, 0, ..., 0}) with k trailing zero bytes.
var ac3CRC16Table [8][256]uint16

func init() {
	const poly uint16 = 0x8005
	for i := range 256 {
		crc := uint16(i) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = (crc << 1) ^ poly
			} else {
				crc <<= 1
			}
		}
		ac3CRC16Table[0][i] = crc
	}
	for k := 1; k < 8; k++ {
		for i := range 256 {
			prev := ac3CRC16Table[k-1][i]
			ac3CRC16Table[k][i] = (prev << 8) ^ ac3CRC16Table[0][byte(prev>>8)]
		}
	}
}

// ac3CRC16Generic computes the ETSI TS 102 366 CRC-16 using Slicing-by-8.
// It serves as the pure-Go fallback on unsupported CPUs, under -tags purego,
// and for inputs shorter than 16 bytes.
func ac3CRC16Generic(data []byte) uint16 {
	var crc uint16
	t := &ac3CRC16Table
	for len(data) >= 8 {
		_ = data[7]
		crc = t[7][byte(crc>>8)^data[0]] ^
			t[6][byte(crc)^data[1]] ^
			t[5][data[2]] ^
			t[4][data[3]] ^
			t[3][data[4]] ^
			t[2][data[5]] ^
			t[1][data[6]] ^
			t[0][data[7]]
		data = data[8:]
	}
	for _, b := range data {
		crc = (crc << 8) ^ t[0][byte(crc>>8)^b]
	}
	return crc
}
