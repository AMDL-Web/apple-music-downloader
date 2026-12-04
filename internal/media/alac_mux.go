package media

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"strings"
	"sync"

	"amdl/internal/sysproc"
	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

// alacInlineCheck records the outcome of the inline ALAC bitstream check and
// terminator repair performed while streaming decrypted ALAC samples to disk.
type alacInlineCheck struct {
	verified        bool
	err             error
	repairedPackets int
	sampleCount     int
}

type alacMuxResult struct {
	usedPureGo bool
	check      alacInlineCheck
}

type alacMuxMode int

const (
	alacMuxInit alacMuxMode = iota
	alacMuxPureGo
	alacMuxFFmpeg
)

type alacBoxState int

const (
	boxStateHeader alacBoxState = iota
	boxStateBuffer
	boxStateMdat
)

type fragSampleSpec struct {
	absOff int64 // relative to incoming stream start, or -1 for mdat payload byte 0
	relOff uint64
	size   uint32
	dur    uint32
}

const (
	alacMuxWriteBufSize = 256 << 10
	maxBufferedMetaBox  = 16 << 20
)

var alacMuxBufWriterPool = sync.Pool{
	New: func() any { return bufio.NewWriterSize(nil, alacMuxWriteBufSize) },
}

func acquireAlacBufWriter(w io.Writer) *bufio.Writer {
	bw := alacMuxBufWriterPool.Get().(*bufio.Writer)
	bw.Reset(w)
	return bw
}

func releaseAlacBufWriter(bw *bufio.Writer) {
	if bw == nil {
		return
	}
	bw.Reset(nil)
	alacMuxBufWriterPool.Put(bw)
}

// produceToFlatALACFile streams a decrypted fragmented-MP4 producer into a
// progressive M4A at outPath without spawning ffmpeg when the init segment is
// a standard single-track ALAC stream. If the init segment contains a layout
// outside that fast path (non-ALAC, multiple tracks, edit lists, or sample
// groups), it falls back transparently to ffmpeg without seeking the input.
//
// When verifyALAC is true and the pure-Go path runs, every ALAC packet is
// entropy-verified inline while hot in CPU cache, and any packet missing its
// trailing TYPE_END (0b111) element is patched in place before hitting disk.
var alacBatchPlausible = ammp4.PlausibleSamples(ammp4.PlausibleALAC)

func (p *MP4Processor) produceToFlatALACFile(
	ctx context.Context,
	outPath string,
	verifyALAC bool,
	produce func(dst io.Writer, check func([][]byte) bool, onFlush func()) error,
	afterInput func(),
) (alacMuxResult, error) {
	return p.produceToFlatALACFileOpts(ctx, outPath, verifyALAC, false, produce, afterInput)
}

func (p *MP4Processor) produceToFlatALACFileOpts(
	ctx context.Context,
	outPath string,
	verifyALAC bool,
	forceCo64 bool,
	produce func(dst io.Writer, check func([][]byte) bool, onFlush func()) error,
	afterInput func(),
) (alacMuxResult, error) {
	if produce == nil {
		return alacMuxResult{}, errors.New("nil streamed flatten producer")
	}
	sink := &alacMuxSink{
		ctx:        ctx,
		ffmpegPath: p.cfg.Tools.FFmpeg,
		outPath:    outPath,
		verifyALAC: verifyALAC,
		forceCo64:  forceCo64,
		state:      boxStateHeader,
	}
	defer sink.abort()

	check := func(samples [][]byte) bool {
		if sink.mode == alacMuxPureGo {
			return alacBatchPlausible(samples)
		}
		return true
	}
	// Passing a non-nil OnFlush makes ammp4.DecryptStream flush the init
	// segment into sink before decrypting fragment 1, so sink.mode reflects the
	// actual container codec before check runs.
	produceErr := produce(sink, check, func() {})
	if sink.mode == alacMuxFFmpeg {
		return alacMuxResult{usedPureGo: false}, sink.finishFFmpeg(produceErr, afterInput)
	}
	if produceErr != nil {
		return alacMuxResult{}, produceErr
	}
	if afterInput != nil {
		afterInput()
	}
	res, err := sink.finalizePureGo()
	if err != nil {
		return alacMuxResult{}, err
	}
	return res, nil
}

