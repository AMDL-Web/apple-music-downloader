package media

import (
	"amdl/internal/domain"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// inlineAudioCheck records the outcome of the inline pure-Go bitstream check
// (and ALAC terminator/escape-frame tail normalization when applicable)
// performed while streaming decrypted audio samples to disk.
type inlineAudioCheck struct {
	codec           string
	verified        bool
	err             error
	repairedPackets int
	alacDamage      *domain.ALACDamage
	sampleCount     int
}

type progressiveMuxResult struct {
	codec         string
	outputCodec   string // "flac" when ALAC was streamed directly to native FLAC
	check         inlineAudioCheck
	appleLoudness *ammp4.Loudness
	pcmLoudness   *trackLoudness
}

const (
	progressiveMuxWriteBufSize = 256 << 10
	// faststartFreePaddingBytes is the trailing free-box cushion kept right
	// after moov (ftyp -> moov -> free -> mdat).
	faststartFreePaddingBytes = 16 << 10
)

// headReserveHint gives decryptToFlatAudioFile enough metadata to size the
// leading faststart free reservation slot before opening the output M4A.
type headReserveHint struct {
	durationMS  int
	hasLyrics   bool
	embedCover  bool
	embedLyrics bool
	coverBytes  int
}

func (h *headReserveHint) toAMCore() *ammp4.HeadReserveHint {
	if h == nil {
		return nil
	}
	return &ammp4.HeadReserveHint{
		DurationMS:  h.durationMS,
		HasLyrics:   h.hasLyrics,
		EmbedCover:  h.embedCover,
		EmbedLyrics: h.embedLyrics,
		CoverBytes:  h.coverBytes,
	}
}
