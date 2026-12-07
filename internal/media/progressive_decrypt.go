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
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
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
	verifyInline bool
	forceCo64    bool
	workers      int
	onProgress   func(consumed uint64)
	afterInput   func()
}

type fragmentVerifyResult struct {
	parseErrSample         int
	unterminated           int
	firstUnterminated      int
	repairedPackets        int
	damagedEscapeFrames    int
	invisibleDamagedFrames int
	damagedFrameIndices    []int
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
		outPath:      outPath,
		verifyInline: opts.verifyInline,
		forceCo64:    opts.forceCo64,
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
	priorSamples := uint64(len(s.sampleSizes))
	if err := s.collectFragmentSampleGroups(frag.Traf, priorSamples, uint64(n)); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}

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

	// Record chunk metadata and write decrypted (and possibly repaired) payload.
	s.chunkOffsets = append(s.chunkOffsets, s.outMdatDataPos+s.outMdatWritten)
	s.chunkSampleCnts = append(s.chunkSampleCnts, uint32(n))

	if frag.Contiguous {
		if frag.ContigEnd > frag.ContigStart {
			if err := writeDirectChunked(s.outBuf, frag.MdatPayload[frag.ContigStart:frag.ContigEnd]); err != nil {
				return fmt.Errorf("progressive mux: write fragment samples: %w", err)
			}
		}
	} else {
		for i, pkt := range samples {
			if len(pkt) > 0 {
				if err := writeDirectChunked(s.outBuf, pkt); err != nil {
					return fmt.Errorf("progressive mux: write sample %d: %w", int(priorSamples)+i+1, err)
				}
			}
		}
	}

	s.sampleSizes = slices.Grow(s.sampleSizes, n)
	var written uint64
	var totalDur uint64
	for i := range n {
		sz := uint32(len(samples[i]))
		written += uint64(sz)
		s.sampleSizes = append(s.sampleSizes, sz)

		dur := metas[i].Duration
		if l := len(s.sttsDeltas); l > 0 && s.sttsDeltas[l-1] == dur {
			s.sttsCounts[l-1]++
		} else {
			s.sttsCounts = append(s.sttsCounts, 1)
			s.sttsDeltas = append(s.sttsDeltas, dur)
		}
		cts := metas[i].CompositionTimeOffset
		if cts != 0 {
			s.hasCtts = true
		}
		if l := len(s.cttsOffsets); l > 0 && s.cttsOffsets[l-1] == cts {
			s.cttsCounts[l-1]++
		} else {
			s.cttsCounts = append(s.cttsCounts, 1)
			s.cttsOffsets = append(s.cttsOffsets, cts)
		}
		totalDur += uint64(dur)
	}
	s.outMdatWritten += written
	s.totalDuration += totalDur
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
			}
			patched := false
			if st.NeedsRepair() {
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
			if st.CleanTerminator() {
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
	if s.unterminated == 0 && r.firstUnterminated > 0 {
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
	if s.packetErr == nil && r.packetErr != nil {
		s.packetErrSample = r.packetErrSample
		s.packetErr = r.packetErr
	}
}