type alacMuxSink struct {
	ctx        context.Context
	ffmpegPath string
	outPath    string
	verifyALAC bool
	forceCo64  bool

	mode alacMuxMode

	// Incremental top-level MP4 box parser state.
	state      alacBoxState
	inOffset   uint64
	hdrBuf     [16]byte
	hdrPos     int
	hdrNeed    int
	boxStart   uint64
	boxHdrLen  uint64
	boxSize    uint64
	boxType    string
	boxRem     uint64
	boxBuf     []byte
	initRaw    []byte
	initFtyp   *mp4ff.FtypBox
	initMoov   *mp4ff.MoovBox
	trex       *mp4ff.TrexBox
	alacParams ammp4.ALACParams
	// alacSampleRate is the magic cookie's sample rate in Hz.
	alacSampleRate uint32
	hasInitMoov    bool

	// Pending moof state for the immediately following mdat box.
	moofOffset   uint64
	pendingFrags []fragSampleSpec
	haveMoof     bool

	// Active mdat sample-streaming state.
	mdatPos      uint64
	sampleCursor int
	sampleBuf    []byte

	// Pure-Go progressive M4A output state.
	outFile         *os.File
	outBuf          *bufio.Writer
	outFtypSize     uint64
	outMdatDataPos  uint64
	outMdatWritten  uint64
	sampleSizes     []uint32
	sttsCounts      []uint32
	sttsDeltas      []uint32
	chunkOffsets    []uint64
	chunkSampleCnts []uint32
	totalDuration   uint64

	// Inline ALAC integrity/repair accounting.
	parseErrSample    int
	unterminated      int
	firstUnterminated int
	repairedPackets   int

	// Lazy ffmpeg fallback state.
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr bytes.Buffer
	closed bool
}

func (s *alacMuxSink) Write(p []byte) (int, error) {
	if s.mode == alacMuxFFmpeg {
		return s.stdin.Write(p)
	}
	total := len(p)
	for len(p) > 0 {
		if s.mode == alacMuxFFmpeg {
			n, err := s.stdin.Write(p)
			return total - len(p) + n, err
		}
		switch s.state {
		case boxStateHeader:
			if s.hdrNeed == 0 {
				s.hdrNeed = 8
			}
			take := min(len(p), s.hdrNeed-s.hdrPos)
			copy(s.hdrBuf[s.hdrPos:], p[:take])
			s.hdrPos += take
			p = p[take:]
			if s.hdrPos < s.hdrNeed {
				continue
			}
			rawSize := binary.BigEndian.Uint32(s.hdrBuf[0:4])
			if rawSize == 1 && s.hdrNeed == 8 {
				s.hdrNeed = 16
				continue
			}
			s.boxStart = s.inOffset
			s.boxType = string(s.hdrBuf[4:8])
			s.boxHdrLen = uint64(s.hdrNeed)
			switch rawSize {
			case 0:
				// Size-0 (extends-to-EOF) boxes are not emitted by DecryptStream;
				// fall back to ffmpeg if encountered during init.
				if s.mode == alacMuxInit {
					if err := s.startFFmpegFallback(s.hdrBuf[:s.hdrPos]); err != nil {
						return total - len(p), err
					}
					continue
				}
				return total - len(p), fmt.Errorf("alac mux: unsupported extends-to-EOF %s box", s.boxType)
			case 1:
				s.boxSize = binary.BigEndian.Uint64(s.hdrBuf[8:16])
			default:
				s.boxSize = uint64(rawSize)
			}
			if s.boxSize < s.boxHdrLen {
				return total - len(p), fmt.Errorf("alac mux: invalid box %s size %d", s.boxType, s.boxSize)
			}
			payload := s.boxSize - s.boxHdrLen
			s.inOffset += s.boxSize
			s.boxRem = payload
			hdrBytes := s.hdrBuf[:s.hdrPos]
			s.hdrPos = 0
			s.hdrNeed = 0

			if s.mode == alacMuxPureGo && s.boxType == "mdat" {
				if err := s.beginMdat(payload); err != nil {
					return total - len(p), err
				}
				if payload == 0 {
					if err := s.endMdat(); err != nil {
						return total - len(p), err
					}
					s.state = boxStateHeader
				} else {
					s.state = boxStateMdat
				}
				continue
			}

			if s.boxSize > maxBufferedMetaBox {
				if s.mode == alacMuxInit {
					if err := s.startFFmpegFallback(hdrBytes); err != nil {
						return total - len(p), err
					}
					continue
				}
				return total - len(p), fmt.Errorf("alac mux: metadata box %s too large (%d bytes)", s.boxType, s.boxSize)
			}
			s.boxBuf = append(s.boxBuf[:0], hdrBytes...)
			if payload == 0 {
				if err := s.handleMetaBox(); err != nil {
					return total - len(p), err
				}
				s.state = boxStateHeader
			} else {
				s.state = boxStateBuffer
			}

		case boxStateBuffer:
			take := uint64(len(p))
			if take > s.boxRem {
				take = s.boxRem
			}
			s.boxBuf = append(s.boxBuf, p[:take]...)
			p = p[take:]
			s.boxRem -= take
			if s.boxRem == 0 {
				if err := s.handleMetaBox(); err != nil {
					return total - len(p), err
				}
				s.state = boxStateHeader
			}

		case boxStateMdat:
			take := uint64(len(p))
			if take > s.boxRem {
				take = s.boxRem
			}
			if err := s.consumeMdat(p[:take]); err != nil {
				return total - len(p), err
			}
			p = p[take:]
			s.boxRem -= take
			if s.boxRem == 0 {
				if err := s.endMdat(); err != nil {
					return total - len(p), err
				}
				s.state = boxStateHeader
			}
		}
	}
	return total, nil
}

