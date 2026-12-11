package media

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/limits"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

const (
	// flacMaxMetadataBlockBytes is the 24-bit payload length ceiling imposed by
	// RFC 9639 §8.1 on every FLAC metadata block (including METADATA_BLOCK_PICTURE).
	flacMaxMetadataBlockBytes = 0xFFFFFF // 16,777,215 bytes (~16 MiB)

	// flacBlockType constants from RFC 9639 Table 1.
	flacBlockStreamInfo    = 0
	flacBlockPadding       = 1
	flacBlockSeekTable     = 3
	flacBlockVorbisComment = 4
	flacBlockPicture       = 6

	// flacDefaultPaddingBytes reserves 16 KiB of trailing PADDING right after
	// VORBIS_COMMENT (mirroring AMDL's 16 KiB faststart MP4 free box) so
	// subsequent lyrics refreshes rewrite tags in place without copying audio.
	flacDefaultPaddingBytes = 16 << 10

	// flacVendorString is written into the VORBIS_COMMENT vendor field.
	flacVendorString = "amdl"

	// flacMaxSeekPoints bounds the pre-reserved SEEKTABLE placeholder size.
	flacMaxSeekPoints = 2048

	// flacPictureTypeFrontCover is RFC 9639 picture type 3 ("Cover (front)").
	flacPictureTypeFrontCover = 3

	// flacSeekPointPlaceholder marks an unused 18-byte SEEKTABLE entry.
	flacSeekPointPlaceholder = ^uint64(0)
)

// flacTag is a single KEY=VALUE pair in a FLAC VORBIS_COMMENT block.
type flacTag struct {
	Key   string
	Value string
}

// flacStreamInfo holds the core audio properties parsed from a FLAC STREAMINFO
// metadata block (header-only, 42 bytes total).
type flacStreamInfo struct {
	SampleRate    int
	Channels      int
	BitsPerSample int
	TotalSamples  uint64
}

// flacTranscodeResult summarizes one ALAC-to-FLAC conversion.
type flacTranscodeResult struct {
	SampleRate       int
	BitDepth         int
	Channels         int
	TotalSamples     uint64
	CoverSkippedSize int // >0 when cover exceeded flacMaxMetadataBlockBytes and was omitted
}

// flacMetadataBlock describes one parsed metadata block in a FLAC file.
type flacMetadataBlock struct {
	typ         byte
	isLast      bool
	headerStart int64
	payloadOff  int64
	payloadLen  int64
}

// isFLACFilePath reports whether path carries the .flac extension.
func isFLACFilePath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".flac")
}

// isFLACMagic checks whether the first 4 bytes of path are "fLaC".
func isFLACMagic(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	return string(magic[:]) == "fLaC"
}

// alacToFLACChannelOrder maps RFC 9639 §9.1.3 FLAC channel indices to source
// ALAC channel indices (Apple ALAC default element order). Returns ok=false for
// layouts that have no lossless standard RFC 9639 mapping (such as 4-channel
// ALAC C/L/R/Cs vs. FLAC quad FL/FR/BL/BR) so callers reject rather than swap
// speakers silently.
func alacToFLACChannelOrder(channels int) ([]int, bool) {
	switch channels {
	case 1:
		return []int{0}, true
	case 2:
		return []int{0, 1}, true
	case 3:
		// ALAC: C, L, R -> FLAC: L, R, C
		return []int{1, 2, 0}, true
	case 5:
		// ALAC: C, L, R, Ls, Rs -> FLAC: FL, FR, FC, BL, BR
		return []int{1, 2, 0, 3, 4}, true
	case 6:
		// ALAC 5.1: C, L, R, Ls, Rs, LFE -> FLAC 5.1: FL, FR, FC, LFE, BL, BR
		return []int{1, 2, 0, 5, 3, 4}, true
	case 7:
		// ALAC 6.1: C, L, R, Ls, Rs, Cs, LFE -> FLAC 6.1: FL, FR, FC, LFE, BC, SL, SR
		return []int{1, 2, 0, 6, 5, 3, 4}, true
	case 8:
		// ALAC 7.1: C, L, R, Ls, Rs, Rls, Rrs, LFE -> FLAC 7.1: FL, FR, FC, LFE, BL, BR, SL, SR
		return []int{1, 2, 0, 7, 5, 6, 3, 4}, true
	default:
		return nil, false
	}
}

