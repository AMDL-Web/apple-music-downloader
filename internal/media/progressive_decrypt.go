package media

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"amdl/internal/domain"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

const (
	maxDirectFragmentMdatBytes = uint64(maxInMemoryMediaBytes)
	alacMinPacketsPerWorker    = 6
	dolbyMinPacketsPerWorker   = 32
	aacMinPacketsPerWorker     = 64
	fastDecryptParallelBytes   = 1 << 20
)

// activeDirectCompute tracks goroutines actively executing fragment CPU
// decrypt+verify work (not I/O-waiting streams) so concurrent streams share
// CPU cores without oversubscription or stalling behind I/O-blocked tracks.
var activeDirectCompute atomic.Int32

// writeDirectChunked writes p through bw in progressiveMuxWriteBufSize chunks
// so large contiguous fragments (e.g. 1.7-3.5 MiB Hi-Res ALAC) stay aligned
// with 256 KiB buffered writes rather than issuing multi-megabyte burst writes
// that contend with concurrent checkpoint fsyncs on slow Btrfs/HDD/NTFS disks.
func writeDirectChunked(bw *bufio.Writer, p []byte) error {
	for len(p) > 0 {
		step := min(len(p), progressiveMuxWriteBufSize)
		if _, err := bw.Write(p[:step]); err != nil {
			return err
		}
		p = p[step:]
	}
	return nil
}

type decryptToFlatOptions struct {
	verifyInline         bool
	skipALACRepair       bool
	concealALACEscape    bool
	forceCo64            bool
	headReserve          uint64
	headReserveHint      *headReserveHint
	disableHeadReserve   bool
	outputFLAC           bool
	flacCompressionLevel int
	workers              int
	onProgress           func(consumed uint64)
	afterInput           func()
}

type fragmentVerifyResult struct {
	parseErrSample         int
	unterminated           int
	firstUnterminated      int
	repairedPackets        int
	damagedEscapeFrames    int
	invisibleDamagedFrames int
	damagedFrameIndices    []int
	damagedLocalIndices    []int
	packetErrSample        int
	packetErr              error
	decryptErr             error
}

// decryptToFlatAudioFile streams an encrypted fragmented MP4 through
// amcore-go/mp4.DecryptFragments, fusing in-place sample decryption with
// adaptive multi-core inline bitstream verification while sample bytes stay
// hot in L1/L2 cache, and writes a progressive M4A directly to outPath without
// intermediate fMP4 re-encoding or external tools.
func (p *MP4Processor) decryptToFlatAudioFile(
	ctx context.Context,
	r io.Reader,
	outPath string,
	keyOf ammp4.KeySource,
	opts decryptToFlatOptions,
) (progressiveMuxResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if keyOf == nil {
		return progressiveMuxResult{}, errors.New("mp4: nil KeySource")
	}

	sink := &progressiveMuxSink{
		outPath:              outPath,
		verifyInline:         opts.verifyInline,
		skipALACRepair:       opts.skipALACRepair,
		concealALACEscape:    opts.concealALACEscape,
		forceCo64:            opts.forceCo64,
		headReserve:          opts.headReserve,
		headReserveHint:      opts.headReserveHint,
		disableHeadReserve:   opts.disableHeadReserve,
		outputFLAC:           opts.outputFLAC,
		flacCompressionLevel: opts.flacCompressionLevel,
	}
	defer sink.abort()

	streamErr := ammp4.DecryptFragments(ctx, r, keyOf, ammp4.FragmentOptions{
		MaxMdatBytes: maxDirectFragmentMdatBytes,
		Workers:      opts.workers,
		OnInit: func(initSeg *mp4ff.InitSegment, _ ammp4.InitEncryption) (ammp4.InitDecision, error) {
			if err := sink.initDirect(initSeg); err != nil {
				return ammp4.InitDecision{}, err
			}
			return ammp4.InitDecision{Check: sink.plausibilityCheck}, nil
		},
		OnFragment: func(fragCtx context.Context, frag *ammp4.FragmentInput) error {
			return sink.consumeDirectFragment(fragCtx, frag, opts.workers)
		},
		OnProgress: opts.onProgress,
	})

	if streamErr != nil {
		return progressiveMuxResult{}, streamErr
	}
	if opts.afterInput != nil {
		opts.afterInput()
	}
	res, err := sink.finalizePureGo()
	if err != nil {
		return progressiveMuxResult{}, err
	}
	return res, nil
}

