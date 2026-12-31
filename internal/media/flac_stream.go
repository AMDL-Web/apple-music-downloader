package media

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"amdl/internal/flacenc"
	"amdl/internal/limits"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

const (
	// flacEncoderBlockSize matches RFC 9639's standard fixed block size (4096
	// samples), which aligns 1:1 with Apple Music ALAC's 4096-sample frames.
	flacEncoderBlockSize = flacenc.DefaultBlockSize

	// flacMinStreamInfoBlockSize is the RFC 9639 §8.2 legal minimum block size
	// reported in STREAMINFO.
	flacMinStreamInfoBlockSize = 16

	// flacMinPacketsPerWorker is the minimum number of ALAC packets assigned per
	// parallel FLAC encoding worker so goroutine dispatch stays negligible.
	flacMinPacketsPerWorker = 4

	// Each parallel slice needs its own encoder workspace and wave buffers.
	maxFLACIntraTrackWorkers = 8

	// flacBatchChunkPackets caps how many ALAC packets transcodeALACToFLAC reads
	// and dispatches per parallel wave so memory stays bounded (~4-8 MiB/wave)
	// even on 24-bit/192 kHz Hi-Res tracks.
	flacBatchChunkPackets = 128

	// maxFLACInPlacePaddingBytes caps how much trailing PADDING writeFLACMetadata
	// will keep during an in-place head-slot tag write. Normal head-reserve hits
	// leave ~16-32 KiB; if cover was unexpectedly omitted after reserving several
	// megabytes, falling back to a streaming copy strips the excess slack cleanly.
	maxFLACInPlacePaddingBytes = 256 << 10
)

// Count open streams, including the gaps between downloaded fragments.
// Staggered arrivals must not give every track the full parallel budget.
var activeFLACStreams atomic.Int32

var flacBufWriterPool = sync.Pool{
	New: func() any { return bufio.NewWriterSize(nil, progressiveMuxWriteBufSize) },
}

func acquireFLACBufWriter(w io.Writer) *bufio.Writer {
	bw := flacBufWriterPool.Get().(*bufio.Writer)
	bw.Reset(w)
	return bw
}

func releaseFLACBufWriter(bw *bufio.Writer) {
	if bw == nil {
		return
	}
	bw.Reset(nil)
	flacBufWriterPool.Put(bw)
}

func resolveFLACMaxWorkers(requested int) int {
	if requested <= 0 {
		requested = maxFLACIntraTrackWorkers
	}
	return resolveALACMaxWorkers(requested)
}

func resolveALACMaxWorkers(requested int) int {
	procs := runtime.GOMAXPROCS(0)
	if procs < 1 {
		procs = 1
	}
	if requested > 0 && requested < procs {
		return requested
	}
	return procs
}

func resolveFLACWorkerCount(active, maxW, packetCount int, constrained bool) int {
	// Concurrent tracks already supply parallelism. A single worker streams
	// directly to disk without buffering a whole wave of PCM and FLAC frames.
	if active > 1 || constrained || maxW <= 1 || packetCount < 2*flacMinPacketsPerWorker {
		return 1
	}
	return min(maxW, packetCount/flacMinPacketsPerWorker)
}

