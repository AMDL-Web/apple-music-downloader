package media

import (
	"context"
	"errors"
	"fmt"
	"os"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// checkIntegrityQuick runs pure-Go structural and bitstream checks across
// every sample in the container:
//
//   - Every audio sample the sample table lists lies inside an mdat box within
//     the file, which catches a truncated file or a stale data offset.
//   - Every ALAC packet parses and closes with an END element, as strict
//     decoders require.
//   - Every AC-3 and E-AC-3 (Dolby Digital Plus / Atmos) packet has a valid
//     0x0B77 syncword, exact ETSI TS 102 366 frame tiling, and passing CRC-16
//     (crc1+crc2 for AC-3; crc2 for every E-AC-3 substream).
//   - Every AAC (mp4a) packet has a valid ISO/IEC 14496-3 raw_data_block
//     syntactic header (skipping bounded DSE/FIL elements, rejecting stray
//     ID_END terminators, and validating ics_info / ms_mask / instance tags).
func (p *MP4Processor) checkIntegrityQuick(ctx context.Context, path string) error {
	if err := checkSampleLayout(ctx, path); err != nil {
		return err
	}
	return scanNonALACPackets(ctx, path)
}

// checkSampleLayout delegates pure-Go MP4 box/sample/ALAC layout verification
// to amcore-go/mp4.
func checkSampleLayout(ctx context.Context, path string) error {
	return ammp4.VerifyMP4FileLayout(ctx, path)
}

// checkMP4ContainerLayout verifies the written MP4's top-level box layout,
// moov sample tables, ALAC magic cookie, sample count and mdat sample bounds
// using header/moov reads only (never re-reading mdat payload bytes). When
// pure-Go progressive muxing already verified every packet's bitstream inline,
// this independently confirms on disk that the finalized container and sample
// offsets are intact.
func checkMP4ContainerLayout(path string, expectedSamples int) error {
	_, err := checkMP4ContainerLayoutAndSampleRate(path, expectedSamples, false)
	return err
}

// checkMP4ContainerLayoutAndSampleRate verifies the MP4 container layout and,
// when wantSampleRate is true, extracts the lossy audio sample entry's rate
// from the same already-open file handle to avoid reopening the staged file.
func checkMP4ContainerLayoutAndSampleRate(path string, expectedSamples int, wantSampleRate bool) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	layout, err := ammp4.InspectMP4Layout(f, info.Size())
	if err != nil {
		return 0, err
	}
	if len(layout.Tracks) == 0 {
		return 0, errors.New("mp4: no audio track")
	}
	for _, track := range layout.Tracks {
		if len(track.Samples) == 0 {
			return 0, fmt.Errorf("mp4: %s sample table has no samples", track.Format)
		}
		if expectedSamples > 0 && len(layout.Tracks) == 1 && len(track.Samples) != expectedSamples {
			return 0, fmt.Errorf("mp4: %s sample table lists %d samples, muxed %d", track.Format, len(track.Samples), expectedSamples)
		}
		for i, loc := range track.Samples {
			if !sampleInsideAnyBox(layout.Mdats, loc) {
				return 0, fmt.Errorf("mp4: %s sample %d of %d (offset %d, %d bytes) lies outside the media data; the file is truncated or mis-offset",
					track.Format, i+1, len(track.Samples), loc.Offset, loc.Size)
			}
		}
	}
	var sampleRate int
	if wantSampleRate {
		if audioInfo, probeErr := ammp4.ProbeAudioInfo(f, info.Size()); probeErr == nil {
			switch audioInfo.Codec {
			case "mp4a", "ec-3", "ac-3":
				if audioInfo.SampleRate > 0 {
					sampleRate = audioInfo.SampleRate
				}
			}
		}
	}
	return sampleRate, nil
}

func sampleInsideAnyBox(boxes []ammp4.BoxRange, loc ammp4.SampleLocation) bool {
	if loc.Size < 0 {
		return false
	}
	end := loc.Offset + int64(loc.Size)
	if end < loc.Offset {
		return false
	}
	for _, box := range boxes {
		if loc.Offset >= box.Body && end <= box.End {
			return true
		}
	}
	return false
}
