package cloudprobe

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"io"
	"strconv"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

var be = binary.BigEndian

// Read a length-prefixed field only after checking it against its block.
func field(buf *bytes.Buffer, order binary.ByteOrder) ([]byte, error) {
	if buf.Len() < 4 {
		return nil, io.ErrUnexpectedEOF
	}
	n := order.Uint32(buf.Next(4))
	if uint32(buf.Len()) < n {
		return nil, io.ErrUnexpectedEOF
	}
	return buf.Next(int(n)), nil
}

func probeFLAC(req *cloudlibrary.UploadRequest) error {
	buf := bytes.NewBuffer(req.Audio)
	if string(buf.Next(4)) != "fLaC" {
		return ErrUnsupportedFormat
	}
	m := &req.Metadata
	m.Format, m.AudioCodec = cloudlibrary.FormatFLAC, cloudlibrary.CodecFLAC
	for first := true; ; first = false {
		h := buf.Next(4)
		if len(h) != 4 {
			return io.ErrUnexpectedEOF
		}
		n := int(be.Uint32(h) & 0xffffff)
		if n > buf.Len() {
			return io.ErrUnexpectedEOF
		}
		block := buf.Next(n)
		typ := h[0] & 127
		if typ == 127 || (first && typ != 0) {
			return ErrUnsupportedFormat
		}
		switch typ {
		case 0:
			if n != 34 || !first {
				return ErrUnsupportedFormat
			}
			v := be.Uint64(block[10:])
			m.SampleRate = int(v >> 44)
			if m.SampleRate == 0 {
				return ErrUnsupportedFormat
			}
			m.DurationMS = int((v & 0xfffffffff) * 1000 / uint64(m.SampleRate))
		case 4:
			if err := comments(req, bytes.NewBuffer(block)); err != nil {
				return err
			}
		case 6:
			if err := picture(req, bytes.NewBuffer(block)); err != nil {
				return err
			}
		}
		if h[0]&128 != 0 {
			break
		}
	}
	if buf.Len() < 2 || be.Uint16(buf.Bytes())&0xfffe != 0xfff8 {
		return ErrUnsupportedFormat
	}
	if m.DurationMS > 0 {
		m.BitRateKbps = max(1, buf.Len()*8/m.DurationMS)
	}
	return nil
}

func picture(req *cloudlibrary.UploadRequest, b *bytes.Buffer) error {
	if b.Len() < 4 {
		return io.ErrUnexpectedEOF
	}
	kind := be.Uint32(b.Next(4))
	mime, err := field(b, be)
	if err != nil {
		return err
	}
	if _, err = field(b, be); err != nil {
		return err
	}
	b.Next(16)
	data, err := field(b, be)
	if err == nil && string(mime) != "-->" && (kind == 3 || len(req.Artwork) == 0) {
		req.Artwork = data
	}
	return err
}

func comments(req *cloudlibrary.UploadRequest, b *bytes.Buffer) error {
	le := binary.LittleEndian
	if _, err := field(b, le); err != nil {
		return err
	}
	if b.Len() < 4 {
		return io.ErrUnexpectedEOF
	}
	for n := le.Uint32(b.Next(4)); n > 0; n-- {
		data, err := field(b, le)
		if err != nil {
			return err
		}
		k, v, _ := strings.Cut(string(data), "=")
		k = strings.ToUpper(k)
		if k == "METADATA_BLOCK_PICTURE" {
			p, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				return err
			}
			if err := picture(req, bytes.NewBuffer(p)); err != nil {
				return err
			}
		} else {
			setTag(&req.Metadata, k, v)
		}
	}
	return nil
}

func setTag(m *cloudlibrary.UploadMetadata, k, v string) {
	v = strings.TrimSpace(strings.TrimRight(v, "\x00"))
	number, total, hasTotal := strings.Cut(v, "/")
	switch k {
	case "TITLE", "TIT2":
		m.Title = v
	case "ARTIST", "TPE1":
		m.Artist = v
	case "ALBUM", "TALB":
		m.Album = v
	case "ALBUMARTIST", "ALBUM ARTIST", "TPE2":
		m.AlbumArtist = v
	case "COMPOSER", "TCOM":
		m.Composer = v
	case "GENRE", "TCON":
		m.Genre = v
	case "COMMENT", "COMM":
		m.Comment = v
	case "DATE", "YEAR", "TYER", "TDRC":
		m.Year = Year(v)
	case "TRACKNUMBER", "TRCK":
		m.TrackNumber, _ = strconv.Atoi(number)
		if hasTotal {
			m.TrackCount, _ = strconv.Atoi(total)
		}
	case "TRACKTOTAL", "TOTALTRACKS":
		m.TrackCount, _ = strconv.Atoi(v)
	case "DISCNUMBER", "TPOS":
		m.DiscNumber, _ = strconv.Atoi(number)
		if hasTotal {
			m.DiscCount, _ = strconv.Atoi(total)
		}
	case "DISCTOTAL", "TOTALDISCS":
		m.DiscCount, _ = strconv.Atoi(v)
	case "COMPILATION", "TCMP":
		m.Compilation, _ = strconv.ParseBool(v)
	}
}