// encodeFLACStreamInfo encodes a canonical 34-byte FLAC STREAMINFO body
// (RFC 9639 §8.2).
func encodeFLACStreamInfo(
	sampleRate, channels, bitDepth int,
	totalSamples uint64,
	minBlock, maxBlock, minFrame, maxFrame int,
	md5Sum []byte,
) [34]byte {
	var body [34]byte
	minB := max(minBlock, flacMinStreamInfoBlockSize)
	maxB := max(maxBlock, flacMinStreamInfoBlockSize)
	if minFrame > 0xFFFFFF {
		minFrame = 0
	}
	if maxFrame > 0xFFFFFF {
		maxFrame = 0
	}
	binary.BigEndian.PutUint16(body[0:2], uint16(minB))
	binary.BigEndian.PutUint16(body[2:4], uint16(maxB))
	body[4] = byte(minFrame >> 16)
	body[5] = byte(minFrame >> 8)
	body[6] = byte(minFrame)
	body[7] = byte(maxFrame >> 16)
	body[8] = byte(maxFrame >> 8)
	body[9] = byte(maxFrame)
	packed := (uint64(sampleRate&0xFFFFF) << 44) |
		(uint64((channels-1)&0x7) << 41) |
		(uint64((bitDepth-1)&0x1F) << 36) |
		(totalSamples & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(body[10:18], packed)
	if len(md5Sum) == 16 {
		copy(body[18:34], md5Sum)
	}
	return body
}

// estimateFLACHeadReserve sizes the pre-reserved metadata PADDING region placed
// after STREAMINFO+SEEKTABLE during progressive ALAC-to-FLAC streaming so
// writeFLACMetadata can patch PICTURE + VORBIS_COMMENT + trailing PADDING in
// place with zero audio copies.
func estimateFLACHeadReserve(hint *headReserveHint) int64 {
	const (
		baseVorbisBytes    int64 = 4 << 10
		lyricsReserveBytes int64 = 8 << 10
		pictureOverhead    int64 = 256
	)
	total := baseVorbisBytes + flacDefaultPaddingBytes
	if hint != nil {
		if hint.embedLyrics && hint.hasLyrics {
			total += lyricsReserveBytes
		}
		if hint.embedCover && hint.coverBytes > 0 && hint.coverBytes+64 <= flacMaxMetadataBlockBytes {
			total += int64(hint.coverBytes) + pictureOverhead
		}
	}
	// Align to 8 bytes and ensure at least one 4-byte block header + 16 KiB pad.
	total = (total + 7) &^ 7
	minReserve := int64(4 + flacDefaultPaddingBytes)
	if total < minReserve {
		total = minReserve
	}
	return total
}

func estimateFLACSeekTable(estSeconds int, sampleRate int) (maxPoints int, seekInterval uint64) {
	if estSeconds <= 0 {
		estSeconds = 600
	}
	maxPoints = estSeconds + 2
	if maxPoints < 16 {
		maxPoints = 16
	}
	if maxPoints > flacMaxSeekPoints {
		maxPoints = flacMaxSeekPoints
	}
	seekInterval = uint64(sampleRate)
	if estSeconds > maxPoints && maxPoints > 1 {
		seekInterval = uint64(sampleRate) * uint64((estSeconds+maxPoints-1)/maxPoints)
	}
	return maxPoints, seekInterval
}

// writeFLACPaddingSpan writes valid FLAC PADDING blocks totalling
// exactly spanBytes (>= 4). When sparse is true, f is seeked past each PADDING
// payload rather than writing explicit zero bytes (used when opening a fresh
// staging file so the OS zero-fills on demand without upfront disk I/O).
func writeFLACPaddingSpan(bw *bufio.Writer, f *os.File, spanBytes int64, isLast, sparse bool) error {
	if spanBytes < 4 {
		return fmt.Errorf("flac: invalid padding span %d", spanBytes)
	}
	const maxSingleBlock = int64(4 + flacMaxMetadataBlockBytes)
	// Balance the remaining space across the minimum number of blocks.
	// Filling each block to the limit could leave a 1–3 byte final fragment.
	for count := 1 + (spanBytes-1)/maxSingleBlock; count > 0; count-- {
		size := spanBytes / count
		spanBytes -= size
		blockLast := isLast && count == 1
		payloadLen := int(size - 4)
		if err := writeFLACBlockHeader(bw, flacBlockPadding, blockLast, payloadLen); err != nil {
			return err
		}
		if payloadLen == 0 {
			continue
		}
		if sparse {
			if err := bw.Flush(); err != nil {
				return err
			}
			if _, err := f.Seek(int64(payloadLen), io.SeekCurrent); err != nil {
				return err
			}
			bw.Reset(f)
		} else {
			if err := writeZeroBytes(bw, int64(payloadLen)); err != nil {
				return err
			}
		}
	}
	return nil
}

func decodeALACPacketWithFallback(dec *ammp4.ALACDecoder, params ammp4.ALACParams, pkt []byte) ([][]int32, int, error) {
	chans, n, err := dec.DecodePacket(pkt)
	if err != nil {
		// Untouched upstream-damaged ALAC escape frames (alac_escape_repair=none
		// or external files) can lack a canonical TYPE_END terminator; normalize
		// an in-memory copy so decoding succeeds without altering the source .m4a.
		if st := ammp4.InspectALACPacket(pkt, params); st.NeedsRepair() {
			repaired := append([]byte(nil), pkt...)
			if ammp4.PatchALACPacketTerminator(repaired, st.BodyEndBit) {
				chans, n, err = dec.DecodePacket(repaired)
			}
		}
	}
	return chans, n, err
}

type flacStreamConfig struct {
	dstPath          string
	alacParams       ammp4.ALACParams
	sampleRate       int
	compressionLevel int
	estSeconds       int
	// Either headReserveBytes > 0 (streaming progressive mode, tags written
	// later via writeFLACMetadata) OR immediate tags/cover (batch transcode).
	headReserveBytes  int64
	tags              []flacTag
	cover             []byte
	syncOnClose       bool
	measureReplayGain bool
}

type flacEncodedFrame struct {
	offset    int
	length    int
	blockSize int
}

type flacWorkerResult struct {
	dec *ammp4.ALACDecoder
	enc *flacenc.FrameEncoder
	key flacEncoderKey

	rgSlice     loudnessSliceMeter
	md5Bufs     [2][]byte // ping-pong compact packed PCM for pipelined parallel MD5
	encodedLen  int       // prefix of md5Bufs[slot] already encoded into frameBuf
	tailPlanar  [][]int32 // ordered planar tail samples for trailing short packet
	tailLen     int
	frameBuf    []byte
	frames      []flacEncodedFrame
	irregular   bool
	err         error
	failedIndex int
}

type flacMD5Job struct {
	chunks [][]byte
}

type flacStreamWriter struct {
	flacEncoderKey
	dstPath          string
	alacParams       ammp4.ALACParams
	bytesPerSample   int
	frameLen         int
	chanOrder        []int
	syncOnClose      bool
	constrained      bool
	coverSkippedSize int

	dstFile      *os.File
	bw           *bufio.Writer
	seekTableBuf []byte
	maxPoints    int
	seekInterval uint64

	// Running stream state (single source of truth across sequential + parallel batches).
	md5            flacenc.PlanarMD5
	md5Ch          chan flacMD5Job
	md5Done        chan struct{}
	md5Busy        bool
	md5Slot        int
	md5JobSlices   [2][][]byte
	loudness       *loudnessMeter
	audioOffset    uint64
	totalSamples   uint64
	frameNum       uint64
	nextSeekSample uint64
	seekCount      int
	wrote          bool
	minBlock       int
	maxBlock       int
	minFrame       int
	maxFrame       int

	// Planar carry for sub-4096 packets (lazily allocated only when needed).
	carry     [][]int32
	carryLen  int
	unpackBuf [][]int32

	// Worker zero also handles sequential input and irregular wave fallback.
	// Retain spare workers across small waves until another track needs them.
	workers []*flacWorkerResult

	closed bool
}

func newFLACStreamWriter(cfg flacStreamConfig) (writer *flacStreamWriter, err error) {
	if cfg.sampleRate <= 0 {
		return nil, errors.New("source ALAC track reports no sample rate")
	}
	bitDepth := int(cfg.alacParams.SampleSize)
	channels := int(cfg.alacParams.Channels)
	chanOrder, ok := alacToFLACChannelOrder(channels)
	if !ok {
		return nil, fmt.Errorf("unsupported ALAC channel layout for FLAC (%d channels)", channels)
	}
	level := cfg.compressionLevel
	if level < 0 {
		level = 0
	} else if level > 8 {
		level = 8
	}

	// Validate decoder & encoder configuration upfront before touching disk.
	key := flacEncoderKey{cfg.sampleRate, bitDepth, channels, level}
	first, err := acquireFLACWorker(cfg.alacParams, key)
	if err != nil {
		return nil, err
	}
	defer func() {
		if writer == nil {
			releaseFLACWorker(first)
		}
	}()

	var (
		picPayload       []byte
		vcPayload        []byte
		coverSkippedSize int
	)
	if cfg.headReserveBytes <= 0 {
		var oversized bool
		picPayload, oversized, err = encodeFLACPicturePayload(cfg.cover)
		if err != nil {
			return nil, err
		}
		if oversized {
			coverSkippedSize = len(cfg.cover)
		}
		vcPayload, err = encodeVorbisCommentPayload(flacVendorString, cfg.tags)
		if err != nil {
			return nil, err
		}
	}

	maxPoints, seekInterval := estimateFLACSeekTable(cfg.estSeconds, cfg.sampleRate)
	seekTablePayloadLen := maxPoints * 18
	seekTableBuf := make([]byte, seekTablePayloadLen)
	for i := range maxPoints {
		binary.BigEndian.PutUint64(seekTableBuf[i*18:i*18+8], flacSeekPointPlaceholder)
	}

	dstFile, err := os.OpenFile(cfg.dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open destination FLAC: %w", err)
	}
	bw := acquireFLACBufWriter(dstFile)
	fail := func(e error) (*flacStreamWriter, error) {
		releaseFLACBufWriter(bw)
		_ = dstFile.Close()
		return nil, e
	}

	if _, err := bw.WriteString("fLaC"); err != nil {
		return fail(err)
	}
	// 1. STREAMINFO placeholder (offset 4, 4-byte header + 34-byte body).
	if err := writeFLACBlockHeader(bw, flacBlockStreamInfo, false, 34); err != nil {
		return fail(err)
	}
	var zeroStreamInfo [34]byte
	if _, err := bw.Write(zeroStreamInfo[:]); err != nil {
		return fail(err)
	}
	// 2. SEEKTABLE placeholder (offset 42, 4-byte header + maxPoints*18 bytes).
	if err := writeFLACBlockHeader(bw, flacBlockSeekTable, false, seekTablePayloadLen); err != nil {
		return fail(err)
	}
	if _, err := bw.Write(seekTableBuf); err != nil {
		return fail(err)
	}

	if cfg.headReserveBytes > 0 {
		// 3. Pre-reserved PADDING slot for zero-copy head tagging (last metadata block).
		if err := writeFLACPaddingSpan(bw, dstFile, cfg.headReserveBytes, true, true); err != nil {
			return fail(err)
		}
	} else {
		// 3. Optional PICTURE block.
		if len(picPayload) > 0 {
			if err := writeFLACBlockHeader(bw, flacBlockPicture, false, len(picPayload)); err != nil {
				return fail(err)
			}
			if _, err := bw.Write(picPayload); err != nil {
				return fail(err)
			}
		}
		// 4. VORBIS_COMMENT block.
		if err := writeFLACBlockHeader(bw, flacBlockVorbisComment, false, len(vcPayload)); err != nil {
			return fail(err)
		}
		if _, err := bw.Write(vcPayload); err != nil {
			return fail(err)
		}
		// 5. Trailing 16 KiB PADDING block (last metadata block before audio frames).
		if err := writeFLACBlockHeader(bw, flacBlockPadding, true, flacDefaultPaddingBytes); err != nil {
			return fail(err)
		}
		if err := writeZeroBytes(bw, flacDefaultPaddingBytes); err != nil {
			return fail(err)
		}
	}

	bytesPerSample := (bitDepth + 7) / 8
	var meter *loudnessMeter
	if cfg.measureReplayGain && channels >= 1 && channels <= 2 {
		if m, mErr := newLoudnessMeter(cfg.sampleRate, channels, bitDepth); mErr == nil {
			meter = m
		}
	}
	writer = &flacStreamWriter{
		dstPath:          cfg.dstPath,
		alacParams:       cfg.alacParams,
		flacEncoderKey:   key,
		bytesPerSample:   bytesPerSample,
		frameLen:         bytesPerSample * channels,
		chanOrder:        chanOrder,
		syncOnClose:      cfg.syncOnClose,
		constrained:      limits.ConstrainedMemory(),
		coverSkippedSize: coverSkippedSize,
		dstFile:          dstFile,
		bw:               bw,
		seekTableBuf:     seekTableBuf,
		maxPoints:        maxPoints,
		seekInterval:     seekInterval,
		loudness:         meter,
		workers:          []*flacWorkerResult{first},
	}
	writer.md5.Reset()
	activeFLACStreams.Add(1)
	return writer, nil
}

func (w *flacStreamWriter) startMD5Worker() {
	if w.md5Ch != nil {
		return
	}
	w.md5Ch = make(chan flacMD5Job, 1)
	w.md5Done = make(chan struct{}, 1)
	go func() {
		for job := range w.md5Ch {
			for _, chunk := range job.chunks {
				w.md5.WriteInterleaved(chunk)
			}
			w.md5Done <- struct{}{}
		}
	}()
}

func (w *flacStreamWriter) waitMD5() {
	if w.md5Busy {
		<-w.md5Done
		w.md5Busy = false
	}
}

func (w *flacStreamWriter) stopMD5Worker() {
	w.waitMD5()
	if w.md5Ch != nil {
		close(w.md5Ch)
		w.md5Ch = nil
		w.md5Done = nil
	}
}

func (w *flacStreamWriter) emitEncodedFrame(frame []byte, blockSize int, final bool) error {
	if w.seekCount < w.maxPoints && w.totalSamples >= w.nextSeekSample {
		off := w.seekCount * 18
		binary.BigEndian.PutUint64(w.seekTableBuf[off:off+8], w.totalSamples)
		binary.BigEndian.PutUint64(w.seekTableBuf[off+8:off+16], w.audioOffset)
		binary.BigEndian.PutUint16(w.seekTableBuf[off+16:off+18], uint16(blockSize))
		w.seekCount++
		w.nextSeekSample = w.totalSamples + w.seekInterval
	}
	if _, err := w.bw.Write(frame); err != nil {
		return err
	}
	sz := len(frame)
	w.audioOffset += uint64(sz)
	w.totalSamples += uint64(blockSize)
	w.frameNum++
	if !w.wrote {
		w.minFrame, w.maxFrame, w.minBlock, w.maxBlock, w.wrote = sz, sz, blockSize, blockSize, true
	} else {
		w.minFrame = min(w.minFrame, sz)
		w.maxFrame = max(w.maxFrame, sz)
		if !final {
			w.minBlock = min(w.minBlock, blockSize)
			w.maxBlock = max(w.maxBlock, blockSize)
		}
	}
	return nil
}

func (w *flacStreamWriter) ensureCarry() {
	if len(w.carry) == w.channels {
		return
	}
	w.carry = make([][]int32, w.channels)
	for ch := range w.channels {
		w.carry[ch] = make([]int32, flacEncoderBlockSize)
	}
}

// writeOrderedPlanarSequential encodes already-FLAC-ordered planar samples
// through w.carry and worker zero in exact flacEncoderBlockSize chunks, leaving
// any trailing < flacEncoderBlockSize samples in w.carry. Caller must have
// called w.waitMD5() beforehand.
func (w *flacStreamWriter) writeOrderedPlanarSequential(chans [][]int32, n int) error {
	if n <= 0 {
		return nil
	}
	worker := w.workers[0]
	encodeFull := func(block [][]int32) error {
		w.md5.WritePlanar(block, flacEncoderBlockSize, w.bytesPerSample)
		frame, err := worker.enc.EncodePlanar(block, flacEncoderBlockSize, w.frameNum, worker.frameBuf[:0])
		if err != nil {
			return err
		}
		worker.frameBuf = frame[:0]
		return w.emitEncodedFrame(frame, flacEncoderBlockSize, false)
	}

	off := 0
	if w.carryLen > 0 {
		w.ensureCarry()
		need := flacEncoderBlockSize - w.carryLen
		if n < need {
			for ch := range w.channels {
				copy(w.carry[ch][w.carryLen:w.carryLen+n], chans[ch][:n])
			}
			w.carryLen += n
			return nil
		}
		for ch := range w.channels {
			copy(w.carry[ch][w.carryLen:flacEncoderBlockSize], chans[ch][:need])
		}
		if err := encodeFull(w.carry); err != nil {
			return err
		}
		w.carryLen = 0
		off = need
	}

	var view [flacenc.MaxChannels][]int32
	for n-off >= flacEncoderBlockSize {
		for ch := range w.channels {
			view[ch] = chans[ch][off : off+flacEncoderBlockSize]
		}
		if err := encodeFull(view[:w.channels]); err != nil {
			return err
		}
		off += flacEncoderBlockSize
	}

	if rem := n - off; rem > 0 {
		w.ensureCarry()
		for ch := range w.channels {
			copy(w.carry[ch][:rem], chans[ch][off:n])
		}
		w.carryLen = rem
	}
	return nil
}

// writeInterleavedSequentialFallback unpacks interleaved LE PCM (already in
// FLAC channel order) from an irregular parallel wave and encodes it via
// writeOrderedPlanarSequential to preserve exact sequential determinism.
func (w *flacStreamWriter) writeInterleavedSequentialFallback(pcm []byte) error {
	if len(pcm) == 0 {
		return nil
	}
	if len(w.unpackBuf) != w.channels {
		w.unpackBuf = make([][]int32, w.channels)
		for ch := range w.channels {
			w.unpackBuf[ch] = make([]int32, flacEncoderBlockSize)
		}
	}
	totalSamples := len(pcm) / w.frameLen
	bps := w.bytesPerSample
	signShift := uint(32 - bps*8)
	off := 0
	for totalSamples > 0 {
		chunk := min(totalSamples, flacEncoderBlockSize)
		for i := range chunk {
			for ch := range w.channels {
				var v uint32
				for b := range bps {
					v |= uint32(pcm[off+b]) << uint(b*8)
				}
				off += bps
				w.unpackBuf[ch][i] = int32(v<<signShift) >> signShift
			}
		}
		if err := w.writeOrderedPlanarSequential(w.unpackBuf, chunk); err != nil {
			return err
		}
		totalSamples -= chunk
	}
	return nil
}

// WriteALACPackets decodes a contiguous slice of ALAC packets and encodes them
// into FLAC frames. Recheck competing tracks at each wave boundary so the
// last track can resume parallel encoding as soon as the others finish.
func (w *flacStreamWriter) WriteALACPackets(ctx context.Context, packets [][]byte, baseSampleIdx, requestedWorkers int) error {
	if w.closed {
		return errors.New("flac stream writer already closed")
	}
	maxW := resolveFLACMaxWorkers(requestedWorkers)
	// Progressive input can deliver a whole fragment at once. Bound it
	// like the file path, including any planar buffers needed for metering.
	for len(packets) > 0 {
		n := min(len(packets), flacBatchChunkPackets)
		if err := w.writeWave(ctx, packets[:n], baseSampleIdx, activeFLACStreams.Load, maxW); err != nil {
			return err
		}
		baseSampleIdx += n
		packets = packets[n:]
	}
	return nil
}

func (w *flacStreamWriter) writeWave(ctx context.Context, packets [][]byte, baseSampleIdx int, streamCount func() int32, maxW int) error {
	// Compact out any zero-length packets so parallel packet indices map 1:1
	// to expected 4096-sample FLAC frame numbers.
	hasEmpty := false
	for _, pkt := range packets {
		if len(pkt) == 0 {
			hasEmpty = true
			break
		}
	}
	if hasEmpty {
		compact := make([][]byte, 0, len(packets))
		for _, pkt := range packets {
			if len(pkt) > 0 {
				compact = append(compact, pkt)
			}
		}
		packets = compact
		if len(packets) == 0 {
			return nil
		}
	}

	active := int(streamCount())
	numWorkers := resolveFLACWorkerCount(active, maxW, len(packets), w.constrained)
	if w.carryLen > 0 {
		numWorkers = 1
	}
	for len(w.workers) < numWorkers {
		worker, err := acquireFLACWorker(w.alacParams, w.flacEncoderKey)
		if err != nil {
			return err
		}
		w.workers = append(w.workers, worker)
		// Other streams can finish opening while we allocate codec
		// workspaces. Stop before reserving a wave of PCM and frame data.
		active = int(streamCount())
		if active > 1 {
			numWorkers = 1
			break
		}
	}
	if active > 1 && len(w.workers) > 1 {
		// A stream that started alone may now be part of a batch. Wait for
		// any in-flight MD5 reading their buffers before releasing them.
		w.waitMD5()
		w.releaseWorkersFrom(1)
	}

	if numWorkers == 1 {
		w.waitMD5()
		worker := w.workers[0]
		var ordered [flacenc.MaxChannels][]int32
		for i, pkt := range packets {
			if i&31 == 0 && ctx != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			chans, n, err := decodeALACPacketWithFallback(worker.dec, w.alacParams, pkt)
			if err != nil {
				worker.err = err
				return fmt.Errorf("decode ALAC sample %d: %w", baseSampleIdx+i, err)
			}
			w.loudness.WritePlanar(chans, n)
			for dstCh, srcCh := range w.chanOrder {
				ordered[dstCh] = chans[srcCh][:n]
			}
			if w.carryLen == 0 && n == flacEncoderBlockSize {
				// Hot path: direct planar MD5 + direct planar encode (zero pcmBuf!).
				w.md5.WritePlanar(ordered[:w.channels], n, w.bytesPerSample)
				frame, err := worker.enc.EncodePlanar(ordered[:w.channels], n, w.frameNum, worker.frameBuf[:0])
				if err != nil {
					return fmt.Errorf("encode FLAC frames at ALAC sample %d: %w", baseSampleIdx+i, err)
				}
				worker.frameBuf = frame[:0]
				if err := w.emitEncodedFrame(frame, n, false); err != nil {
					return fmt.Errorf("encode FLAC frames at ALAC sample %d: %w", baseSampleIdx+i, err)
				}
			} else {
				if err := w.writeOrderedPlanarSequential(ordered[:w.channels], n); err != nil {
					return fmt.Errorf("encode FLAC frames at ALAC sample %d: %w", baseSampleIdx+i, err)
				}
			}
		}
		return nil
	}

	// Parallel wave: use ping-pong slot disjoint from any in-flight MD5 job
	// running on slot^1 so workers execute concurrently with previous wave's MD5.
	// Advance w.md5Slot only when this wave actually hands slot to the MD5 worker,
	// so a cancelled/errored wave cannot cause a retry to overwrite the in-flight slot.
	slot := w.md5Slot & 1

	for _, worker := range w.workers[:numWorkers] {
		worker.resetWave(slot)
	}

	startFrameNum := w.frameNum
	base := len(packets) / numWorkers
	rem := len(packets) % numWorkers
	firstExtra := numWorkers - rem
	workerRange := func(worker int) (start, end int) {
		start = worker*base + max(0, worker-firstExtra)
		end = start + base
		if worker >= firstExtra {
			end++
		}
		return start, end
	}

	var warmupPkts int
	if w.loudness != nil {
		warmupPkts = loudnessWarmupPackets(w.sampleRate, flacEncoderBlockSize)
		baseCurSubFrames := w.loudness.curSubFrames
		step := w.loudness.stepSamples
		for worker := range numWorkers {
			start, _ := workerRange(worker)
			expOffset := (baseCurSubFrames + start*flacEncoderBlockSize) % step
			w.workers[worker].rgSlice.prepare(w.loudness, expOffset, worker == 0)
		}
	}

	runWorker := func(worker, start, end int) {
		isLastWorker := worker == numWorkers-1
		w.encodeWorkerSlice(ctx, w.workers[worker], slot, packets, start, end, isLastWorker, startFrameNum+uint64(start), warmupPkts)
	}

	var wg sync.WaitGroup
	wg.Add(numWorkers - 1)
	for worker := 1; worker < numWorkers; worker++ {
		start, end := workerRange(worker)
		go func(worker, start, end int) {
			defer wg.Done()
			runWorker(worker, start, end)
		}(worker, start, end)
	}

	start0, end0 := workerRange(0)
	// The owner must join its workers even if its own encode panics and
	// the outer track recovery calls Abort.
	func() {
		defer wg.Wait()
		runWorker(0, start0, end0)
	}()

	anyIrregular := false
	for i := range numWorkers {
		if w.workers[i].err != nil {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("decode ALAC sample %d: %w", baseSampleIdx+w.workers[i].failedIndex, w.workers[i].err)
		}
		if w.workers[i].irregular {
			anyIrregular = true
		}
	}

	// Stitch overlap-warmed ReplayGain slices in sample order, falling back to
	// sequential feeding if irregular mid-wave short packets shifted 100 ms
	// boundaries or left insufficient warmup samples.
	if w.loudness != nil {
		if w.loudness.canMergeSlices(numWorkers, func(i int) *loudnessSliceMeter { return &w.workers[i].rgSlice }) {
			for i := range numWorkers {
				w.loudness.mergeSlice(&w.workers[i].rgSlice, i == numWorkers-1)
			}
		} else {
			for i := range numWorkers {
				res := w.workers[i]
				if len(res.md5Bufs[slot]) > 0 {
					w.loudness.WriteInterleavedLE(res.md5Bufs[slot])
				}
				if res.tailLen > 0 {
					w.loudness.WritePlanar(res.tailPlanar, res.tailLen)
				}
			}
		}
	}
	if anyIrregular {
		w.waitMD5()
		for i := range numWorkers {
			res := w.workers[i]
			if err := w.writeInterleavedSequentialFallback(res.md5Bufs[slot]); err != nil {
				return fmt.Errorf("encode FLAC frames: %w", err)
			}
			if res.tailLen > 0 {
				if err := w.writeOrderedPlanarSequential(res.tailPlanar, res.tailLen); err != nil {
					return fmt.Errorf("encode FLAC frames: %w", err)
				}
			}
		}
		return nil
	}

	// Wait for the previous wave's MD5 (on slot^1) before submitting this wave's
	// MD5 (on slot). Because workers ran concurrently with the previous wave's
	// MD5, this wait is normally zero.
	w.waitMD5()
	chunks := w.md5JobSlices[slot][:0]
	for i := range numWorkers {
		res := w.workers[i]
		if res.encodedLen > 0 {
			chunks = append(chunks, res.md5Bufs[slot][:res.encodedLen])
		}
	}
	w.md5JobSlices[slot] = chunks
	if len(chunks) > 0 {
		w.startMD5Worker()
		w.md5Busy = true
		w.md5Slot++
		w.md5Ch <- flacMD5Job{chunks: chunks}
	}

	for i := range numWorkers {
		res := w.workers[i]
		for _, fr := range res.frames {
			if err := w.emitEncodedFrame(res.frameBuf[fr.offset:fr.offset+fr.length], fr.blockSize, false); err != nil {
				return fmt.Errorf("write FLAC frame: %w", err)
			}
		}
	}

	if last := w.workers[numWorkers-1]; last.tailLen > 0 {
		// Stash trailing short packet in planar carry; Finalize (or a subsequent
		// wave) will hash it after waitMD5() and encode it without allocation.
		w.ensureCarry()
		for ch := range w.channels {
			copy(w.carry[ch][:last.tailLen], last.tailPlanar[ch][:last.tailLen])
		}
		w.carryLen = last.tailLen
	}
	return nil
}

func (w *flacStreamWriter) encodeWorkerSlice(
	ctx context.Context,
	res *flacWorkerResult,
	slot int,
	packets [][]byte,
	start, end int,
	isLastWorker bool,
	baseFrameNum uint64,
	warmupPkts int,
) {
	dec := res.dec
	var (
		waveFrameIdx uint64
		pktCount     = end - start
		ordered      [flacenc.MaxChannels][]int32
	)
	blockBytes := flacEncoderBlockSize * w.frameLen
	if cap(res.md5Bufs[slot]) < pktCount*blockBytes {
		res.md5Bufs[slot] = make([]byte, 0, pktCount*blockBytes)
	}
	// Reserve verbatim PCM plus room for frame and subframe headers.
	if size := pktCount * (blockBytes + 64); cap(res.frameBuf) < size {
		res.frameBuf = make([]byte, 0, size)
	}
	if cap(res.frames) < pktCount {
		res.frames = make([]flacEncodedFrame, 0, pktCount)
	}

	if w.loudness != nil && start > 0 && warmupPkts > 0 {
		wStart := max(0, start-warmupPkts)
		for i := wStart; i < start; i++ {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					res.err = err
					res.failedIndex = i
					return
				}
			}
			chans, n, err := decodeALACPacketWithFallback(dec, w.alacParams, packets[i])
			if err != nil {
				res.err = err
				res.failedIndex = i
				return
			}
			res.rgSlice.WarmupPlanar(chans, n)
		}
	}

	for i := start; i < end; i++ {
		if (i-start)&15 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				res.err = err
				res.failedIndex = i
				return
			}
		}
		chans, n, err := decodeALACPacketWithFallback(dec, w.alacParams, packets[i])
		if err != nil {
			res.err = err
			res.failedIndex = i
			return
		}
		if w.loudness != nil {
			res.rgSlice.WritePlanar(chans, n)
		}

		for dstCh, srcCh := range w.chanOrder {
			ordered[dstCh] = chans[srcCh][:n]
		}

		// Trailing short packet on the final worker: keep planar samples only,
		// skip packing into md5Bufs[slot] (Finalize hashes & encodes directly).
		if !res.irregular && isLastWorker && i == end-1 && n > 0 && n < flacEncoderBlockSize {
			if len(res.tailPlanar) != w.channels {
				res.tailPlanar = make([][]int32, w.channels)
			}
			for ch := range w.channels {
				if cap(res.tailPlanar[ch]) < n {
					res.tailPlanar[ch] = make([]int32, n)
				} else {
					res.tailPlanar[ch] = res.tailPlanar[ch][:n]
				}
				copy(res.tailPlanar[ch], ordered[ch])
			}
			res.tailLen = n
			continue
		}

		// Pack compact interleaved LE bytes in parallel across workers for the
		// pipelined MD5 goroutine (and irregular fallback if needed).
		needBytes := n * w.frameLen
		pcmStart := len(res.md5Bufs[slot])
		if cap(res.md5Bufs[slot]) < pcmStart+needBytes {
			grown := make([]byte, pcmStart+needBytes, max(cap(res.md5Bufs[slot])*2, pcmStart+needBytes))
			copy(grown, res.md5Bufs[slot])
			res.md5Bufs[slot] = grown
		} else {
			res.md5Bufs[slot] = res.md5Bufs[slot][:pcmStart+needBytes]
		}
		flacenc.PackInterleavedLE(res.md5Bufs[slot][pcmStart:pcmStart+needBytes], ordered[:w.channels], n, w.bytesPerSample)

		if res.irregular {
			continue
		}
		if n == flacEncoderBlockSize {
			targetFrameNum := baseFrameNum + waveFrameIdx
			off := len(res.frameBuf)
			out, err := res.enc.EncodePlanar(ordered[:w.channels], n, targetFrameNum, res.frameBuf)
			if err != nil {
				res.err = err
				res.failedIndex = i
				return
			}
			res.frameBuf = out
			res.frames = append(res.frames, flacEncodedFrame{
				offset:    off,
				length:    len(out) - off,
				blockSize: n,
			})
			waveFrameIdx++
			res.encodedLen = len(res.md5Bufs[slot])
		} else {
			// Non-standard packet size mid-stream: abort parallel FLAC encode
			// for this wave and let caller feed all decoded PCM sequentially.
			res.irregular = true
		}
	}
}

