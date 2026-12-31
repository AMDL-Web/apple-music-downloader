package flacenc

import (
	"fmt"
	"math/bits"
)

type subframeKind uint8

const (
	subframeConstant subframeKind = iota
	subframeVerbatim
	subframeFixed
	subframeLPC
)

type subframePlan struct {
	kind       subframeKind
	order      int
	wasted     int
	estBits    int
	estPO      int
	qcoeff     [maxLPCOrder]int32
	shift      int
	cand       int
	plannedLPC bool
}

type channelScan struct {
	allEqual bool
	wasted   int
	effBps   int
	hdrBits  int
	fixedOrd int
	fixedRes int // estimated residual bits for best fixed order
	fixedTot int // total estimated subframe bits for best fixed order
	verbTot  int // total subframe bits for verbatim
}

type candBuf struct {
	res []int32
}

func (c *candBuf) ensureRes(n int) []int32 {
	if cap(c.res) < n {
		c.res = make([]int32, n)
	}
	return c.res[:n]
}

// FrameEncoder encodes planar int32 PCM blocks into RFC 9639 FLAC frames with
// caller-specified frame numbers, reusing all internal scratch buffers across
// both full 4096-sample blocks and arbitrary short tail blocks (1..4095).
//
// A FrameEncoder is not safe for concurrent use by multiple goroutines; use one
// encoder per worker.
type FrameEncoder struct {
	cfg    Config
	params levelParams

	bw bitWriter

	// Stereo decorrelation buffers (allocated only when Channels == 2 && stereo != independent).
	mid  []int32
	side []int32

	// Shifted samples buffer (for non-zero wasted bits).
	shifted []int32

	// Candidate residual buffers: slots 0..3 correspond to L, R, M, S (mono/multi uses slot 0).
	cand [4]candBuf

	// Apodization windows: cached default 4096 window + reusable short-tail window.
	defaultWindow []float64
	tailWindow    []float64
	tailWindowLen int

	lpc  lpcScratch
	rice riceScratch
}

// NewFrameEncoder validates cfg and allocates a reusable planar FrameEncoder.
func NewFrameEncoder(cfg Config) (*FrameEncoder, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if cfg.CompressionLevel < 0 {
		cfg.CompressionLevel = 0
	} else if cfg.CompressionLevel > 8 {
		cfg.CompressionLevel = 8
	}
	p := paramsForLevel(cfg.CompressionLevel)

	e := &FrameEncoder{
		cfg:    cfg,
		params: p,
	}
	if cfg.Channels == 2 && p.stereo != stereoIndependent {
		e.mid = make([]int32, DefaultBlockSize)
		e.side = make([]int32, DefaultBlockSize)
	}
	if p.maxLPCOrder > 0 {
		e.defaultWindow = make([]float64, DefaultBlockSize)
		tukeyWindowInto(e.defaultWindow, 0.5)
		e.lpc = newLPCScratch(DefaultBlockSize, p.maxLPCOrder)
	}
	return e, nil
}

// Config returns the normalized configuration this encoder was constructed with.
func (e *FrameEncoder) Config() Config {
	return e.cfg
}

func (e *FrameEncoder) ensureStereo(n int) (mid, side []int32) {
	if cap(e.mid) < n {
		e.mid = make([]int32, n)
	}
	if cap(e.side) < n {
		e.side = make([]int32, n)
	}
	return e.mid[:n], e.side[:n]
}

func (e *FrameEncoder) ensureShifted(n int) []int32 {
	if cap(e.shifted) < n {
		e.shifted = make([]int32, n)
	}
	return e.shifted[:n]
}

func (e *FrameEncoder) windowFor(n int) []float64 {
	if e.params.maxLPCOrder == 0 {
		return nil
	}
	if n == len(e.defaultWindow) {
		return e.defaultWindow
	}
	if e.tailWindowLen != n {
		if cap(e.tailWindow) < n {
			e.tailWindow = make([]float64, n)
		}
		e.tailWindow = e.tailWindow[:n]
		tukeyWindowInto(e.tailWindow, 0.5)
		e.tailWindowLen = n
	}
	return e.tailWindow[:n]
}

func frameByteBound(nch, bs, bps int) int {
	totalBits := nch*bs*(bps+1) + nch*16 + 160 + 24
	return (totalBits + 7) / 8
}