// readFLACStreamInfo validates the FLAC file structure (fLaC magic, exact
// 34-byte STREAMINFO block, complete metadata block chain within file bounds,
// and first audio frame sync word when audio samples are declared) without
// scanning audio frames or decoding artwork.
func readFLACStreamInfo(path string) (flacStreamInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return flacStreamInfo{}, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return flacStreamInfo{}, err
	}
	fileSize := st.Size()
	blocks, audioStart, err := readFLACMetadataBlocks(f, fileSize)
	if err != nil {
		return flacStreamInfo{}, err
	}
	if len(blocks) == 0 || blocks[0].typ != flacBlockStreamInfo || blocks[0].payloadLen != 34 {
		return flacStreamInfo{}, errors.New("invalid or missing FLAC STREAMINFO block")
	}
	var body [34]byte
	if _, err := f.ReadAt(body[:], blocks[0].payloadOff); err != nil {
		return flacStreamInfo{}, fmt.Errorf("read FLAC STREAMINFO body: %w", err)
	}
	// Bytes 10..17 of STREAMINFO body pack:
	//   sample_rate   (20 bits)
	//   channels - 1  ( 3 bits)
	//   bps - 1       ( 5 bits)
	//   total_samples (36 bits)
	packed := binary.BigEndian.Uint64(body[10:18])
	sampleRate := int((packed >> 44) & 0xFFFFF)
	channels := int((packed>>41)&0x7) + 1
	bps := int((packed>>36)&0x1F) + 1
	totalSamples := packed & 0xFFFFFFFFF
	if sampleRate <= 0 || channels < 1 || channels > 8 || bps < 4 || bps > 32 {
		return flacStreamInfo{}, errors.New("invalid FLAC STREAMINFO parameters")
	}
	// Reject truncated FLAC files that only hold metadata headers without any
	// audio frame bytes or without a valid RFC 9639 frame sync code (0xFFF8/9).
	if audioStart+2 > fileSize {
		return flacStreamInfo{}, errors.New("truncated FLAC stream: missing audio frames")
	}
	var syncHdr [2]byte
	if _, err := f.ReadAt(syncHdr[:], audioStart); err != nil {
		return flacStreamInfo{}, fmt.Errorf("read FLAC first frame header: %w", err)
	}
	if syncHdr[0] != 0xFF || (syncHdr[1]&0xFE) != 0xF8 {
		return flacStreamInfo{}, errors.New("invalid FLAC first frame sync code")
	}
	return flacStreamInfo{
		SampleRate:    sampleRate,
		Channels:      channels,
		BitsPerSample: bps,
		TotalSamples:  totalSamples,
	}, nil
}

// buildFLACTags maps an Apple Music song and embedded LRC lyrics into standard
// Vorbis Comments matching AMDL's MP4 tagging (internal/media/mp4.go).
func buildFLACTags(cfg config.DownloadConfig, song applemusic.Song, lyrics string) []flacTag {
	rawAlbumArtist := firstNonEmpty(song.AlbumArtist, song.ArtistName)
	artist := formatArtistList(song.ArtistName, song.Artists, cfg.ArtistSeparator)
	albumArtist := formatArtistList(rawAlbumArtist, song.AlbumArtists, cfg.ArtistSeparator)
	date := firstNonEmpty(song.AlbumRelease, song.ReleaseDate)

	tags := make([]flacTag, 0, 32)
	add := func(k, v string) {
		if v != "" {
			tags = append(tags, flacTag{Key: k, Value: v})
		}
	}
	addInt := func(k string, n int) {
		if n > 0 {
			tags = append(tags, flacTag{Key: k, Value: strconv.Itoa(n)})
		}
	}

	add("TITLE", song.Name)
	add("ARTIST", artist)
	add("ALBUM", song.AlbumName)
	add("ALBUMARTIST", albumArtist)
	add("COMPOSER", song.ComposerName)
	add("GENRE", firstGenre(song.GenreNames))
	addInt("TRACKNUMBER", song.TrackNumber)
	addInt("TRACKTOTAL", song.TrackCount)
	addInt("DISCNUMBER", song.DiscNumber)
	addInt("DISCTOTAL", song.DiscCount)
	add("DATE", date)
	add("COPYRIGHT", song.Copyright)
	add("LABEL", song.RecordLabel)
	add("PUBLISHER", song.RecordLabel)
	add("PERFORMER", song.ArtistName)
	add("RELEASETIME", song.ReleaseDate)
	add("ISRC", song.ISRC)
	add("UPC", song.UPC)

	// Sort tags (matching mp4.go)
	add("TITLESORT", song.Name)
	add("ARTISTSORT", song.ArtistName)
	add("ALBUMSORT", song.AlbumName)
	add("ALBUMARTISTSORT", rawAlbumArtist)
	add("COMPOSERSORT", song.ComposerName)

	// Multi-value artist arrays (MusicBrainz Picard / Navidrome standard:
	// repeated ARTISTS and ALBUMARTISTS Vorbis Comments when >1 entry).
	addMultiFLACTags(&tags, "ARTISTS", song.Artists)
	addMultiFLACTags(&tags, "ALBUMARTISTS", song.AlbumArtists)

	// iTunes / Apple Music catalog identifiers & advisory.
	switch song.ContentRating {
	case "explicit":
		add("ITUNESADVISORY", "1")
	case "clean":
		add("ITUNESADVISORY", "2")
	}
	add("ITUNESALBUMID", song.AlbumID)
	add("ITUNESARTISTID", song.ArtistID)
	add("ITUNESCATALOGID", song.ID)

	if lyrics != "" {
		add("LYRICS", lyrics)
	}
	return tags
}

