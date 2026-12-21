package media

import (
	"context"
	"encoding/binary"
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

// verifyMP4VideoContainer runs a fast header/moov-only structural integrity
// probe on a finalized MP4/M4V music video without reading mdat payloads:
//   - Validates top-level box layout (moov + mdat) and audio track sample
//     tables via ammp4.InspectMP4Layout.
//   - Validates the video track's VisualSampleEntry via ammp4.ProbeVideoInfo.
//   - Walks every video track's stbl (stsz/stsc/stco|co64) inside moov and
//     confirms >0 video samples with every sample offset/length inside an mdat.
//   - When expectAudio is true, requires at least one valid audio track with a
//     decodable AudioSampleEntry and returns its sample rate if available.
func verifyMP4VideoContainer(path string, expectAudio bool) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if _, err := ammp4.ProbeVideoInfo(f, size); err != nil {
		return 0, fmt.Errorf("mp4 video header: %w", err)
	}
	layout, err := ammp4.InspectMP4Layout(f, size)
	if err != nil {
		return 0, err
	}
	if len(layout.Mdats) == 0 {
		return 0, errors.New("mp4: missing mdat box")
	}
	if expectAudio && len(layout.Tracks) == 0 {
		return 0, errors.New("mp4: no audio track")
	}
	for _, track := range layout.Tracks {
		if len(track.Samples) == 0 {
			return 0, fmt.Errorf("mp4: %s sample table has no samples", track.Format)
		}
		for i, loc := range track.Samples {
			if !sampleInsideAnyBox(layout.Mdats, loc) {
				return 0, fmt.Errorf("mp4: %s sample %d of %d (offset %d, %d bytes) lies outside the media data; the file is truncated or mis-offset",
					track.Format, i+1, len(track.Samples), loc.Offset, loc.Size)
			}
		}
	}

	moovLen := layout.Moov.End - layout.Moov.Start
	if moovLen < 8 || layout.Moov.Body < layout.Moov.Start || layout.Moov.End > size {
		return 0, errors.New("mp4: invalid moov box bounds")
	}
	moovBytes := make([]byte, moovLen)
	if _, err := f.ReadAt(moovBytes, layout.Moov.Start); err != nil {
		return 0, fmt.Errorf("mp4: read moov box: %w", err)
	}
	moovBody := moovBytes[layout.Moov.Body-layout.Moov.Start:]
	if err := verifyVideoTrackSampleTables(moovBody, layout.Mdats); err != nil {
		return 0, err
	}

	var sampleRate int
	if expectAudio {
		audioInfo, aerr := ammp4.ProbeAudioInfo(f, size)
		if aerr != nil {
			return 0, fmt.Errorf("mp4 audio header: %w", aerr)
		}
		if audioInfo.SampleRate > 0 {
			sampleRate = audioInfo.SampleRate
		}
	}
	return sampleRate, nil
}

func verifyVideoTrackSampleTables(moovBody []byte, mdats []ammp4.BoxRange) error {
	videoTracks := 0
	for off := 0; off < len(moovBody); {
		typ, body, next, ok := nextMP4SubBox(moovBody, off)
		if !ok {
			return errors.New("mp4: malformed box inside moov")
		}
		off = next
		if typ != "trak" {
			continue
		}
		mdia, found := findMP4SubBox(body, "mdia")
		if !found {
			continue
		}
		hdlr, found := findMP4SubBox(mdia, "hdlr")
		if !found || len(hdlr) < 12 || string(hdlr[8:12]) != "vide" {
			continue
		}
		videoTracks++
		minf, found := findMP4SubBox(mdia, "minf")
		if !found {
			return errors.New("mp4: video track missing minf")
		}
		stbl, found := findMP4SubBox(minf, "stbl")
		if !found {
			return errors.New("mp4: video track missing stbl")
		}
		samples, err := parseMP4SampleLocations(stbl)
		if err != nil {
			return fmt.Errorf("mp4: video sample table: %w", err)
		}
		if len(samples) == 0 {
			return errors.New("mp4: video sample table has no samples")
		}
		for i, loc := range samples {
			if !sampleInsideAnyBox(mdats, loc) {
				return fmt.Errorf("mp4: video sample %d of %d (offset %d, %d bytes) lies outside the media data; the file is truncated or mis-offset",
					i+1, len(samples), loc.Offset, loc.Size)
			}
		}
	}
	if videoTracks == 0 {
		return errors.New("mp4: no video track sample table")
	}
	return nil
}

