package media

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/SyngUp/amcore-hiro-go/download"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

const maxDirectFragmentMdatBytes = uint64(maxInMemoryMediaBytes)

// errOptimisticFLACNeedsM4A signals that optimistic progressive ALAC-to-FLAC
// streaming detected at least one upstream-damaged ALAC escape frame while
// remote exact repair is active. Callers discard the staged FLAC and fall back
// to decrypting rawPath into a flat M4A so remote exact repair can run before
// transcoding to FLAC.
var errOptimisticFLACNeedsM4A = errors.New("progressive flac: damaged ALAC escape frame requires M4A for remote repair")

type decryptToFlatOptions struct {
	verifyInline            bool
	skipALACRepair          bool
	concealALACEscape       bool
	abortOnALACEscapeDamage bool
	forceCo64               bool
	headReserve             uint64
	headReserveHint         *headReserveHint
	disableHeadReserve      bool
	outputFLAC              bool
	flacCompressionLevel    int
	measureReplayGain       bool
	workers                 int
	onProgress              func(consumed uint64)
	afterInput              func()
}

// decryptToFlatAudioFile streams an encrypted (or clear) fragmented MP4 through
// amcore-hiro-go/mp4, fusing in-place sample decryption with adaptive
// multi-core inline bitstream verification while writing either a progressive
// faststart M4A (via download.ProgressiveM4A) or a direct native FLAC file
// (via DecryptAudioSamples + flacStreamWriter when outputFLAC is enabled).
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

	repairMode := ammp4.ALACRepairNone
	if opts.verifyInline {
		switch {
		case opts.concealALACEscape:
			repairMode = ammp4.ALACRepairConceal
		case !opts.skipALACRepair:
			repairMode = ammp4.ALACRepairTerminatorsOnly
		}
	}

	if opts.outputFLAC {
		return decryptToProgressiveFLAC(ctx, r, outPath, keyOf, repairMode, opts)
	}

	var rgObserver *alacLoudnessObserver
	var sampleObserver ammp4.SampleStreamHandler
	if opts.measureReplayGain {
		rgObserver = newALACLoudnessObserver(opts.workers)
		if opts.verifyInline {
			sampleObserver = rgObserver
		} else {
			sampleObserver = sampleOnlyObserver{o: rgObserver}
		}
	}

	dst := download.File{Path: outPath, Overwrite: true}
	res, err := download.ProgressiveM4A(ctx, r, dst, keyOf, ammp4.ProgressiveDecryptOptions{
		MaxMdatBytes:       maxDirectFragmentMdatBytes,
		VerifyInline:       opts.verifyInline,
		ALACRepair:         repairMode,
		ForceCo64:          opts.forceCo64,
		HeadReserve:        opts.headReserve,
		HeadReserveHint:    opts.headReserveHint.toAMCore(),
		DisableHeadReserve: opts.disableHeadReserve,
		Workers:            opts.workers,
		OnProgress:         opts.onProgress,
		AfterInput:         opts.afterInput,
		SampleObserver:     sampleObserver,
	})
	if err != nil {
		return progressiveMuxResult{}, err
	}

	var pcmLoudness *trackLoudness
	if rgObserver != nil {
		if l, ok := rgObserver.Result(); ok {
			pcmLoudness = &l
		}
	}

	return progressiveMuxResult{
		codec:         res.Codec,
		headFaststart: res.HeadFaststart,
		check:         inlineCheckFromAMCore(res.InlineVerify),
		appleLoudness: res.Loudness,
		pcmLoudness:   pcmLoudness,
	}, nil
}

func inlineCheckFromAMCore(v ammp4.InlineVerifyResult) inlineAudioCheck {
	if !v.Verified {
		return inlineAudioCheck{}
	}
	check := inlineAudioCheck{
		codec:       v.Codec,
		verified:    true,
		err:         v.Err,
		sampleCount: v.SampleCount,
	}
	if v.ALACReport != nil {
		check.repairedPackets = v.ALACReport.PatchedPackets
		check.alacDamage = alacDamageFromReport(*v.ALACReport)
		check.alacBitDepth = v.ALACReport.BitDepth
		check.alacSampleRate = v.ALACReport.SampleRate
	}
	return check
}

type progressiveFLACSampleHandler struct {
	outPath    string
	opts       decryptToFlatOptions
	writer     *flacStreamWriter
	sampleRate int
}