func addMultiFLACTags(tags *[]flacTag, key string, values []string) {
	var clean []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			clean = append(clean, v)
		}
	}
	if len(clean) <= 1 {
		return
	}
	for _, v := range clean {
		*tags = append(*tags, flacTag{Key: key, Value: v})
	}
}

// encodeVorbisCommentPayload encodes a FLAC VORBIS_COMMENT block body.
func encodeVorbisCommentPayload(vendor string, tags []flacTag) ([]byte, error) {
	if vendor == "" {
		vendor = flacVendorString
	}
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(vendor)))
	buf.WriteString(vendor)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(tags)))
	for _, tag := range tags {
		entry := tag.Key + "=" + tag.Value
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(entry)))
		buf.WriteString(entry)
	}
	if buf.Len() > flacMaxMetadataBlockBytes {
		return nil, fmt.Errorf("flac VORBIS_COMMENT block exceeds 16 MiB limit (%d bytes)", buf.Len())
	}
	return buf.Bytes(), nil
}

// parseVorbisCommentPayload decodes a FLAC VORBIS_COMMENT block body into its
// vendor string and ordered key/value pairs.
func parseVorbisCommentPayload(data []byte) (vendor string, tags []flacTag, err error) {
	if len(data) < 8 {
		return "", nil, errors.New("truncated VORBIS_COMMENT block")
	}
	vendorLen := int(binary.LittleEndian.Uint32(data[0:4]))
	off := 4
	if vendorLen < 0 || off+vendorLen+4 > len(data) {
		return "", nil, errors.New("invalid VORBIS_COMMENT vendor length")
	}
	vendor = string(data[off : off+vendorLen])
	off += vendorLen
	count := int(binary.LittleEndian.Uint32(data[off : off+4]))
	off += 4
	if count < 0 || count > 1<<20 {
		return "", nil, errors.New("invalid VORBIS_COMMENT count")
	}
	tags = make([]flacTag, 0, count)
	for i := 0; i < count; i++ {
		if off+4 > len(data) {
			return "", nil, errors.New("truncated VORBIS_COMMENT entry length")
		}
		n := int(binary.LittleEndian.Uint32(data[off : off+4]))
		off += 4
		if n < 0 || off+n > len(data) {
			return "", nil, errors.New("truncated VORBIS_COMMENT entry")
		}
		entry := string(data[off : off+n])
		off += n
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		tags = append(tags, flacTag{Key: k, Value: v})
	}
	return vendor, tags, nil
}

// encodeFLACPicturePayload builds a FLAC METADATA_BLOCK_PICTURE payload for
// front cover artwork. If the encoded block would exceed RFC 9639's 24-bit
// block length ceiling (16,777,215 bytes), it returns (nil, true, nil) so the
// caller can skip embedding and emit a warning.
func encodeFLACPicturePayload(cover []byte) (payload []byte, oversized bool, err error) {
	if len(cover) == 0 {
		return nil, false, nil
	}
	mime := detectImageMIME(cover)
	const desc = ""
	totalLen := 32 + len(mime) + len(desc) + len(cover)
	if totalLen > flacMaxMetadataBlockBytes {
		return nil, true, nil
	}

	var width, height, depth uint32
	if cfg, _, decErr := image.DecodeConfig(bytes.NewReader(cover)); decErr == nil {
		width = uint32(cfg.Width)
		height = uint32(cfg.Height)
		depth = 24
	}

	buf := make([]byte, 0, totalLen)
	buf = binary.BigEndian.AppendUint32(buf, flacPictureTypeFrontCover)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(mime)))
	buf = append(buf, mime...)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(desc)))
	buf = append(buf, desc...)
	buf = binary.BigEndian.AppendUint32(buf, width)
	buf = binary.BigEndian.AppendUint32(buf, height)
	buf = binary.BigEndian.AppendUint32(buf, depth)
	buf = binary.BigEndian.AppendUint32(buf, 0) // colors (non-indexed)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(cover)))
	buf = append(buf, cover...)
	return buf, false, nil
}

func detectImageMIME(data []byte) string {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "image/png"
	}
	return "image/jpeg"
}

func writeFLACBlockHeader(w io.Writer, blockType byte, isLast bool, payloadLen int) error {
	var hdr [4]byte
	hdr[0] = blockType & 0x7f
	if isLast {
		hdr[0] |= 0x80
	}
	hdr[1] = byte(payloadLen >> 16)
	hdr[2] = byte(payloadLen >> 8)
	hdr[3] = byte(payloadLen)
	_, err := w.Write(hdr[:])
	return err
}

// transcodeALACToFLAC decodes all ALAC packets from srcM4APath in pure Go
// (via amcore-hiro-go's ALACDecoder), encodes them into a single-pass native
// FLAC file at dstFLACPath (via go-flac/pcm.FrameEncoder) with SEEKTABLE,
// optional METADATA_BLOCK_PICTURE, VORBIS_COMMENT, and 16 KiB trailing PADDING,
// then back-patches the finalized STREAMINFO (exact TotalSamples + MD5) and
// SEEKTABLE in place.
const alacSeqReadBufSize = 512 << 10

var alacReadBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, alacSeqReadBufSize)
		return &b
	},
}

// seqWindowReader batches sequential sample reads over an io.ReaderAt so
// transcoding an ALAC mdat (thousands of small packets) issues ~50-100 reads
// instead of one pread syscall per packet. Non-sequential jumps transparently
// refill the window at the requested offset.
type seqWindowReader struct {
	r     io.ReaderAt
	buf   []byte
	start int64
	end   int64
}

func (w *seqWindowReader) readPacket(off int64, size int, scratch *[]byte) ([]byte, error) {
	if size <= 0 {
		return nil, nil
	}
	if off >= w.start && off+int64(size) <= w.end {
		s := off - w.start
		return w.buf[s : s+int64(size)], nil
	}
	if size > len(w.buf) {
		if cap(*scratch) < size {
			*scratch = make([]byte, size)
		}
		pkt := (*scratch)[:size]
		if _, err := w.r.ReadAt(pkt, off); err != nil {
			return nil, err
		}
		return pkt, nil
	}
	n, err := w.r.ReadAt(w.buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n < size {
		return nil, io.ErrUnexpectedEOF
	}
	w.start = off
	w.end = off + int64(n)
	return w.buf[:size], nil
}

func transcodeALACToFLAC(
	ctx context.Context,
	srcM4APath string,
	dstFLACPath string,
	compressionLevel int,
	tags []flacTag,
	cover []byte,
) (flacTranscodeResult, error) {
	return transcodeALACToFLACWithLayout(ctx, srcM4APath, nil, dstFLACPath, compressionLevel, tags, cover)
}

func transcodeALACToFLACWithLayout(
	ctx context.Context,
	srcM4APath string,
	preLayout *ammp4.MP4Layout,
	dstFLACPath string,
	compressionLevel int,
	tags []flacTag,
	cover []byte,
) (flacTranscodeResult, error) {
	if err := ctx.Err(); err != nil {
		return flacTranscodeResult{}, err
	}

	srcFile, err := os.Open(srcM4APath)
	if err != nil {
		return flacTranscodeResult{}, fmt.Errorf("open source ALAC: %w", err)
	}
	defer srcFile.Close()

	layout := preLayout
	if layout == nil {
		srcStat, err := srcFile.Stat()
		if err != nil {
			return flacTranscodeResult{}, fmt.Errorf("stat source ALAC: %w", err)
		}
		parsed, err := ammp4.InspectMP4Layout(srcFile, srcStat.Size())
		if err != nil {
			return flacTranscodeResult{}, fmt.Errorf("inspect source ALAC layout: %w", err)
		}
		layout = &parsed
	}
	var alacTrack *ammp4.SoundTrackInfo
	for i := range layout.Tracks {
		if layout.Tracks[i].Format == "alac" && layout.Tracks[i].ALAC != nil {
			alacTrack = &layout.Tracks[i]
			break
		}
	}
	if alacTrack == nil {
		return flacTranscodeResult{}, errors.New("source M4A contains no ALAC track")
	}

	params := *alacTrack.ALAC
	sampleRate := int(params.SampleRate)
	if sampleRate <= 0 {
		// Fall back to sample rate reader if cookie lacked the trailing rate field.
		if info := readAdoptedAudioInfo(srcM4APath); info.sampleRate > 0 {
			sampleRate = info.sampleRate
		}
	}
	if sampleRate <= 0 {
		return flacTranscodeResult{}, errors.New("source ALAC track reports no sample rate")
	}
	bitDepth := int(params.SampleSize)
	channels := int(params.Channels)
	chanOrder, ok := alacToFLACChannelOrder(channels)
	if !ok {
		return flacTranscodeResult{}, fmt.Errorf("unsupported ALAC channel layout for FLAC (%d channels)", channels)
	}

	alacDec, err := ammp4.NewALACDecoder(params)
	if err != nil {
		return flacTranscodeResult{}, fmt.Errorf("init ALAC decoder: %w", err)
	}

	if compressionLevel < 0 {
		compressionLevel = 0
	} else if compressionLevel > 8 {
		compressionLevel = 8
	}
	frameEnc, err := flacpcm.NewFrameEncoder(flacpcm.Config{
		SampleRate:       sampleRate,
		BitDepth:         bitDepth,
		Channels:         channels,
		CompressionLevel: compressionLevel,
	})
	if err != nil {
		return flacTranscodeResult{}, fmt.Errorf("init FLAC frame encoder: %w", err)
	}

	// Build metadata block payloads upfront so the entire file is written
	// sequentially in a single pass with zero audio copies.
	var res flacTranscodeResult
	res.SampleRate = sampleRate
	res.BitDepth = bitDepth
	res.Channels = channels

	picPayload, oversized, err := encodeFLACPicturePayload(cover)
	if err != nil {
		return flacTranscodeResult{}, err
	}
	if oversized {
		res.CoverSkippedSize = len(cover)
	}

	vcPayload, err := encodeVorbisCommentPayload(flacVendorString, tags)
	if err != nil {
		return flacTranscodeResult{}, err
	}

	// Reserve SEEKTABLE with ~1 seek point per second, capped at flacMaxSeekPoints.
	estSeconds := int(uint64(len(alacTrack.Samples)) * uint64(params.MaxSamplesPerFrame) / uint64(sampleRate))
	maxPoints := estSeconds + 2
	if maxPoints < 16 {
		maxPoints = 16
	}
	if maxPoints > flacMaxSeekPoints {
		maxPoints = flacMaxSeekPoints
	}
	seekInterval := uint64(sampleRate)
	if estSeconds > maxPoints && maxPoints > 1 {
		seekInterval = uint64(sampleRate) * uint64((estSeconds+maxPoints-1)/maxPoints)
	}

	dstFile, err := os.OpenFile(dstFLACPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return flacTranscodeResult{}, fmt.Errorf("open destination FLAC: %w", err)
	}
	dstClosed := false
	defer func() {
		if !dstClosed {
			_ = dstFile.Close()
		}
	}()

	bw := bufio.NewWriterSize(dstFile, progressiveMuxWriteBufSize)
	if _, err := bw.WriteString("fLaC"); err != nil {
		return flacTranscodeResult{}, err
	}

	// 1. STREAMINFO placeholder (offset 4, 4-byte header + 34-byte body).
	const streamInfoHeaderOff int64 = 4
	if err := writeFLACBlockHeader(bw, flacBlockStreamInfo, false, 34); err != nil {
		return flacTranscodeResult{}, err
	}
	var zeroStreamInfo [34]byte
	if _, err := bw.Write(zeroStreamInfo[:]); err != nil {
		return flacTranscodeResult{}, err
	}

	// 2. SEEKTABLE placeholder (offset 42, 4-byte header + maxPoints*18 bytes).
	const seekTableHeaderOff int64 = 42
	seekTablePayloadLen := maxPoints * 18
	if err := writeFLACBlockHeader(bw, flacBlockSeekTable, false, seekTablePayloadLen); err != nil {
		return flacTranscodeResult{}, err
	}
	seekTableBuf := make([]byte, seekTablePayloadLen)
	for i := 0; i < maxPoints; i++ {
		binary.BigEndian.PutUint64(seekTableBuf[i*18:i*18+8], flacSeekPointPlaceholder)
	}
	if _, err := bw.Write(seekTableBuf); err != nil {
		return flacTranscodeResult{}, err
	}

	// 3. Optional PICTURE block (placed before VORBIS_COMMENT + PADDING so
	// future lyrics rewrites overwrite only the tail [VORBIS_COMMENT][PADDING]).
	if len(picPayload) > 0 {
		if err := writeFLACBlockHeader(bw, flacBlockPicture, false, len(picPayload)); err != nil {
			return flacTranscodeResult{}, err
		}
		if _, err := bw.Write(picPayload); err != nil {
			return flacTranscodeResult{}, err
		}
	}

	// 4. VORBIS_COMMENT block.
	if err := writeFLACBlockHeader(bw, flacBlockVorbisComment, false, len(vcPayload)); err != nil {
		return flacTranscodeResult{}, err
	}
	if _, err := bw.Write(vcPayload); err != nil {
		return flacTranscodeResult{}, err
	}

	// 5. Trailing 16 KiB PADDING block (last metadata block before audio frames).
	if err := writeFLACBlockHeader(bw, flacBlockPadding, true, flacDefaultPaddingBytes); err != nil {
		return flacTranscodeResult{}, err
	}
	if err := writeZeroBytes(bw, flacDefaultPaddingBytes); err != nil {
		return flacTranscodeResult{}, err
	}

	// 6. Stream ALAC packets -> PCM -> FLAC frames.
	bytesPerSample := (bitDepth + 7) / 8
	readBufPtr := alacReadBufPool.Get().(*[]byte)
	defer alacReadBufPool.Put(readBufPtr)
	seqReader := seqWindowReader{r: srcFile, buf: *readBufPtr}
	var (
		pktBuf         []byte
		pcmBuf         []byte
		audioOffset    uint64
		totalSamples   uint64
		nextSeekSample uint64
		seekCount      int
	)
	emitFrame := func(frame []byte, blockSize int) error {
		if seekCount < maxPoints && totalSamples >= nextSeekSample {
			off := seekCount * 18
			binary.BigEndian.PutUint64(seekTableBuf[off:off+8], totalSamples)
			binary.BigEndian.PutUint64(seekTableBuf[off+8:off+16], audioOffset)
			binary.BigEndian.PutUint16(seekTableBuf[off+16:off+18], uint16(blockSize))
			seekCount++
			nextSeekSample = totalSamples + seekInterval
		}
		if _, err := bw.Write(frame); err != nil {
			return err
		}
		audioOffset += uint64(len(frame))
		totalSamples += uint64(blockSize)
		return nil
	}

	for i, loc := range alacTrack.Samples {
		if i&31 == 0 {
			if err := ctx.Err(); err != nil {
				return flacTranscodeResult{}, err
			}
		}
		if loc.Size <= 0 {
			continue
		}
		pkt, err := seqReader.readPacket(loc.Offset, loc.Size, &pktBuf)
		if err != nil {
			return flacTranscodeResult{}, fmt.Errorf("read ALAC sample %d: %w", i, err)
		}
		chans, n, err := alacDec.DecodePacket(pkt)
		if err != nil {
			// Untouched upstream-damaged ALAC escape frames (alac_escape_repair=none
			// or external files) can lack a canonical TYPE_END terminator; normalize
			// an in-memory copy so decoding succeeds without altering the source .m4a.
			if st := ammp4.InspectALACPacket(pkt, params); st.NeedsRepair() {
				repaired := append([]byte(nil), pkt...)
				if ammp4.PatchALACPacketTerminator(repaired, st.BodyEndBit) {
					chans, n, err = alacDec.DecodePacket(repaired)
				}
			}
			if err != nil {
				return flacTranscodeResult{}, fmt.Errorf("decode ALAC sample %d: %w", i, err)
			}
		}
		needBytes := n * channels * bytesPerSample
		if cap(pcmBuf) < needBytes {
			pcmBuf = make([]byte, needBytes)
		}
		pcmBytes := pcmBuf[:needBytes]
		packInterleavedLE(pcmBytes, chans, chanOrder, n, bytesPerSample)
		if _, err := frameEnc.Write(pcmBytes, emitFrame); err != nil {
			return flacTranscodeResult{}, fmt.Errorf("encode FLAC frames at ALAC sample %d: %w", i, err)
		}
	}

	if err := frameEnc.Finalize(emitFrame); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("finalize FLAC stream: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("flush FLAC stream: %w", err)
	}

	// 7. Patch finalized STREAMINFO (exact TotalSamples + MD5 + min/max sizes)
	// and SEEKTABLE in place.
	siBytes := frameEnc.StreamInfoBytes()
	if len(siBytes) != 34 {
		return flacTranscodeResult{}, fmt.Errorf("unexpected STREAMINFO length %d", len(siBytes))
	}
	if _, err := dstFile.WriteAt(siBytes, streamInfoHeaderOff+4); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("patch FLAC STREAMINFO: %w", err)
	}
	if _, err := dstFile.WriteAt(seekTableBuf, seekTableHeaderOff+4); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("patch FLAC SEEKTABLE: %w", err)
	}
	if err := dstFile.Sync(); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("sync FLAC file: %w", err)
	}
	dstClosed = true
	if err := dstFile.Close(); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("close FLAC file: %w", err)
	}

	res.TotalSamples = totalSamples
	return res, nil
}