func (s *alacMuxSink) handleMetaBox() error {
	if s.mode == alacMuxInit {
		s.initRaw = append(s.initRaw, s.boxBuf...)
		switch s.boxType {
		case "ftyp":
			box, err := mp4ff.DecodeBox(s.boxStart, bytes.NewReader(s.boxBuf))
			if err != nil {
				return s.startFFmpegFallback(nil)
			}
			if ftyp, ok := box.(*mp4ff.FtypBox); ok {
				s.initFtyp = ftyp
			}
		case "moov":
			box, err := mp4ff.DecodeBox(s.boxStart, bytes.NewReader(s.boxBuf))
			if err != nil {
				return s.startFFmpegFallback(nil)
			}
			moov, ok := box.(*mp4ff.MoovBox)
			if !ok {
				return s.startFFmpegFallback(nil)
			}
			s.initMoov = moov
			s.hasInitMoov = true
			params, rate, trex, eligible := inspectProgressiveALACInit(s.initFtyp, moov)
			if !eligible {
				return s.startFFmpegFallback(nil)
			}
			s.alacParams = params
			s.alacSampleRate = rate
			s.trex = trex
			return s.beginPureGoOutput()
		case "free", "skip", "wide":
			// Optional padding box before moov; keep buffered in initRaw.
		default:
			// Unexpected box before moov: hand off to ffmpeg.
			return s.startFFmpegFallback(nil)
		}
		return nil
	}

	// Pure-Go fragment phase.
	switch s.boxType {
	case "moof":
		box, err := mp4ff.DecodeBox(s.boxStart, bytes.NewReader(s.boxBuf))
		if err != nil {
			return fmt.Errorf("alac mux: decode moof: %w", err)
		}
		moof, ok := box.(*mp4ff.MoofBox)
		if !ok {
			return fmt.Errorf("alac mux: expected moof, got %T", box)
		}
		return s.handleMoof(moof)
	case "emsg", "prft", "free", "skip", "sidx", "styp", "mfra":
		// Non-sample fragment metadata boxes are not carried into progressive M4A.
		return nil
	default:
		return nil
	}
}

func inspectProgressiveALACInit(ftyp *mp4ff.FtypBox, moov *mp4ff.MoovBox) (ammp4.ALACParams, uint32, *mp4ff.TrexBox, bool) {
	if ftyp == nil || moov == nil || moov.Mvhd == nil || len(moov.Traks) != 1 {
		return ammp4.ALACParams{}, 0, nil, false
	}
	trak := moov.Traks[0]
	if trak == nil || trak.Tkhd == nil || trak.Edts != nil {
		return ammp4.ALACParams{}, 0, nil, false
	}
	if trak.Mdia == nil || trak.Mdia.Mdhd == nil || trak.Mdia.Mdhd.Timescale == 0 || trak.Mdia.Hdlr == nil {
		return ammp4.ALACParams{}, 0, nil, false
	}
	if trak.Mdia.Hdlr.HandlerType != "soun" {
		return ammp4.ALACParams{}, 0, nil, false
	}
	minf := trak.Mdia.Minf
	if minf == nil || minf.Stbl == nil || minf.Stbl.Stsd == nil {
		return ammp4.ALACParams{}, 0, nil, false
	}
	stbl := minf.Stbl
	if len(stbl.Sbgps) > 0 || len(stbl.Sgpds) > 0 {
		return ammp4.ALACParams{}, 0, nil, false
	}
	if len(stbl.Stsd.Children) != 1 {
		return ammp4.ALACParams{}, 0, nil, false
	}
	entry, ok := stbl.Stsd.Children[0].(*mp4ff.AudioSampleEntryBox)
	if !ok || entry.Type() != "alac" {
		return ammp4.ALACParams{}, 0, nil, false
	}
	params, rate, err := extractALACParamsFromAudioEntry(entry)
	if err != nil {
		return ammp4.ALACParams{}, 0, nil, false
	}
	var trex *mp4ff.TrexBox
	if moov.Mvex != nil {
		for _, t := range moov.Mvex.Trexs {
			if t.TrackID == trak.Tkhd.TrackID {
				trex = t
				break
			}
		}
		if trex == nil && len(moov.Mvex.Trexs) > 0 {
			trex = moov.Mvex.Trexs[0]
		}
	}
	return params, rate, trex, true
}

// extractALACParamsFromAudioEntry returns the decoder parameters and the
// sample rate in Hz (0 when the cookie omits it) of the entry's magic cookie.
func extractALACParamsFromAudioEntry(entry *mp4ff.AudioSampleEntryBox) (ammp4.ALACParams, uint32, error) {
	var raw bytes.Buffer
	if err := entry.Encode(&raw); err != nil {
		return ammp4.ALACParams{}, 0, err
	}
	data := raw.Bytes()
	// SampleEntry box header (8) + AudioSampleEntry fixed header (28).
	if len(data) < 36 {
		return ammp4.ALACParams{}, 0, errors.New("alac sample entry too short")
	}
	if body, ok := findChildAtomBody(data[36:], "alac"); ok {
		return parseALACMagicCookie(body)
	}
	if wave, ok := findChildAtomBody(data[36:], "wave"); ok {
		if body, ok := findChildAtomBody(wave, "alac"); ok {
			return parseALACMagicCookie(body)
		}
	}
	return ammp4.ALACParams{}, 0, errors.New("missing alac config atom")
}