func (w *flacStreamWriter) Finalize() (flacTranscodeResult, error) {
	if w.closed {
		return flacTranscodeResult{}, errors.New("flac stream writer already closed")
	}
	defer w.Abort()

	if w.carryLen > 0 {
		// Encode the trailing short block directly with worker zero's reusable
		// FrameEncoder while any final wave's background MD5 finishes in parallel!
		worker := w.workers[0]
		frame, err := worker.enc.EncodePlanar(w.carry, w.carryLen, w.frameNum, worker.frameBuf[:0])
		if err != nil {
			return flacTranscodeResult{}, fmt.Errorf("finalize FLAC stream: %w", err)
		}
		worker.frameBuf = frame[:0]
		if err := w.emitEncodedFrame(frame, w.carryLen, true); err != nil {
			return flacTranscodeResult{}, fmt.Errorf("finalize FLAC stream: %w", err)
		}
		w.waitMD5()
		w.md5.WritePlanar(w.carry, w.carryLen, w.bytesPerSample)
		w.carryLen = 0
	} else {
		w.waitMD5()
	}

	if !w.wrote {
		return flacTranscodeResult{}, errors.New("flac: no audio frames encoded")
	}
	if err := w.bw.Flush(); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("flush FLAC stream: %w", err)
	}

	const (
		streamInfoHeaderOff int64 = 4
		seekTableHeaderOff  int64 = 42
	)
	siBody := encodeFLACStreamInfo(
		w.sampleRate, w.channels, w.bitDepth,
		w.totalSamples,
		w.minBlock, w.maxBlock,
		w.minFrame, w.maxFrame,
		w.md5.Sum(nil),
	)
	if _, err := w.dstFile.WriteAt(siBody[:], streamInfoHeaderOff+4); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("patch FLAC STREAMINFO: %w", err)
	}
	if _, err := w.dstFile.WriteAt(w.seekTableBuf, seekTableHeaderOff+4); err != nil {
		return flacTranscodeResult{}, fmt.Errorf("patch FLAC SEEKTABLE: %w", err)
	}
	if w.syncOnClose {
		if err := w.dstFile.Sync(); err != nil {
			return flacTranscodeResult{}, fmt.Errorf("sync FLAC file: %w", err)
		}
	}
	err := w.dstFile.Close()
	w.dstFile = nil
	if err != nil {
		return flacTranscodeResult{}, fmt.Errorf("close FLAC file: %w", err)
	}
	var measured *trackLoudness
	if w.loudness != nil {
		if l, ok := w.loudness.takeResult(); ok {
			measured = &l
		}
		w.loudness = nil
	}
	return flacTranscodeResult{
		SampleRate:       w.sampleRate,
		BitDepth:         w.bitDepth,
		Channels:         w.channels,
		TotalSamples:     w.totalSamples,
		CoverSkippedSize: w.coverSkippedSize,
		Loudness:         measured,
	}, nil
}