// packInterleavedLE packs planar int32 channel buffers into little-endian
// interleaved PCM bytes expected by go-flac/pcm.FrameEncoder, reordering source
// ALAC channels according to chanOrder (FLAC RFC 9639 §9.1.3).
func packInterleavedLE(dst []byte, chans [][]int32, chanOrder []int, n, bytesPerSample int) {
	if n <= 0 {
		return
	}
	chCount := len(chanOrder)
	switch {
	case chCount == 2 && bytesPerSample == 2 && chanOrder[0] == 0 && chanOrder[1] == 1:
		l, r := chans[0][:n], chans[1][:n]
		_ = dst[n*4-1]
		_ = r[n-1]
		off := 0
		for i := 0; i < n; i++ {
			lv, rv := l[i], r[i]
			dst[off] = byte(lv)
			dst[off+1] = byte(lv >> 8)
			dst[off+2] = byte(rv)
			dst[off+3] = byte(rv >> 8)
			off += 4
		}
	case chCount == 2 && bytesPerSample == 3 && chanOrder[0] == 0 && chanOrder[1] == 1:
		l, r := chans[0][:n], chans[1][:n]
		_ = dst[n*6-1]
		_ = r[n-1]
		off := 0
		for i := 0; i < n; i++ {
			lv, rv := l[i], r[i]
			dst[off] = byte(lv)
			dst[off+1] = byte(lv >> 8)
			dst[off+2] = byte(lv >> 16)
			dst[off+3] = byte(rv)
			dst[off+4] = byte(rv >> 8)
			dst[off+5] = byte(rv >> 16)
			off += 6
		}
	case chCount == 1 && bytesPerSample == 2 && chanOrder[0] == 0:
		l := chans[0][:n]
		off := 0
		for i := 0; i < n; i++ {
			lv := l[i]
			dst[off] = byte(lv)
			dst[off+1] = byte(lv >> 8)
			off += 2
		}
	case chCount == 1 && bytesPerSample == 3 && chanOrder[0] == 0:
		l := chans[0][:n]
		off := 0
		for i := 0; i < n; i++ {
			lv := l[i]
			dst[off] = byte(lv)
			dst[off+1] = byte(lv >> 8)
			dst[off+2] = byte(lv >> 16)
			off += 3
		}
	default:
		off := 0
		for i := 0; i < n; i++ {
			for _, srcCh := range chanOrder {
				v := chans[srcCh][i]
				for b := 0; b < bytesPerSample; b++ {
					dst[off] = byte(v >> uint(b*8))
					off++
				}
			}
		}
	}
}