func (s *progressiveMuxSink) initDirect(initSeg *mp4ff.InitSegment) error {
	for _, child := range initSeg.Children {
		switch child.Type() {
		case "ftyp", "moov", "free", "skip", "wide":
		default:
			return fmt.Errorf("progressive mux: unexpected box %s before moov", child.Type())
		}
	}
	s.initMoov = initSeg.Moov
	info, reason, eligible := inspectProgressiveAudioInit(initSeg.Ftyp, s.initMoov)
	if !eligible {
		return fmt.Errorf("progressive mux: %s", reason)
	}
	s.codec = info.codec
	s.alacParams = info.alacParams
	s.alacSampleRate = info.alacSampleRate
	s.aacIsAAC = info.aacIsAAC
	s.aacChannelConfig = info.aacChannelConfig
	s.initSgpds = info.initSgpds
	return s.beginPureGoOutput()
}

func (s *progressiveMuxSink) consumeDirectFragment(
	ctx context.Context,
	frag *ammp4.FragmentInput,
	requestedWorkers int,
) error {
	samples := frag.Samples
	metas := frag.Metas
	n := len(samples)
	priorSamples := uint64(s.sampleCount)
	if s.pendingEscape != nil {
		priorSamples++
	}
	if s.flacWriter == nil {
		if err := s.collectFragmentSampleGroups(frag.Traf, priorSamples, uint64(n)); err != nil {
			return err
		}
	}
	if n == 0 {
		return nil
	}

	s.damagedLocalIndices = s.damagedLocalIndices[:0]
	// Decrypt (for indices >= frag.DecryptFrom) and/or run inline bitstream
	// verification while sample bytes remain hot in CPU cache.
	if frag.DecryptFrom < n || s.verifyInline {
		if err := s.processFragmentSamples(
			ctx, samples, int(priorSamples)+1, frag.TotalSampleBytes,
			frag.Decrypter, frag.Encs, frag.DecryptFrom, requestedWorkers,
		); err != nil {
			return err
		}
	}

	// Conceal any damaged escape sample held over from the previous fragment now
	// that samples[0] is decrypted and available as right-side lookahead.
	if s.pendingEscape != nil {
		if err := s.flushPendingEscape(samples[0]); err != nil {
			return err
		}
	}

	// Conceal damaged escape frames within this fragment after all samples in
	// the fragment are decrypted; if the very last sample is a damaged escape
	// frame, hold it until the next fragment (or EOF) supplies lookahead.
	deferLast := false
	if s.concealALACEscape && s.codec == "alac" && len(s.damagedLocalIndices) > 0 {
		for _, localIdx := range s.damagedLocalIndices {
			sampleNum := int(priorSamples) + localIdx + 1
			if localIdx == n-1 {
				st := ammp4.InspectALACPacket(samples[localIdx], s.alacParams)
				s.pendingEscape = &pendingEscapeSample{
					pkt:       append([]byte(nil), samples[localIdx]...),
					meta:      metas[localIdx],
					sampleNum: sampleNum,
					bodyEnd:   st.BodyEndBit,
				}
				deferLast = true
				continue
			}
			s.concealOrPatchALACPacket(samples[localIdx], samples[localIdx+1], sampleNum, -1)
		}
	}

	writeCount := n
	if deferLast {
		writeCount = n - 1
	}
	if writeCount == 0 {
		return nil
	}

	if s.flacWriter != nil {
		if err := s.flacWriter.WriteALACPackets(ctx, samples[:writeCount], s.sampleCount, requestedWorkers); err != nil {
			return fmt.Errorf("progressive flac: %w", err)
		}
		s.sampleCount += writeCount
		return nil
	}

	// Record chunk metadata and write decrypted (and possibly repaired) payload.
	s.chunkOffsets = append(s.chunkOffsets, s.outMdatDataPos+s.outMdatWritten)
	s.chunkSampleCnts = append(s.chunkSampleCnts, uint32(writeCount))

	if frag.Contiguous {
		contigEnd := frag.ContigEnd
		if deferLast {
			contigEnd -= uint64(len(samples[n-1]))
		}
		if contigEnd > frag.ContigStart {
			if err := writeDirectChunked(s.outBuf, frag.MdatPayload[frag.ContigStart:contigEnd]); err != nil {
				return fmt.Errorf("progressive mux: write fragment samples: %w", err)
			}
		}
	} else {
		for i := range writeCount {
			pkt := samples[i]
			if len(pkt) > 0 {
				if err := writeDirectChunked(s.outBuf, pkt); err != nil {
					return fmt.Errorf("progressive mux: write sample %d: %w", int(priorSamples)+i+1, err)
				}
			}
		}
	}

	s.sampleSizes = slices.Grow(s.sampleSizes, writeCount)
	var written uint64
	var totalDur uint64
	for i := range writeCount {
		sz := uint32(len(samples[i]))
		written += uint64(sz)
		s.sampleSizes = append(s.sampleSizes, sz)
		s.recordSampleTiming(metas[i])
		totalDur += uint64(metas[i].Duration)
	}
	s.sampleCount += writeCount
	s.outMdatWritten += written
	s.totalDuration += totalDur
	return nil
}

