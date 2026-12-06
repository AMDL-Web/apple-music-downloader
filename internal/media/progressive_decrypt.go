package media

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

const (
	directMuxReadBufSize       = 256 << 10
	maxPooledDirectSlabSize    = 4 << 20
	maxPooledBackupSlabSize    = 256 << 10
	maxDirectFragmentMdatBytes = uint64(maxInMemoryMediaBytes)
	alacMinPacketsPerWorker    = 6
	dolbyMinPacketsPerWorker   = 32
	aacMinPacketsPerWorker     = 64
	fastDecryptParallelBytes   = 1 << 20
)

var (
	directMuxBufReaderPool = sync.Pool{
		New: func() any { return bufio.NewReaderSize(nil, directMuxReadBufSize) },
	}
	directMuxPayloadSlabPool = sync.Pool{}
	directBackupSlabPool     = sync.Pool{}
	// activeDirectCompute tracks goroutines actively executing fragment CPU
	// decrypt+verify work (not I/O-waiting streams) so concurrent streams share
	// CPU cores without oversubscription or stalling behind I/O-blocked tracks.
	activeDirectCompute atomic.Int32
)

func acquireDirectBufReader(r io.Reader) (*bufio.Reader, func()) {
	if br, ok := r.(*bufio.Reader); ok && br.Size() >= 64<<10 {
		return br, func() {}
	}
	br := directMuxBufReaderPool.Get().(*bufio.Reader)
	br.Reset(r)
	return br, func() {
		br.Reset(nil)
		directMuxBufReaderPool.Put(br)
	}
}

func acquireDirectPayloadSlab() []byte {
	if p, ok := directMuxPayloadSlabPool.Get().(*[]byte); ok {
		return (*p)[:0]
	}
	return nil
}

func releaseDirectPayloadSlab(b []byte) {
	if cap(b) > 0 && cap(b) <= maxPooledDirectSlabSize {
		b = b[:0]
		directMuxPayloadSlabPool.Put(&b)
	}
}

func acquireDirectBackupSlab(size int) []byte {
	if p, ok := directBackupSlabPool.Get().(*[]byte); ok {
		b := *p
		if cap(b) >= size {
			return b[:size]
		}
	}
	allocCap := size
	if allocCap < 64<<10 {
		allocCap = 64 << 10
	}
	return make([]byte, size, allocCap)
}

func releaseDirectBackupSlab(b []byte) {
	if cap(b) > 0 && cap(b) <= maxPooledBackupSlabSize {
		b = b[:0]
		directBackupSlabPool.Put(&b)
	}
}

func growDirectPayloadSlab(buf []byte, payload uint64) []byte {
	need := int(payload)
	if cap(buf) >= need {
		return buf[:need]
	}
	// Allocate with 25% headroom so VBR ALAC fragments that fluctuate slightly
	// in byte size reuse the same backing array for the entire track.
	newCap := need + need/4
	if newCap < 256<<10 {
		newCap = 256 << 10
	}
	if need <= maxPooledDirectSlabSize && newCap > maxPooledDirectSlabSize {
		newCap = maxPooledDirectSlabSize
	}
	return make([]byte, need, newCap)
}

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

type fragSampleMeta struct {
	dur uint32
	cts int32
}

type fragmentVerifyResult struct {
	parseErrSample    int
	unterminated      int
	firstUnterminated int
	repairedPackets   int
	packetErrSample   int
	packetErr         error
	decryptErr        error
}

type directDecryptState struct {
	keyOf   ammp4.KeySource
	workers int
	decs    map[int]ammp4.SampleDecrypter
	checked map[int]bool
}

func (s *directDecryptState) decrypterFor(desc int) (ammp4.SampleDecrypter, error) {
	if dec, ok := s.decs[desc]; ok {
		return dec, nil
	}
	dec, err := s.keyOf(desc, false)
	if err != nil {
		return nil, err
	}
	if dec == nil {
		return nil, fmt.Errorf("mp4: nil decrypter for sample description %d", desc)
	}
	s.decs[desc] = dec
	return dec, nil
}