// readFLACMetadataBlocks parses the metadata block directory at the beginning
// of r without touching audio frames. Returns the blocks and the file offset
// where the first audio frame starts.
func readFLACMetadataBlocks(r io.ReaderAt, fileSize int64) ([]flacMetadataBlock, int64, error) {
	if fileSize < 42 {
		return nil, 0, errors.New("file too small to be FLAC")
	}
	var magic [4]byte
	if _, err := r.ReadAt(magic[:], 0); err != nil {
		return nil, 0, err
	}
	if string(magic[:]) != "fLaC" {
		return nil, 0, errors.New("missing fLaC magic")
	}

	var blocks []flacMetadataBlock
	off := int64(4)
	for {
		if off+4 > fileSize {
			return nil, 0, errors.New("truncated FLAC metadata block header")
		}
		var hdr [4]byte
		if _, err := r.ReadAt(hdr[:], off); err != nil {
			return nil, 0, err
		}
		isLast := (hdr[0] & 0x80) != 0
		typ := hdr[0] & 0x7f
		if typ == 127 {
			return nil, 0, errors.New("invalid FLAC metadata block type 127")
		}
		length := int64(hdr[1])<<16 | int64(hdr[2])<<8 | int64(hdr[3])
		payloadOff := off + 4
		if payloadOff+length > fileSize {
			return nil, 0, errors.New("FLAC metadata block extends past EOF")
		}
		blocks = append(blocks, flacMetadataBlock{
			typ:         typ,
			isLast:      isLast,
			headerStart: off,
			payloadOff:  payloadOff,
			payloadLen:  length,
		})
		off = payloadOff + length
		if isLast {
			return blocks, off, nil
		}
	}
}