func (s *progressiveMuxSink) recordSampleTiming(meta ammp4.SampleMeta) {
	dur := meta.Duration
	if l := len(s.sttsDeltas); l > 0 && s.sttsDeltas[l-1] == dur {
		s.sttsCounts[l-1]++
	} else {
		s.sttsCounts = append(s.sttsCounts, 1)
		s.sttsDeltas = append(s.sttsDeltas, dur)
	}
	cts := meta.CompositionTimeOffset
	if cts != 0 {
		s.hasCtts = true
	}
	if l := len(s.cttsOffsets); l > 0 && s.cttsOffsets[l-1] == cts {
		s.cttsCounts[l-1]++
	} else {
		s.cttsCounts = append(s.cttsCounts, 1)
		s.cttsOffsets = append(s.cttsOffsets, cts)
	}
}

func (s *progressiveMuxSink) concealOrPatchALACPacket(pkt, nextPkt []byte, sampleNum, bodyEndHint int) {
	if ammp4.ConcealALACEscapePacket(pkt, nextPkt, s.alacParams) {
		s.concealedEscapeFrames++
		s.repairedPackets++
	} else {
		bodyEnd := bodyEndHint
		if bodyEnd < 0 {
			bodyEnd = ammp4.InspectALACPacket(pkt, s.alacParams).BodyEndBit
		}
		if bodyEnd >= 0 && ammp4.PatchALACPacketTerminator(pkt, bodyEnd) {
			s.repairedPackets++
		}
	}
	st := ammp4.InspectALACPacket(pkt, s.alacParams)
	if !st.CleanTerminator() {
		if s.firstUnterminated == 0 || sampleNum < s.firstUnterminated {
			s.firstUnterminated = sampleNum
		}
		s.unterminated++
	}
}

func (s *progressiveMuxSink) flushPendingEscape(nextPkt []byte) error {
	pe := s.pendingEscape
	s.pendingEscape = nil
	if pe == nil {
		return nil
	}
	s.concealOrPatchALACPacket(pe.pkt, nextPkt, pe.sampleNum, pe.bodyEnd)

	if s.flacWriter != nil {
		if len(pe.pkt) > 0 {
			if err := s.flacWriter.WriteALACPackets(context.Background(), [][]byte{pe.pkt}, pe.sampleNum-1, 1); err != nil {
				return fmt.Errorf("progressive flac: encode concealed sample %d: %w", pe.sampleNum, err)
			}
		}
		s.sampleCount++
		return nil
	}

	s.chunkOffsets = append(s.chunkOffsets, s.outMdatDataPos+s.outMdatWritten)
	s.chunkSampleCnts = append(s.chunkSampleCnts, 1)
	if len(pe.pkt) > 0 {
		if err := writeDirectChunked(s.outBuf, pe.pkt); err != nil {
			return fmt.Errorf("progressive mux: write concealed sample %d: %w", pe.sampleNum, err)
		}
	}
	sz := uint32(len(pe.pkt))
	s.sampleSizes = append(s.sampleSizes, sz)
	s.sampleCount++
	s.recordSampleTiming(pe.meta)
	s.outMdatWritten += uint64(sz)
	s.totalDuration += uint64(pe.meta.Duration)
	return nil
}

