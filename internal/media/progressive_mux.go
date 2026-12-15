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
	alacBitDepth    int
	alacSampleRate  int
	sampleCount     int
}

type progressiveMuxResult struct {
	codec         string
	outputCodec   string // "flac" when ALAC was streamed directly to native FLAC
	sampleRate    int    // container sample rate in Hz when already known during muxing
	headFaststart bool   // true when moov was placed at head with faststart padding
	check         inlineAudioCheck
	appleLoudness *ammp4.Loudness
	pcmLoudness   *trackLoudness
}

const (
	progressiveMuxWriteBufSize = 256 << 10
	// Fresh padding follows ilst inside moov/udta/meta for tagged files.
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
