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
	mp4bits "github.com/Eyevinn/mp4ff/bits"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

// inlineAudioCheck records the outcome of the inline pure-Go bitstream check
// (and ALAC terminator repair when applicable) performed while streaming
// decrypted audio samples to disk.
type inlineAudioCheck struct {
	codec           string
	verified        bool
	err             error
	repairedPackets int
	sampleCount     int
}

type progressiveMuxResult struct {
	usedPureGo bool
	codec      string
	check      inlineAudioCheck
}

type progressiveMuxMode int

const (
	progressiveMuxInit progressiveMuxMode = iota
	progressiveMuxPureGo
	progressiveMuxFFmpeg
)

type progressiveBoxState int

const (
	boxStateHeader progressiveBoxState = iota
	boxStateBuffer
	boxStateMdat
)

type fragSampleSpec struct {
	absOff int64 // relative to incoming stream start, or -1 for mdat payload byte 0
	relOff uint64
	size   uint32
	dur    uint32
	cts    int32
}

const (
	progressiveMuxWriteBufSize = 256 << 10
	maxBufferedMetaBox         = 16 << 20
	// sbgpFragmentIndexBase is the ISO/IEC 14496-12 section 8.9.4 base offset
	// for group_description_index values referencing a fragment-local sgpd box
	// (0x10001 = entry 1 in traf/sgpd).
	sbgpFragmentIndexBase = 65536
)

var progressiveMuxBufWriterPool = sync.Pool{
	New: func() any { return bufio.NewWriterSize(nil, progressiveMuxWriteBufSize) },
}

func acquireMuxBufWriter(w io.Writer) *bufio.Writer {
	bw := progressiveMuxBufWriterPool.Get().(*bufio.Writer)
	bw.Reset(w)
	return bw
}

func releaseMuxBufWriter(bw *bufio.Writer) {
	if bw == nil {
		return
	}
	bw.Reset(nil)
	progressiveMuxBufWriterPool.Put(bw)
}

var alacBatchPlausible = ammp4.PlausibleSamples(ammp4.PlausibleALAC)

// produceToFlatAudioFile streams a decrypted fragmented-MP4 producer into a
// progressive M4A at outPath without spawning ffmpeg when the init segment is
// a standard single-track audio stream (alac, mp4a, ec-3, or ac-3). If the
// init segment contains a layout outside that fast path (unsupported codec,
// multiple tracks, complex edit lists, or unsupported sample groups), it falls
// back transparently to ffmpeg without seeking the input.
//
// When verifyInline is true on the pure-Go path, every sample is checked inline
// while hot in CPU cache: ALAC packets are entropy-verified and any packet
// missing its trailing TYPE_END (0b111) element is patched in place before
// hitting disk; AC-3 and E-AC-3 packets are verified with syncword, frame
// tiling, and ETSI TS 102 366 CRC-16; AAC (mp4a) packets are checked for valid
// ISO/IEC 14496-3 raw_data_block syntactic headers.
func (p *MP4Processor) produceToFlatAudioFile(
	ctx context.Context,
	outPath string,
	verifyInline bool,
	produce func(dst io.Writer, check func([][]byte) bool, onFlush func()) error,
	afterInput func(),
) (progressiveMuxResult, error) {
	return p.produceToFlatAudioFileOpts(ctx, outPath, verifyInline, false, produce, afterInput)
}

func (p *MP4Processor) produceToFlatAudioFileOpts(
	ctx context.Context,
	outPath string,
	verifyInline bool,
	forceCo64 bool,
	produce func(dst io.Writer, check func([][]byte) bool, onFlush func()) error,
	afterInput func(),
) (progressiveMuxResult, error) {
	if produce == nil {
		return progressiveMuxResult{}, errors.New("nil streamed flatten producer")
	}
	sink := &progressiveMuxSink{
		ctx:          ctx,
		ffmpegPath:   p.cfg.Tools.FFmpeg,
		outPath:      outPath,
		verifyInline: verifyInline,
		forceCo64:    forceCo64,
		state:        boxStateHeader,
	}
	defer sink.abort()

	check := func(samples [][]byte) bool {
		if sink.mode != progressiveMuxPureGo {
			return true
		}
		switch sink.codec {
		case "alac":
			return alacBatchPlausible(samples)
		case "ec-3", "ac-3":
			return dolbyBatchPlausible(samples)
		case "mp4a":
			if sink.aacIsAAC {
				return ammp4.PlausibleSamples(func(sample []byte) bool {
					return verifyAACPacket(sample, sink.aacChannelConfig) == nil
				})(samples)
			}
			return true
		default:
			return true
		}
	}
	// Passing a non-nil OnFlush makes ammp4.DecryptStream flush the init
	// segment into sink before decrypting fragment 1, so sink.mode and
	// sink.codec reflect the actual container codec before check runs.
	produceErr := produce(sink, check, func() {})
	if sink.mode == progressiveMuxFFmpeg {
		return progressiveMuxResult{usedPureGo: false, codec: sink.codec}, sink.finishFFmpeg(produceErr, afterInput)
	}
	if produceErr != nil {
		return progressiveMuxResult{}, produceErr
	}
	if afterInput != nil {
		afterInput()
	}
	res, err := sink.finalizePureGo()
	if err != nil {
		return progressiveMuxResult{}, err
	}
	return res, nil
}

type progressiveInitInfo struct {
	codec            string
	alacParams       ammp4.ALACParams
	alacSampleRate   uint32
	aacIsAAC         bool
	aacChannelConfig byte
	trex             *mp4ff.TrexBox
	initSgpds        []*mp4ff.SgpdBox
}