func findChildAtomBody(data []byte, typ string) ([]byte, bool) {
	for pos := 0; pos+8 <= len(data); {
		size := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		hdr := 8
		if size == 1 {
			if pos+16 > len(data) {
				return nil, false
			}
			ext := binary.BigEndian.Uint64(data[pos+8 : pos+16])
			if ext < 16 || ext > uint64(len(data)-pos) {
				return nil, false
			}
			size = int(ext)
			hdr = 16
		} else if size == 0 {
			size = len(data) - pos
		}
		if size < hdr || pos+size > len(data) {
			return nil, false
		}
		if string(data[pos+4:pos+8]) == typ {
			return data[pos+hdr : pos+size], true
		}
		pos += size
	}
	return nil, false
}

func parseALACMagicCookie(cookie []byte) (ammp4.ALACParams, uint32, error) {
	if len(cookie) < 24 {
		return ammp4.ALACParams{}, 0, errors.New("alac config atom too short")
	}
	params := ammp4.ALACParams{
		MaxSamplesPerFrame: binary.BigEndian.Uint32(cookie[4:8]),
		SampleSize:         cookie[9],
		RiceHistoryMult:    cookie[10],
		RiceInitialHistory: cookie[11],
		RiceLimit:          cookie[12],
		Channels:           cookie[13],
	}
	if params.MaxSamplesPerFrame == 0 || params.SampleSize == 0 || params.Channels == 0 {
		return ammp4.ALACParams{}, 0, errors.New("invalid alac config atom")
	}
	var rate uint32
	if len(cookie) >= 28 {
		rate = binary.BigEndian.Uint32(cookie[24:28])
	}
	return params, rate, nil
}

func (s *alacMuxSink) beginPureGoOutput() error {
	f, err := os.OpenFile(s.outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("alac mux: open output: %w", err)
	}
	bw := acquireAlacBufWriter(f)

	ftyp := mp4ff.NewFtyp("M4A ", 0, []string{"M4A ", "isom", "iso2"})
	if err := ftyp.Encode(bw); err != nil {
		releaseAlacBufWriter(bw)
		_ = f.Close()
		return fmt.Errorf("alac mux: write ftyp: %w", err)
	}
	// Reserve 8-byte free box + 8-byte mdat header placeholder. If mdat stays
	// <= 4 GiB, only the 8-byte mdat header is patched on finalize; if it grows
	// past 4 GiB, both slots become a single 16-byte extended mdat header with
	// zero payload shifting and unchanged sample offsets.
	placeholder := [16]byte{
		0, 0, 0, 8, 'f', 'r', 'e', 'e',
		0, 0, 0, 0, 'm', 'd', 'a', 't',
	}
	if _, err := bw.Write(placeholder[:]); err != nil {
		releaseAlacBufWriter(bw)
		_ = f.Close()
		return fmt.Errorf("alac mux: write mdat placeholder: %w", err)
	}

	s.outFile = f
	s.outBuf = bw
	s.outFtypSize = ftyp.Size()
	s.outMdatDataPos = s.outFtypSize + 16
	s.initRaw = nil
	s.mode = alacMuxPureGo
	return nil
}

func (s *alacMuxSink) handleMoof(moof *mp4ff.MoofBox) error {
	if len(moof.Trafs) != 1 || moof.Trafs[0].Tfhd == nil {
		return fmt.Errorf("alac mux: unsupported moof track fragment count %d", len(moof.Trafs))
	}
	traf := moof.Trafs[0]
	tfhd := traf.Tfhd
	baseOff := int64(s.boxStart)
	if tfhd.HasBaseDataOffset() {
		baseOff = int64(tfhd.BaseDataOffset)
	}

	s.pendingFrags = s.pendingFrags[:0]
	var curAbs int64 = -1
	for i, trun := range traf.Truns {
		trun.AddSampleDefaultValues(tfhd, s.trex)
		if trun.HasDataOffset() {
			curAbs = baseOff + int64(trun.DataOffset)
		} else if i == 0 {
			if tfhd.HasBaseDataOffset() {
				curAbs = baseOff
			} else {
				curAbs = -1 // mdat payload byte 0
			}
		}
		for _, smp := range trun.GetSamples() {
			s.pendingFrags = append(s.pendingFrags, fragSampleSpec{
				absOff: curAbs,
				size:   smp.Size,
				dur:    smp.Dur,
			})
			if curAbs >= 0 {
				curAbs += int64(smp.Size)
			}
		}
	}
	s.moofOffset = s.boxStart
	s.haveMoof = true
	return nil
}