func nextMP4SubBox(buf []byte, off int) (typ string, body []byte, next int, ok bool) {
	if off+8 > len(buf) {
		return "", nil, 0, false
	}
	sz := uint64(binary.BigEndian.Uint32(buf[off : off+4]))
	typ = string(buf[off+4 : off+8])
	hdr := 8
	switch sz {
	case 0:
		sz = uint64(len(buf) - off)
	case 1:
		if off+16 > len(buf) {
			return "", nil, 0, false
		}
		sz = binary.BigEndian.Uint64(buf[off+8 : off+16])
		hdr = 16
	}
	if sz < uint64(hdr) || sz > uint64(len(buf)-off) {
		return "", nil, 0, false
	}
	end := off + int(sz)
	return typ, buf[off+hdr : end], end, true
}

func findMP4SubBox(buf []byte, want string) ([]byte, bool) {
	for off := 0; off < len(buf); {
		typ, body, next, ok := nextMP4SubBox(buf, off)
		if !ok {
			return nil, false
		}
		off = next
		if typ == want {
			return body, true
		}
	}
	return nil, false
}

func parseMP4SampleLocations(stbl []byte) ([]ammp4.SampleLocation, error) {
	stsz, ok := findMP4SubBox(stbl, "stsz")
	if !ok || len(stsz) < 12 {
		return nil, errors.New("missing or truncated stsz")
	}
	constSize := binary.BigEndian.Uint32(stsz[4:8])
	sampleCount := int(binary.BigEndian.Uint32(stsz[8:12]))
	if sampleCount == 0 {
		return nil, nil
	}
	var sizes []uint32
	if constSize == 0 {
		if len(stsz) < 12+sampleCount*4 {
			return nil, errors.New("truncated stsz entries")
		}
		sizes = make([]uint32, sampleCount)
		for i := range sampleCount {
			sizes[i] = binary.BigEndian.Uint32(stsz[12+i*4 : 16+i*4])
		}
	}

	var chunkOffsets []int64
	if stco, hasStco := findMP4SubBox(stbl, "stco"); hasStco {
		if len(stco) < 8 {
			return nil, errors.New("truncated stco")
		}
		n := int(binary.BigEndian.Uint32(stco[4:8]))
		if len(stco) < 8+n*4 {
			return nil, errors.New("truncated stco entries")
		}
		chunkOffsets = make([]int64, n)
		for i := range n {
			chunkOffsets[i] = int64(binary.BigEndian.Uint32(stco[8+i*4 : 12+i*4]))
		}
	} else if co64, hasCo64 := findMP4SubBox(stbl, "co64"); hasCo64 {
		if len(co64) < 8 {
			return nil, errors.New("truncated co64")
		}
		n := int(binary.BigEndian.Uint32(co64[4:8]))
		if len(co64) < 8+n*8 {
			return nil, errors.New("truncated co64 entries")
		}
		chunkOffsets = make([]int64, n)
		for i := range n {
			chunkOffsets[i] = int64(binary.BigEndian.Uint64(co64[8+i*8 : 16+i*8]))
		}
	} else {
		return nil, errors.New("missing stco/co64")
	}
	if len(chunkOffsets) == 0 {
		return nil, errors.New("empty chunk offset table")
	}

	stsc, ok := findMP4SubBox(stbl, "stsc")
	if !ok || len(stsc) < 8 {
		return nil, errors.New("missing or truncated stsc")
	}
	stscCount := int(binary.BigEndian.Uint32(stsc[4:8]))
	if stscCount == 0 || len(stsc) < 8+stscCount*12 {
		return nil, errors.New("invalid stsc entries")
	}
	type stscRun struct {
		firstChunk      int
		samplesPerChunk int
	}
	runs := make([]stscRun, stscCount)
	for i := range stscCount {
		base := 8 + i*12
		runs[i] = stscRun{
			firstChunk:      int(binary.BigEndian.Uint32(stsc[base : base+4])),
			samplesPerChunk: int(binary.BigEndian.Uint32(stsc[base+4 : base+8])),
		}
		if runs[i].firstChunk < 1 || runs[i].samplesPerChunk < 0 {
			return nil, errors.New("invalid stsc run")
		}
	}

	locs := make([]ammp4.SampleLocation, 0, sampleCount)
	sampleIdx := 0
	for rIdx, run := range runs {
		endChunk := len(chunkOffsets)
		if rIdx+1 < len(runs) {
			endChunk = min(endChunk, runs[rIdx+1].firstChunk-1)
		}
		for chunk := run.firstChunk; chunk <= endChunk && sampleIdx < sampleCount; chunk++ {
			off := chunkOffsets[chunk-1]
			for range run.samplesPerChunk {
				if sampleIdx >= sampleCount {
					break
				}
				sz := constSize
				if sizes != nil {
					sz = sizes[sampleIdx]
				}
				locs = append(locs, ammp4.SampleLocation{Offset: off, Size: int(sz)})
				off += int64(sz)
				sampleIdx++
			}
		}
	}
	if sampleIdx != sampleCount {
		return nil, fmt.Errorf("stsc/stco covered %d of %d samples", sampleIdx, sampleCount)
	}
	return locs, nil
}
