package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/zhaarey/go-mp4tag"
)

// buildPureGoALACEscapePacket constructs a spec-compliant uncompressed stereo
// ALAC escape packet (ID_CPE + 23-bit header + raw interleaved samples +
// ID_END=111 + 6 zero pad bits) without invoking ffmpeg. When dirtyPadBits is
// non-zero, those bits are OR'd into the 6 trailing pad bits of the final byte
// to reproduce Apple's FFmpeg-invisible damaged escape frames (#282).
func buildPureGoALACEscapePacket(t testing.TB, params ammp4.ALACParams, dirtyPadBits byte) []byte {
	t.Helper()
	if params.Channels != 2 {
		t.Fatalf("buildPureGoALACEscapePacket only supports stereo, got %d channels", params.Channels)
	}
	if params.SampleSize != 16 && params.SampleSize != 24 {
		t.Fatalf("unsupported ALAC sample size %d", params.SampleSize)
	}

	// Header layout (23 bits total):
	//   3 bits  element_tag = 1 (ID_CPE)           -> 001
	//   4 bits  element_instance_tag = 0           -> 0000
	//  12 bits  unused = 0                         -> 0000 0000 0000
	//   1 bit   hasSize = 0 (uses maxFrameLength)  -> 0
	//   2 bits  extraBits = 0                      -> 00
	//   1 bit   isEscape = 1 (uncompressed)        -> 1
	// Body: MaxSamplesPerFrame * Channels * SampleSize bits (multiple of 8).
	// End:  3 bits ID_END = 111 + 6 zero pad bits -> puts 1 at bit 7 of the
	//       last sample byte and 0xC0 in the final byte.
	sampleBytes := int(params.MaxSamplesPerFrame) * int(params.Channels) * (int(params.SampleSize) / 8)
	buf := make([]byte, 3+sampleBytes+1)
	// First 23 bits:
	//   byte 0: 001_0000_0 = 0x20
	//   byte 1: 0000_0000  = 0x00
	//   byte 2: 000_0_00_1_x = 0x02 (bit 7 is the first bit of sample data)
	buf[0] = 0x20
	buf[1] = 0x00
	buf[2] = 0x02

	// Populate deterministic non-zero sample bytes shifted by 7 bits (all 0x55
	// pattern leaves bit 0 clear so we can cleanly set bit 0 of the final sample
	// byte for the first bit of ID_END=111).
	for i := 3; i < 3+sampleBytes; i++ {
		buf[i] = 0x54
	}
	// Bit 23 + sampleBytes*8 is bit 7 (LSB) of buf[2+sampleBytes].
	buf[2+sampleBytes] |= 0x01
	// Remaining 2 bits of ID_END (11) occupy the top 2 bits of the final byte.
	buf[3+sampleBytes] = 0xC0 | (dirtyPadBits & 0x3F)

	st := ammp4.InspectALACPacket(buf, params)
	if !st.Valid() || !st.IsEscape {
		t.Fatalf("synthetic ALAC escape packet invalid: %+v", st)
	}
	if dirtyPadBits == 0 && !st.CleanTerminator() {
		t.Fatalf("clean synthetic ALAC escape packet failed CleanTerminator: %+v", st)
	}
	if dirtyPadBits != 0 && !st.InvisibleDamagedEscape() {
		t.Fatalf("dirty synthetic ALAC escape packet not classified as InvisibleDamagedEscape: %+v", st)
	}
	return buf
}

// buildAppleALACMagicCookie builds the 28-byte alac FullBox payload (4-byte
// version/flags + 24-byte ALACSpecificConfig) that Apple Music places inside
// the AudioSampleEntryBox.
func buildAppleALACMagicCookie(maxFrame uint32, bitDepth uint8, channels uint8, sampleRate uint32) []byte {
	cookie := make([]byte, 28)
	// Bytes 0..3: FullBox version/flags = 0
	binary.BigEndian.PutUint32(cookie[4:8], maxFrame)
	cookie[8] = 0 // compatibleVersion
	cookie[9] = bitDepth
	cookie[10] = 40 // pb (rice history mult)
	cookie[11] = 10 // mb (rice initial history)
	cookie[12] = 14 // kb (rice limit)
	cookie[13] = channels
	binary.BigEndian.PutUint16(cookie[14:16], 255) // maxRun
	binary.BigEndian.PutUint32(cookie[16:20], maxFrame*uint32(channels)*(uint32(bitDepth)/8)+16)
	binary.BigEndian.PutUint32(cookie[20:24], sampleRate*uint32(channels)*uint32(bitDepth))
	binary.BigEndian.PutUint32(cookie[24:28], sampleRate)
	return cookie
}