func (s *alacMuxSink) beginMdat(payloadLen uint64) error {
	if !s.haveMoof {
		return errors.New("alac mux: mdat without preceding moof")
	}
	mdatDataStart := s.boxStart + s.boxHdrLen
	var prevEnd uint64
	for i := range s.pendingFrags {
		sp := &s.pendingFrags[i]
		if sp.absOff < 0 {
			sp.relOff = prevEnd
		} else {
			if uint64(sp.absOff) < mdatDataStart {
				return fmt.Errorf("alac mux: sample %d offset %d precedes mdat payload %d", i, sp.absOff, mdatDataStart)
			}
			sp.relOff = uint64(sp.absOff) - mdatDataStart
		}
		if sp.relOff < prevEnd {
			return fmt.Errorf("alac mux: overlapping or out-of-order sample %d in mdat", i)
		}
		end := sp.relOff + uint64(sp.size)
		if end > payloadLen {
			return fmt.Errorf("alac mux: sample %d end %d exceeds mdat payload %d", i, end, payloadLen)
		}
		prevEnd = end
	}
	if len(s.pendingFrags) > 0 {
		s.chunkOffsets = append(s.chunkOffsets, s.outMdatDataPos+s.outMdatWritten)
		s.chunkSampleCnts = append(s.chunkSampleCnts, uint32(len(s.pendingFrags)))
	}
	s.mdatPos = 0
	s.sampleCursor = 0
	s.sampleBuf = s.sampleBuf[:0]
	return nil
}

func (s *alacMuxSink) consumeMdat(p []byte) error {
	for len(p) > 0 {
		if s.sampleCursor >= len(s.pendingFrags) {
			s.mdatPos += uint64(len(p))
			return nil
		}
		sp := s.pendingFrags[s.sampleCursor]
		// Skip any padding before this sample.
		if s.mdatPos < sp.relOff {
			skip := sp.relOff - s.mdatPos
			if uint64(len(p)) < skip {
				s.mdatPos += uint64(len(p))
				return nil
			}
			p = p[skip:]
			s.mdatPos += skip
			if len(p) == 0 {
				return nil
			}
		}
		want := int(sp.size)
		if want == 0 {
			if err := s.emitSample(nil, sp.dur); err != nil {
				return err
			}
			s.sampleCursor++
			continue
		}
		need := want - len(s.sampleBuf)
		if cap(s.sampleBuf) < want {
			next := make([]byte, len(s.sampleBuf), want)
			copy(next, s.sampleBuf)
			s.sampleBuf = next
		}
		take := min(len(p), need)
		s.sampleBuf = append(s.sampleBuf, p[:take]...)
		p = p[take:]
		s.mdatPos += uint64(take)
		if len(s.sampleBuf) == want {
			if err := s.emitSample(s.sampleBuf, sp.dur); err != nil {
				return err
			}
			s.sampleBuf = s.sampleBuf[:0]
			s.sampleCursor++
		}
	}
	return nil
}

func (s *alacMuxSink) endMdat() error {
	for s.sampleCursor < len(s.pendingFrags) && s.pendingFrags[s.sampleCursor].size == 0 {
		if err := s.emitSample(nil, s.pendingFrags[s.sampleCursor].dur); err != nil {
			return err
		}
		s.sampleCursor++
	}
	if s.sampleCursor != len(s.pendingFrags) || len(s.sampleBuf) != 0 {
		return fmt.Errorf("alac mux: truncated mdat (consumed %d/%d samples)", s.sampleCursor, len(s.pendingFrags))
	}
	s.haveMoof = false
	s.pendingFrags = s.pendingFrags[:0]
	return nil
}

func (s *alacMuxSink) emitSample(pkt []byte, dur uint32) error {
	sampleNum := len(s.sampleSizes) + 1
	if sampleNum&63 == 0 && s.ctx != nil {
		if err := s.ctx.Err(); err != nil {
			return err
		}
	}
	if s.verifyALAC {
		s.checkAndRepairALACPacket(pkt, sampleNum)
	}
	if len(pkt) > 0 {
		if _, err := s.outBuf.Write(pkt); err != nil {
			return fmt.Errorf("alac mux: write sample %d: %w", sampleNum, err)
		}
	}
	s.outMdatWritten += uint64(len(pkt))
	s.sampleSizes = append(s.sampleSizes, uint32(len(pkt)))
	if n := len(s.sttsDeltas); n > 0 && s.sttsDeltas[n-1] == dur {
		s.sttsCounts[n-1]++
	} else {
		s.sttsCounts = append(s.sttsCounts, 1)
		s.sttsDeltas = append(s.sttsDeltas, dur)
	}
	s.totalDuration += uint64(dur)
	return nil
}

func (s *alacMuxSink) checkAndRepairALACPacket(pkt []byte, sampleNum int) {
	bodyEnd := ammp4.FindALACBodyEndBit(pkt, s.alacParams)
	if bodyEnd < 0 {
		if s.parseErrSample == 0 {
			s.parseErrSample = sampleNum
		}
		return
	}
	totalBits := len(pkt) * 8
	if bodyEnd < totalBits && !ammp4.HasALACEndTag(pkt, bodyEnd) {
		if patchALACPacketTerminator(pkt, bodyEnd) {
			s.repairedPackets++
		}
	}
	if ammp4.HasALACEndTag(pkt, bodyEnd) && totalBits-(bodyEnd+3) <= 8 {
		return
	}
	if s.unterminated == 0 {
		s.firstUnterminated = sampleNum
	}
	s.unterminated++
}