// decryptPlausiblePrefix decrypts and plausibility-checks only the minimal
// sample prefix required by ammp4.PlausibleSamples, returning the verified
// SampleDecrypter and the number of leading samples already decrypted so the
// remainder of the fragment can proceed directly into fused parallel
// decrypt+verify without backing up or double-touching the whole fragment.
func (s *directDecryptState) decryptPlausiblePrefix(
	desc int,
	samples [][]byte,
	encs []ammp4.SampleEncryption,
	check func([][]byte) bool,
) (ammp4.SampleDecrypter, int, error) {
	dec, err := s.decrypterFor(desc)
	if err != nil {
		return nil, 0, err
	}
	if check == nil || s.checked[desc] || len(samples) == 0 {
		return dec, 0, nil
	}

	prefixEnd := ammp4.PlausiblePrefixEnd(samples)
	prefixSamples := samples[:prefixEnd]
	var prefixEncs []ammp4.SampleEncryption
	if len(encs) > 0 {
		prefixEncs = encs[:prefixEnd]
	}

	total := 0
	for _, d := range prefixSamples {
		total += len(d)
	}
	backupSlab := acquireDirectBackupSlab(total)
	defer releaseDirectBackupSlab(backupSlab)
	pos := 0
	for _, d := range prefixSamples {
		copy(backupSlab[pos:], d)
		pos += len(d)
	}

	if err := ammp4.DecryptSamples(dec, prefixSamples, prefixEncs, 1); err != nil {
		return nil, 0, err
	}
	if !check(prefixSamples) {
		fresh, err := s.keyOf(desc, true)
		if err != nil {
			return nil, 0, err
		}
		if fresh == nil {
			return nil, 0, fmt.Errorf("mp4: nil refreshed decrypter for sample description %d", desc)
		}
		pos = 0
		for i := range prefixSamples {
			copy(prefixSamples[i], backupSlab[pos:pos+len(prefixSamples[i])])
			pos += len(prefixSamples[i])
		}
		if err := ammp4.DecryptSamples(fresh, prefixSamples, prefixEncs, 1); err != nil {
			return nil, 0, err
		}
		if !check(prefixSamples) {
			return nil, 0, fmt.Errorf("%w (sample description %d)", ammp4.ErrPlausibilityFailed, desc)
		}
		s.decs[desc] = fresh
		dec = fresh
	}
	s.checked[desc] = true
	return dec, prefixEnd, nil
}