// buildAppleFragmentedALAC constructs a complete fragmented MP4 stream in pure
// Go matching Apple Music's real ALAC wire quirks: AudioSampleEntry declares
// 16 bits and (for rates > 65535 Hz) 1 Hz, and moov.udta is either absent or
// holds only Apple's "swre" box without a meta/ilst shell.
func buildAppleFragmentedALAC(t testing.TB, sampleRate uint32, bitDepth uint8, udtaMode string, packets [][]byte) []byte {
	t.Helper()
	const maxFrame uint32 = 64

	cookie := buildAppleALACMagicCookie(maxFrame, bitDepth, 2, sampleRate)
	alacChild := mp4ff.CreateUnknownBox("alac", uint64(8+len(cookie)), cookie)

	// Mirror Apple Music's AudioSampleEntry quirks: always 16-bit, and 1 Hz
	// when the real rate exceeds 16-bit uint16 range.
	declaredRate := uint16(sampleRate)
	if sampleRate > 65535 {
		declaredRate = 1
	}
	entry := mp4ff.CreateAudioSampleEntryBox("alac", 2, 16, declaredRate, alacChild)

	stsd := mp4ff.NewStsdBox()
	stsd.AddChild(entry)
	stbl := mp4ff.NewStblBox()
	stbl.AddChild(stsd)
	stbl.AddChild(&mp4ff.SttsBox{})
	stbl.AddChild(&mp4ff.StscBox{})
	stbl.AddChild(&mp4ff.StszBox{})
	stbl.AddChild(&mp4ff.StcoBox{})

	dinf := &mp4ff.DinfBox{}
	dinf.AddChild(mp4ff.CreateDref())
	minf := mp4ff.NewMinfBox()
	minf.AddChild(&mp4ff.SmhdBox{})
	minf.AddChild(dinf)
	minf.AddChild(stbl)

	hdlr, err := mp4ff.CreateHdlr("soun")
	if err != nil {
		t.Fatalf("CreateHdlr: %v", err)
	}
	mdia := mp4ff.NewMdiaBox()
	mdia.AddChild(&mp4ff.MdhdBox{Timescale: sampleRate, Language: 0x55c4})
	mdia.AddChild(hdlr)
	mdia.AddChild(minf)

	trak := mp4ff.NewTrakBox()
	trak.AddChild(&mp4ff.TkhdBox{Flags: 0x3, TrackID: 1, Volume: 0x0100})
	trak.AddChild(mdia)

	mvex := &mp4ff.MvexBox{}
	mvex.AddChild(&mp4ff.TrexBox{
		TrackID:                       1,
		DefaultSampleDescriptionIndex: 1,
		DefaultSampleDuration:         maxFrame,
	})

	moov := mp4ff.NewMoovBox()
	moov.AddChild(&mp4ff.MvhdBox{Timescale: sampleRate, Rate: 0x00010000, Volume: 0x0100, NextTrackID: 2})
	moov.AddChild(trak)
	moov.AddChild(mvex)

	switch udtaMode {
	case "none":
	case "swre-only":
		swreRaw := append([]byte{0, 0, 0, 20, 's', 'w', 'r', 'e'}, []byte("U\xc41.25.36.42")...)
		swre, err := mp4ff.DecodeBox(0, bytes.NewReader(swreRaw))
		if err != nil {
			t.Fatalf("decode swre: %v", err)
		}
		udta := &mp4ff.UdtaBox{}
		udta.AddChild(swre)
		moov.AddChild(udta)
	default:
		t.Fatalf("unknown udtaMode %q", udtaMode)
	}

	ftyp := mp4ff.NewFtyp("iso5", 0x200, []string{"iso5", "iso6", "mp41"})

	// Split packets across two moof+mdat fragments to exercise multi-fragment
	// chunk offset accumulation and sample-table merging.
	mid := max(1, len(packets)/2)
	groups := [][][]byte{packets[:mid], packets[mid:]}

	var out bytes.Buffer
	if err := ftyp.Encode(&out); err != nil {
		t.Fatalf("encode ftyp: %v", err)
	}
	if err := moov.Encode(&out); err != nil {
		t.Fatalf("encode moov: %v", err)
	}
	var decodeTime uint64
	for seqIdx, grp := range groups {
		if len(grp) == 0 {
			continue
		}
		frag, err := mp4ff.CreateFragment(uint32(seqIdx+1), 1)
		if err != nil {
			t.Fatalf("CreateFragment: %v", err)
		}
		for _, pkt := range grp {
			frag.AddFullSample(mp4ff.FullSample{
				Sample: mp4ff.Sample{
					Dur:  maxFrame,
					Size: uint32(len(pkt)),
				},
				DecodeTime: decodeTime,
				Data:       pkt,
			})
			decodeTime += uint64(maxFrame)
		}
		if err := frag.Encode(&out); err != nil {
			t.Fatalf("encode fragment %d: %v", seqIdx+1, err)
		}
	}
	return out.Bytes()
}