// patchALACPacketTerminator writes the 3-bit TYPE_END (0b111) element at
// bodyEndBit and clears every trailing pad bit in pkt, matching
// amcore-go/mp4.RepairALACTerminators.
func patchALACPacketTerminator(pkt []byte, bodyEndBit int) bool {
	totalBits := len(pkt) * 8
	if bodyEndBit < 0 || bodyEndBit+3 > totalBits {
		return false
	}
	for i := 0; i < 3; i++ {
		bitPos := bodyEndBit + i
		pkt[bitPos/8] |= 1 << uint(7-(bitPos&7))
	}
	padStart := bodyEndBit + 3
	byteIdx := padStart / 8
	if bitInByte := padStart & 7; bitInByte != 0 {
		pkt[byteIdx] &= byte(0xff << uint(8-bitInByte))
		byteIdx++
	}
	clear(pkt[byteIdx:])
	return true
}

func (s *alacMuxSink) finalizePureGo() (alacMuxResult, error) {
	if s.mode != alacMuxPureGo || s.outFile == nil {
		return alacMuxResult{}, errors.New("alac mux: stream ended before init moov")
	}
	if s.state != boxStateHeader || s.hdrPos != 0 || s.haveMoof {
		return alacMuxResult{}, errors.New("alac mux: stream ended mid-box or without mdat")
	}
	if len(s.sampleSizes) == 0 {
		return alacMuxResult{}, errors.New("alac mux: no samples written")
	}
	if err := s.outBuf.Flush(); err != nil {
		return alacMuxResult{}, fmt.Errorf("alac mux: flush mdat: %w", err)
	}

	// Patch mdat box header in place.
	if s.outMdatWritten+8 <= math.MaxUint32 {
		if _, err := s.outFile.Seek(int64(s.outFtypSize+8), io.SeekStart); err != nil {
			return alacMuxResult{}, fmt.Errorf("alac mux: seek mdat header: %w", err)
		}
		var hdr [8]byte
		binary.BigEndian.PutUint32(hdr[0:4], uint32(s.outMdatWritten+8))
		copy(hdr[4:8], "mdat")
		if _, err := s.outFile.Write(hdr[:]); err != nil {
			return alacMuxResult{}, fmt.Errorf("alac mux: patch mdat header: %w", err)
		}
	} else {
		if _, err := s.outFile.Seek(int64(s.outFtypSize), io.SeekStart); err != nil {
			return alacMuxResult{}, fmt.Errorf("alac mux: seek extended mdat header: %w", err)
		}
		var hdr [16]byte
		binary.BigEndian.PutUint32(hdr[0:4], 1)
		copy(hdr[4:8], "mdat")
		binary.BigEndian.PutUint64(hdr[8:16], s.outMdatWritten+16)
		if _, err := s.outFile.Write(hdr[:]); err != nil {
			return alacMuxResult{}, fmt.Errorf("alac mux: patch extended mdat header: %w", err)
		}
	}

	if _, err := s.outFile.Seek(0, io.SeekEnd); err != nil {
		return alacMuxResult{}, fmt.Errorf("alac mux: seek moov tail: %w", err)
	}

	moov, err := s.buildProgressiveMoov()
	if err != nil {
		return alacMuxResult{}, err
	}
	s.outBuf.Reset(s.outFile)
	if err := moov.Encode(s.outBuf); err != nil {
		return alacMuxResult{}, fmt.Errorf("alac mux: write moov: %w", err)
	}
	if err := s.outBuf.Flush(); err != nil {
		return alacMuxResult{}, fmt.Errorf("alac mux: flush moov: %w", err)
	}
	releaseAlacBufWriter(s.outBuf)
	s.outBuf = nil
	err = s.outFile.Close()
	s.outFile = nil
	s.closed = true
	if err != nil {
		return alacMuxResult{}, fmt.Errorf("alac mux: close output: %w", err)
	}

	var check alacInlineCheck
	if s.verifyALAC {
		check.verified = true
		check.repairedPackets = s.repairedPackets
		check.sampleCount = len(s.sampleSizes)
		switch {
		case s.parseErrSample > 0:
			check.err = fmt.Errorf("mp4: ALAC packet %d of %d does not parse", s.parseErrSample, len(s.sampleSizes))
		case s.unterminated > 0:
			check.err = fmt.Errorf("mp4: %d ALAC packets of %d lack a clean END element (first: packet %d)",
				s.unterminated, len(s.sampleSizes), s.firstUnterminated)
		}
	}
	return alacMuxResult{usedPureGo: true, check: check}, nil
}