// EncodePlanar encodes one block of n samples (1 <= n <= 65535) from planar
// int32 channel slices (already in RFC 9639 channel order) with the given
// frameNum, appending the complete FLAC frame (header + subframes + padding +
// CRC-16) to dst and returning the extended slice.
func (e *FrameEncoder) EncodePlanar(chans [][]int32, n int, frameNum uint64, dst []byte) ([]byte, error) {
	if n <= 0 || n > 65535 {
		return nil, fmt.Errorf("flacenc: invalid block size %d (want 1..65535)", n)
	}
	if frameNum > 0x7fffffff {
		return nil, fmt.Errorf("flacenc: invalid fixed-block frame number %d (want 0..0x7fffffff)", frameNum)
	}
	if len(chans) < e.cfg.Channels {
		return nil, fmt.Errorf("flacenc: got %d channels, want %d", len(chans), e.cfg.Channels)
	}
	for ch := range e.cfg.Channels {
		if len(chans[ch]) < n {
			return nil, fmt.Errorf("flacenc: channel %d has %d samples, want at least %d", ch, len(chans[ch]), n)
		}
	}

	frameStart := len(dst)
	e.bw.init(dst, frameByteBound(e.cfg.Channels, n, e.cfg.BitDepth))

	if e.cfg.Channels == 2 && e.params.stereo != stereoIndependent {
		e.encodeStereo(chans[0][:n], chans[1][:n], n, frameNum)
	} else {
		e.encodeIndependent(chans[:e.cfg.Channels], n, frameNum)
	}

	e.bw.alignByte()
	crc16 := Checksum16(e.bw.buf[frameStart:])
	out := append(e.bw.buf, byte(crc16>>8), byte(crc16))
	e.bw.buf = nil
	return out, nil
}

func (e *FrameEncoder) encodeIndependent(chans [][]int32, n int, frameNum uint64) {
	bps := e.cfg.BitDepth
	window := e.windowFor(n)
	writeFrameHeader(&e.bw, n, e.cfg.Channels-1, e.cfg.SampleRate, bps, frameNum)
	for c := range e.cfg.Channels {
		s := chans[c][:n]
		allEq, orAll := scanChannel(s)
		scan := e.prescanChannel(s, bps, allEq, orAll)
		plan := e.planChannel(0, s, bps, scan, window)
		e.writeSubframe(s, bps, &plan)
	}
}

func (e *FrameEncoder) encodeStereo(l, r []int32, n int, frameNum uint64) {
	bps := e.cfg.BitDepth
	mid, side := e.ensureStereo(n)
	orL, orR, orM, orS, eqL, eqR, eqM, eqS := stereoDecorrelateAndScan(mid, side, l, r)

	scanL := e.prescanChannel(l, bps, eqL, orL)
	scanR := e.prescanChannel(r, bps, eqR, orR)
	scanM := e.prescanChannel(mid, bps, eqM, orM)
	scanS := e.prescanChannel(side, bps+1, eqS, orS)

	window := e.windowFor(n)

	// Fast path for identical channels (true mono in stereo container):
	// side is constant 0 (~33 bits), so left-side (L == M == R) is trivially optimal
	// and we only need to run LPC on one channel instead of four.
	if eqS && side[0] == 0 {
		planL := e.planChannel(0, l, bps, scanL, window)
		planS := subframePlan{kind: subframeConstant, estBits: 1 + 6 + 1 + bps + 1, cand: 3}
		writeFrameHeader(&e.bw, n, chAssignLeftSide, e.cfg.SampleRate, bps, frameNum)
		e.writeSubframe(l, bps, &planL)
		e.writeSubframe(side, bps+1, &planS)
		return
	}

	// Determine which channels actually need full planning (including LPC).
	// When pruneStereo is enabled (levels 3..6), skip planning channels that
	// cannot plausibly participate in any winning stereo assignment based on
	// fixed-predictor bit estimates (leaving a conservative safety margin).
	needL, needR, needM, needS := true, true, true, true
	if e.params.stereo == stereoAdaptive {
		// Adaptive mode only compares independent (L+R) vs mid-side (M+S).
		// Left-side and right-side are never selected.
		if e.params.pruneStereo && n >= 256 {
			indepEst := min(scanL.fixedTot, scanL.verbTot) + min(scanR.fixedTot, scanR.verbTot)
			msEst := min(scanM.fixedTot, scanM.verbTot) + min(scanS.fixedTot, scanS.verbTot)
			margin := min(indepEst, msEst) / 10 // 10% safety margin
			if msEst+margin < indepEst {
				needL, needR = false, false
			} else if indepEst+margin < msEst {
				needM, needS = false, false
			}
		}
	} else if e.params.pruneStereo && n >= 256 {
		estL := min(scanL.fixedTot, scanL.verbTot)
		estR := min(scanR.fixedTot, scanR.verbTot)
		estM := min(scanM.fixedTot, scanM.verbTot)
		estS := min(scanS.fixedTot, scanS.verbTot)

		indepEst := estL + estR
		lsEst := estL + estS
		rsEst := estS + estR
		msEst := estM + estS
		bestEst := min(indepEst, lsEst, rsEst, msEst)
		// Only prune a channel if EVERY stereo pair containing it exceeds bestEst
		// by more than 8%. This preserves compression within <= 0.1-0.2% while
		// cutting redundant LPC analysis on strongly correlated or uncorrelated frames.
		thresh := bestEst + bestEst/12 // ~8.3% margin
		needL = indepEst <= thresh || lsEst <= thresh
		needR = indepEst <= thresh || rsEst <= thresh
		needM = msEst <= thresh
		needS = lsEst <= thresh || rsEst <= thresh || msEst <= thresh
	}

	const infBits = int(^uint(0) >> 2)
	planL := subframePlan{estBits: infBits}
	planR := subframePlan{estBits: infBits}
	planM := subframePlan{estBits: infBits}
	planS := subframePlan{estBits: infBits}

	if needL {
		planL = e.planChannel(0, l, bps, scanL, window)
	}
	if needR {
		planR = e.planChannel(1, r, bps, scanR, window)
	}
	if needM {
		planM = e.planChannel(2, mid, bps, scanM, window)
	}
	if needS {
		planS = e.planChannel(3, side, bps+1, scanS, window)
	}

	chAssign := chAssignIndep2
	minCost := infBits
	if needL && needR {
		minCost = planL.estBits + planR.estBits
	}
	if e.params.stereo == stereoAdaptive {
		if needM && needS {
			if ms := planM.estBits + planS.estBits; ms < minCost {
				chAssign = chAssignMidSide
			}
		}
	} else {
		if needL && needS {
			if ls := planL.estBits + planS.estBits; ls < minCost {
				minCost, chAssign = ls, chAssignLeftSide
			}
		}
		if needR && needS {
			if rs := planS.estBits + planR.estBits; rs < minCost {
				minCost, chAssign = rs, chAssignRightSide
			}
		}
		if needM && needS {
			if ms := planM.estBits + planS.estBits; ms < minCost {
				chAssign = chAssignMidSide
			}
		}
	}

	writeFrameHeader(&e.bw, n, chAssign, e.cfg.SampleRate, bps, frameNum)
	switch chAssign {
	case chAssignLeftSide:
		e.writeSubframe(l, bps, &planL)
		e.writeSubframe(side, bps+1, &planS)
	case chAssignRightSide:
		e.writeSubframe(side, bps+1, &planS)
		e.writeSubframe(r, bps, &planR)
	case chAssignMidSide:
		e.writeSubframe(mid, bps, &planM)
		e.writeSubframe(side, bps+1, &planS)
	default:
		e.writeSubframe(l, bps, &planL)
		e.writeSubframe(r, bps, &planR)
	}
}