// readFLACLyrics reads the LYRICS Vorbis Comment from a FLAC file without
// touching audio frames or artwork.
func readFLACLyrics(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return "", false
	}
	blocks, _, err := readFLACMetadataBlocks(f, stat.Size())
	if err != nil {
		return "", false
	}
	for _, b := range blocks {
		if b.typ != flacBlockVorbisComment {
			continue
		}
		payload := make([]byte, b.payloadLen)
		if _, err := io.ReadFull(io.NewSectionReader(f, b.payloadOff, b.payloadLen), payload); err != nil {
			return "", false
		}
		_, tags, err := parseVorbisCommentPayload(payload)
		if err != nil {
			return "", false
		}
		for _, tag := range tags {
			if strings.EqualFold(tag.Key, "LYRICS") {
				return tag.Value, true
			}
		}
		return "", true
	}
	return "", false
}

// rewriteFLACLyrics replaces the LYRICS Vorbis Comment in path while keeping
// every other tag, picture block, seektable, and audio frame untouched.
//
// Fast path: when path is not a symlink and the updated VORBIS_COMMENT fits
// inside its existing slot plus any immediately following PADDING block(s)
// (leaving 0 or >= 4 bytes for a shortened PADDING block), it overwrites only
// that metadata slice in one contiguous WriteAt with best-effort rollback and
// zero audio reads/copies.
//
// Fallback: streams the updated metadata region (with a fresh 16 KiB PADDING
// block) + original audio frames into a staging file and renames atomically.
func rewriteFLACLyrics(ctx context.Context, path, lyrics string, streamLimit *limits.Semaphore) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if existing, ok := readFLACLyrics(path); ok && existing == lyrics {
		return nil
	}

	lstat, err := os.Lstat(path)
	if err != nil {
		return err
	}
	isSymlink := lstat.Mode()&os.ModeSymlink != 0

	openFlags := os.O_RDWR
	if isSymlink {
		openFlags = os.O_RDONLY
	}
	f, err := os.OpenFile(path, openFlags, 0)
	if err != nil {
		return err
	}
	fileClosed := false
	defer func() {
		if !fileClosed {
			_ = f.Close()
		}
	}()

	stat, err := f.Stat()
	if err != nil {
		return err
	}
	blocks, audioStart, err := readFLACMetadataBlocks(f, stat.Size())
	if err != nil {
		return fmt.Errorf("parse FLAC metadata: %w", err)
	}

	vcIdx := -1
	vendor := flacVendorString
	var tags []flacTag
	for i, b := range blocks {
		if b.typ == flacBlockVorbisComment {
			vcIdx = i
			payload := make([]byte, b.payloadLen)
			if _, err := io.ReadFull(io.NewSectionReader(f, b.payloadOff, b.payloadLen), payload); err != nil {
				return err
			}
			v, parsed, err := parseVorbisCommentPayload(payload)
			if err != nil {
				return err
			}
			if v != "" {
				vendor = v
			}
			tags = parsed
			break
		}
	}

	// Replace existing LYRICS entries while preserving all other comments in order.
	updated := make([]flacTag, 0, len(tags)+1)
	for _, tag := range tags {
		if strings.EqualFold(tag.Key, "LYRICS") {
			continue
		}
		updated = append(updated, tag)
	}
	if lyrics != "" {
		updated = append(updated, flacTag{Key: "LYRICS", Value: lyrics})
	}
	newVCPayload, err := encodeVorbisCommentPayload(vendor, updated)
	if err != nil {
		return err
	}

	// Fast path: in-place overwrite inside [VORBIS_COMMENT][adjacent PADDING...].
	if !isSymlink && vcIdx >= 0 {
		slotStart := blocks[vcIdx].headerStart
		slotEndIdx := vcIdx
		for slotEndIdx+1 < len(blocks) && blocks[slotEndIdx+1].typ == flacBlockPadding {
			slotEndIdx++
		}
		slotEnd := blocks[slotEndIdx].payloadOff + blocks[slotEndIdx].payloadLen
		slotSize := slotEnd - slotStart
		isTailSlot := blocks[slotEndIdx].isLast
		newVCSize := int64(4 + len(newVCPayload))
		rem := slotSize - newVCSize
		if rem == 0 || (rem >= 4 && rem-4 <= flacMaxMetadataBlockBytes) {
			if slotSize <= maxSingleWriteHeadSlotBytes {
				origSlot := make([]byte, slotSize)
				if _, err := io.ReadFull(io.NewSectionReader(f, slotStart, slotSize), origSlot); err != nil {
					return err
				}
				buf := make([]byte, slotSize)
				vcIsLast := isTailSlot && rem == 0
				buf[0] = flacBlockVorbisComment
				if vcIsLast {
					buf[0] |= 0x80
				}
				buf[1] = byte(len(newVCPayload) >> 16)
				buf[2] = byte(len(newVCPayload) >> 8)
				buf[3] = byte(len(newVCPayload))
				copy(buf[4:], newVCPayload)
				if rem >= 4 {
					padPayload := int(rem - 4)
					off := int(newVCSize)
					buf[off] = flacBlockPadding
					if isTailSlot {
						buf[off] |= 0x80
					}
					buf[off+1] = byte(padPayload >> 16)
					buf[off+2] = byte(padPayload >> 8)
					buf[off+3] = byte(padPayload)
				}
				if _, err := f.WriteAt(buf, slotStart); err != nil {
					_, _ = f.WriteAt(origSlot, slotStart)
					return err
				}
				fileClosed = true
				return f.Close()
			}
		}
	}

	// Fallback: atomic streaming rewrite with fresh 16 KiB PADDING block.
	if streamLimit != nil {
		release, acqErr := streamLimit.Acquire(ctx)
		if acqErr != nil {
			return acqErr
		}
		defer release()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), stagingPattern(path))
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(tmp, progressiveMuxWriteBufSize)
	if _, err := bw.WriteString("fLaC"); err != nil {
		_ = tmp.Close()
		return err
	}
	copyBuf := make([]byte, progressiveMuxWriteBufSize)
	// Preserve all non-VORBIS_COMMENT, non-PADDING blocks in original order.
	for _, b := range blocks {
		if b.typ == flacBlockVorbisComment || b.typ == flacBlockPadding {
			continue
		}
		if err := writeFLACBlockHeader(bw, b.typ, false, int(b.payloadLen)); err != nil {
			_ = tmp.Close()
			return err
		}
		if _, err := copyWithContext(ctx, bw, io.NewSectionReader(f, b.payloadOff, b.payloadLen), copyBuf); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	// Append updated VORBIS_COMMENT + 16 KiB PADDING (marked last).
	if err := writeFLACBlockHeader(bw, flacBlockVorbisComment, false, len(newVCPayload)); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := bw.Write(newVCPayload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := writeFLACBlockHeader(bw, flacBlockPadding, true, flacDefaultPaddingBytes); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := writeZeroBytes(bw, flacDefaultPaddingBytes); err != nil {
		_ = tmp.Close()
		return err
	}
	// Stream original audio frames verbatim.
	if _, err := copyWithContext(ctx, bw, io.NewSectionReader(f, audioStart, stat.Size()-audioStart), copyBuf); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(stat.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	fileClosed = true
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

const maxSingleWriteHeadSlotBytes = 4 << 20

var zeroPadBuf [32 << 10]byte

func writeZeroBytes(w io.Writer, n int64) error {
	for n > 0 {
		step := min(n, int64(len(zeroPadBuf)))
		if _, err := w.Write(zeroPadBuf[:step]); err != nil {
			return err
		}
		n -= step
	}
	return nil
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader, buf []byte) (int64, error) {
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			if err := ctx.Err(); err != nil {
				return written, err
			}
			nw, werr := dst.Write(buf[:nr])
			if nw > 0 {
				written += int64(nw)
			}
			if werr != nil {
				return written, werr
			}
			if nr != nw {
				return written, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return written, nil
			}
			return written, rerr
		}
	}
}