func (s *alacMuxSink) buildProgressiveMoov() (*mp4ff.MoovBox, error) {
	inMoov := s.initMoov
	inTrak := inMoov.Traks[0]
	inMdhd := inTrak.Mdia.Mdhd
	inMvhd := inMoov.Mvhd
	inTkhd := inTrak.Tkhd

	movieTimescale := inMvhd.Timescale
	if movieTimescale == 0 {
		movieTimescale = inMdhd.Timescale
	}
	movieDuration := mulDivRound(s.totalDuration, uint64(movieTimescale), uint64(inMdhd.Timescale))

	mvhd := *inMvhd
	mvhd.Timescale = movieTimescale
	mvhd.Duration = movieDuration
	if mvhd.Rate == 0 {
		mvhd.Rate = 0x00010000
	}
	if mvhd.Volume == 0 {
		mvhd.Volume = 0x0100
	}
	if mvhd.NextTrackID <= inTkhd.TrackID {
		mvhd.NextTrackID = inTkhd.TrackID + 1
	}
	if mvhd.Duration > math.MaxUint32 || mvhd.CreationTime > math.MaxUint32 || mvhd.ModificationTime > math.MaxUint32 {
		mvhd.Version = 1
	} else {
		mvhd.Version = 0
	}

	tkhd := *inTkhd
	tkhd.Flags = 0x000003 // track_enabled | track_in_movie
	tkhd.Duration = movieDuration
	if tkhd.Volume == 0 {
		tkhd.Volume = 0x0100
	}
	if tkhd.Duration > math.MaxUint32 || tkhd.CreationTime > math.MaxUint32 || tkhd.ModificationTime > math.MaxUint32 {
		tkhd.Version = 1
	} else {
		tkhd.Version = 0
	}

	mdhd := *inMdhd
	mdhd.Duration = s.totalDuration
	if mdhd.Duration > math.MaxUint32 || mdhd.CreationTime > math.MaxUint32 || mdhd.ModificationTime > math.MaxUint32 {
		mdhd.Version = 1
	} else {
		mdhd.Version = 0
	}

	stts := &mp4ff.SttsBox{
		SampleCount:     s.sttsCounts,
		SampleTimeDelta: s.sttsDeltas,
	}

	stsc := &mp4ff.StscBox{}
	var prevPerChunk uint32
	for i, cnt := range s.chunkSampleCnts {
		if i == 0 || cnt != prevPerChunk {
			if err := stsc.AddEntry(uint32(i+1), cnt, 1); err != nil {
				return nil, fmt.Errorf("alac mux: build stsc: %w", err)
			}
			prevPerChunk = cnt
		}
	}

	stsz := &mp4ff.StszBox{
		SampleNumber: uint32(len(s.sampleSizes)),
		SampleSize:   s.sampleSizes,
	}

	stsd := inTrak.Mdia.Minf.Stbl.Stsd
	if entry, ok := stsd.Children[0].(*mp4ff.AudioSampleEntryBox); ok {
		normalizeALACSampleEntry(entry, s.alacParams.SampleSize, s.alacSampleRate)
	}
	stbl := mp4ff.NewStblBox()
	stbl.AddChild(stsd)
	stbl.AddChild(stts)
	stbl.AddChild(stsc)
	stbl.AddChild(stsz)

	maxOffset := s.chunkOffsets[len(s.chunkOffsets)-1]
	if !s.forceCo64 && maxOffset <= math.MaxUint32 {
		offsets32 := make([]uint32, len(s.chunkOffsets))
		for i, off := range s.chunkOffsets {
			offsets32[i] = uint32(off)
		}
		stbl.AddChild(&mp4ff.StcoBox{ChunkOffset: offsets32})
	} else {
		stbl.AddChild(&mp4ff.Co64Box{ChunkOffset: s.chunkOffsets})
	}

	minf := mp4ff.NewMinfBox()
	if inTrak.Mdia.Minf.Smhd != nil {
		minf.AddChild(inTrak.Mdia.Minf.Smhd)
	} else {
		minf.AddChild(&mp4ff.SmhdBox{})
	}
	if inTrak.Mdia.Minf.Dinf != nil {
		minf.AddChild(inTrak.Mdia.Minf.Dinf)
	} else {
		dinf := &mp4ff.DinfBox{}
		dinf.AddChild(mp4ff.CreateDref())
		minf.AddChild(dinf)
	}
	minf.AddChild(stbl)

	mdia := mp4ff.NewMdiaBox()
	mdia.AddChild(&mdhd)
	mdia.AddChild(inTrak.Mdia.Hdlr)
	mdia.AddChild(minf)

	trak := mp4ff.NewTrakBox()
	trak.AddChild(&tkhd)
	trak.AddChild(mdia)

	moov := mp4ff.NewMoovBox()
	moov.AddChild(&mvhd)
	moov.AddChild(trak)
	hasUdta := false
	for _, child := range inMoov.Children {
		if child.Type() == "udta" {
			hasUdta = true
			if udta, ok := child.(*mp4ff.UdtaBox); ok {
				ensureUdtaMetadataShell(udta)
			}
			moov.AddChild(child)
		}
	}
	if !hasUdta {
		moov.AddChild(newMetadataUdtaBox())
	}
	return moov, nil
}