type sampleGroupState struct {
	groupingType   string
	sgpdVersion    byte
	sgpdFlags      uint32
	defaultGroupID uint32
	initEntryCount int
	entries        []mp4ff.SampleGroupEntry
	entryKeys      map[string]uint32 // encoded entry bytes -> 1-based global index

	hasSbgp      bool
	sbgpVersion  byte
	sbgpFlags    uint32
	sbgpParam    uint32
	sampleCounts []uint32
	groupIndices []uint32
}

func newSampleGroupStateFromInit(sgpd *mp4ff.SgpdBox) (*sampleGroupState, error) {
	st := &sampleGroupState{
		groupingType:   sgpd.GroupingType,
		sgpdVersion:    sgpd.Version,
		sgpdFlags:      sgpd.Flags,
		defaultGroupID: sgpd.DefaultGroupDescriptionIndex,
		initEntryCount: len(sgpd.SampleGroupEntries),
		entries:        make([]mp4ff.SampleGroupEntry, 0, len(sgpd.SampleGroupEntries)),
		entryKeys:      make(map[string]uint32, len(sgpd.SampleGroupEntries)),
	}
	for _, entry := range sgpd.SampleGroupEntries {
		key, err := encodeSampleGroupEntryBytes(entry)
		if err != nil {
			return nil, err
		}
		st.entries = append(st.entries, entry)
		idx := uint32(len(st.entries))
		if _, exists := st.entryKeys[key]; !exists {
			st.entryKeys[key] = idx
		}
	}
	return st, nil
}

func newSampleGroupState(groupingType string, sgpdVersion byte, sgpdFlags uint32) *sampleGroupState {
	if sgpdVersion < 1 {
		sgpdVersion = 1
	}
	return &sampleGroupState{
		groupingType: groupingType,
		sgpdVersion:  sgpdVersion,
		sgpdFlags:    sgpdFlags,
		entryKeys:    make(map[string]uint32, 4),
	}
}

func (g *sampleGroupState) internEntry(entry mp4ff.SampleGroupEntry) (uint32, error) {
	key, err := encodeSampleGroupEntryBytes(entry)
	if err != nil {
		return 0, err
	}
	if idx, ok := g.entryKeys[key]; ok {
		return idx, nil
	}
	g.entries = append(g.entries, entry)
	idx := uint32(len(g.entries))
	g.entryKeys[key] = idx
	return idx, nil
}

func (g *sampleGroupState) appendRun(count uint64, descIndex uint32) {
	for count > 0 {
		chunk := count
		if chunk > math.MaxUint32 {
			chunk = math.MaxUint32
		}
		c32 := uint32(chunk)
		if n := len(g.groupIndices); n > 0 && g.groupIndices[n-1] == descIndex &&
			uint64(g.sampleCounts[n-1])+chunk <= math.MaxUint32 {
			g.sampleCounts[n-1] += c32
		} else {
			g.sampleCounts = append(g.sampleCounts, c32)
			g.groupIndices = append(g.groupIndices, descIndex)
		}
		count -= chunk
	}
}

func (g *sampleGroupState) buildSgpd() *mp4ff.SgpdBox {
	if len(g.entries) == 0 {
		return nil
	}
	box := &mp4ff.SgpdBox{
		Version:                      g.sgpdVersion,
		Flags:                        g.sgpdFlags,
		GroupingType:                 g.groupingType,
		DefaultGroupDescriptionIndex: g.defaultGroupID,
		SampleGroupEntries:           g.entries,
	}
	if box.Version < 1 {
		box.Version = 1
	}
	firstLen := g.entries[0].Size()
	uniform := firstLen > 0 && firstLen <= math.MaxUint32
	if uniform {
		for _, e := range g.entries[1:] {
			if e.Size() != firstLen {
				uniform = false
				break
			}
		}
	}
	if uniform {
		box.DefaultLength = uint32(firstLen)
	} else {
		box.DefaultLength = 0
		box.DescriptionLengths = make([]uint32, len(g.entries))
		for i, e := range g.entries {
			box.DescriptionLengths[i] = uint32(e.Size())
		}
	}
	return box
}

func (g *sampleGroupState) buildSbgp() *mp4ff.SbgpBox {
	if !g.hasSbgp || len(g.sampleCounts) == 0 {
		return nil
	}
	return &mp4ff.SbgpBox{
		Version:                 g.sbgpVersion,
		Flags:                   g.sbgpFlags,
		GroupingType:            g.groupingType,
		GroupingTypeParameter:   g.sbgpParam,
		SampleCounts:            g.sampleCounts,
		GroupDescriptionIndices: g.groupIndices,
	}
}

func encodeSampleGroupEntryBytes(entry mp4ff.SampleGroupEntry) (string, error) {
	if entry == nil {
		return "", errors.New("nil sample group entry")
	}
	sz := entry.Size()
	if sz > 1<<20 {
		return "", fmt.Errorf("sample group entry too large (%d bytes)", sz)
	}
	sw := mp4bits.NewFixedSliceWriter(int(sz))
	entry.Encode(sw)
	if err := sw.AccError(); err != nil {
		return "", err
	}
	return string(sw.Bytes()), nil
}