func (h *progressiveFLACSampleHandler) OnInit(info ammp4.SampleStreamInfo) error {
	if info.Codec != "alac" || info.ALAC == nil {
		return fmt.Errorf("progressive flac: expected alac stream, got %q", info.Codec)
	}
	sampleRate := int(info.ALACSampleRate)
	if sampleRate <= 0 {
		sampleRate = int(info.Timescale)
	}
	var estSeconds int
	if h.opts.headReserveHint != nil && h.opts.headReserveHint.durationMS > 0 {
		sec := h.opts.headReserveHint.durationMS / 1000
		estSeconds = sec + sec/10 + 4
	}
	var headReserveBytes int64
	switch {
	case h.opts.disableHeadReserve:
		headReserveBytes = int64(4 + flacDefaultPaddingBytes)
	case h.opts.headReserve > 0:
		headReserveBytes = max(int64(h.opts.headReserve), 4)
	default:
		headReserveBytes = estimateFLACHeadReserve(h.opts.headReserveHint)
	}
	fw, err := newFLACStreamWriter(flacStreamConfig{
		dstPath:           h.outPath,
		alacParams:        *info.ALAC,
		sampleRate:        sampleRate,
		compressionLevel:  h.opts.flacCompressionLevel,
		estSeconds:        estSeconds,
		headReserveBytes:  headReserveBytes,
		syncOnClose:       false,
		measureReplayGain: h.opts.measureReplayGain,
	})
	if err != nil {
		return fmt.Errorf("progressive flac: %w", err)
	}
	h.writer = fw
	h.sampleRate = sampleRate
	return nil
}

func (h *progressiveFLACSampleHandler) OnSamples(ctx context.Context, samples [][]byte, baseSampleIndex int) error {
	if h.writer == nil {
		return errors.New("progressive flac: samples arrived before init")
	}
	// Decryption can use all CPUs. Only inherit a smaller limit for FLAC.
	workers := min(h.opts.workers, maxFLACIntraTrackWorkers)
	if err := h.writer.WriteALACPackets(ctx, samples, baseSampleIndex, workers); err != nil {
		return fmt.Errorf("progressive flac: %w", err)
	}
	return nil
}

func decryptToProgressiveFLAC(
	ctx context.Context,
	r io.Reader,
	outPath string,
	keyOf ammp4.KeySource,
	repairMode ammp4.ALACRepairMode,
	opts decryptToFlatOptions,
) (progressiveMuxResult, error) {
	handler := &progressiveFLACSampleHandler{
		outPath: outPath,
		opts:    opts,
	}
	defer func() {
		if handler.writer != nil {
			handler.writer.Abort()
		}
	}()

	afterInput := opts.afterInput
	if opts.abortOnALACEscapeDamage {
		// Defer the remuxing stage transition until after we know no damaged
		// escape frame will trigger a fallback to M4A.
		afterInput = nil
	}
	res, err := ammp4.DecryptAudioSamples(ctx, r, keyOf, ammp4.ProgressiveDecryptOptions{
		MaxMdatBytes: maxDirectFragmentMdatBytes,
		VerifyInline: opts.verifyInline,
		ALACRepair:   repairMode,
		Workers:      opts.workers,
		OnProgress:   opts.onProgress,
		AfterInput:   afterInput,
	}, handler)
	if err != nil {
		return progressiveMuxResult{}, err
	}
	if opts.abortOnALACEscapeDamage && res.InlineVerify.ALACReport != nil && res.InlineVerify.ALACReport.DamagedEscapeFrames > 0 {
		return progressiveMuxResult{}, errOptimisticFLACNeedsM4A
	}
	if opts.abortOnALACEscapeDamage && opts.afterInput != nil {
		opts.afterInput()
	}
	if handler.writer == nil {
		return progressiveMuxResult{}, errors.New("progressive flac: stream ended before init moov")
	}
	flacRes, err := handler.writer.Finalize()
	if err != nil {
		return progressiveMuxResult{}, fmt.Errorf("progressive flac: %w", err)
	}
	handler.writer = nil
	return progressiveMuxResult{
		codec:         res.Codec,
		outputCodec:   "flac",
		sampleRate:    handler.sampleRate,
		check:         inlineCheckFromAMCore(res.InlineVerify),
		appleLoudness: res.Loudness,
		pcmLoudness:   flacRes.Loudness,
	}, nil
}