func (s *progressiveMuxSink) processFragmentSamples(
	ctx context.Context,
	samples [][]byte,
	baseSampleNum int,
	totalSampleBytes int,
	dec ammp4.SampleDecrypter,
	encs []ammp4.SampleEncryption,
	decryptFrom int,
	requestedWorkers int,
) error {
	doDecrypt := decryptFrom < len(samples)
	if !s.verifyInline {
		if !doDecrypt {
			return nil
		}
		workers := resolveMaxWorkers(requestedWorkers)
		var remEncs []ammp4.SampleEncryption
		if len(encs) > 0 {
			remEncs = encs[decryptFrom:]
		}
		return ammp4.DecryptSamples(dec, samples[decryptFrom:], remEncs, workers)
	}

	if doDecrypt && len(encs) > 0 && len(encs) != len(samples) {
		return fmt.Errorf("mp4: %d samples but %d senc entries", len(samples), len(encs))
	}

	active := int(activeDirectCompute.Add(1))
	defer activeDirectCompute.Add(-1)

	maxW := resolveMaxWorkers(requestedWorkers)
	minPerWorker, eligible := s.parallelVerifyThreshold(len(samples), totalSampleBytes, dec, doDecrypt)
	numWorkers := 1
	if maxW > 1 && eligible {
		budget := maxW
		if active > 1 {
			budget = max(1, maxW/active)
		}
		numWorkers = min(budget, len(samples)/minPerWorker)
		if numWorkers < 1 {
			numWorkers = 1
		}
	}

	if numWorkers <= 1 {
		res := s.processSampleRange(ctx, samples, 0, len(samples), baseSampleNum, dec, encs, decryptFrom)
		if res.decryptErr != nil {
			return res.decryptErr
		}
		s.mergeVerifyResult(res)
		return nil
	}

	if cap(s.verifyResults) < numWorkers {
		s.verifyResults = make([]fragmentVerifyResult, numWorkers)
	} else {
		s.verifyResults = s.verifyResults[:numWorkers]
		clear(s.verifyResults)
	}
	results := s.verifyResults
	base := len(samples) / numWorkers
	rem := len(samples) % numWorkers

	var wg sync.WaitGroup
	wg.Add(numWorkers - 1)
	for w := 1; w < numWorkers; w++ {
		start := w*base + min(w, rem)
		end := start + base
		if w < rem {
			end++
		}
		go func(worker, start, end int) {
			defer wg.Done()
			results[worker] = s.processSampleRange(ctx, samples, start, end, baseSampleNum, dec, encs, decryptFrom)
		}(w, start, end)
	}

	// Run chunk 0 on the caller goroutine to avoid spawning an extra worker.
	end0 := base
	if rem > 0 {
		end0++
	}
	results[0] = s.processSampleRange(ctx, samples, 0, end0, baseSampleNum, dec, encs, decryptFrom)
	wg.Wait()

	for i := range numWorkers {
		if results[i].decryptErr != nil {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			return results[i].decryptErr
		}
	}
	for i := range numWorkers {
		s.mergeVerifyResult(results[i])
	}
	return nil
}

func resolveMaxWorkers(requested int) int {
	procs := runtime.GOMAXPROCS(0)
	if procs < 1 {
		procs = 1
	}
	if requested > 0 && requested < procs {
		return requested
	}
	return procs
}

type fastPathDecrypterCheck interface {
	FastPath() bool
}

func (s *progressiveMuxSink) parallelVerifyThreshold(
	sampleCount int,
	totalBytes int,
	dec ammp4.SampleDecrypter,
	doDecrypt bool,
) (minPerWorker int, eligible bool) {
	switch s.codec {
	case "alac":
		return alacMinPacketsPerWorker, sampleCount >= alacMinPacketsPerWorker*2
	case "ec-3", "ac-3":
		return dolbyMinPacketsPerWorker, sampleCount >= dolbyMinPacketsPerWorker*2
	case "mp4a":
		if doDecrypt {
			fast := false
			if fp, ok := dec.(fastPathDecrypterCheck); ok && fp.FastPath() {
				fast = true
			}
			if !fast || totalBytes >= fastDecryptParallelBytes {
				return aacMinPacketsPerWorker, sampleCount >= aacMinPacketsPerWorker*2
			}
		}
		return aacMinPacketsPerWorker, false
	default:
		return 0, false
	}
}