type progressiveMuxSink struct {
	ctx          context.Context
	ffmpegPath   string
	outPath      string
	verifyInline bool
	forceCo64    bool

	mode           progressiveMuxMode
	fallbackReason string

	// Incremental top-level MP4 box parser state.
	state            progressiveBoxState
	inOffset         uint64
	hdrBuf           [16]byte
	hdrPos           int
	hdrNeed          int
	boxStart         uint64
	boxHdrLen        uint64
	boxSize          uint64
	boxType          string
	boxRem           uint64
	boxBuf           []byte
	initRaw          []byte
	initFtyp         *mp4ff.FtypBox
	initMoov         *mp4ff.MoovBox
	codec            string
	trex             *mp4ff.TrexBox
	alacParams       ammp4.ALACParams
	alacSampleRate   uint32
	aacIsAAC         bool
	aacChannelConfig byte
	initSgpds        []*mp4ff.SgpdBox
	hasInitMoov      bool

	// Pending moof state for the immediately following mdat box.
	moofOffset   uint64
	pendingFrags []fragSampleSpec
	haveMoof     bool

	// Active mdat sample-streaming state.
	mdatPos      uint64
	sampleCursor int
	sampleBuf    []byte

	// Pure-Go progressive M4A output state.
	outFile          *os.File
	outBuf           *bufio.Writer
	outFtypSize      uint64
	outMdatDataPos   uint64
	outMdatWritten   uint64
	sampleSizes      []uint32
	sttsCounts       []uint32
	sttsDeltas       []uint32
	hasCtts          bool
	cttsCounts       []uint32
	cttsOffsets      []int32
	chunkOffsets     []uint64
	chunkSampleCnts  []uint32
	totalDuration    uint64
	sampleGroups     map[string]*sampleGroupState
	sampleGroupOrder []*sampleGroupState

	// Inline bitstream integrity/repair accounting.
	parseErrSample    int
	unterminated      int
	firstUnterminated int
	repairedPackets   int
	packetErrSample   int
	packetErr         error

	// Lazy ffmpeg fallback state.
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr bytes.Buffer
	closed bool
}

