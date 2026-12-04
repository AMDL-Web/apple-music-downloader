package media

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"

	"amdl/internal/sysproc"
	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
)

// quickDecodeSeconds is how much audio the quick integrity check decodes at
// each end of a track.
const quickDecodeSeconds = 5

// checkIntegrityQuick is download.integrity_mode quick: instead of decoding the
// whole track it checks what the full decode has caught, more cheaply.
//
//   - Every audio sample the sample table lists lies inside an mdat box within
//     the file, which catches a truncated file or a stale data offset.
//   - Every ALAC packet parses and closes with an END element, as ffmpeg's
//     decoder requires. This is the defect repairALACTerminators patches, and
//     it can sit in any single packet of a track; because every ALAC frame is
//     entropy-parsed end to end in Go, ALAC tracks skip the redundant ffmpeg
//     ends decode below.
//   - For non-ALAC (AAC and Dolby) tracks, ffmpeg decodes the first and last
//     quickDecodeSeconds cleanly, which catches wrong keys or garbage that
//     spoils every frame; damage confined to the middle of a lossy track passes.
func (p *MP4Processor) checkIntegrityQuick(ctx context.Context, path string) error {
	if err := checkSampleLayout(ctx, path); err != nil {
		return err
	}
	if isALACOnlyMP4(path) {
		return nil
	}
	return p.decodeTrackEnds(ctx, path)
}

// decodeTrackEnds decodes the start and the end of the file in one ffmpeg run,
// one input per end, and fails on any error ffmpeg reports, like
// checkIntegrityFile.
func (p *MP4Processor) decodeTrackEnds(ctx context.Context, path string) error {
	window := strconv.Itoa(quickDecodeSeconds)
	cmd := exec.CommandContext(ctx, p.cfg.Tools.FFmpeg, "-nostdin", "-y", "-v", "error",
		"-threads", "1", "-t", window, "-i", path,
		"-threads", "1", "-sseof", "-"+window, "-i", path,
		"-map", "0:a:0", "-map", "1:a:0", "-c:a", "pcm_s16le", "-f", "null", "/dev/null")
	sysproc.NoConsole(cmd)
	out, err := cmd.CombinedOutput()
	diagnostic := toolDiagnostic(out)
	switch {
	case err != nil && diagnostic != "":
		return fmt.Errorf("ffmpeg decode of the first and last %ss: %w: %s", window, err, diagnostic)
	case err != nil:
		return fmt.Errorf("ffmpeg decode of the first and last %ss: %w", window, err)
	case diagnostic != "":
		return fmt.Errorf("ffmpeg decode of the first and last %ss reported errors: %s", window, diagnostic)
	}
	return nil
}

// checkSampleLayout delegates pure-Go MP4 box/sample/ALAC layout verification
// to amcore-go/mp4.
func checkSampleLayout(ctx context.Context, path string) error {
	return ammp4.VerifyMP4FileLayout(ctx, path)
}
