package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

const maxDirectFragmentMdatBytes = uint64(maxInMemoryMediaBytes)

type decryptToFlatOptions struct {
	verifyInline       bool
	skipALACRepair     bool
	concealALACEscape  bool
	forceCo64          bool
	headReserve        uint64
	headReserveHint    *headReserveHint
	disableHeadReserve bool
	workers            int
	onProgress         func(consumed uint64)
	afterInput         func()
}

// decryptToFlatAudioFile streams an encrypted (or clear) fragmented MP4 through
// amcore-hiro-go/mp4.DecryptToProgressiveM4A, fusing in-place sample decryption
// with adaptive multi-core inline bitstream verification while writing a
// progressive faststart M4A directly to outPath.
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

	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return progressiveMuxResult{}, fmt.Errorf("progressive mux: open output: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	repairMode := ammp4.ALACRepairNone
	if opts.verifyInline {
		switch {
		case opts.concealALACEscape:
			repairMode = ammp4.ALACRepairConceal
		case !opts.skipALACRepair:
			repairMode = ammp4.ALACRepairTerminatorsOnly
		}
	}

	res, err := ammp4.DecryptToProgressiveM4A(ctx, r, f, keyOf, ammp4.ProgressiveDecryptOptions{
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
	})
	if err != nil {
		return progressiveMuxResult{}, err
	}

	closed = true
	if err := f.Close(); err != nil {
		return progressiveMuxResult{}, fmt.Errorf("progressive mux: close output: %w", err)
	}

	var check inlineAudioCheck
	if res.InlineVerify.Verified {
		check = inlineAudioCheck{
			codec:       res.InlineVerify.Codec,
			verified:    true,
			err:         res.InlineVerify.Err,
			sampleCount: res.InlineVerify.SampleCount,
		}
		if res.InlineVerify.ALACReport != nil {
			check.repairedPackets = res.InlineVerify.ALACReport.PatchedPackets
			check.alacDamage = alacDamageFromReport(*res.InlineVerify.ALACReport)
		}
	}
	return progressiveMuxResult{codec: res.Codec, check: check}, nil
}