func (e *FrameEncoder) prescanChannel(s []int32, bps int, allEq bool, orAll int32) channelScan {
	if allEq {
		constBits := 1 + 6 + 1 + bps
		return channelScan{
			allEqual: true,
			effBps:   bps,
			hdrBits:  8,
			fixedTot: constBits,
			verbTot:  constBits,
		}
	}
	wasted := 0
	if orAll != 0 {
		wasted = bits.TrailingZeros32(uint32(orAll))
		if wasted >= bps {
			wasted = bps - 1
		}
	}
	eff := bps - wasted
	hdrBits := 8
	if wasted > 0 {
		hdrBits += wasted
	}
	verbTot := hdrBits + len(s)*eff

	// Fixed-order abs-sums on original samples (shifted by wasted bits if any:
	// since all samples share `wasted` trailing zeros, |r_o(s>>w)| == |r_o(s)| >> w!).
	maxOrder := min(4, len(s)-1)
	var sums [5]uint64
	fixedAbsSums(s, &sums)

	bestOrd, bestRes := 0, int(^uint(0)>>1)
	for o := 0; o <= maxOrder; o++ {
		sum := sums[o]
		if wasted > 0 {
			sum >>= uint(wasted)
		}
		b := estimateRiceBits(sum<<1, len(s)-o)
		if b < bestRes {
			bestRes, bestOrd = b, o
		}
	}
	return channelScan{
		wasted:   wasted,
		effBps:   eff,
		hdrBits:  hdrBits,
		fixedOrd: bestOrd,
		fixedRes: bestRes,
		fixedTot: hdrBits + bestOrd*eff + bestRes,
		verbTot:  verbTot,
	}
}