func (s *progressiveMuxSink) Write(p []byte) (int, error) {
	if s.mode == progressiveMuxFFmpeg {
		return s.stdin.Write(p)
	}
	total := len(p)
	for len(p) > 0 {
		if s.mode == progressiveMuxFFmpeg {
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
				if s.mode == progressiveMuxInit {
					if err := s.startFFmpegFallback("extends-to-EOF box in init", s.hdrBuf[:s.hdrPos]); err != nil {
						return total - len(p), err
					}
					continue
				}
				return total - len(p), fmt.Errorf("progressive mux: unsupported extends-to-EOF %s box", s.boxType)
			case 1:
				s.boxSize = binary.BigEndian.Uint64(s.hdrBuf[8:16])
			default:
				s.boxSize = uint64(rawSize)
			}
			if s.boxSize < s.boxHdrLen {
				return total - len(p), fmt.Errorf("progressive mux: invalid box %s size %d", s.boxType, s.boxSize)
			}
			payload := s.boxSize - s.boxHdrLen
			s.inOffset += s.boxSize
			s.boxRem = payload
			hdrBytes := s.hdrBuf[:s.hdrPos]
			s.hdrPos = 0
			s.hdrNeed = 0

			if s.mode == progressiveMuxPureGo && s.boxType == "mdat" {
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
				if s.mode == progressiveMuxInit {
					if err := s.startFFmpegFallback("oversized metadata box in init", hdrBytes); err != nil {
						return total - len(p), err
					}
					continue
				}
				return total - len(p), fmt.Errorf("progressive mux: metadata box %s too large (%d bytes)", s.boxType, s.boxSize)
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

func (s *progressiveMuxSink) handleMetaBox() error {
	if s.mode == progressiveMuxInit {
		s.initRaw = append(s.initRaw, s.boxBuf...)
		switch s.boxType {
		case "ftyp":
			box, err := mp4ff.DecodeBox(s.boxStart, bytes.NewReader(s.boxBuf))
			if err != nil {
				return s.startFFmpegFallback("decode ftyp failed", nil)
			}
			if ftyp, ok := box.(*mp4ff.FtypBox); ok {
				s.initFtyp = ftyp
			}
		case "moov":
			box, err := mp4ff.DecodeBox(s.boxStart, bytes.NewReader(s.boxBuf))
			if err != nil {
				return s.startFFmpegFallback("decode moov failed", nil)
			}
			moov, ok := box.(*mp4ff.MoovBox)
			if !ok {
				return s.startFFmpegFallback("unexpected moov box type", nil)
			}
			s.initMoov = moov
			s.hasInitMoov = true
			info, reason, eligible := inspectProgressiveAudioInit(s.initFtyp, moov)
			if !eligible {
				return s.startFFmpegFallback(reason, nil)
			}
			s.codec = info.codec
			s.alacParams = info.alacParams
			s.alacSampleRate = info.alacSampleRate
			s.aacIsAAC = info.aacIsAAC
			s.aacChannelConfig = info.aacChannelConfig
			s.trex = info.trex
			s.initSgpds = info.initSgpds
			return s.beginPureGoOutput()
		case "free", "skip", "wide":
			// Optional padding box before moov; keep buffered in initRaw.
		default:
			// Unexpected box before moov: hand off to ffmpeg.
			return s.startFFmpegFallback("unexpected box "+s.boxType+" before moov", nil)
		}
		return nil
	}

	// Pure-Go fragment phase.
	switch s.boxType {
	case "moof":
		box, err := mp4ff.DecodeBox(s.boxStart, bytes.NewReader(s.boxBuf))
		if err != nil {
			return fmt.Errorf("progressive mux: decode moof: %w", err)
		}
		moof, ok := box.(*mp4ff.MoofBox)
		if !ok {
			return fmt.Errorf("progressive mux: expected moof, got %T", box)
		}
		return s.handleMoof(moof)
	case "emsg", "prft", "free", "skip", "sidx", "styp", "mfra":
		// Non-sample fragment metadata boxes are not carried into progressive M4A.
		return nil
	default:
		return nil
	}
}

func isEncryptionGroupingType(typ string) bool {
	return typ == "seig" || typ == "seam"
}

func isAudioRollGroupingType(typ string) bool {
	return typ == "roll" || typ == "prol"
}

func inspectProgressiveAudioInit(ftyp *mp4ff.FtypBox, moov *mp4ff.MoovBox) (progressiveInitInfo, string, bool) {
	if ftyp == nil || moov == nil || moov.Mvhd == nil {
		return progressiveInitInfo{}, "missing ftyp or moov/mvhd", false
	}
	if len(moov.Traks) != 1 {
		return progressiveInitInfo{}, fmt.Sprintf("track count %d != 1", len(moov.Traks)), false
	}
	trak := moov.Traks[0]
	if trak == nil || trak.Tkhd == nil {
		return progressiveInitInfo{}, "missing trak/tkhd", false
	}
	if reason, ok := validateProgressiveEditList(trak.Edts); !ok {
		return progressiveInitInfo{}, reason, false
	}
	if trak.Mdia == nil || trak.Mdia.Mdhd == nil || trak.Mdia.Mdhd.Timescale == 0 || trak.Mdia.Hdlr == nil {
		return progressiveInitInfo{}, "missing mdia/mdhd/hdlr", false
	}
	if trak.Mdia.Hdlr.HandlerType != "soun" {
		return progressiveInitInfo{}, "non-audio handler " + trak.Mdia.Hdlr.HandlerType, false
	}
	minf := trak.Mdia.Minf
	if minf == nil || minf.Stbl == nil || minf.Stbl.Stsd == nil {
		return progressiveInitInfo{}, "missing minf/stbl/stsd", false
	}
	stbl := minf.Stbl

	var initSgpds []*mp4ff.SgpdBox
	seenSgpd := make(map[string]bool)
	for _, child := range stbl.Children {
		switch child.Type() {
		case "stsd", "stts", "stsc", "stsz", "stco", "co64", "ctts", "stss":
			// Rebuilt or replaced in progressive output.
		case "sgpd":
			sgpd, ok := child.(*mp4ff.SgpdBox)
			if !ok {
				return progressiveInitInfo{}, "invalid sgpd box", false
			}
			if isEncryptionGroupingType(sgpd.GroupingType) {
				continue
			}
			if !isAudioRollGroupingType(sgpd.GroupingType) {
				return progressiveInitInfo{}, "unsupported stbl sgpd grouping " + sgpd.GroupingType, false
			}
			if sgpd.Version < 1 {
				return progressiveInitInfo{}, "unsupported stbl sgpd v0", false
			}
			if seenSgpd[sgpd.GroupingType] {
				return progressiveInitInfo{}, "duplicate stbl sgpd " + sgpd.GroupingType, false
			}
			seenSgpd[sgpd.GroupingType] = true
			initSgpds = append(initSgpds, sgpd)
		case "sbgp":
			sbgp, ok := child.(*mp4ff.SbgpBox)
			if !ok {
				return progressiveInitInfo{}, "invalid sbgp box", false
			}
			if isEncryptionGroupingType(sbgp.GroupingType) {
				continue
			}
			if !isAudioRollGroupingType(sbgp.GroupingType) {
				return progressiveInitInfo{}, "unsupported stbl sbgp grouping " + sbgp.GroupingType, false
			}
			if len(sbgp.SampleCounts) > 0 {
				return progressiveInitInfo{}, "non-empty init stbl sbgp", false
			}
		default:
			return progressiveInitInfo{}, "unsupported stbl child " + child.Type(), false
		}
	}

	if len(stbl.Stsd.Children) != 1 {
		return progressiveInitInfo{}, fmt.Sprintf("stsd entry count %d != 1", len(stbl.Stsd.Children)), false
	}
	entry, ok := stbl.Stsd.Children[0].(*mp4ff.AudioSampleEntryBox)
	if !ok {
		return progressiveInitInfo{}, "non-audio sample entry", false
	}
	if audioEntryHasSinf(entry) {
		return progressiveInitInfo{}, "encrypted sample entry still carries sinf", false
	}

	info := progressiveInitInfo{
		codec:     entry.Type(),
		initSgpds: initSgpds,
	}
	switch info.codec {
	case "alac":
		params, rate, err := extractALACParamsFromAudioEntry(entry)
		if err != nil {
			return progressiveInitInfo{}, "invalid alac config: " + err.Error(), false
		}
		info.alacParams = params
		info.alacSampleRate = rate
	case "mp4a":
		if !audioEntryHasConfigAtom(entry, "esds") {
			return progressiveInitInfo{}, "mp4a sample entry missing esds", false
		}
		info.aacIsAAC, info.aacChannelConfig = aacConfigFromAudioEntry(entry)
	case "ec-3":
		if !audioEntryHasConfigAtom(entry, "dec3") {
			return progressiveInitInfo{}, "ec-3 sample entry missing dec3", false
		}
	case "ac-3":
		if !audioEntryHasConfigAtom(entry, "dac3") {
			return progressiveInitInfo{}, "ac-3 sample entry missing dac3", false
		}
	default:
		return progressiveInitInfo{}, "unsupported audio sample entry " + info.codec, false
	}

	if moov.Mvex != nil {
		for _, t := range moov.Mvex.Trexs {
			if t.TrackID == trak.Tkhd.TrackID {
				info.trex = t
				break
			}
		}
		if info.trex == nil && len(moov.Mvex.Trexs) > 0 {
			info.trex = moov.Mvex.Trexs[0]
		}
	}
	return info, "", true
}

func validateProgressiveEditList(edts *mp4ff.EdtsBox) (string, bool) {
	if edts == nil {
		return "", true
	}
	if len(edts.Elst) != 1 || edts.Elst[0] == nil {
		return fmt.Sprintf("unsupported edts elst count %d", len(edts.Elst)), false
	}
	elst := edts.Elst[0]
	if len(elst.Entries) != 1 {
		return fmt.Sprintf("unsupported elst entry count %d", len(elst.Entries)), false
	}
	e := elst.Entries[0]
	if e.MediaTime < 0 || e.MediaRateInteger != 1 || e.MediaRateFraction != 0 {
		return "unsupported non-forward or empty edit list entry", false
	}
	return "", true
}

func audioEntryHasSinf(entry *mp4ff.AudioSampleEntryBox) bool {
	if entry == nil {
		return false
	}
	if entry.Sinf != nil {
		return true
	}
	for _, child := range entry.Children {
		if child.Type() == "sinf" {
			return true
		}
		if wave, ok := child.(*mp4ff.WaveBox); ok {
			for _, nested := range wave.Children {
				if nested.Type() == "sinf" {
					return true
				}
			}
		}
	}
	return false
}

func audioEntryHasConfigAtom(entry *mp4ff.AudioSampleEntryBox, atomType string) bool {
	if entry == nil {
		return false
	}
	switch atomType {
	case "esds":
		if entry.Esds != nil {
			return true
		}
	case "dec3":
		if entry.Dec3 != nil {
			return true
		}
	case "dac3":
		if entry.Dac3 != nil {
			return true
		}
	}
	for _, child := range entry.Children {
		if child.Type() == atomType {
			return true
		}
		if wave, ok := child.(*mp4ff.WaveBox); ok {
			for _, nested := range wave.Children {
				if nested.Type() == atomType {
					return true
				}
			}
		}
	}
	return false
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

func (s *progressiveMuxSink) beginPureGoOutput() error {
	if len(s.initSgpds) > 0 {
		s.sampleGroups = make(map[string]*sampleGroupState, len(s.initSgpds))
		for _, sgpd := range s.initSgpds {
			st, err := newSampleGroupStateFromInit(sgpd)
			if err != nil {
				return s.startFFmpegFallback("init sgpd encode failed: "+err.Error(), nil)
			}
			s.sampleGroups[st.groupingType] = st
			s.sampleGroupOrder = append(s.sampleGroupOrder, st)
		}
	}

	f, err := os.OpenFile(s.outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("progressive mux: open output: %w", err)
	}
	bw := acquireMuxBufWriter(f)

	ftyp := mp4ff.NewFtyp("M4A ", 0, []string{"M4A ", "isom", "iso2"})
	if err := ftyp.Encode(bw); err != nil {
		releaseMuxBufWriter(bw)
		_ = f.Close()
		return fmt.Errorf("progressive mux: write ftyp: %w", err)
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
		releaseMuxBufWriter(bw)
		_ = f.Close()
		return fmt.Errorf("progressive mux: write mdat placeholder: %w", err)
	}

	s.outFile = f
	s.outBuf = bw
	s.outFtypSize = ftyp.Size()
	s.outMdatDataPos = s.outFtypSize + 16
	s.initRaw = nil
	s.mode = progressiveMuxPureGo
	return nil
}

func (s *progressiveMuxSink) handleMoof(moof *mp4ff.MoofBox) error {
	if len(moof.Trafs) != 1 || moof.Trafs[0].Tfhd == nil {
		return fmt.Errorf("progressive mux: unsupported moof track fragment count %d", len(moof.Trafs))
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
				cts:    smp.CompositionTimeOffset,
			})
			if curAbs >= 0 {
				curAbs += int64(smp.Size)
			}
		}
	}

	if err := s.collectFragmentSampleGroups(traf, uint64(len(s.sampleSizes)), uint64(len(s.pendingFrags))); err != nil {
		return err
	}

	s.moofOffset = s.boxStart
	s.haveMoof = true
	return nil
}

func (s *progressiveMuxSink) collectFragmentSampleGroups(traf *mp4ff.TrafBox, priorSamples, fragSamples uint64) error {
	var (
		fragSgpds map[string]*mp4ff.SgpdBox
		fragSbgps []*mp4ff.SbgpBox
	)
	for _, child := range traf.Children {
		switch b := child.(type) {
		case *mp4ff.SgpdBox:
			if isEncryptionGroupingType(b.GroupingType) {
				continue
			}
			if !isAudioRollGroupingType(b.GroupingType) {
				return fmt.Errorf("progressive mux: unsupported fragment sgpd grouping %q", b.GroupingType)
			}
			if b.Version < 1 {
				return fmt.Errorf("progressive mux: unsupported fragment sgpd v%d for %q", b.Version, b.GroupingType)
			}
			if fragSgpds == nil {
				fragSgpds = make(map[string]*mp4ff.SgpdBox, 2)
			}
			if _, dup := fragSgpds[b.GroupingType]; dup {
				return fmt.Errorf("progressive mux: duplicate fragment sgpd for %q", b.GroupingType)
			}
			fragSgpds[b.GroupingType] = b
		case *mp4ff.SbgpBox:
			if isEncryptionGroupingType(b.GroupingType) {
				continue
			}
			if !isAudioRollGroupingType(b.GroupingType) {
				return fmt.Errorf("progressive mux: unsupported fragment sbgp grouping %q", b.GroupingType)
			}
			if b.Version > 1 {
				return fmt.Errorf("progressive mux: unsupported fragment sbgp v%d for %q", b.Version, b.GroupingType)
			}
			fragSbgps = append(fragSbgps, b)
		}
	}

	seenInFrag := make(map[string]bool, len(fragSbgps))
	for _, sbgp := range fragSbgps {
		gt := sbgp.GroupingType
		if seenInFrag[gt] {
			return fmt.Errorf("progressive mux: duplicate fragment sbgp for %q", gt)
		}
		seenInFrag[gt] = true
		if len(sbgp.SampleCounts) != len(sbgp.GroupDescriptionIndices) {
			return fmt.Errorf("progressive mux: malformed fragment sbgp %q count mismatch", gt)
		}

		if s.sampleGroups == nil {
			s.sampleGroups = make(map[string]*sampleGroupState, 2)
		}
		st := s.sampleGroups[gt]
		if st == nil {
			var ver byte = 1
			var flags uint32
			if fg := fragSgpds[gt]; fg != nil {
				ver, flags = fg.Version, fg.Flags
			}
			st = newSampleGroupState(gt, ver, flags)
			s.sampleGroups[gt] = st
			s.sampleGroupOrder = append(s.sampleGroupOrder, st)
		}
		if !st.hasSbgp {
			st.hasSbgp = true
			st.sbgpVersion = sbgp.Version
			st.sbgpFlags = sbgp.Flags
			st.sbgpParam = sbgp.GroupingTypeParameter
			if priorSamples > 0 {
				st.appendRun(priorSamples, 0)
			}
		} else if st.sbgpVersion != sbgp.Version || st.sbgpFlags != sbgp.Flags || st.sbgpParam != sbgp.GroupingTypeParameter {
			return fmt.Errorf("progressive mux: inconsistent sbgp version/flags for %q", gt)
		}

		var covered uint64
		for i, cnt := range sbgp.SampleCounts {
			if cnt == 0 {
				return fmt.Errorf("progressive mux: zero sample count in sbgp %q", gt)
			}
			idx := sbgp.GroupDescriptionIndices[i]
			var mapped uint32
			switch {
			case idx == 0:
				mapped = 0
			case idx > sbgpFragmentIndexBase:
				fg := fragSgpds[gt]
				localIdx := int(idx - sbgpFragmentIndexBase - 1)
				if fg == nil || localIdx < 0 || localIdx >= len(fg.SampleGroupEntries) {
					return fmt.Errorf("progressive mux: sbgp %q references missing fragment sgpd entry %d", gt, idx-sbgpFragmentIndexBase)
				}
				var err error
				mapped, err = st.internEntry(fg.SampleGroupEntries[localIdx])
				if err != nil {
					return fmt.Errorf("progressive mux: intern fragment sgpd %q: %w", gt, err)
				}
			case idx == sbgpFragmentIndexBase:
				return fmt.Errorf("progressive mux: invalid sbgp %q group description index %d", gt, idx)
			default:
				if int(idx) > st.initEntryCount {
					return fmt.Errorf("progressive mux: sbgp %q references init sgpd entry %d of %d", gt, idx, st.initEntryCount)
				}
				mapped = idx
			}
			st.appendRun(uint64(cnt), mapped)
			covered += uint64(cnt)
		}
		if covered > fragSamples {
			return fmt.Errorf("progressive mux: sbgp %q covers %d samples, fragment has %d", gt, covered, fragSamples)
		}
		if covered < fragSamples {
			st.appendRun(fragSamples-covered, 0)
		}
	}

	if fragSamples > 0 {
		for _, st := range s.sampleGroupOrder {
			if st.hasSbgp && !seenInFrag[st.groupingType] {
				st.appendRun(fragSamples, 0)
			}
		}
	}
	return nil
}

func (s *progressiveMuxSink) beginMdat(payloadLen uint64) error {
	if !s.haveMoof {
		return errors.New("progressive mux: mdat without preceding moof")
	}
	mdatDataStart := s.boxStart + s.boxHdrLen
	var prevEnd uint64
	for i := range s.pendingFrags {
		sp := &s.pendingFrags[i]
		if sp.absOff < 0 {
			sp.relOff = prevEnd
		} else {
			if uint64(sp.absOff) < mdatDataStart {
				return fmt.Errorf("progressive mux: sample %d offset %d precedes mdat payload %d", i, sp.absOff, mdatDataStart)
			}
			sp.relOff = uint64(sp.absOff) - mdatDataStart
		}
		if sp.relOff < prevEnd {
			return fmt.Errorf("progressive mux: overlapping or out-of-order sample %d in mdat", i)
		}
		end := sp.relOff + uint64(sp.size)
		if end > payloadLen {
			return fmt.Errorf("progressive mux: sample %d end %d exceeds mdat payload %d", i, end, payloadLen)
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

func (s *progressiveMuxSink) consumeMdat(p []byte) error {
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
			if err := s.emitSample(nil, sp.dur, sp.cts); err != nil {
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
			if err := s.emitSample(s.sampleBuf, sp.dur, sp.cts); err != nil {
				return err
			}
			s.sampleBuf = s.sampleBuf[:0]
			s.sampleCursor++
		}
	}
	return nil
}

func (s *progressiveMuxSink) endMdat() error {
	for s.sampleCursor < len(s.pendingFrags) && s.pendingFrags[s.sampleCursor].size == 0 {
		sp := s.pendingFrags[s.sampleCursor]
		if err := s.emitSample(nil, sp.dur, sp.cts); err != nil {
			return err
		}
		s.sampleCursor++
	}
	if s.sampleCursor != len(s.pendingFrags) || len(s.sampleBuf) != 0 {
		return fmt.Errorf("progressive mux: truncated mdat (consumed %d/%d samples)", s.sampleCursor, len(s.pendingFrags))
	}
	s.haveMoof = false
	s.pendingFrags = s.pendingFrags[:0]
	return nil
}

func (s *progressiveMuxSink) emitSample(pkt []byte, dur uint32, cts int32) error {
	sampleNum := len(s.sampleSizes) + 1
	if sampleNum&63 == 0 && s.ctx != nil {
		if err := s.ctx.Err(); err != nil {
			return err
		}
	}
	if s.verifyInline {
		switch s.codec {
		case "alac":
			s.checkAndRepairALACPacket(pkt, sampleNum)
		case "ec-3", "ac-3":
			if s.packetErr == nil {
				if err := verifyDolbyPacket(s.codec, pkt); err != nil {
					s.packetErrSample = sampleNum
					s.packetErr = err
				}
			}
		case "mp4a":
			if s.aacIsAAC && s.packetErr == nil {
				if err := verifyAACPacket(pkt, s.aacChannelConfig); err != nil {
					s.packetErrSample = sampleNum
					s.packetErr = err
				}
			}
		}
	}
	if len(pkt) > 0 {
		if _, err := s.outBuf.Write(pkt); err != nil {
			return fmt.Errorf("progressive mux: write sample %d: %w", sampleNum, err)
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
	if cts != 0 {
		s.hasCtts = true
	}
	if n := len(s.cttsOffsets); n > 0 && s.cttsOffsets[n-1] == cts {
		s.cttsCounts[n-1]++
	} else {
		s.cttsCounts = append(s.cttsCounts, 1)
		s.cttsOffsets = append(s.cttsOffsets, cts)
	}
	s.totalDuration += uint64(dur)
	return nil
}

func (s *progressiveMuxSink) checkAndRepairALACPacket(pkt []byte, sampleNum int) {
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

func (s *progressiveMuxSink) finalizePureGo() (progressiveMuxResult, error) {
	if s.mode != progressiveMuxPureGo || s.outFile == nil {
		return progressiveMuxResult{}, errors.New("progressive mux: stream ended before init moov")
	}
	if s.state != boxStateHeader || s.hdrPos != 0 || s.haveMoof {
		return progressiveMuxResult{}, errors.New("progressive mux: stream ended mid-box or without mdat")
	}
	if len(s.sampleSizes) == 0 {
		return progressiveMuxResult{}, errors.New("progressive mux: no samples written")
	}
	if err := s.outBuf.Flush(); err != nil {
		return progressiveMuxResult{}, fmt.Errorf("progressive mux: flush mdat: %w", err)
	}

	// Patch mdat box header in place.
	if s.outMdatWritten+8 <= math.MaxUint32 {
		if _, err := s.outFile.Seek(int64(s.outFtypSize+8), io.SeekStart); err != nil {
			return progressiveMuxResult{}, fmt.Errorf("progressive mux: seek mdat header: %w", err)
		}
		var hdr [8]byte
		binary.BigEndian.PutUint32(hdr[0:4], uint32(s.outMdatWritten+8))
		copy(hdr[4:8], "mdat")
		if _, err := s.outFile.Write(hdr[:]); err != nil {
			return progressiveMuxResult{}, fmt.Errorf("progressive mux: patch mdat header: %w", err)
		}
	} else {
		if _, err := s.outFile.Seek(int64(s.outFtypSize), io.SeekStart); err != nil {
			return progressiveMuxResult{}, fmt.Errorf("progressive mux: seek extended mdat header: %w", err)
		}
		var hdr [16]byte
		binary.BigEndian.PutUint32(hdr[0:4], 1)
		copy(hdr[4:8], "mdat")
		binary.BigEndian.PutUint64(hdr[8:16], s.outMdatWritten+16)
		if _, err := s.outFile.Write(hdr[:]); err != nil {
			return progressiveMuxResult{}, fmt.Errorf("progressive mux: patch extended mdat header: %w", err)
		}
	}

	if _, err := s.outFile.Seek(0, io.SeekEnd); err != nil {
		return progressiveMuxResult{}, fmt.Errorf("progressive mux: seek moov tail: %w", err)
	}

	moov, err := s.buildProgressiveMoov()
	if err != nil {
		return progressiveMuxResult{}, err
	}
	s.outBuf.Reset(s.outFile)
	if err := moov.Encode(s.outBuf); err != nil {
		return progressiveMuxResult{}, fmt.Errorf("progressive mux: write moov: %w", err)
	}
	if err := s.outBuf.Flush(); err != nil {
		return progressiveMuxResult{}, fmt.Errorf("progressive mux: flush moov: %w", err)
	}
	releaseMuxBufWriter(s.outBuf)
	s.outBuf = nil
	err = s.outFile.Close()
	s.outFile = nil
	s.closed = true
	if err != nil {
		return progressiveMuxResult{}, fmt.Errorf("progressive mux: close output: %w", err)
	}

	var check inlineAudioCheck
	if s.verifyInline {
		switch s.codec {
		case "alac":
			check.codec = s.codec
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
		case "ec-3", "ac-3":
			check.codec = s.codec
			check.verified = true
			check.sampleCount = len(s.sampleSizes)
			if s.packetErr != nil {
				check.err = fmt.Errorf("mp4: %s packet %d of %d: %w", s.codec, s.packetErrSample, len(s.sampleSizes), s.packetErr)
			}
		case "mp4a":
			if s.aacIsAAC {
				check.codec = s.codec
				check.verified = true
				check.sampleCount = len(s.sampleSizes)
				if s.packetErr != nil {
					check.err = fmt.Errorf("mp4: mp4a packet %d of %d: %w", s.packetErrSample, len(s.sampleSizes), s.packetErr)
				}
			}
		}
	}
	return progressiveMuxResult{usedPureGo: true, codec: s.codec, check: check}, nil
}

func (s *progressiveMuxSink) buildProgressiveMoov() (*mp4ff.MoovBox, error) {
	inMoov := s.initMoov
	inTrak := inMoov.Traks[0]
	inMdhd := inTrak.Mdia.Mdhd
	inMvhd := inMoov.Mvhd
	inTkhd := inTrak.Tkhd

	movieTimescale := inMvhd.Timescale
	if movieTimescale == 0 {
		movieTimescale = inMdhd.Timescale
	}
	// When a fragmented init carries a zero-duration priming placeholder
	// (segment_duration=0, media_time=priming), a coarse movie timescale such
	// as 1000 Hz would quantize elst.segment_duration to whole milliseconds and
	// drop/pad trailing samples in gapless players. Adopting mdhd.Timescale
	// (matching ffmpeg's progressive audio M4A muxer) keeps presentation
	// duration exact to the single audio sample.
	if inTrak.Edts != nil && inTrak.Edts.Elst[0].Entries[0].SegmentDuration == 0 {
		movieTimescale = inMdhd.Timescale
	}

	movieDuration := mulDivRound(s.totalDuration, uint64(movieTimescale), uint64(inMdhd.Timescale))
	var outEdts *mp4ff.EdtsBox
	if inTrak.Edts != nil {
		inElst := inTrak.Edts.Elst[0]
		entry := inElst.Entries[0]
		if entry.SegmentDuration == 0 {
			mediaTime := uint64(entry.MediaTime)
			if mediaTime >= s.totalDuration {
				return nil, fmt.Errorf("progressive mux: edit list media_time %d >= media duration %d", mediaTime, s.totalDuration)
			}
			presentationMedia := s.totalDuration - mediaTime
			segDur := mulDivRound(presentationMedia, uint64(movieTimescale), uint64(inMdhd.Timescale))
			if segDur == 0 {
				return nil, errors.New("progressive mux: edit list presentation duration rounds to zero")
			}
			entry.SegmentDuration = segDur
		}
		movieDuration = entry.SegmentDuration
		elst := &mp4ff.ElstBox{
			Flags:   inElst.Flags,
			Entries: []mp4ff.ElstEntry{entry},
		}
		if entry.SegmentDuration > math.MaxUint32 || entry.MediaTime > math.MaxInt32 || entry.MediaTime < math.MinInt32 {
			elst.Version = 1
		} else {
			elst.Version = 0
		}
		outEdts = &mp4ff.EdtsBox{}
		outEdts.AddChild(elst)
	}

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
				return nil, fmt.Errorf("progressive mux: build stsc: %w", err)
			}
			prevPerChunk = cnt
		}
	}

	stsz := &mp4ff.StszBox{
		SampleNumber: uint32(len(s.sampleSizes)),
		SampleSize:   s.sampleSizes,
	}

	stsd := inTrak.Mdia.Minf.Stbl.Stsd
	if s.codec == "alac" {
		if entry, ok := stsd.Children[0].(*mp4ff.AudioSampleEntryBox); ok {
			normalizeALACSampleEntry(entry, s.alacParams.SampleSize, s.alacSampleRate)
		}
	}
	stbl := mp4ff.NewStblBox()
	stbl.AddChild(stsd)
	stbl.AddChild(stts)
	if s.hasCtts {
		ctts := &mp4ff.CttsBox{Version: 1}
		if err := ctts.AddSampleCountsAndOffset(s.cttsCounts, s.cttsOffsets); err != nil {
			return nil, fmt.Errorf("progressive mux: build ctts: %w", err)
		}
		stbl.AddChild(ctts)
	}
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

	for _, sg := range s.sampleGroupOrder {
		if sgpd := sg.buildSgpd(); sgpd != nil {
			stbl.AddChild(sgpd)
		}
		if sbgp := sg.buildSbgp(); sbgp != nil {
			stbl.AddChild(sbgp)
		}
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
	if outEdts != nil {
		trak.AddChild(outEdts)
	}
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

func (s *progressiveMuxSink) startFFmpegFallback(reason string, extra []byte) error {
	s.fallbackReason = reason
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
		if reason != "" {
			return fmt.Errorf("progressive mux fallback (%s): start ffmpeg: %w", reason, err)
		}
		return fmt.Errorf("start streamed flatten: %w", err)
	}
	s.cmd = cmd
	s.stdin = stdin
	s.mode = progressiveMuxFFmpeg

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

func (s *progressiveMuxSink) finishFFmpeg(produceErr error, afterInput func()) error {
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

func (s *progressiveMuxSink) abort() {
	if s.closed {
		return
	}
	if s.outBuf != nil {
		releaseMuxBufWriter(s.outBuf)
		s.outBuf = nil
	}
	if s.outFile != nil {
		_ = s.outFile.Close()
		s.outFile = nil
	}
	if s.mode == progressiveMuxFFmpeg && s.cmd != nil {
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		_ = s.cmd.Wait()
	}
	s.closed = true
}