func (s *progressiveMuxSink) processSampleRange(
	ctx context.Context,
	samples [][]byte,
	start, end int,
	baseSampleNum int,
	dec ammp4.SampleDecrypter,
	encs []ammp4.SampleEncryption,
	decryptFrom int,
) fragmentVerifyResult {
	var res fragmentVerifyResult
	hasEncs := len(encs) > 0
	var zeroEnc ammp4.SampleEncryption
	codec := s.codec
	alacParams := s.alacParams
	aacIsAAC := s.aacIsAAC
	aacChanCfg := s.aacChannelConfig

	for i := start; i < end; i++ {
		if (i-start)&63 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				res.decryptErr = err
				return res
			}
		}
		pkt := samples[i]
		if i >= decryptFrom {
			enc := zeroEnc
			if hasEncs {
				enc = encs[i]
			}
			if err := dec.DecryptSample(pkt, enc); err != nil {
				res.decryptErr = err
				return res
			}
		}

		sampleNum := baseSampleNum + i
		switch codec {
		case "alac":
			st := ammp4.InspectALACPacket(pkt, alacParams)
			if !st.Valid() {
				if res.parseErrSample == 0 {
					res.parseErrSample = sampleNum
				}
				continue
			}
			damagedEscape := st.DamagedEscape()
			if damagedEscape {
				res.damagedEscapeFrames++
				if st.InvisibleDamagedEscape() {
					res.invisibleDamagedFrames++
				}
				if s.concealALACEscape {
					if len(res.damagedFrameIndices) < domain.MaxALACDamageFrameIndices {
						res.damagedFrameIndices = append(res.damagedFrameIndices, sampleNum)
					}
					res.damagedLocalIndices = append(res.damagedLocalIndices, i)
					continue
				}
			}
			patched := false
			if st.NeedsRepair() && !s.skipALACRepair {
				if ammp4.PatchALACPacketTerminator(pkt, st.BodyEndBit) {
					res.repairedPackets++
					patched = true
				}
			}
			if damagedEscape || patched {
				if len(res.damagedFrameIndices) < domain.MaxALACDamageFrameIndices {
					res.damagedFrameIndices = append(res.damagedFrameIndices, sampleNum)
				}
			}
			if patched {
				st = ammp4.InspectALACPacket(pkt, alacParams)
			}
			if st.CleanTerminator() || (s.skipALACRepair && st.NeedsRepair()) {
				continue
			}
			if res.unterminated == 0 {
				res.firstUnterminated = sampleNum
			}
			res.unterminated++
		case "ec-3", "ac-3":
			if res.packetErr == nil {
				if err := verifyDolbyPacket(codec, pkt); err != nil {
					res.packetErrSample = sampleNum
					res.packetErr = err
				}
			}
		case "mp4a":
			if aacIsAAC && res.packetErr == nil {
				if err := verifyAACPacket(pkt, aacChanCfg); err != nil {
					res.packetErrSample = sampleNum
					res.packetErr = err
				}
			}
		}
	}
	return res
}

func (s *progressiveMuxSink) mergeVerifyResult(r fragmentVerifyResult) {
	if s.parseErrSample == 0 && r.parseErrSample > 0 {
		s.parseErrSample = r.parseErrSample
	}
	if r.firstUnterminated > 0 && (s.firstUnterminated == 0 || r.firstUnterminated < s.firstUnterminated) {
		s.firstUnterminated = r.firstUnterminated
	}
	s.unterminated += r.unterminated
	s.repairedPackets += r.repairedPackets
	s.damagedEscapeFrames += r.damagedEscapeFrames
	s.invisibleDamagedFrames += r.invisibleDamagedFrames
	if len(r.damagedFrameIndices) > 0 && len(s.damagedFrameIndices) < domain.MaxALACDamageFrameIndices {
		rem := domain.MaxALACDamageFrameIndices - len(s.damagedFrameIndices)
		s.damagedFrameIndices = append(s.damagedFrameIndices, r.damagedFrameIndices[:min(rem, len(r.damagedFrameIndices))]...)
	}
	if len(r.damagedLocalIndices) > 0 {
		s.damagedLocalIndices = append(s.damagedLocalIndices, r.damagedLocalIndices...)
	}
	if s.packetErr == nil && r.packetErr != nil {
		s.packetErrSample = r.packetErrSample
		s.packetErr = r.packetErr
	}
}
