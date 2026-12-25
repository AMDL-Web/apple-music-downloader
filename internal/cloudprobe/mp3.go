package cloudprobe

import (
	"bytes"
	"io"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

func syncSafe(b []byte) int {
	var n int
	for _, v := range b {
		if v > 127 {
			return -1
		}
		n = n<<7 | int(v)
	}
	return n
}

func splitText(b []byte, enc byte) ([]byte, []byte) {
	width := 1
	if enc == 1 || enc == 2 {
		width = 2
	}
	for i := 0; i+width <= len(b); i += width {
		if b[i] == 0 && b[i+width-1] == 0 {
			return b[:i], b[i+width:]
		}
	}
	return b, nil
}

func decodeText(b []byte, enc byte) string {
	b, _ = splitText(b, enc)
	switch enc {
	case 0:
		b, _ = charmap.ISO8859_1.NewDecoder().Bytes(b)
	case 1, 2:
		b, _ = unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder().Bytes(b)
	}
	return string(b)
}

func readID3(req *cloudlibrary.UploadRequest) ([]byte, error) {
	b := req.Audio
	if !bytes.HasPrefix(b, []byte("ID3")) {
		return b, nil
	}
	if len(b) < 10 || b[3] < 3 || b[3] > 4 {
		return nil, ErrUnsupportedFormat
	}
	size := syncSafe(b[6:10])
	if size < 0 || size > len(b)-10 {
		return nil, io.ErrUnexpectedEOF
	}
	v4 := b[3] == 4
	end := 10 + size
	if v4 && b[5]&0x10 != 0 {
		end += 10
	}
	if end > len(b) {
		return nil, io.ErrUnexpectedEOF
	}
	tag, rest := b[10:10+size], b[end:]
	if b[5]&0x40 != 0 {
		if len(tag) < 4 {
			return nil, io.ErrUnexpectedEOF
		}
		n := int(be.Uint32(tag)) + 4
		if v4 {
			n = syncSafe(tag[:4])
		}
		if n < 4 || n > len(tag) {
			return nil, io.ErrUnexpectedEOF
		}
		tag = tag[n:]
	}
	if !v4 && b[5]&128 != 0 {
		tag = deUnsync(tag)
	}
	for len(tag) >= 10 && tag[0] != 0 {
		name := string(tag[:4])
		n := int(be.Uint32(tag[4:8]))
		if v4 {
			n = syncSafe(tag[4:8])
		}
		if n < 0 || n > len(tag)-10 {
			return nil, io.ErrUnexpectedEOF
		}
		flags := tag[9]
		data := tag[10 : 10+n]
		tag = tag[10+n:]
		if n == 0 || (v4 && flags&0x0c != 0) || (!v4 && flags&0xc0 != 0) {
			// Skip empty, compressed, or encrypted frames (ID3v2.4 §4.1.2:
			// 0x08 compression, 0x04 encryption; ID3v2.3 §3.3.1: 0x80/0x40).
			continue
		}
		if v4 {
			if flags&0x02 != 0 || b[5]&0x80 != 0 {
				data = deUnsync(data)
			}
			// ID3v2.4 §4.1.2 extra frame header fields appear in flag-bit order:
			// 1-byte group identifier (0x40) BEFORE 4-byte Data Length Indicator (0x01).
			if flags&0x40 != 0 {
				if len(data) < 1 {
					continue
				}
				data = data[1:]
			}
			if flags&0x01 != 0 {
				if len(data) < 4 {
					continue
				}
				data = data[4:]
			}
		} else if flags&0x20 != 0 {
			// ID3v2.3 §3.3.1: 1-byte group identifier (0x20).
			if len(data) < 1 {
				continue
			}
			data = data[1:]
		}
		if len(data) < 1 {
			continue
		}
		enc, data := data[0], data[1:]
		switch {
		case name == "APIC":
			_, data = splitText(data, 0)
			if len(data) > 1 {
				kind := data[0]
				_, pic := splitText(data[1:], enc)
				if len(pic) > 0 && (kind == 3 || len(req.Artwork) == 0) {
					req.Artwork = pic
				}
			}
		case name == "COMM" && len(data) >= 3:
			_, comment := splitText(data[3:], enc)
			setTag(&req.Metadata, name, decodeText(comment, enc))
		case name[0] == 'T':
			setTag(&req.Metadata, name, decodeText(data, enc))
		}
	}
	return rest, nil
}

func deUnsync(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte{255, 0}, []byte{255})
}

func probeMP3(req *cloudlibrary.UploadRequest) error {
	b, err := readID3(req)
	if err != nil {
		return err
	}
	if len(b) >= 128 && string(b[len(b)-128:len(b)-125]) == "TAG" {
		b = b[:len(b)-128]
	}
	for len(b) >= 4 && b[0] == 0 {
		b = b[1:]
	}
	if len(b) < 4 || b[0] != 0xff || b[1]&0xe6 != 0xe2 {
		return ErrUnsupportedFormat
	}
	version, rate, br := b[1]>>3&3, b[2]>>2&3, b[2]>>4
	if version == 1 || rate == 3 || br == 0 || br == 15 {
		return ErrUnsupportedFormat
	}
	m := &req.Metadata
	m.AudioCodec, m.Format = cloudlibrary.CodecMP3, cloudlibrary.FormatMP3
	m.SampleRate = []int{44100, 48000, 32000}[rate]
	samples, side := 1152, 32
	bitRate := []int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}[br]
	mono := b[3]>>6 == 3
	if mono {
		side = 17
	}
	if version != 3 {
		samples, side = 576, 17
		if mono {
			side = 9
		}
		m.SampleRate /= 2
		if version == 0 {
			m.SampleRate /= 2
		}
		bitRate = []int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}[br]
	}
	frameSize := samples*bitRate*125/m.SampleRate + int(b[2]>>1&1)
	if len(b) < frameSize {
		return io.ErrUnexpectedEOF
	}
	off := 4 + side
	var frames uint32
	if len(b) >= off+12 && (string(b[off:off+4]) == "Xing" || string(b[off:off+4]) == "Info") && be.Uint32(b[off+4:])&1 != 0 {
		frames = be.Uint32(b[off+8:])
	} else if len(b) >= 54 && string(b[36:40]) == "VBRI" {
		frames = be.Uint32(b[50:])
	}
	if frames != 0 {
		m.DurationMS = int(int64(frames) * int64(samples) * 1000 / int64(m.SampleRate))
	} else {
		m.BitRateKbps = bitRate
		m.DurationMS = len(b) * 8 / bitRate
	}
	return nil
}