func (w *flacStreamWriter) Abort() {
	if w == nil || w.closed {
		return
	}
	w.closed = true
	w.stopMD5Worker()
	if w.bw != nil {
		releaseFLACBufWriter(w.bw)
		w.bw = nil
	}
	if w.dstFile != nil {
		_ = w.dstFile.Close()
		w.dstFile = nil
	}
	activeFLACStreams.Add(-1)
	w.releaseWorkersFrom(0)
	w.workers = nil
}

func (w *flacStreamWriter) releaseWorkersFrom(start int) {
	for _, worker := range w.workers[start:] {
		releaseFLACWorker(worker)
	}
	w.workers = slices.Delete(w.workers, start, len(w.workers))
}

// writeFLACMetadata writes PICTURE (optional) and VORBIS_COMMENT metadata into
// an existing native FLAC file while preserving STREAMINFO, SEEKTABLE, and all
// audio frames verbatim (zero re-encoding).
//
// Fast path: when the trailing metadata region ([PICTURE|VORBIS_COMMENT|PADDING]*)
// right before audioStart fits the new blocks with 0 or 4..maxFLACInPlacePaddingBytes
// bytes of trailing PADDING, it overwrites only that head slot in place (~1-2 ms,
// zero audio reads or copies).
//
// Fallback: streams the updated metadata region (with a fresh 16 KiB PADDING
// block) plus the already-encoded audio frames into a staging file and renames
// atomically.
func writeFLACMetadata(
	ctx context.Context,
	path string,
	tags []flacTag,
	cover []byte,
	streamLimit *limits.Semaphore,
) (coverSkippedSize int, err error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	picPayload, oversized, err := encodeFLACPicturePayload(cover)
	if err != nil {
		return 0, err
	}
	if oversized {
		coverSkippedSize = len(cover)
	}
	vcPayload, err := encodeVorbisCommentPayload(flacVendorString, tags)
	if err != nil {
		return 0, err
	}

	lstat, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	isSymlink := lstat.Mode()&os.ModeSymlink != 0

	openFlags := os.O_RDWR
	if isSymlink {
		openFlags = os.O_RDONLY
	}
	f, err := os.OpenFile(path, openFlags, 0)
	if err != nil {
		return 0, err
	}
	fileClosed := false
	defer func() {
		if !fileClosed {
			_ = f.Close()
		}
	}()

	stat, err := f.Stat()
	if err != nil {
		return 0, err
	}
	blocks, audioStart, err := readFLACMetadataBlocks(f, stat.Size())
	if err != nil {
		return 0, fmt.Errorf("parse FLAC metadata: %w", err)
	}
	if len(blocks) == 0 || blocks[0].typ != flacBlockStreamInfo {
		return 0, errors.New("parse FLAC metadata: missing STREAMINFO block")
	}

	// Find the suffix of replaceable metadata blocks (PICTURE, VORBIS_COMMENT,
	// PADDING) right before audioStart, ensuring no earlier block is a
	// replaceable type we'd duplicate.
	slotIdx := len(blocks)
	for slotIdx > 1 {
		typ := blocks[slotIdx-1].typ
		if typ == flacBlockPadding || typ == flacBlockVorbisComment || typ == flacBlockPicture {
			slotIdx--
		} else {
			break
		}
	}
	hasEarlierReplaceable := false
	for i := 1; i < slotIdx; i++ {
		typ := blocks[i].typ
		if typ == flacBlockPadding || typ == flacBlockVorbisComment || typ == flacBlockPicture {
			hasEarlierReplaceable = true
			break
		}
	}

	var needed int64
	if len(picPayload) > 0 {
		needed += int64(4 + len(picPayload))
	}
	needed += int64(4 + len(vcPayload))

	if !isSymlink && !hasEarlierReplaceable && slotIdx < len(blocks) {
		slotStart := blocks[slotIdx].headerStart
		slotSize := audioStart - slotStart
		rem := slotSize - needed
		if rem == 0 || (rem >= 4 && rem <= maxFLACInPlacePaddingBytes) {
			if _, err := f.Seek(slotStart, io.SeekStart); err != nil {
				return 0, err
			}
			bw := acquireFLACBufWriter(f)
			var writeErr error
			if len(picPayload) > 0 {
				if err := writeFLACBlockHeader(bw, flacBlockPicture, false, len(picPayload)); err != nil {
					writeErr = err
				} else if _, err := bw.Write(picPayload); err != nil {
					writeErr = err
				}
			}
			if writeErr == nil {
				vcIsLast := rem == 0
				if err := writeFLACBlockHeader(bw, flacBlockVorbisComment, vcIsLast, len(vcPayload)); err != nil {
					writeErr = err
				} else if _, err := bw.Write(vcPayload); err != nil {
					writeErr = err
				}
			}
			if writeErr == nil && rem >= 4 {
				writeErr = writeFLACPaddingSpan(bw, f, rem, true, false)
			}
			if writeErr == nil {
				writeErr = bw.Flush()
			}
			releaseFLACBufWriter(bw)
			if writeErr != nil {
				return 0, writeErr
			}
			fileClosed = true
			return coverSkippedSize, f.Close()
		}
	}

	// Fallback: atomic streaming copy of preserved metadata + new tags/cover +
	// 16 KiB PADDING + already-encoded audio frames verbatim.
	if streamLimit != nil {
		release, acqErr := streamLimit.Acquire(ctx)
		if acqErr != nil {
			return 0, acqErr
		}
		defer release()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), stagingPattern(path))
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := acquireFLACBufWriter(tmp)
	failTmp := func(e error) (int, error) {
		releaseFLACBufWriter(bw)
		_ = tmp.Close()
		return 0, e
	}

	if _, err := bw.WriteString("fLaC"); err != nil {
		return failTmp(err)
	}
	copyBuf := make([]byte, progressiveMuxWriteBufSize)
	for _, b := range blocks {
		if b.typ == flacBlockPicture || b.typ == flacBlockVorbisComment || b.typ == flacBlockPadding {
			continue
		}
		if err := writeFLACBlockHeader(bw, b.typ, false, int(b.payloadLen)); err != nil {
			return failTmp(err)
		}
		if _, err := copyWithContext(ctx, bw, io.NewSectionReader(f, b.payloadOff, b.payloadLen), copyBuf); err != nil {
			return failTmp(err)
		}
	}
	if len(picPayload) > 0 {
		if err := writeFLACBlockHeader(bw, flacBlockPicture, false, len(picPayload)); err != nil {
			return failTmp(err)
		}
		if _, err := bw.Write(picPayload); err != nil {
			return failTmp(err)
		}
	}
	if err := writeFLACBlockHeader(bw, flacBlockVorbisComment, false, len(vcPayload)); err != nil {
		return failTmp(err)
	}
	if _, err := bw.Write(vcPayload); err != nil {
		return failTmp(err)
	}
	if err := writeFLACBlockHeader(bw, flacBlockPadding, true, flacDefaultPaddingBytes); err != nil {
		return failTmp(err)
	}
	if err := writeZeroBytes(bw, flacDefaultPaddingBytes); err != nil {
		return failTmp(err)
	}
	if _, err := copyWithContext(ctx, bw, io.NewSectionReader(f, audioStart, stat.Size()-audioStart), copyBuf); err != nil {
		return failTmp(err)
	}
	if err := bw.Flush(); err != nil {
		return failTmp(err)
	}
	releaseFLACBufWriter(bw)
	if err := tmp.Chmod(stat.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	fileClosed = true
	if err := f.Close(); err != nil {
		return 0, err
	}
	if err := replaceFile(ctx, tmpPath, path); err != nil {
		return 0, err
	}
	cleanupTmp = false
	return coverSkippedSize, nil
}