func (e *FrameEncoder) planChannel(idx int, s []int32, bps int, scan channelScan, window []float64) subframePlan {
	if scan.allEqual {
		return subframePlan{kind: subframeConstant, estBits: 1 + 6 + 1 + bps, cand: idx}
	}
	n := len(s)
	eff := scan.effBps
	hdrBits := scan.hdrBits

	shifted := s
	if scan.wasted > 0 {
		shifted = e.ensureShifted(n)
		w := uint(scan.wasted)
		for i, v := range s {
			shifted[i] = v >> w
		}
	}

	best := subframePlan{kind: subframeVerbatim, wasted: scan.wasted, estBits: scan.verbTot, cand: idx}
	if scan.fixedTot < best.estBits {
		best = subframePlan{
			kind:    subframeFixed,
			order:   scan.fixedOrd,
			wasted:  scan.wasted,
			estBits: scan.fixedTot,
			cand:    idx,
		}
	}

	if e.params.maxLPCOrder > 0 && window != nil && n > 1 {
		var qc [maxLPCOrder]int32
		if lOrder, sh, ok := analyzeLPC(shifted, window, e.params.maxLPCOrder, e.params.lpcPrecision, eff, &e.lpc, qc[:]); ok {
			res := e.cand[idx].ensureRes(n - lOrder)
			lpcResidualEncode(res, shifted, qc[:lOrder], sh)
			estPO, lResBits := planRiceFast(res, n, lOrder, e.params.maxPartitionOrder, &e.rice)
			lpcBits := hdrBits + lOrder*eff + 4 + 5 + lOrder*e.params.lpcPrecision + lResBits
			if lpcBits < best.estBits {
				best = subframePlan{
					kind:       subframeLPC,
					order:      lOrder,
					wasted:     scan.wasted,
					estBits:    lpcBits,
					estPO:      estPO,
					qcoeff:     qc,
					shift:      sh,
					cand:       idx,
					plannedLPC: true,
				}
			}
		}
	}

	if best.kind == subframeFixed {
		res := e.cand[idx].ensureRes(n - best.order)
		computeFixedResiduals(res, shifted, best.order)
		estPO, fResBits := planRiceFast(res, n, best.order, e.params.maxPartitionOrder, &e.rice)
		best.estPO = estPO
		best.estBits = hdrBits + best.order*eff + fResBits
		if scan.verbTot <= best.estBits {
			best = subframePlan{kind: subframeVerbatim, wasted: scan.wasted, estBits: scan.verbTot, cand: idx}
		}
	}

	return best
}

func (e *FrameEncoder) writeSubframe(s []int32, bps int, plan *subframePlan) {
	bw := &e.bw
	switch plan.kind {
	case subframeConstant:
		writeSubframeHeaderBits(bw, 0, 0)
		bw.writeSignedBits(int64(s[0]), uint(bps))
		return
	case subframeVerbatim:
		writeSubframeHeaderBits(bw, 1, plan.wasted)
		eff := uint(bps - plan.wasted)
		w := uint(plan.wasted)
		for _, v := range s {
			bw.writeSignedBits(int64(v>>w), eff)
		}
		return
	}

	n := len(s)
	order := plan.order
	eff := uint(bps - plan.wasted)
	w := uint(plan.wasted)
	res := e.cand[plan.cand].res[:n-order]

	probeNeighbors := e.cfg.CompressionLevel >= 7
	_, plans, paramBits, exactResBits := refineRicePlan(
		res, n, order, plan.estPO, e.params.maxPartitionOrder, probeNeighbors, &e.rice,
	)

	// Final safety check: if exact Rice bits somehow exceed verbatim, emit verbatim.
	hdrBits := 8
	if plan.wasted > 0 {
		hdrBits += plan.wasted
	}
	verbBits := hdrBits + n*int(eff)
	extraHdr := order * int(eff)
	if plan.kind == subframeLPC {
		extraHdr += 4 + 5 + order*e.params.lpcPrecision
	}
	if hdrBits+extraHdr+exactResBits >= verbBits {
		writeSubframeHeaderBits(bw, 1, plan.wasted)
		for _, v := range s {
			bw.writeSignedBits(int64(v>>w), eff)
		}
		return
	}

	if plan.kind == subframeLPC {
		writeSubframeHeaderBits(bw, 31+order, plan.wasted)
		for i := range order {
			bw.writeSignedBits(int64(s[i]>>w), eff)
		}
		bw.writeBits(uint64(e.params.lpcPrecision-1), 4)
		bw.writeSignedBits(int64(plan.shift), 5)
		prec := uint(e.params.lpcPrecision)
		for i := range order {
			bw.writeSignedBits(int64(plan.qcoeff[i]), prec)
		}
	} else {
		writeSubframeHeaderBits(bw, 8+order, plan.wasted)
		for i := range order {
			bw.writeSignedBits(int64(s[i]>>w), eff)
		}
	}
	writeRicePlanned(bw, res, n, order, plans, paramBits)
}

func writeSubframeHeaderBits(bw *bitWriter, typeCode, wasted int) {
	// 1-bit 0 pad (MSB) + 6-bit typeCode + 1-bit wasted flag = 8 bits!
	if wasted == 0 {
		bw.writeBits(uint64(typeCode&0x3F)<<1, 8)
		return
	}
	bw.writeBits((uint64(typeCode&0x3F)<<1)|1, 8)
	bw.writeUnary(uint64(wasted - 1))
}