func newMetadataUdtaBox() *mp4ff.UdtaBox {
	udta := &mp4ff.UdtaBox{}
	udta.AddChild(newMetadataMetaBox())
	return udta
}

func newMetadataMetaBox() *mp4ff.MetaBox {
	hdlr := &mp4ff.HdlrBox{HandlerType: "mdir"}
	hdlr.Reserved[0] = binary.BigEndian.Uint32([]byte("appl"))
	meta := mp4ff.CreateMetaBox(0, hdlr)
	meta.AddChild(&mp4ff.IlstBox{})
	return meta
}

func ensureUdtaMetadataShell(udta *mp4ff.UdtaBox) {
	var meta *mp4ff.MetaBox
	for _, child := range udta.Children {
		if box, ok := child.(*mp4ff.MetaBox); ok {
			meta = box
			break
		}
	}
	if meta == nil {
		udta.AddChild(newMetadataMetaBox())
		return
	}
	for _, child := range meta.Children {
		if child.Type() == "ilst" {
			return
		}
	}
	meta.AddChild(&mp4ff.IlstBox{})
}

// normalizeALACSampleEntry rewrites the AudioSampleEntry's sample size and
// sample rate fields the way the ffmpeg remux this muxer replaces did. Apple's
// fragmented init segments always declare 16 bits, and 1 Hz for rates above
// 65535; decoders take the real values from the alac magic cookie, but readers
// that look only at the sample entry would report 24-bit/96 kHz ALAC as
// 16-bit/1 Hz. ffmpeg writes the cookie's bit depth and halves a rate that
// does not fit the 16-bit integer part (96 and 192 kHz become 48000).
func normalizeALACSampleEntry(entry *mp4ff.AudioSampleEntryBox, bitDepth uint8, sampleRate uint32) {
	if bitDepth > 0 {
		entry.SampleSize = uint16(bitDepth)
	}
	if sampleRate > 0 {
		for sampleRate > math.MaxUint16 {
			sampleRate /= 2
		}
		entry.SampleRate = uint16(sampleRate)
	}
}

func mulDivRound(val, num, den uint64) uint64 {
	if den == 0 || num == den {
		return val
	}
	hi, lo := bits.Mul64(val, num)
	q, r := bits.Div64(hi, lo, den)
	if r >= (den+1)/2 {
		q++
	}
	return q
}

func (s *alacMuxSink) startFFmpegFallback(extra []byte) error {
	cmd := exec.CommandContext(s.ctx, s.ffmpegPath,
		"-y", "-threads", "1", "-f", "mp4", "-i", "pipe:0",
		"-fflags", "+bitexact", "-map_metadata", "0",
		"-c:a", "copy", "-c:v", "copy", "-f", "mp4", "-brand", "M4A ", s.outPath)
	sysproc.NoConsole(cmd)
	cmd.Stderr = &s.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open streamed flatten stdin: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start streamed flatten: %w", err)
	}
	s.cmd = cmd
	s.stdin = stdin
	s.mode = alacMuxFFmpeg

	if len(s.initRaw) > 0 {
		if _, err := s.stdin.Write(s.initRaw); err != nil {
			return err
		}
		s.initRaw = nil
	}
	if len(extra) > 0 {
		if _, err := s.stdin.Write(extra); err != nil {
			return err
		}
	}
	return nil
}

func (s *alacMuxSink) finishFFmpeg(produceErr error, afterInput func()) error {
	closeErr := s.stdin.Close()
	if produceErr == nil && closeErr == nil && afterInput != nil {
		afterInput()
	}
	waitErr := s.cmd.Wait()
	s.closed = true
	if waitErr != nil && s.ctx.Err() != nil {
		waitErr = fmt.Errorf("%w (process wait: %w)", s.ctx.Err(), waitErr)
	}
	if produceErr != nil && closeErr != nil {
		produceErr = fmt.Errorf("produce media: %w; close streamed flatten stdin: %w", produceErr, closeErr)
	} else if closeErr != nil {
		produceErr = fmt.Errorf("close streamed flatten stdin: %w", closeErr)
	}
	if produceErr != nil {
		if waitErr != nil {
			return fmt.Errorf("stream media: %w; streamed flatten: %w: %s", produceErr, waitErr, strings.TrimSpace(s.stderr.String()))
		}
		return produceErr
	}
	if waitErr != nil {
		return fmt.Errorf("streamed flatten: %w: %s", waitErr, strings.TrimSpace(s.stderr.String()))
	}
	return nil
}

func (s *alacMuxSink) abort() {
	if s.closed {
		return
	}
	if s.outBuf != nil {
		releaseAlacBufWriter(s.outBuf)
		s.outBuf = nil
	}
	if s.outFile != nil {
		_ = s.outFile.Close()
		s.outFile = nil
	}
	if s.mode == alacMuxFFmpeg && s.cmd != nil {
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		_ = s.cmd.Wait()
	}
	s.closed = true
}