// Pure-Go replay of real Apple Music ALAC header quirks (#220 missing/swre-only
// udta, #222 16-bit/1 Hz stsd sample entry, #224 strict container layout check).
// Requires zero external ffmpeg binary so it runs in every environment.
func TestAppleALACHeaderReplayWithoutFFmpeg(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		sampleRate     uint32
		bitDepth       uint8
		udtaMode       string
		wantStsdRate   uint16
		wantUdtaShapes string
	}{
		{
			name:           "no-udta-24bit-96k",
			sampleRate:     96000,
			bitDepth:       24,
			udtaMode:       "none",
			wantStsdRate:   48000,
			wantUdtaShapes: "meta",
		},
		{
			name:           "swre-only-24bit-192k",
			sampleRate:     192000,
			bitDepth:       24,
			udtaMode:       "swre-only",
			wantStsdRate:   48000,
			wantUdtaShapes: "swre,meta",
		},
		{
			name:           "swre-only-16bit-44k1",
			sampleRate:     44100,
			bitDepth:       16,
			udtaMode:       "swre-only",
			wantStsdRate:   44100,
			wantUdtaShapes: "swre,meta",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := ammp4.ALACParams{
				MaxSamplesPerFrame: 64,
				SampleSize:         tc.bitDepth,
				RiceHistoryMult:    40,
				RiceInitialHistory: 10,
				RiceLimit:          14,
				Channels:           2,
			}
			packets := make([][]byte, 6)
			for i := range packets {
				packets[i] = buildPureGoALACEscapePacket(t, params, 0)
			}
			wire := buildAppleFragmentedALAC(t, tc.sampleRate, tc.bitDepth, tc.udtaMode, packets)

			tmp := t.TempDir()
			outPath := filepath.Join(tmp, "replayed.m4a")
			proc := newMP4Processor(config.Default())
			res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), outPath, identityKeySource, decryptToFlatOptions{
				verifyInline: true,
			})
			if err != nil {
				t.Fatalf("decryptToFlatAudioFile: %v", err)
			}
			if !res.check.verified || res.check.err != nil || res.check.sampleCount != len(packets) {
				t.Fatalf("unexpected inline check: %+v", res.check)
			}
			if res.check.alacDamage != nil && res.check.alacDamage.HasDamage() {
				t.Fatalf("clean stream reported ALACDamage: %+v", res.check.alacDamage)
			}

			// Verify stsd normalization (#222) and udta/meta/ilst shell (#220).
			f, err := os.Open(outPath)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := mp4ff.DecodeFile(f)
			_ = f.Close()
			if err != nil {
				t.Fatalf("DecodeFile(output): %v", err)
			}
			entry := decoded.Moov.Traks[0].Mdia.Minf.Stbl.Stsd.Children[0].(*mp4ff.AudioSampleEntryBox)
			if entry.SampleSize != uint16(tc.bitDepth) || entry.SampleRate != tc.wantStsdRate {
				t.Fatalf("stsd entry = %d-bit / %d Hz, want %d-bit / %d Hz",
					entry.SampleSize, entry.SampleRate, tc.bitDepth, tc.wantStsdRate)
			}
			var udtaChildren []string
			for _, child := range decoded.Moov.Children {
				if udta, ok := child.(*mp4ff.UdtaBox); ok {
					for _, c := range udta.Children {
						udtaChildren = append(udtaChildren, c.Type())
					}
				}
			}
			if got := strings.Join(udtaChildren, ","); got != tc.wantUdtaShapes {
				t.Fatalf("moov.udta children = %q, want %q", got, tc.wantUdtaShapes)
			}

			// Tagging with go-mp4tag must succeed without udta/meta errors (#220).
			song := applemusic.Song{
				ID: "1490555703", Name: "純Go重放测试", ArtistName: "岸田教団&THE明星ロケッツ",
				AlbumName: "Hi-Res Replay", TrackNumber: 1,
			}
			if err := proc.writeMetadata(context.Background(), outPath, song, "[00:01.00]replay", nil); err != nil {
				t.Fatalf("writeMetadata: %v", err)
			}
			mp4f, err := mp4tag.Open(outPath)
			if err != nil {
				t.Fatalf("mp4tag.Open: %v", err)
			}
			tags, err := mp4f.Read()
			_ = mp4f.Close()
			if err != nil {
				t.Fatalf("mp4tag.Read: %v", err)
			}
			if tags.Title != song.Name || tags.Lyrics != "[00:01.00]replay" {
				t.Fatalf("tags = (%q, %q), want (%q, %q)", tags.Title, tags.Lyrics, song.Name, "[00:01.00]replay")
			}

			// Adopted audio info reads back exact magic-cookie rate & bit depth.
			if info := readAdoptedAudioInfo(outPath); info.sampleRate != int(tc.sampleRate) || info.bitDepth != int(tc.bitDepth) {
				t.Fatalf("readAdoptedAudioInfo = %+v, want %d-bit / %d Hz", info, tc.bitDepth, tc.sampleRate)
			}

			// Strict container layout verifier accepts the finished file and rejects
			// a truncated copy (#224).
			if err := ammp4.VerifyMP4FileLayout(context.Background(), outPath); err != nil {
				t.Fatalf("VerifyMP4FileLayout on valid output: %v", err)
			}
			rawOut, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatal(err)
			}
			truncPath := filepath.Join(tmp, "truncated.m4a")
			if err := os.WriteFile(truncPath, rawOut[:len(rawOut)/2], 0o600); err != nil {
				t.Fatal(err)
			}
			if err := ammp4.VerifyMP4FileLayout(context.Background(), truncPath); err == nil {
				t.Fatal("VerifyMP4FileLayout accepted a truncated M4A")
			}
		})
	}
}