// decryptToFlatAudioFile reads an encrypted fragmented MP4 directly from r,
// decrypts each fragment in place, runs inline bitstream verification (with
// adaptive multi-core parallel ALAC verification and terminator repair) while
// sample bytes are still hot in L1/L2 cache, and writes a progressive M4A to
// outPath without re-encoding or re-decoding fMP4 boxes between decryption and
// muxing. Unsupported container layouts fall back transparently to ffmpeg.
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

	br, releaseReader := acquireDirectBufReader(r)
	defer releaseReader()

	initSeg, offset, err := ammp4.ReadInitSegment(br, 0)
	if err != nil {
		return progressiveMuxResult{}, fmt.Errorf("mp4: read init segment: %w", err)
	}
	if initSeg == nil || initSeg.Moov == nil {
		return progressiveMuxResult{}, errors.New("mp4: no moov box in init segment")
	}

	// Capture trex and encryption defaults BEFORE PrepareInit collapses sample
	// entries and strips sinf/tenc.
	encInfo := ammp4.InspectInitEncryption(initSeg)
	trex := ammp4.TrackTrex(initSeg.Moov, encInfo.TrackID)

	if _, err := ammp4.PrepareInit(initSeg); err != nil {
		return progressiveMuxResult{}, err
	}

	sink := &progressiveMuxSink{
		ctx:          ctx,
		ffmpegPath:   p.cfg.Tools.FFmpeg,
		outPath:      outPath,
		verifyInline: opts.verifyInline,
		forceCo64:    opts.forceCo64,
	}
	defer sink.abort()

	if err := sink.initDirect(initSeg); err != nil {
		return progressiveMuxResult{}, err
	}

	var ffmpegBW *bufio.Writer
	if sink.mode == progressiveMuxFFmpeg {
		ffmpegBW = acquireMuxBufWriter(sink.stdin)
		defer func() {
			if ffmpegBW != nil {
				releaseMuxBufWriter(ffmpegBW)
			}
		}()
		if err := initSeg.Encode(ffmpegBW); err != nil {
			releaseMuxBufWriter(ffmpegBW)
			ffmpegBW = nil
			return progressiveMuxResult{usedPureGo: false, codec: sink.codec},
				sink.finishFFmpeg(fmt.Errorf("mp4: encode init segment: %w", err), opts.afterInput)
		}
		if err := ffmpegBW.Flush(); err != nil {
			releaseMuxBufWriter(ffmpegBW)
			ffmpegBW = nil
			return progressiveMuxResult{usedPureGo: false, codec: sink.codec},
				sink.finishFFmpeg(err, opts.afterInput)
		}
	}

	decryptState := &directDecryptState{
		keyOf:   keyOf,
		workers: opts.workers,
		decs:    make(map[int]ammp4.SampleDecrypter, 2),
		checked: make(map[int]bool, 2),
	}

	var (
		fragCount   int
		moof        *mp4ff.MoofBox
		moofOffset  uint64
		moofSize    uint64
		extraBoxes  []mp4ff.Box
		boxScratch  []byte
		mdatBuf     = acquireDirectPayloadSlab()
		sampleData  [][]byte
		sampleMetas []fragSampleMeta
		encsBuf     []ammp4.SampleEncryption
		hdrBuf      [16]byte
	)
	defer func() { releaseDirectPayloadSlab(mdatBuf) }()

	finishErr := func(streamErr error) (progressiveMuxResult, error) {
		if sink.mode == progressiveMuxFFmpeg {
			if ffmpegBW != nil {
				_ = ffmpegBW.Flush()
				releaseMuxBufWriter(ffmpegBW)
				ffmpegBW = nil
			}
			return progressiveMuxResult{usedPureGo: false, codec: sink.codec},
				sink.finishFFmpeg(streamErr, opts.afterInput)
		}
		return progressiveMuxResult{}, streamErr
	}

	for {
		if err := ctx.Err(); err != nil {
			return finishErr(err)
		}
		hdr, err := mp4ff.DecodeHeader(br)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return finishErr(fmt.Errorf("mp4: read fragment: %w", err))
		}
		if hdr.Size < uint64(hdr.Hdrlen) {
			return finishErr(fmt.Errorf("mp4: invalid box %s size %d", hdr.Name, hdr.Size))
		}
		payload := hdr.Size - uint64(hdr.Hdrlen)
		switch hdr.Name {
		case "moof":
			box, err := ammp4.DecodeSmallBox(br, hdr, offset, &boxScratch)
			if err != nil {
				return finishErr(fmt.Errorf("mp4: read fragment: %w", err))
			}
			m, ok := box.(*mp4ff.MoofBox)
			if !ok {
				return finishErr(fmt.Errorf("mp4: expected moof, got %T", box))
			}
			moof = m
			moofOffset = offset
			moofSize = hdr.Size
			offset += hdr.Size

		case "emsg", "prft":
			if sink.mode == progressiveMuxPureGo {
				if payload > math.MaxInt64 {
					return finishErr(fmt.Errorf("mp4: invalid box %s payload size %d", hdr.Name, payload))
				}
				if _, err := io.CopyN(io.Discard, br, int64(payload)); err != nil {
					return finishErr(fmt.Errorf("mp4: read fragment: %w", err))
				}
			} else {
				box, err := ammp4.DecodeSmallBox(br, hdr, offset, &boxScratch)
				if err != nil {
					return finishErr(fmt.Errorf("mp4: read fragment: %w", err))
				}
				extraBoxes = append(extraBoxes, box)
			}
			offset += hdr.Size

		case "mdat":
			mdatOffset := offset
			offset += hdr.Size
			if moof == nil {
				return finishErr(fmt.Errorf("mp4: mdat box without preceding moof (ends @ offset %d)", offset))
			}
			if payload > maxDirectFragmentMdatBytes {
				return finishErr(fmt.Errorf("mp4: fragment mdat size %d exceeds limit %d", payload, maxDirectFragmentMdatBytes))
			}
			mdatBuf = growDirectPayloadSlab(mdatBuf, payload)
			if _, err := io.ReadFull(br, mdatBuf); err != nil {
				return finishErr(fmt.Errorf("mp4: read fragment: %w", err))
			}
			if err := ammp4.ParseMoofSenc(moof, encInfo); err != nil {
				return finishErr(err)
			}

			desc := encInfo.DefaultSampleDescIndex
			if len(moof.Trafs) > 0 && moof.Trafs[0].Tfhd != nil && moof.Trafs[0].Tfhd.HasSampleDescriptionIndex() {
				desc = int(moof.Trafs[0].Tfhd.SampleDescriptionIndex)
			}

			if sink.mode == progressiveMuxPureGo {
				if len(moof.Trafs) != 1 || moof.Trafs[0].Tfhd == nil {
					return finishErr(fmt.Errorf("progressive mux: unsupported moof track fragment count %d", len(moof.Trafs)))
				}
				traf := moof.Trafs[0]
				var contiguous bool
				var contigStart, contigEnd uint64
				var totalSampleBytes int
				sampleData, sampleMetas, contiguous, contigStart, contigEnd, totalSampleBytes, err = extractDirectFragmentSamples(
					traf, trex, moofOffset, mdatOffset+uint64(hdr.Hdrlen), mdatBuf, sampleData[:0], sampleMetas[:0],
				)
				if err != nil {
					return finishErr(err)
				}
				encs, encrypted, err := ammp4.ExtractFragmentEncryption(moof, len(sampleData), encInfo, encsBuf[:0])
				if err != nil {
					return finishErr(fmt.Errorf("mp4: fragment %d encryption metadata: %w", fragCount, err))
				}
				encsBuf = encs

				var fusedDec ammp4.SampleDecrypter
				decryptFrom := len(sampleData)
				if encrypted && len(sampleData) > 0 {
					if !decryptState.checked[desc] {
						// First fragment for this sample description: decrypt and
						// plausibility-check only the minimal prefix, then fuse
						// decryption of the remaining samples with parallel verify.
						dec, prefixEnd, err := decryptState.decryptPlausiblePrefix(desc, sampleData, encs, sink.plausibilityCheck)
						if err != nil {
							return finishErr(err)
						}
						fusedDec = dec
						decryptFrom = prefixEnd
					} else {
						dec, err := decryptState.decrypterFor(desc)
						if err != nil {
							return finishErr(err)
						}
						fusedDec = dec
						decryptFrom = 0
					}
				}

				if err := sink.consumeDirectFragment(
					ctx, traf, mdatBuf, sampleData, sampleMetas,
					contiguous, contigStart, contigEnd, totalSampleBytes,
					fusedDec, encs, decryptFrom, opts.workers,
				); err != nil {
					return finishErr(err)
				}
			} else {
				// FFmpeg fallback path: decrypt and stream fMP4 fragment to ffmpeg stdin.
				if err := writeDirectFFmpegFragment(
					ffmpegBW, fragCount, moof, moofOffset, moofSize, mdatOffset, hdr,
					extraBoxes, mdatBuf, trex, encInfo, desc, decryptState,
					&sampleData, &encsBuf, &hdrBuf,
				); err != nil {
					return finishErr(err)
				}
				if err := ffmpegBW.Flush(); err != nil {
					return finishErr(err)
				}
				extraBoxes = extraBoxes[:0]
			}

			moof = nil
			fragCount++
			if opts.onProgress != nil {
				opts.onProgress(offset)
			}

		default:
			if payload > math.MaxInt64 {
				return finishErr(fmt.Errorf("mp4: invalid box %s payload size %d", hdr.Name, payload))
			}
			if _, err := io.CopyN(io.Discard, br, int64(payload)); err != nil {
				return finishErr(fmt.Errorf("mp4: read fragment: %w", err))
			}
			offset += hdr.Size
		}
	}

	if fragCount == 0 {
		return finishErr(errors.New("mp4: no fragments extracted from media"))
	}
	if moof != nil {
		return finishErr(errors.New("progressive mux: stream ended mid-fragment without mdat"))
	}

	if sink.mode == progressiveMuxFFmpeg {
		flushErr := ffmpegBW.Flush()
		releaseMuxBufWriter(ffmpegBW)
		ffmpegBW = nil
		return progressiveMuxResult{usedPureGo: false, codec: sink.codec},
			sink.finishFFmpeg(flushErr, opts.afterInput)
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
			return s.startFFmpegFallback("unexpected box " + child.Type() + " before moov")
		}
	}
	s.initMoov = initSeg.Moov
	info, reason, eligible := inspectProgressiveAudioInit(initSeg.Ftyp, s.initMoov)
	if !eligible {
		return s.startFFmpegFallback(reason)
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
	traf *mp4ff.TrafBox,
	mdatBuf []byte,
	samples [][]byte,
	metas []fragSampleMeta,
	contiguous bool,
	contigStart uint64,
	contigEnd uint64,
	totalSampleBytes int,
	dec ammp4.SampleDecrypter,
	encs []ammp4.SampleEncryption,
	decryptFrom int,
	requestedWorkers int,
) error {
	n := len(samples)
	priorSamples := uint64(len(s.sampleSizes))
	if err := s.collectFragmentSampleGroups(traf, priorSamples, uint64(n)); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}

	// Decrypt (for indices >= decryptFrom) and/or run inline bitstream
	// verification while sample bytes remain hot in CPU cache.
	if decryptFrom < n || s.verifyInline {
		if err := s.processFragmentSamples(
			ctx, samples, int(priorSamples)+1, totalSampleBytes,
			dec, encs, decryptFrom, requestedWorkers,
		); err != nil {
			return err
		}
	}

	// Record chunk metadata and write decrypted (and possibly repaired) payload.
	s.chunkOffsets = append(s.chunkOffsets, s.outMdatDataPos+s.outMdatWritten)
	s.chunkSampleCnts = append(s.chunkSampleCnts, uint32(n))

	if contiguous {
		if contigEnd > contigStart {
			if err := writeDirectChunked(s.outBuf, mdatBuf[contigStart:contigEnd]); err != nil {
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

		dur := metas[i].dur
		if l := len(s.sttsDeltas); l > 0 && s.sttsDeltas[l-1] == dur {
			s.sttsCounts[l-1]++
		} else {
			s.sttsCounts = append(s.sttsCounts, 1)
			s.sttsDeltas = append(s.sttsDeltas, dur)
		}
		cts := metas[i].cts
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
			bodyEnd := ammp4.FindALACBodyEndBit(pkt, alacParams)
			if bodyEnd < 0 {
				if res.parseErrSample == 0 {
					res.parseErrSample = sampleNum
				}
				continue
			}
			totalBits := len(pkt) * 8
			if bodyEnd < totalBits && !ammp4.HasALACEndTag(pkt, bodyEnd) {
				if patchALACPacketTerminator(pkt, bodyEnd) {
					res.repairedPackets++
				}
			}
			if ammp4.HasALACEndTag(pkt, bodyEnd) && totalBits-(bodyEnd+3) <= 8 {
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
	if s.packetErr == nil && r.packetErr != nil {
		s.packetErrSample = r.packetErrSample
		s.packetErr = r.packetErr
	}
}

func extractDirectFragmentSamples(
	traf *mp4ff.TrafBox,
	trex *mp4ff.TrexBox,
	moofOffset uint64,
	mdatDataStart uint64,
	mdatBuf []byte,
	dstSamples [][]byte,
	dstMetas []fragSampleMeta,
) (
	samples [][]byte,
	metas []fragSampleMeta,
	contiguous bool,
	contigStart uint64,
	contigEnd uint64,
	totalBytes int,
	err error,
) {
	tfhd := traf.Tfhd
	baseOff := int64(moofOffset)
	if tfhd.HasBaseDataOffset() {
		baseOff = int64(tfhd.BaseDataOffset)
	}
	payloadLen := uint64(len(mdatBuf))

	totalCount := 0
	for _, trun := range traf.Truns {
		totalCount += int(trun.SampleCount())
	}
	samples = slices.Grow(dstSamples[:0], totalCount)
	metas = slices.Grow(dstMetas[:0], totalCount)

	var curAbs int64
	hasCurAbs := false
	var prevEnd uint64
	contiguous = true
	sampleIdx := 0

	for i, trun := range traf.Truns {
		trun.AddSampleDefaultValues(tfhd, trex)
		if trun.HasDataOffset() {
			curAbs = baseOff + int64(trun.DataOffset)
			hasCurAbs = true
		} else if i == 0 {
			if tfhd.HasBaseDataOffset() {
				curAbs = baseOff
				hasCurAbs = true
			} else {
				hasCurAbs = false // mdat payload byte 0
			}
		}
		for _, smp := range trun.GetSamples() {
			var relOff uint64
			if !hasCurAbs {
				relOff = prevEnd
			} else {
				if curAbs < 0 || uint64(curAbs) < mdatDataStart {
					return nil, nil, false, 0, 0, 0,
						fmt.Errorf("progressive mux: sample %d offset %d precedes mdat payload %d", sampleIdx, curAbs, mdatDataStart)
				}
				relOff = uint64(curAbs) - mdatDataStart
				curAbs += int64(smp.Size)
			}
			if relOff < prevEnd {
				return nil, nil, false, 0, 0, 0,
					fmt.Errorf("progressive mux: overlapping or out-of-order sample %d in mdat", sampleIdx)
			}
			end := relOff + uint64(smp.Size)
			if end > payloadLen {
				return nil, nil, false, 0, 0, 0,
					fmt.Errorf("progressive mux: sample %d end %d exceeds mdat payload %d", sampleIdx, end, payloadLen)
			}
			if sampleIdx == 0 {
				contigStart = relOff
			} else if relOff != prevEnd {
				contiguous = false
			}
			if smp.Size == 0 {
				samples = append(samples, nil)
			} else {
				samples = append(samples, mdatBuf[relOff:end])
			}
			metas = append(metas, fragSampleMeta{dur: smp.Dur, cts: smp.CompositionTimeOffset})
			totalBytes += int(smp.Size)
			prevEnd = end
			sampleIdx++
		}
	}
	contigEnd = prevEnd
	return samples, metas, contiguous, contigStart, contigEnd, totalBytes, nil
}

func writeDirectFFmpegFragment(
	bw *bufio.Writer,
	fragCount int,
	moof *mp4ff.MoofBox,
	moofOffset, moofSize, mdatOffset uint64,
	hdr mp4ff.BoxHeader,
	extraBoxes []mp4ff.Box,
	mdatBuf []byte,
	trex *mp4ff.TrexBox,
	encInfo ammp4.InitEncryption,
	desc int,
	state *directDecryptState,
	sampleData *[][]byte,
	encsBuf *[]ammp4.SampleEncryption,
	hdrBuf *[16]byte,
) error {
	fastOK := false
	if len(moof.Trafs) == 1 && mdatOffset == moofOffset+moofSize {
		traf := moof.Trafs[0]
		if traf.Tfhd != nil && !traf.Tfhd.HasBaseDataOffset() && traf.Tfhd.DefaultBaseIfMoof() {
			*sampleData, fastOK = ammp4.SliceFragmentSamples(traf, trex, moofSize+uint64(hdr.Hdrlen), mdatBuf, (*sampleData)[:0])
		}
	}

	if fastOK {
		encs, encrypted, err := ammp4.ExtractFragmentEncryption(moof, len(*sampleData), encInfo, (*encsBuf)[:0])
		if err != nil {
			return fmt.Errorf("mp4: fragment %d encryption metadata: %w", fragCount, err)
		}
		*encsBuf = encs
		if encrypted {
			dec, err := state.decrypterFor(desc)
			if err != nil {
				return err
			}
			if err := ammp4.DecryptSamples(dec, *sampleData, encs, state.workers); err != nil {
				return err
			}
		}
		if err := ammp4.StripMoofEncryption(fragCount, moof); err != nil {
			return err
		}
		for _, b := range extraBoxes {
			if err := b.Encode(bw); err != nil {
				return fmt.Errorf("mp4: encode fragment %d: %w", fragCount, err)
			}
		}
		if err := moof.Encode(bw); err != nil {
			return fmt.Errorf("mp4: encode fragment %d: %w", fragCount, err)
		}
		ammp4.WriteBoxHeader(hdrBuf[:], hdr)
		if _, err := bw.Write(hdrBuf[:hdr.Hdrlen]); err != nil {
			return fmt.Errorf("mp4: encode fragment %d: %w", fragCount, err)
		}
		if _, err := bw.Write(mdatBuf); err != nil {
			return fmt.Errorf("mp4: encode fragment %d: %w", fragCount, err)
		}
		return nil
	}

	// Fallback for multi-track or explicit base_data_offset fragments.
	frag := mp4ff.NewFragment()
	for _, b := range extraBoxes {
		frag.AddChild(b)
	}
	frag.AddChild(moof)
	mdat := &mp4ff.MdatBox{StartPos: mdatOffset, Data: mdatBuf}
	frag.AddChild(mdat)
	full, err := frag.GetFullSamples(trex)
	if err != nil {
		return fmt.Errorf("mp4: get fragment samples: %w", err)
	}
	sd := (*sampleData)[:0]
	for i := range full {
		sd = append(sd, full[i].Data)
	}
	*sampleData = sd
	encs, encrypted, err := ammp4.ExtractFragmentEncryption(moof, len(sd), encInfo, (*encsBuf)[:0])
	if err != nil {
		return fmt.Errorf("mp4: fragment %d encryption metadata: %w", fragCount, err)
	}
	*encsBuf = encs
	if encrypted {
		dec, err := state.decrypterFor(desc)
		if err != nil {
			return err
		}
		if err := ammp4.DecryptSamples(dec, sd, encs, state.workers); err != nil {
			return err
		}
	}
	return ammp4.EncodeDecryptedFragment(bw, fragCount, frag, sd)
}
