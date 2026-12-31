package flacenc

import "fmt"

const (
	// DefaultBlockSize is the preallocated workspace block length (matching
	// standard FLAC / ALAC 4096-sample frames).
	DefaultBlockSize = 4096

	// MaxSampleRate is the highest sample rate representable by RFC 9639
	// frame headers (code 14: 65535 * 10 Hz).
	MaxSampleRate = 655350

	// MinBitDepth and MaxBitDepth define the supported sample bit depths.
	MinBitDepth = 4
	MaxBitDepth = 24

	// MaxChannels is the RFC 9639 maximum channel count.
	MaxChannels = 8

	maxLPCOrder       = 32
	maxQLPShift       = 15
	maxPartitionOrder = 15
)

// Config configures a reusable planar FLAC FrameEncoder.
type Config struct {
	SampleRate       int
	BitDepth         int
	Channels         int
	CompressionLevel int
}

func (c Config) validate() error {
	if c.SampleRate <= 0 || c.SampleRate > MaxSampleRate {
		return fmt.Errorf("flacenc: invalid sample rate %d (want 1..%d)", c.SampleRate, MaxSampleRate)
	}
	if c.BitDepth < MinBitDepth || c.BitDepth > MaxBitDepth {
		return fmt.Errorf("flacenc: invalid bit depth %d (want %d..%d)", c.BitDepth, MinBitDepth, MaxBitDepth)
	}
	if c.Channels < 1 || c.Channels > MaxChannels {
		return fmt.Errorf("flacenc: invalid channel count %d (want 1..%d)", c.Channels, MaxChannels)
	}
	return nil
}

type stereoMode uint8

const (
	stereoIndependent stereoMode = iota
	stereoAdaptive               // independent vs mid/side
	stereoFull                   // independent, left/side, right/side, mid/side
)

type levelParams struct {
	stereo            stereoMode
	maxPartitionOrder int
	maxLPCOrder       int
	lpcPrecision      int
	pruneStereo       bool // fast stereo correlation pruning for levels 3..6
}

func paramsForLevel(level int) levelParams {
	if level < 0 {
		level = 0
	} else if level > 8 {
		level = 8
	}
	// Mirrors libFLAC / go-flac compression profiles across levels 0..8.
	table := [9]levelParams{
		0: {stereo: stereoIndependent, maxPartitionOrder: 3, maxLPCOrder: 0, lpcPrecision: 0},
		1: {stereo: stereoAdaptive, maxPartitionOrder: 3, maxLPCOrder: 0, lpcPrecision: 0},
		2: {stereo: stereoFull, maxPartitionOrder: 3, maxLPCOrder: 0, lpcPrecision: 0},
		3: {stereo: stereoFull, maxPartitionOrder: 4, maxLPCOrder: 6, lpcPrecision: 15, pruneStereo: true},
		4: {stereo: stereoFull, maxPartitionOrder: 4, maxLPCOrder: 8, lpcPrecision: 15, pruneStereo: true},
		5: {stereo: stereoFull, maxPartitionOrder: 5, maxLPCOrder: 8, lpcPrecision: 15, pruneStereo: true},
		6: {stereo: stereoFull, maxPartitionOrder: 6, maxLPCOrder: 8, lpcPrecision: 15, pruneStereo: true},
		7: {stereo: stereoFull, maxPartitionOrder: 6, maxLPCOrder: 12, lpcPrecision: 15, pruneStereo: false},
		8: {stereo: stereoFull, maxPartitionOrder: 6, maxLPCOrder: 12, lpcPrecision: 15, pruneStereo: false},
	}
	return table[level]
}