// Pure-Go replay of an upstream-corrupted Apple ALAC stream containing an
// FFmpeg-invisible damaged escape frame (TYPE_END=111 with non-zero trailing
// pad bits, #282). Verifies inline detection, Damage telemetry, terminator
// normalization, and strict on-disk layout verification without ffmpeg.
func TestAppleALACInvisibleEscapeDamageReplayWithoutFFmpeg(t *testing.T) {
	t.Parallel()
	params := ammp4.ALACParams{
		MaxSamplesPerFrame: 64,
		SampleSize:         24,
		RiceHistoryMult:    40,
		RiceInitialHistory: 10,
		RiceLimit:          14,
		Channels:           2,
	}
	packets := [][]byte{
		buildPureGoALACEscapePacket(t, params, 0),
		buildPureGoALACEscapePacket(t, params, 0x3D), // 0xC0 | 0x3D -> 0xFD (dirty 6-bit pad)
		buildPureGoALACEscapePacket(t, params, 0),
		buildPureGoALACEscapePacket(t, params, 0),
	}
	wire := buildAppleFragmentedALAC(t, 96000, 24, "swre-only", packets)

	outPath := filepath.Join(t.TempDir(), "repaired-inline.m4a")
	proc := newMP4Processor(config.Default())
	res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(wire), outPath, identityKeySource, decryptToFlatOptions{
		verifyInline: true,
	})
	if err != nil {
		t.Fatalf("decryptToFlatAudioFile: %v", err)
	}
	if !res.check.verified || res.check.err != nil {
		t.Fatalf("unexpected inline check: %+v", res.check)
	}
	dmg := res.check.alacDamage
	if dmg == nil || dmg.DamagedEscapeFrames != 1 || dmg.InvisibleDamagedFrames != 1 || dmg.PatchedPackets != 1 {
		t.Fatalf("alacDamage = %+v, want damaged=1 invisible=1 patched=1", dmg)
	}
	if err := ammp4.VerifyMP4FileLayout(context.Background(), outPath); err != nil {
		t.Fatalf("VerifyMP4FileLayout on normalized output: %v", err)
	}

	rawOut, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := ammp4.InspectMP4Layout(bytes.NewReader(rawOut), int64(len(rawOut)))
	if err != nil || len(layout.Tracks) == 0 || layout.Tracks[0].ALAC == nil {
		t.Fatalf("InspectMP4Layout: %v", err)
	}
	for i, loc := range layout.Tracks[0].Samples {
		pkt := rawOut[loc.Offset : loc.Offset+int64(loc.Size)]
		if st := ammp4.InspectALACPacket(pkt, *layout.Tracks[0].ALAC); !st.CleanTerminator() {
			t.Fatalf("output sample %d still has unclean terminator: %+v", i+1, st)
		}
	}
}
