package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	"github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/widevine"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/drm"
	"amdl/internal/jobs"
	"amdl/internal/limits"
	"amdl/internal/mvstream"
)

func testPBVarint(v uint64) []byte {
	var buf [10]byte
	n := binary.PutUvarint(buf[:], v)
	return buf[:n]
}

func testPBFieldVarint(num, v uint64) []byte {
	return append(testPBVarint(num<<3), testPBVarint(v)...)
}

func testPBFieldBytes(num uint64, b []byte) []byte {
	out := testPBVarint((num << 3) | 2)
	out = append(out, testPBVarint(uint64(len(b)))...)
	return append(out, b...)
}

func testBuildWVD(t *testing.T, secLevel uint8, systemID uint32, company, model string) ([]byte, *rsa.PrivateKey) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	privDER := x509.MarshalPKCS1PrivateKey(priv)
	pubDER := x509.MarshalPKCS1PublicKey(&priv.PublicKey)

	var drmCert []byte
	drmCert = append(drmCert, testPBFieldVarint(1, 2)...)
	drmCert = append(drmCert, testPBFieldBytes(4, pubDER)...)
	drmCert = append(drmCert, testPBFieldVarint(5, uint64(systemID))...)

	var signedCert []byte
	signedCert = append(signedCert, testPBFieldBytes(1, drmCert)...)
	signedCert = append(signedCert, testPBFieldBytes(2, bytes.Repeat([]byte{0xaa}, 32))...)

	var cid []byte
	cid = append(cid, testPBFieldVarint(1, 1)...)
	cid = append(cid, testPBFieldBytes(2, signedCert)...)
	cid = append(cid, testPBFieldBytes(3, append(testPBFieldBytes(1, []byte("company_name")), testPBFieldBytes(2, []byte(company))...))...)
	cid = append(cid, testPBFieldBytes(3, append(testPBFieldBytes(1, []byte("model_name")), testPBFieldBytes(2, []byte(model))...))...)

	out := make([]byte, 0, 11+len(privDER)+len(cid))
	out = append(out, 'W', 'V', 'D', 2, widevine.DeviceTypeAndroid, secLevel, 0)
	out = binary.BigEndian.AppendUint16(out, uint16(len(privDER)))
	out = append(out, privDER...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(cid)))
	out = append(out, cid...)
	return out, priv
}

func testAESCMAC(key, msg []byte) []byte {
	blk, _ := aes.NewCipher(key)
	var l [16]byte
	blk.Encrypt(l[:], l[:])
	shift := func(in [16]byte) (out [16]byte) {
		var carry byte
		for i := 15; i >= 0; i-- {
			out[i] = (in[i] << 1) | carry
			carry = in[i] >> 7
		}
		if in[0]&0x80 != 0 {
			out[15] ^= 0x87
		}
		return out
	}
	k1 := shift(l)
	k2 := shift(k1)

	n := (len(msg) + 15) / 16
	complete := len(msg) > 0 && len(msg)%16 == 0
	if n == 0 {
		n = 1
	}
	var last [16]byte
	if complete {
		copy(last[:], msg[(n-1)*16:])
		for i := range 16 {
			last[i] ^= k1[i]
		}
	} else {
		rem := msg[(n-1)*16:]
		copy(last[:], rem)
		last[len(rem)] = 0x80
		for i := range 16 {
			last[i] ^= k2[i]
		}
	}
	var x [16]byte
	for i := range n - 1 {
		for j := range 16 {
			x[j] ^= msg[i*16+j]
		}
		blk.Encrypt(x[:], x[:])
	}
	for j := range 16 {
		x[j] ^= last[j]
	}
	blk.Encrypt(x[:], x[:])
	return x[:]
}

func testExtractSignedMessageBody(challenge []byte) []byte {
	// Widevine SignedMessage: field 2 (wire type 2) is msg (LicenseRequest bytes).
	for i := 0; i < len(challenge); {
		tag, n := binary.Uvarint(challenge[i:])
		if n <= 0 {
			break
		}
		i += n
		fieldNum := tag >> 3
		wireType := tag & 7
		switch wireType {
		case 0:
			_, m := binary.Uvarint(challenge[i:])
			if m <= 0 {
				return nil
			}
			i += m
		case 2:
			ln, m := binary.Uvarint(challenge[i:])
			if m <= 0 || i+m+int(ln) > len(challenge) {
				return nil
			}
			val := challenge[i+m : i+m+int(ln)]
			if fieldNum == 2 {
				return val
			}
			i += m + int(ln)
		default:
			return nil
		}
	}
	return nil
}

func testSignWidevineLicense(t *testing.T, pub *rsa.PublicKey, challenge, kid, contentKey []byte) []byte {
	t.Helper()
	reqBytes := testExtractSignedMessageBody(challenge)
	if len(reqBytes) == 0 {
		t.Fatalf("failed to extract LicenseRequest from challenge")
	}
	sessionKey := bytes.Repeat([]byte{0x42}, 16)
	encCtx := append(append([]byte{1}, "ENCRYPTION\x00"...), reqBytes...)
	encCtx = binary.BigEndian.AppendUint32(encCtx, 128)
	encKey := testAESCMAC(sessionKey, encCtx)

	authCtx := append(append([]byte{1}, "AUTHENTICATION\x00"...), reqBytes...)
	authCtx = binary.BigEndian.AppendUint32(authCtx, 512)
	k1 := testAESCMAC(sessionKey, authCtx)
	authCtx[0] = 2
	k2 := testAESCMAC(sessionKey, authCtx)
	authKey := append(k1, k2...)

	iv := bytes.Repeat([]byte{0x24}, 16)
	pad := aes.BlockSize - len(contentKey)%aes.BlockSize
	padded := append(bytes.Clone(contentKey), bytes.Repeat([]byte{byte(pad)}, pad)...)
	blk, err := aes.NewCipher(encKey)
	if err != nil {
		t.Fatal(err)
	}
	encCK := make([]byte, len(padded))
	cipher.NewCBCEncrypter(blk, iv).CryptBlocks(encCK, padded)

	kc := append([]byte(nil), testPBFieldBytes(1, kid)...)
	kc = append(kc, testPBFieldBytes(2, iv)...)
	kc = append(kc, testPBFieldBytes(3, encCK)...)
	kc = append(kc, testPBFieldVarint(4, widevine.KeyTypeContent)...)
	body := testPBFieldBytes(3, kc)

	mac := hmac.New(sha256.New, authKey)
	mac.Write(body)
	sig := mac.Sum(nil)

	wrapped, err := rsa.EncryptOAEP(sha1.New(), rand.Reader, pub, sessionKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	out = append(out, testPBFieldVarint(1, 2)...) // LICENSE
	out = append(out, testPBFieldBytes(2, body)...)
	out = append(out, testPBFieldBytes(3, sig)...)
	out = append(out, testPBFieldBytes(4, wrapped)...)
	return out
}

func testWidevinePSSHBase64(kid []byte) string {
	wvData := testPBFieldBytes(2, kid) // WidevinePsshData.key_ids
	sysID := []byte{0xed, 0xef, 0x8b, 0xa9, 0x79, 0xd6, 0x4a, 0xce, 0xa3, 0xc8, 0x27, 0xdc, 0xd5, 0x1d, 0x21, 0xed}
	payload := make([]byte, 0, 4+16+4+len(wvData))
	payload = append(payload, 0, 0, 0, 0) // version=0, flags=0
	payload = append(payload, sysID...)
	payload = binary.BigEndian.AppendUint32(payload, uint32(len(wvData)))
	payload = append(payload, wvData...)
	box := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(box[0:4], uint32(len(box)))
	copy(box[4:8], "pssh")
	copy(box[8:], payload)
	return base64.StdEncoding.EncodeToString(box)
}

// testBuildSyntheticFMP4 builds a minimal ISO-compliant fragmented MP4 (init + 1 fragment)
// that MuxInterleavedMP4File and ProbeVideoInfo/ProbeAudioInfo parse cleanly.
func testBuildSyntheticFMP4(handler, codec string, timescale, width, height uint32, sampleData []byte) (initSeg, fragSeg []byte) {
	box := func(typ string, payload []byte) []byte {
		out := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], payload)
		return out
	}

	ftyp := box("ftyp", []byte("isom\x00\x00\x00\x00isomiso2mp42"))

	// mvhd v0 (100 bytes: 4 version/flags + 96 body)
	mvhd := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhd[12:16], 1000)       // timescale
	binary.BigEndian.PutUint32(mvhd[16:20], 1000)       // duration
	binary.BigEndian.PutUint32(mvhd[20:24], 0x00010000) // rate
	binary.BigEndian.PutUint16(mvhd[24:26], 0x0100)     // volume
	binary.BigEndian.PutUint32(mvhd[36:40], 0x00010000) // matrix[0]
	binary.BigEndian.PutUint32(mvhd[52:56], 0x00010000) // matrix[4]
	binary.BigEndian.PutUint32(mvhd[68:72], 0x40000000) // matrix[8]
	binary.BigEndian.PutUint32(mvhd[96:100], 2)         // next_track_id

	// tkhd v0 (84 bytes)
	tkhd := make([]byte, 84)
	tkhd[3] = 0x03                                // flags: enabled|in_movie
	binary.BigEndian.PutUint32(tkhd[12:16], 1)    // track_id
	binary.BigEndian.PutUint32(tkhd[20:24], 1000) // duration
	if handler == "soun" {
		binary.BigEndian.PutUint16(tkhd[36:38], 0x0100) // volume
	}
	binary.BigEndian.PutUint32(tkhd[40:44], 0x00010000)
	binary.BigEndian.PutUint32(tkhd[56:60], 0x00010000)
	binary.BigEndian.PutUint32(tkhd[72:76], 0x40000000)
	binary.BigEndian.PutUint32(tkhd[76:80], width<<16)
	binary.BigEndian.PutUint32(tkhd[80:84], height<<16)

	// mdhd v0 (24 bytes)
	mdhd := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhd[12:16], timescale)
	binary.BigEndian.PutUint32(mdhd[16:20], timescale)

	hdlr := make([]byte, 25)
	copy(hdlr[8:12], handler)

	var entryBody []byte
	if handler == "vide" {
		entryBody = make([]byte, 78)
		binary.BigEndian.PutUint16(entryBody[6:8], 1)
		binary.BigEndian.PutUint16(entryBody[24:26], uint16(width))
		binary.BigEndian.PutUint16(entryBody[26:28], uint16(height))
		binary.BigEndian.PutUint32(entryBody[28:32], 0x00480000)
		binary.BigEndian.PutUint32(entryBody[32:36], 0x00480000)
		binary.BigEndian.PutUint16(entryBody[40:42], 1)
		binary.BigEndian.PutUint16(entryBody[74:76], 0x0018)
		binary.BigEndian.PutUint16(entryBody[76:78], 0xFFFF)
	} else {
		entryBody = make([]byte, 28)
		binary.BigEndian.PutUint16(entryBody[6:8], 1)
		binary.BigEndian.PutUint16(entryBody[16:18], 2)
		binary.BigEndian.PutUint16(entryBody[18:20], 16)
		binary.BigEndian.PutUint32(entryBody[24:28], timescale<<16)
	}
	entry := box(codec, entryBody)
	stsdP := make([]byte, 8+len(entry))
	binary.BigEndian.PutUint32(stsdP[4:8], 1)
	copy(stsdP[8:], entry)
	emptyTable := make([]byte, 8)
	stbl := box("stbl", bytes.Join([][]byte{
		box("stsd", stsdP),
		box("stts", emptyTable),
		box("stsc", emptyTable),
		box("stsz", make([]byte, 12)),
		box("stco", emptyTable),
	}, nil))
	var mediaHdr []byte
	if handler == "vide" {
		mediaHdr = box("vmhd", make([]byte, 12))
	} else {
		mediaHdr = box("smhd", make([]byte, 8))
	}
	drefP := make([]byte, 8)
	binary.BigEndian.PutUint32(drefP[4:8], 1)
	urlBox := box("url ", []byte{0, 0, 0, 1})
	dinf := box("dinf", box("dref", append(drefP, urlBox...)))
	minf := box("minf", bytes.Join([][]byte{mediaHdr, dinf, stbl}, nil))
	mdia := box("mdia", bytes.Join([][]byte{box("mdhd", mdhd), box("hdlr", hdlr), minf}, nil))
	trak := box("trak", bytes.Join([][]byte{box("tkhd", tkhd), mdia}, nil))

	trex := make([]byte, 24)
	binary.BigEndian.PutUint32(trex[4:8], 1)           // track_id
	binary.BigEndian.PutUint32(trex[8:12], 1)          // default_sample_description_index
	binary.BigEndian.PutUint32(trex[12:16], timescale) // default_sample_duration
	mvex := box("mvex", box("trex", trex))

	moov := box("moov", bytes.Join([][]byte{box("mvhd", mvhd), trak, mvex}, nil))
	initSeg = bytes.Join([][]byte{ftyp, moov}, nil)
	fragSeg = testBuildSyntheticFMP4Fragment(1, 0, timescale, sampleData)
	return initSeg, fragSeg
}

func testBuildSyntheticFMP4Fragment(seqNum, baseDecodeTime, sampleDuration uint32, sampleData []byte) []byte {
	box := func(typ string, body []byte) []byte {
		out := make([]byte, 8+len(body))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], body)
		return out
	}
	mfhd := make([]byte, 8)
	binary.BigEndian.PutUint32(mfhd[4:8], seqNum)
	tfhd := make([]byte, 8)
	tfhd[1] = 0x02 // default-base-is-moof (0x020000)
	binary.BigEndian.PutUint32(tfhd[4:8], 1)
	tfdt := make([]byte, 8) // version 0
	binary.BigEndian.PutUint32(tfdt[4:8], baseDecodeTime)

	buildTrun := func(dataOffset int32) []byte {
		trun := make([]byte, 20)
		// flags: data_offset_present (0x000001) | sample_duration_present (0x000100) | sample_size_present (0x000200)
		trun[2] = 0x03
		trun[3] = 0x01
		binary.BigEndian.PutUint32(trun[4:8], 1) // sample_count = 1
		binary.BigEndian.PutUint32(trun[8:12], uint32(dataOffset))
		binary.BigEndian.PutUint32(trun[12:16], sampleDuration)
		binary.BigEndian.PutUint32(trun[16:20], uint32(len(sampleData)))
		return box("trun", trun)
	}
	probeMoof := box("moof", bytes.Join([][]byte{
		box("mfhd", mfhd),
		box("traf", bytes.Join([][]byte{box("tfhd", tfhd), box("tfdt", tfdt), buildTrun(0)}, nil)),
	}, nil))
	moof := box("moof", bytes.Join([][]byte{
		box("mfhd", mfhd),
		box("traf", bytes.Join([][]byte{box("tfhd", tfhd), box("tfdt", tfdt), buildTrun(int32(len(probeMoof) + 8))}, nil)),
	}, nil))
	mdat := box("mdat", sampleData)
	return bytes.Join([][]byte{moof, mdat}, nil)
}

type fakeDRMLiveProvider struct {
	mu           sync.Mutex
	masterURL    string
	hc           *http.Client
	licenseCalls []string
	onLicense    func(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte, callIndex int) ([]byte, error)
}

func (f *fakeDRMLiveProvider) HasReadyAccount() bool { return true }
func (f *fakeDRMLiveProvider) HTTPClient() *http.Client {
	if f.hc != nil {
		return f.hc
	}
	return http.DefaultClient
}
func (f *fakeDRMLiveProvider) WebPlaybackMusicVideo(_ context.Context, _ string) (ampapi.WebPlaybackVideo, error) {
	return ampapi.WebPlaybackVideo{HLSPlaylistURL: f.masterURL}, nil
}
func (f *fakeDRMLiveProvider) AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error) {
	f.mu.Lock()
	idx := len(f.licenseCalls)
	f.licenseCalls = append(f.licenseCalls, keySystem+":"+keyURI)
	f.mu.Unlock()
	return f.onLicense(ctx, adamID, keySystem, keyURI, challenge, idx)
}

func TestProcessMusicVideoHLSMultiDRM4KAndKeyFailover(t *testing.T) {
	t.Parallel()

	videoKID := bytes.Repeat([]byte{0x12}, 16)
	audioKID := bytes.Repeat([]byte{0x34}, 16)
	videoCK := bytes.Repeat([]byte{0x56}, 16)
	audioCK := bytes.Repeat([]byte{0x78}, 16)

	wvdPrimary, _ := testBuildWVD(t, widevine.SecurityLevelL1, 22584, "VendorA", "PrimaryL1")
	wvdBackup, backupPriv := testBuildWVD(t, widevine.SecurityLevelL1, 22585, "VendorB", "BackupL1")

	videoInit, videoFrag := testBuildSyntheticFMP4("vide", "hvc1", 24000, 3840, 2160, bytes.Repeat([]byte("HEVC4K-FRAME-DATA"), 4))
	videoFrag2 := testBuildSyntheticFMP4Fragment(2, 24000, 24000, bytes.Repeat([]byte("HEVC4K-SEG2-DATA"), 4))
	audioInit, audioFrag := testBuildSyntheticFMP4("soun", "ec-3", 48000, 0, 0, bytes.Repeat([]byte("ATMOS-FRAME-DATA"), 4))

	videoPSSH := testWidevinePSSHBase64(videoKID)
	audioPSSH := testWidevinePSSHBase64(audioKID)

	var masters, audios atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			masters.Add(1)
			fmt.Fprintf(w, `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-atmos",NAME="English",CHANNELS="16/JOC",DEFAULT=YES,URI="%s/audio-atmos.m3u8?accessKey=cdn-token"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-stereo-256",NAME="English",CHANNELS="2",DEFAULT=NO,URI="%s/audio-aac.m3u8?accessKey=cdn-token"
#EXT-X-STREAM-INF:BANDWIDTH=18000000,RESOLUTION=3840x2160,FRAME-RATE=23.976,CODECS="hvc1.2.4.L150.B0,ec-3",VIDEO-RANGE=PQ,AUDIO="audio-atmos",ALLOWED-CPC="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed:WIDEVINE_HARDWARE"
%s/video-4k.m3u8?accessKey=cdn-token
#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,FRAME-RATE=23.976,CODECS="avc1.640028,mp4a.40.2",VIDEO-RANGE=SDR,AUDIO="audio-stereo-256"
%s/video-1080p.m3u8?accessKey=cdn-token
`, srv.URL, srv.URL, srv.URL, srv.URL)
		case "/video-4k.m3u8":
			fmt.Fprintf(w, `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:6
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,%s",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
#EXT-X-MAP:URI="video-init.mp4"
#EXTINF:1.0,
video-seg1.m4s
#EXTINF:1.0,
video-seg2.m4s
#EXT-X-ENDLIST
`, videoPSSH)
		case "/audio-atmos.m3u8":
			audios.Add(1)
			fmt.Fprintf(w, `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:6
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,%s",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
#EXT-X-MAP:URI="audio-init.mp4"
#EXTINF:1.0,
audio-seg1.m4s
#EXT-X-ENDLIST
`, audioPSSH)
		case "/video-init.mp4":
			_, _ = w.Write(videoInit)
		case "/video-seg1.m4s":
			if r.URL.Query().Get("accessKey") != "cdn-token" {
				http.Error(w, "missing accessKey", http.StatusForbidden)
				return
			}
			_, _ = w.Write(videoFrag)
		case "/video-seg2.m4s":
			if r.URL.Query().Get("accessKey") != "cdn-token" {
				http.Error(w, "missing accessKey", http.StatusForbidden)
				return
			}
			_, _ = w.Write(videoFrag2)
		case "/audio-init.mp4":
			_, _ = w.Write(audioInit)
		case "/audio-seg1.m4s":
			if r.URL.Query().Get("accessKey") != "cdn-token" {
				http.Error(w, "missing accessKey", http.StatusForbidden)
				return
			}
			_, _ = w.Write(audioFrag)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var attemptedPrimary, attemptedBackup bool
	live := &fakeDRMLiveProvider{
		masterURL: srv.URL + "/master.m3u8",
		hc:        srv.Client(),
		onLicense: func(_ context.Context, _, _, keyURI string, challenge []byte, _ int) ([]byte, error) {
			// Primary L1 device carries model "PrimaryL1" in its plaintext ClientIdentification.
			if bytes.Contains(challenge, []byte("PrimaryL1")) {
				attemptedPrimary = true
				return nil, ampapi.LicenseError{KeySystem: ampapi.KeySystemWidevine, Status: -1021, ErrorCode: "-42191"}
			}
			attemptedBackup = true
			if strings.Contains(keyURI, videoPSSH) {
				return testSignWidevineLicense(t, &backupPriv.PublicKey, challenge, videoKID, videoCK), nil
			}
			return testSignWidevineLicense(t, &backupPriv.PublicKey, challenge, audioKID, audioCK), nil
		},
	}

	drmStore, err := drm.NewStore(filepath.Join(t.TempDir(), "drm"), nil)
	if err != nil {
		t.Fatalf("drm.NewStore: %v", err)
	}
	c1, err := drmStore.Import(t.Context(), "primary.wvd", wvdPrimary, false)
	if err != nil {
		t.Fatalf("import primary: %v", err)
	}
	c2, err := drmStore.Import(t.Context(), "backup.wvd", wvdBackup, false)
	if err != nil {
		t.Fatalf("import backup: %v", err)
	}
	if _, err := drmStore.SetOrder([]string{c1.ID, c2.ID}); err != nil {
		t.Fatalf("SetOrder: %v", err)
	}

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.EmbedCover = false
	cfg.Download.MusicVideoQuality = config.MusicVideoQuality2160p
	cfg.Download.MusicVideoCodec = config.MusicVideoCodecH264 // 4K locks effective codec to HEVC
	cfg.Download.MusicVideoDynamicRange = config.MusicVideoRangeHDR
	cfg.Download.MusicVideoAudio = config.MusicVideoAudioAtmos

	mv := applemusic.Song{
		ID:               "1677888865",
		Kind:             applemusic.TypeVideo,
		Name:             "Faint (4K UPGRADE)",
		ArtistName:       "LINKIN PARK",
		DurationInMillis: 1000,
	}
	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper},
		http:    srv.Client(),
	})
	d.SetDRM(drmStore, live)

	reporter := &recordingReporter{}
	job := domain.Job{
		ID:           "job-mv-hls-4k",
		Input:        "https://music.apple.com/jp/music-video/faint/1677888865",
		CanonicalKey: "music-video:jp:1677888865",
	}
	if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
		t.Logf("licenseCalls=%v attemptedPrimary=%v attemptedBackup=%v events=%d", live.licenseCalls, attemptedPrimary, attemptedBackup, len(reporter.events))
		for _, ev := range reporter.events {
			t.Logf("  ev type=%s phase=%s msg=%s", ev.Type, ev.Phase, ev.Message)
		}
		t.Fatalf("ProcessJob(hls 4k): %v", err)
	}

	if !attemptedPrimary || !attemptedBackup {
		t.Fatalf("expected pool failover primary->backup, got primary=%v backup=%v", attemptedPrimary, attemptedBackup)
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemCompleted {
		t.Fatalf("final status = %s, want completed", final.Status)
	}
	got := drmStore.Snapshot().Credentials
	if got[0].Status != drm.StatusLocalOK || got[1].Status != drm.StatusVerified || got[1].VerifiedAt == "" {
		t.Fatalf("expected only the successful backup device to be verified: %+v", got)
	}
	if !strings.HasSuffix(final.OutputPath, ".mp4") {
		t.Fatalf("OutputPath = %q, want .mp4 suffix", final.OutputPath)
	}
	if final.Codec != "hevc" {
		t.Fatalf("Codec = %q, want hevc", final.Codec)
	}
	if final.SampleRate != 48000 {
		t.Fatalf("SampleRate = %d, want 48000", final.SampleRate)
	}
	if !strings.Contains(final.StatusMessage, "2160p HDR10 · Atmos") {
		t.Fatalf("StatusMessage = %q, want 2160p HDR10 · Atmos", final.StatusMessage)
	}

	// Verify on-disk container tags (stik=6 + metadata) and disk probe (2160p HEVC .mp4).
	rawOut, err := os.ReadFile(final.OutputPath)
	if err != nil {
		t.Fatalf("read output mp4: %v", err)
	}
	tags, err := ammp4.ReadTags(bytes.NewReader(rawOut), int64(len(rawOut)))
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if tags.MediaType != ammp4.MediaTypeMusicVideo || tags.Title != mv.Name || tags.Artist != mv.ArtistName {
		t.Fatalf("unexpected tags = %+v", tags)
	}
	probed := readAdoptedAudioInfo(final.OutputPath)
	if probed.codec != "hevc" || probed.quality != "2160p" || probed.sampleRate != 48000 {
		t.Fatalf("readAdoptedAudioInfo(.mp4) = %+v, want codec=hevc quality=2160p sampleRate=48000", probed)
	}

	// Second run with overwrite_existing=false adopts existing .mp4 without re-requesting licenses.
	beforeCalls := len(live.licenseCalls)
	reporter2 := &recordingReporter{}
	job2 := job
	job2.ID = "job-mv-hls-4k-skip"
	if err := d.ProcessJob(t.Context(), job2, reporter2); err != nil {
		t.Fatalf("second ProcessJob(hls 4k): %v", err)
	}
	final2 := reporter2.items[len(reporter2.items)-1]
	if final2.Status != domain.ItemSkipped || final2.Codec != "hevc" {
		t.Fatalf("second run item = %+v, want skipped hevc", final2)
	}
	// Note: video key acquisition happens before claimOutput only if not pre-adopted,
	// so verify the file on disk was preserved intact.
	afterOut, err := os.ReadFile(final.OutputPath)
	if err != nil || !bytes.Equal(rawOut, afterOut) {
		t.Fatalf("expected existing .mp4 preserved untouched on overwrite_existing=false (calls %d->%d)", beforeCalls, len(live.licenseCalls))
	}

	// The same policy and credential failover must work without the file
	// pipeline, including independent audio selection, key caching, and random access.
	catCtx := mvstream.WithKeyCache(mvstream.WithCatalog(t.Context(), &mvstream.Catalog{}), &mvstream.KeyCache{})
	req := mvstream.Request{VideoID: mv.ID, Quality: "best", Enhanced: true, DiscoverOnly: true}
	beforeCalls = len(live.licenseCalls)
	masters.Store(0)
	audios.Store(0)
	menu, err := d.ResolveHLSVideo(catCtx, req, cfg.Download)
	if err != nil || menu.HLS != nil || len(menu.Available) == 0 || len(live.licenseCalls) != beforeCalls || audios.Load() != 0 {
		t.Fatalf("menu prepared streams: %v %v", menu.Available, err)
	}
	if len(menu.AudioTracks) == 0 {
		t.Fatalf("expected menu to advertise HLS audio tracks, got none")
	}
	req.DiscoverOnly, req.Quality = false, "2160p"
	res, err := d.ResolveHLSVideo(catCtx, req, cfg.Download)
	if err != nil || res.HLS == nil || res.Quality != "2160p" || res.HLS.Audio.Codec != "ec-3" ||
		!bytes.Equal(res.HLS.Video.Key, videoCK) || !bytes.Equal(res.HLS.Audio.Key, audioCK) {
		t.Fatalf("resolve enhanced video: quality %q, err %v", res.Quality, err)
	}
	if res.AudioGroup == "" || len(res.AudioTracks) == 0 {
		t.Fatalf("expected AudioGroup & AudioTracks populated, got group=%q tracks=%+v", res.AudioGroup, res.AudioTracks)
	}
	callsAfterFirst := len(live.licenseCalls)
	if _, err := d.ResolveHLSVideo(catCtx, req, cfg.Download); err != nil || masters.Load() != 1 || audios.Load() != 1 {
		t.Fatalf("repeated selection: masters=%d audio=%d err=%v", masters.Load(), audios.Load(), err)
	}
	if len(live.licenseCalls) != callsAfterFirst {
		t.Fatalf("key cache did not reuse licenses: before=%d after=%d", callsAfterFirst, len(live.licenseCalls))
	}
	reader, err := mvstream.Open(t.Context(), srv.Client(), res.HLS)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reader.Video.Read(t.Context(), 1); err != nil || !bytes.Equal(got, videoFrag2) {
		t.Fatalf("direct second fragment: got %d bytes, err %v", len(got), err)
	}
	req.AVCOnly = true
	beforeCalls = len(live.licenseCalls)
	if _, err := d.ResolveHLSVideo(catCtx, req, cfg.Download); err == nil || len(live.licenseCalls) != beforeCalls {
		t.Fatal("must exclude 4K HEVC before license acquisition on AVC-only hosts")
	}
}

func TestProcessMusicVideoHLSAllKeysFailFallsBackToClassic(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x11}, 16), IV: bytes.Repeat([]byte{0x22}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x33}, 16), IV: bytes.Repeat([]byte{0x44}, 16)}
	videoPlain := bytes.Repeat([]byte("CLASSIC-FALLBACK-V"), 4)
	audioPlain := bytes.Repeat([]byte("CLASSIC-FALLBACK-A"), 4)
	classicBytes := makeSyntheticClassicM4VForTest([][]byte{videoPlain}, [][]byte{audioPlain}, videoKey, audioKey)

	var triedSD atomic.Bool
	videoPSSH := testWidevinePSSHBase64(bytes.Repeat([]byte{0x99}, 16))
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			fmt.Fprintf(w, `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-stereo-256",NAME="English",CHANNELS="2",DEFAULT=YES,URI="%s/audio.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=18000000,RESOLUTION=3840x2160,FRAME-RATE=23.976,CODECS="hvc1.2.4.L150.B0,mp4a.40.2",VIDEO-RANGE=SDR,AUDIO="audio-stereo-256",ALLOWED-CPC="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed:WIDEVINE_HARDWARE"
%s/video-4k.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,FRAME-RATE=23.976,CODECS="avc1.640028,mp4a.40.2",VIDEO-RANGE=SDR,AUDIO="audio-stereo-256"
%s/video-1080p.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=862x362,CODECS="avc1.64001f,mp4a.40.2",AUDIO="audio-stereo-256"
%s/video-sd.m3u8
`, srv.URL, srv.URL, srv.URL, srv.URL)
		case "/video-sd.m3u8":
			triedSD.Store(true)
			http.NotFound(w, r)
		case "/video-4k.m3u8", "/video-1080p.m3u8":
			fmt.Fprintf(w, `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:6
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,%s",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
#EXT-X-MAP:URI="%s/init.mp4"
#EXTINF:1.0,
%s/seg1.m4s
#EXT-X-ENDLIST
`, videoPSSH, srv.URL, srv.URL)
		case "/classic-1080p.m4v":
			if !triedSD.Load() {
				t.Error("Classic started before HLS SD was exhausted")
			}
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "classic-1080p.m4v", time.Time{}, bytes.NewReader(classicBytes))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	wvd, _ := testBuildWVD(t, widevine.SecurityLevelL1, 22586, "VendorC", "RevokedL1")
	live := &fakeDRMLiveProvider{
		masterURL: srv.URL + "/master.m3u8",
		hc:        srv.Client(),
		onLicense: func(_ context.Context, _, _, _ string, _ []byte, _ int) ([]byte, error) {
			return nil, ampapi.LicenseError{KeySystem: ampapi.KeySystemWidevine, Status: -1021, ErrorCode: "-42191"}
		},
	}
	drmStore, err := drm.NewStore(filepath.Join(t.TempDir(), "drm"), nil)
	if err != nil {
		t.Fatalf("drm.NewStore: %v", err)
	}
	if _, err := drmStore.Import(t.Context(), "revoked.wvd", wvd, false); err != nil {
		t.Fatalf("import wvd: %v", err)
	}

	mv := applemusic.Song{
		ID:               "1677888866",
		Kind:             applemusic.TypeVideo,
		Name:             "Fallback Test",
		ArtistName:       "Test Artist",
		DurationInMillis: 1000,
	}
	disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Title: mv.Name,
		Assets: []amclassic.ClassicAsset{{
			Flavor:        "1080p",
			URL:           srv.URL + "/classic-1080p.m4v",
			FileSize:      int64(len(classicBytes)),
			FileExtension: "m4v",
			Kind:          "music-video",
			Sinfs:         []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}},
		}},
		DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
			return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
		},
	})

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.EmbedCover = false

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
		http:    srv.Client(),
	})
	d.SetDRM(drmStore, live)

	reporter := &recordingReporter{}
	job := domain.Job{
		ID:           "job-mv-hls-fallback",
		Input:        "https://music.apple.com/jp/music-video/fallback-test/1677888866",
		CanonicalKey: "music-video:jp:1677888866",
	}
	if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
		t.Fatalf("ProcessJob(hls fallback to classic): %v", err)
	}
	if got := len(live.licenseCalls); got != 2 {
		t.Fatalf("got %d device attempts, want 4K and 1080p before Classic 1080p", got)
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemCompleted {
		t.Fatalf("final status = %s, want completed", final.Status)
	}
	if !strings.HasSuffix(final.OutputPath, ".m4v") {
		t.Fatalf("OutputPath = %q, want .m4v Classic fallback", final.OutputPath)
	}
	if final.Codec != "h264" {
		t.Fatalf("Codec = %q, want h264", final.Codec)
	}
	if final.CodecFallback == nil || !final.CodecFallback.IsDowngrade || final.CodecFallback.RequestedCodec != "2160p" || final.CodecFallback.ActualCodec != "1080p" {
		t.Fatalf("CodecFallback = %+v, want 2160p -> 1080p downgrade", final.CodecFallback)
	}
	outBytes, err := os.ReadFile(final.OutputPath)
	if err != nil {
		t.Fatalf("read fallback m4v: %v", err)
	}
	if !bytes.Contains(outBytes, videoPlain) || !bytes.Contains(outBytes, audioPlain) {
		t.Fatalf("fallback Classic .m4v missing decrypted payloads")
	}
	tags, err := ammp4.ReadTags(bytes.NewReader(outBytes), int64(len(outBytes)))
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if tags.MediaType != ammp4.MediaTypeMusicVideo {
		t.Fatalf("fallback MediaType = %d, want MediaTypeMusicVideo", tags.MediaType)
	}
}

func TestInheritPlaylistQuery(t *testing.T) {
	t.Parallel()
	const pl = "https://mvod.itunes.apple.com/path/video.m3u8?accessKey=secret123"
	cases := []struct {
		name, resource, want string
	}{
		{
			name:     "same origin inherits accessKey",
			resource: "https://mvod.itunes.apple.com/path/seg1.m4s",
			want:     "https://mvod.itunes.apple.com/path/seg1.m4s?accessKey=secret123",
		},
		{
			name:     "existing query preserved",
			resource: "https://mvod.itunes.apple.com/path/seg1.m4s?accessKey=own",
			want:     "https://mvod.itunes.apple.com/path/seg1.m4s?accessKey=own",
		},
		{
			name:     "cross origin never leaks query",
			resource: "https://other.example.com/path/seg1.m4s",
			want:     "https://other.example.com/path/seg1.m4s",
		},
	}
	for _, tc := range cases {
		if got := mvstream.ResourceURL(pl, tc.resource); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestHLSSegmentIntegrityRejectsEmptyIgnoredRangeAndShortReads(t *testing.T) {
	t.Parallel()

	videoKID := bytes.Repeat([]byte{0x21}, 16)
	audioKID := bytes.Repeat([]byte{0x43}, 16)
	videoCK := bytes.Repeat([]byte{0x65}, 16)
	audioCK := bytes.Repeat([]byte{0x87}, 16)

	wvd, priv := testBuildWVD(t, widevine.SecurityLevelL1, 22590, "VendorIntegrity", "TestL1")
	videoInit, videoFrag1 := testBuildSyntheticFMP4("vide", "hvc1", 24000, 3840, 2160, bytes.Repeat([]byte("VID-SEG1-DATA"), 4))
	videoFrag2 := testBuildSyntheticFMP4Fragment(2, 24000, 24000, bytes.Repeat([]byte("VID-SEG2-DATA"), 4))
	audioInit, audioFrag := testBuildSyntheticFMP4("soun", "mp4a", 48000, 0, 0, bytes.Repeat([]byte("AUD-SEG1-DATA"), 4))
	combinedVideo := bytes.Join([][]byte{videoInit, videoFrag1, videoFrag2}, nil)

	videoPSSH := testWidevinePSSHBase64(videoKID)
	audioPSSH := testWidevinePSSHBase64(audioKID)

	modes := []struct {
		name string
	}{
		{name: "empty_trailing_segment"},
		{name: "range_ignored_returns_200"},
		{name: "short_content_length_response"},
	}

	for _, tc := range modes {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/master.m3u8":
					fmt.Fprintf(w, `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-stereo-256",NAME="English",CHANNELS="2",DEFAULT=YES,URI="%s/audio.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=18000000,RESOLUTION=3840x2160,FRAME-RATE=23.976,CODECS="hvc1.2.4.L150.B0,mp4a.40.2",VIDEO-RANGE=SDR,AUDIO="audio-stereo-256"
%s/video.m3u8
`, srv.URL, srv.URL)
				case "/video.m3u8":
					if tc.name == "range_ignored_returns_200" {
						fmt.Fprintf(w, `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:6
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,%s",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
#EXT-X-MAP:URI="video-combined.mp4",BYTERANGE="%d@0"
#EXTINF:1.0,
#EXT-X-BYTERANGE:%d@%d
video-combined.mp4
#EXTINF:1.0,
#EXT-X-BYTERANGE:%d@%d
video-combined.mp4
#EXT-X-ENDLIST
`, videoPSSH, len(videoInit), len(videoFrag1), len(videoInit), len(videoFrag2), len(videoInit)+len(videoFrag1))
						return
					}
					fmt.Fprintf(w, `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:6
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,%s",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
#EXT-X-MAP:URI="video-init.mp4"
#EXTINF:1.0,
video-seg1.m4s
#EXTINF:1.0,
video-seg2.m4s
#EXT-X-ENDLIST
`, videoPSSH)
				case "/audio.m3u8":
					fmt.Fprintf(w, `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:6
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,%s",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
#EXT-X-MAP:URI="audio-init.mp4"
#EXTINF:1.0,
audio-seg1.m4s
#EXT-X-ENDLIST
`, audioPSSH)
				case "/video-init.mp4":
					_, _ = w.Write(videoInit)
				case "/video-seg1.m4s":
					_, _ = w.Write(videoFrag1)
				case "/video-seg2.m4s":
					switch tc.name {
					case "empty_trailing_segment":
						w.WriteHeader(http.StatusOK)
					case "short_content_length_response":
						// Advertise full fragment length, write only half, then close connection abruptly.
						hj, ok := w.(http.Hijacker)
						if !ok {
							t.Errorf("ResponseWriter does not support Hijacker")
							return
						}
						conn, rw, err := hj.Hijack()
						if err != nil {
							t.Errorf("Hijack: %v", err)
							return
						}
						partial := videoFrag2[:len(videoFrag2)/2]
						_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(videoFrag2))
						_, _ = rw.Write(partial)
						_ = rw.Flush()
						_ = conn.Close()
					}
				case "/video-combined.mp4":
					// Intentionally ignore Range header and return 200 OK with the full file.
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(combinedVideo)
				case "/audio-init.mp4":
					_, _ = w.Write(audioInit)
				case "/audio-seg1.m4s":
					_, _ = w.Write(audioFrag)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			live := &fakeDRMLiveProvider{
				masterURL: srv.URL + "/master.m3u8",
				hc:        srv.Client(),
				onLicense: func(_ context.Context, _, _, keyURI string, challenge []byte, _ int) ([]byte, error) {
					if strings.Contains(keyURI, videoPSSH) {
						return testSignWidevineLicense(t, &priv.PublicKey, challenge, videoKID, videoCK), nil
					}
					return testSignWidevineLicense(t, &priv.PublicKey, challenge, audioKID, audioCK), nil
				},
			}
			drmStore, err := drm.NewStore(filepath.Join(t.TempDir(), "drm"), nil)
			if err != nil {
				t.Fatalf("drm.NewStore: %v", err)
			}
			if _, err := drmStore.Import(t.Context(), "test-l1.wvd", wvd, false); err != nil {
				t.Fatalf("import wvd: %v", err)
			}

			outDir := t.TempDir()
			cfg := config.Default()
			cfg.Download.DownloadsDir = outDir
			cfg.Download.TempDir = t.TempDir()
			cfg.Download.EmbedCover = false
			cfg.Download.MaxAttempts = 1
			cfg.Download.MusicVideoQuality = "2160p"
			cfg.Download.MusicVideoCodec = "hevc"
			cfg.Download.MusicVideoDynamicRange = "sdr"
			cfg.Download.MusicVideoAudio = "aac"

			mv := applemusic.Song{ID: "1677888899", Kind: applemusic.TypeVideo, Name: "Corrupt Test", ArtistName: "Artist", DurationInMillis: 2000}
			d := newTestDownloader(&Downloader{
				cfg:     cfg,
				catalog: fakeMusicVideoCatalog{mv: mv},
				wrapper: fakeDownloaderWrapper{status: readyWrapper},
				http:    srv.Client(),
			})
			d.SetDRM(drmStore, live)

			job := domain.Job{
				ID:           "job-mv-corrupt-" + tc.name,
				Input:        "https://music.apple.com/jp/music-video/corrupt/1677888899",
				CanonicalKey: "music-video:jp:1677888899",
			}
			reporter := &recordingReporter{}
			if err := d.ProcessJob(t.Context(), job, reporter); err == nil {
				t.Fatalf("%s: ProcessJob succeeded, want segment integrity error", tc.name)
			}
			entries, _ := os.ReadDir(outDir)
			if len(entries) > 0 {
				t.Fatalf("%s: incomplete output files committed in %q: %v", tc.name, outDir, entries)
			}
		})
	}
}

func TestMixedCPCDeviceSelection(t *testing.T) {
	t.Parallel()
	pr := drm.Credential{Kind: drm.KindPlayReady, Enabled: true, MaxQuality: drm.Quality1080p}
	pr4K := drm.Credential{Kind: drm.KindPlayReady, Enabled: true, MaxQuality: drm.Quality2160p}
	wv := drm.Credential{Kind: drm.KindWidevine, Enabled: true, MaxQuality: drm.Quality1080p}
	hd := hls.VideoVariant{URI: "hd", Width: 1912, Height: 804, HDCP: "TYPE-0", AllowedCPC: hls.PlayReadyKeyFormat + ":SL2000," + hls.WidevineKeyFormat + ":WIDEVINE_HARDWARE"}
	hdHard := hls.VideoVariant{URI: "hd-hard", Width: 1912, Height: 804, HDCP: "TYPE-1", AllowedCPC: hls.PlayReadyKeyFormat + ":SL3000," + hls.WidevineKeyFormat + ":WIDEVINE_HARDWARE"}
	variants := []hls.VideoVariant{{URI: "sd", Width: 862, Height: 362}, hd}
	for _, tc := range []struct {
		dev  drm.Credential
		want string
	}{{pr, "hd"}, {wv, "hd"}} {
		got, err := selectMVVideoVariants(variants, config.Default().Download, drm.ComputeCapabilities([]drm.Credential{tc.dev}))
		if err != nil || len(got) == 0 || got[0].URI != tc.want {
			t.Errorf("first variant for %s: %+v, %v", tc.dev.Kind, got, err)
		}
	}
	// HDCP=TYPE-1 / SL3000 hardware HD stays restricted to hardware devices.
	hardVariants := []hls.VideoVariant{{URI: "sd", Width: 862, Height: 362}, hdHard}
	for _, tc := range []struct {
		dev  drm.Credential
		want string
	}{{pr4K, "hd-hard"}, {wv, "sd"}} {
		got, err := selectMVVideoVariants(hardVariants, config.Default().Download, drm.ComputeCapabilities([]drm.Credential{tc.dev}))
		if err != nil || len(got) == 0 || got[0].URI != tc.want {
			t.Errorf("first hardware-HD variant for %s: %+v, %v", tc.dev.Kind, got, err)
		}
	}
	devs := []drm.LoadedDevice{{Credential: wv}, {Credential: pr4K}}
	pl := hls.EncryptedMediaPlaylist{Keys: []hls.DRMKey{{Format: hls.WidevineKeyFormat}, {Format: hls.PlayReadyKeyFormat}}}
	if got := compatibleDevicesForVariant(devs, hdHard, pl); len(got) != 1 || got[0].Credential.Kind != drm.KindPlayReady {
		t.Fatal("expected only PlayReady SL3000 on HDCP=TYPE-1 HD")
	}
	pl.Keys = pl.Keys[:1]
	if len(compatibleDevicesForVariant(devs, hdHard, pl)) != 0 {
		t.Fatal("device selected without a matching media key")
	}
}

func TestSelectMVVideoVariantsStrictSDRAnd4KHEVC(t *testing.T) {
	t.Parallel()

	variants := []hls.VideoVariant{
		{URI: "https://cdn.example/4k-avc-sdr.m3u8", Width: 3840, Height: 2160, Bandwidth: 22000000, Codecs: "avc1.640033,mp4a.40.2", VideoRange: "SDR"},
		{URI: "https://cdn.example/4k-hevc-hdr.m3u8", Width: 3840, Height: 2160, Bandwidth: 20000000, Codecs: "hvc1.2.4.L150.B0,mp4a.40.2", VideoRange: "PQ"},
		{URI: "https://cdn.example/4k-hevc-dv.m3u8", Width: 3840, Height: 2160, Bandwidth: 21000000, Codecs: "dvh1.05.06,mp4a.40.2", VideoRange: "PQ"},
		{URI: "https://cdn.example/1080-hevc-hdr.m3u8", Width: 1920, Height: 1080, Bandwidth: 9000000, Codecs: "hvc1.2.4.L120.B0,mp4a.40.2", VideoRange: "PQ"},
		{URI: "https://cdn.example/1080-hevc-sdr.m3u8", Width: 1920, Height: 1080, Bandwidth: 8000000, Codecs: "hvc1.1.6.L120.B0,mp4a.40.2", VideoRange: "SDR"},
		{URI: "https://cdn.example/1080-avc-sdr.m3u8", Width: 1920, Height: 1080, Bandwidth: 6000000, Codecs: "avc1.640028,mp4a.40.2", VideoRange: "SDR"},
	}
	caps := drm.Capabilities{HasEnabled: true, Can4K: true, CanPlayReady4K: true, CanWidevine4K: true}

	// 1) SDR-only must strictly exclude all HDR/DV variants AND 4K non-HEVC (4k-avc-sdr).
	cfgSDR := config.Default().Download
	cfgSDR.MusicVideoQuality = "2160p"
	cfgSDR.MusicVideoCodec = "hevc"
	cfgSDR.MusicVideoDynamicRange = "sdr"
	gotSDR, err := selectMVVideoVariants(variants, cfgSDR, caps)
	if err != nil {
		t.Fatalf("selectMVVideoVariants(sdr): %v", err)
	}
	if len(gotSDR) != 2 {
		t.Fatalf("sdr variants len = %d, want 2 (1080 HEVC SDR + 1080 AVC SDR): %+v", len(gotSDR), gotSDR)
	}
	for _, v := range gotSDR {
		if !v.IsSDR() {
			t.Errorf("sdr policy leaked non-SDR variant: %s (%s)", v.URI, v.VideoRange)
		}
		if v.EffectiveHeight() >= 2160 && !v.IsHEVC() {
			t.Errorf("4K policy leaked non-HEVC variant: %s (%s)", v.URI, v.Codecs)
		}
	}

	// 2) SDR-only against an HDR-only manifest must return ErrNoVariants instead of picking HDR.
	hdrOnly := []hls.VideoVariant{variants[1], variants[2], variants[3]}
	if got, err := selectMVVideoVariants(hdrOnly, cfgSDR, caps); err == nil {
		t.Fatalf("selectMVVideoVariants(sdr on HDR-only) = %+v, want error", got)
	}

	// 3) HDR 2160p keeps 4K HEVC and excludes 4K non-HEVC (4k-avc-sdr).
	cfgHDR := config.Default().Download
	cfgHDR.MusicVideoQuality = "2160p"
	cfgHDR.MusicVideoCodec = "h264" // 4K must still lock to HEVC and drop 4K AVC
	cfgHDR.MusicVideoDynamicRange = "hdr"
	gotHDR, err := selectMVVideoVariants(variants, cfgHDR, caps)
	if err != nil {
		t.Fatalf("selectMVVideoVariants(hdr): %v", err)
	}
	if gotHDR[0].URI != "https://cdn.example/4k-hevc-hdr.m3u8" {
		t.Fatalf("top 4K HDR variant = %s, want 4k-hevc-hdr", gotHDR[0].URI)
	}
	for _, v := range gotHDR {
		if v.URI == "https://cdn.example/4k-avc-sdr.m3u8" {
			t.Errorf("4K non-HEVC variant should have been excluded")
		}
	}
}

func TestProcessMusicVideoClassicRespectsMaxQualityCap(t *testing.T) {
	t.Parallel()

	videoKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x12}, 16), IV: bytes.Repeat([]byte{0x23}, 16)}
	audioKey := amclassic.TrackKey{Key: bytes.Repeat([]byte{0x34}, 16), IV: bytes.Repeat([]byte{0x45}, 16)}
	video720Plain := bytes.Repeat([]byte("CLASSIC-720P-V"), 4)
	audio720Plain := bytes.Repeat([]byte("CLASSIC-720P-A"), 4)
	classic720Bytes := makeSyntheticClassicM4VForTest([][]byte{video720Plain}, [][]byte{audio720Plain}, videoKey, audioKey)

	t.Run("hls_fallback_respects_720p_cap", func(t *testing.T) {
		t.Parallel()

		var mu sync.Mutex
		var requested1080 bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/master.m3u8":
				http.Error(w, "hls unavailable", http.StatusServiceUnavailable)
			case "/classic-1080p.m4v":
				mu.Lock()
				requested1080 = true
				mu.Unlock()
				http.Error(w, "should never request 1080p under 720p cap", http.StatusInternalServerError)
			case "/classic-720p.m4v":
				w.Header().Set("Content-Type", "video/mp4")
				http.ServeContent(w, r, "classic-720p.m4v", time.Time{}, bytes.NewReader(classic720Bytes))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		wvd, _ := testBuildWVD(t, widevine.SecurityLevelL3, 4464, "VendorCap", "CapL3")
		live := &fakeDRMLiveProvider{masterURL: srv.URL + "/master.m3u8", hc: srv.Client()}
		drmStore, err := drm.NewStore(filepath.Join(t.TempDir(), "drm"), nil)
		if err != nil {
			t.Fatalf("drm.NewStore: %v", err)
		}
		if _, err := drmStore.Import(t.Context(), "cap-l3.wvd", wvd, false); err != nil {
			t.Fatalf("import wvd: %v", err)
		}

		mv := applemusic.Song{ID: "1677888871", Kind: applemusic.TypeVideo, Name: "Cap 720p", ArtistName: "Cap Artist", DurationInMillis: 1000}
		disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
			Title: mv.Name,
			Assets: []amclassic.ClassicAsset{
				{Flavor: "1080p", URL: srv.URL + "/classic-1080p.m4v", FileSize: 999999, FileExtension: "m4v", Kind: "music-video", Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}}},
				{Flavor: "hdmv", URL: srv.URL + "/classic-720p.m4v", FileSize: int64(len(classic720Bytes)), FileExtension: "m4v", Kind: "music-video", Sinfs: []amclassic.SinfEntry{{ID: 2, Sinf2: []byte{1}}}},
			},
			DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
				return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
			},
		})

		cfg := config.Default()
		cfg.Download.DownloadsDir = t.TempDir()
		cfg.Download.TempDir = t.TempDir()
		cfg.Download.EmbedCover = false
		cfg.Download.MusicVideoQuality = "720p"

		d := newTestDownloader(&Downloader{
			cfg:     cfg,
			catalog: fakeMusicVideoCatalog{mv: mv},
			wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
			http:    srv.Client(),
		})
		d.SetDRM(drmStore, live)

		job := domain.Job{
			ID:           "job-mv-cap-720p",
			Input:        "https://music.apple.com/jp/music-video/cap/1677888871",
			CanonicalKey: "music-video:jp:1677888871",
		}
		reporter := &recordingReporter{}
		if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
			t.Fatalf("ProcessJob(720p cap): %v", err)
		}
		mu.Lock()
		got1080 := requested1080
		mu.Unlock()
		if got1080 {
			t.Fatal("Classic fallback requested 1080p asset despite 720p max quality cap")
		}
		final := reporter.items[len(reporter.items)-1]
		if final.Status != domain.ItemCompleted || !strings.Contains(final.StatusMessage, "720p") {
			t.Fatalf("final item = %+v, want completed 720p", final)
		}
	})

	t.Run("job_override_720p_cap_blocks_1080p_upgrade", func(t *testing.T) {
		t.Parallel()

		var mu sync.Mutex
		var requested1080 bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/classic-1080p.m4v":
				mu.Lock()
				requested1080 = true
				mu.Unlock()
				w.Header().Set("Content-Type", "video/mp4")
				http.ServeContent(w, r, "classic-1080p.m4v", time.Time{}, bytes.NewReader(classic720Bytes))
			case "/classic-720p.m4v":
				http.Error(w, "720p broken", http.StatusNotFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		mv := applemusic.Song{ID: "1677888872", Kind: applemusic.TypeVideo, Name: "Override 720p", ArtistName: "Cap Artist", DurationInMillis: 1000}
		disp := amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
			Title: mv.Name,
			Assets: []amclassic.ClassicAsset{
				{Flavor: "1080p", URL: srv.URL + "/classic-1080p.m4v", FileSize: 999999, FileExtension: "m4v", Kind: "music-video", Sinfs: []amclassic.SinfEntry{{ID: 1, Sinf2: []byte{1}}}},
				{Flavor: "hdmv", URL: srv.URL + "/classic-720p.m4v", FileSize: int64(len(classic720Bytes)), FileExtension: "m4v", Kind: "music-video", Sinfs: []amclassic.SinfEntry{{ID: 2, Sinf2: []byte{1}}}},
			},
			DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
				return map[string]amclassic.TrackKey{"video": videoKey, "audio": audioKey}, nil
			},
		})

		cfg := config.Default()
		cfg.Download.DownloadsDir = t.TempDir()
		cfg.Download.TempDir = t.TempDir()
		cfg.Download.EmbedCover = false
		cfg.Download.MusicVideoQuality = "2160p"
		cfg.Download.MaxAttempts = 1

		d := newTestDownloader(&Downloader{
			cfg:     cfg,
			catalog: fakeMusicVideoCatalog{mv: mv},
			wrapper: fakeDownloaderWrapper{status: readyWrapper, classicDispatch: disp},
			http:    srv.Client(),
		})

		q720 := "720p"
		job := domain.Job{
			ID:           "job-mv-override-720p",
			Input:        "https://music.apple.com/jp/music-video/override/1677888872",
			CanonicalKey: "music-video:jp:1677888872",
			Overrides:    &config.DownloadOverrides{MusicVideoQuality: &q720},
		}
		reporter := &recordingReporter{}
		if err := d.ProcessJob(t.Context(), job, reporter); err == nil {
			t.Fatal("ProcessJob succeeded by upgrading to 1080p despite 720p override cap")
		}
		mu.Lock()
		got1080 := requested1080
		mu.Unlock()
		if got1080 {
			t.Fatal("Classic downloader requested 1080p asset despite 720p per-job override cap")
		}
	})
}

type fakeFairPlayDRMLiveProvider struct {
	fakeDRMLiveProvider
	keyServerURL string
	keyCertURL   string
	fpCalls      []string
	onFairPlay   func(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error)
}

func (f *fakeFairPlayDRMLiveProvider) WebPlaybackMusicVideo(_ context.Context, _ string) (ampapi.WebPlaybackVideo, error) {
	return ampapi.WebPlaybackVideo{
		HLSPlaylistURL: f.masterURL,
		KeyServerURL:   f.keyServerURL,
		KeyCertURL:     f.keyCertURL,
	}, nil
}

func (f *fakeFairPlayDRMLiveProvider) AcquireFairPlayMusicVideoKey(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
	f.mu.Lock()
	f.fpCalls = append(f.fpCalls, keyURI)
	f.mu.Unlock()
	return f.onFairPlay(ctx, adamID, keyURI, opts)
}

// testBuildCBCSVideoFMP4 wraps a synthetic HEVC fMP4 init segment in a CBCS
// sinf/tenc box (with zero constant IV in tenc) and AES-128-CBC encrypts the
// single video sample with key+outOfBandIV so decryption succeeds only when
// NewSampleDecrypterWithIV overrides tenc's constant IV with outOfBandIV.
func testBuildCBCSVideoFMP4(t *testing.T, width, height uint32, plainSample, key, outOfBandIV []byte) (initSeg, fragSeg []byte) {
	t.Helper()
	if len(plainSample)%16 != 0 {
		t.Fatalf("plainSample len %d must be multiple of 16", len(plainSample))
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes.NewCipher: %v", err)
	}
	cipherSample := make([]byte, len(plainSample))
	cipher.NewCBCEncrypter(blk, outOfBandIV).CryptBlocks(cipherSample, plainSample)

	box := func(typ string, body []byte) []byte {
		out := make([]byte, 8+len(body))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], body)
		return out
	}

	ftyp := box("ftyp", []byte("isom\x00\x00\x00\x00isomiso2mp42"))
	mvhd := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhd[12:16], 1000)
	binary.BigEndian.PutUint32(mvhd[16:20], 1000)
	binary.BigEndian.PutUint32(mvhd[20:24], 0x00010000)
	binary.BigEndian.PutUint16(mvhd[24:26], 0x0100)
	binary.BigEndian.PutUint32(mvhd[36:40], 0x00010000)
	binary.BigEndian.PutUint32(mvhd[52:56], 0x00010000)
	binary.BigEndian.PutUint32(mvhd[68:72], 0x40000000)
	binary.BigEndian.PutUint32(mvhd[96:100], 2)

	tkhd := make([]byte, 84)
	tkhd[3] = 0x03
	binary.BigEndian.PutUint32(tkhd[12:16], 1)
	binary.BigEndian.PutUint32(tkhd[20:24], 1000)
	binary.BigEndian.PutUint32(tkhd[40:44], 0x00010000)
	binary.BigEndian.PutUint32(tkhd[56:60], 0x00010000)
	binary.BigEndian.PutUint32(tkhd[72:76], 0x40000000)
	binary.BigEndian.PutUint32(tkhd[76:80], width<<16)
	binary.BigEndian.PutUint32(tkhd[80:84], height<<16)

	mdhd := make([]byte, 24)
	binary.BigEndian.PutUint32(mdhd[12:16], 24000)
	binary.BigEndian.PutUint32(mdhd[16:20], 24000)
	hdlr := make([]byte, 25)
	copy(hdlr[8:12], "vide")

	// tenc v1: isProtected=1, perSampleIVSize=0, constantIVSize=16 (all zeros in init)
	tenc := make([]byte, 4+1+1+1+1+16+1+16)
	tenc[0] = 1 // version 1
	tenc[5] = 0 // full-sample CBC (0:0)
	tenc[6] = 1 // default_isProtected = 1
	tenc[7] = 0 // default_Per_Sample_IV_Size = 0
	// bytes 8..23 = KID (zeros)
	tenc[24] = 16 // default_constant_IV_size = 16
	// bytes 25..40 = wrong/zero constant IV (real IV must come out-of-band)

	schm := make([]byte, 12)
	copy(schm[4:8], "cbcs")
	binary.BigEndian.PutUint32(schm[8:12], 0x00010000)
	sinf := box("sinf", bytes.Join([][]byte{
		box("frma", []byte("hvc1")),
		box("schm", schm),
		box("schi", box("tenc", tenc)),
	}, nil))

	entryBody := make([]byte, 78)
	binary.BigEndian.PutUint16(entryBody[6:8], 1)
	binary.BigEndian.PutUint16(entryBody[24:26], uint16(width))
	binary.BigEndian.PutUint16(entryBody[26:28], uint16(height))
	binary.BigEndian.PutUint32(entryBody[28:32], 0x00480000)
	binary.BigEndian.PutUint32(entryBody[32:36], 0x00480000)
	binary.BigEndian.PutUint16(entryBody[40:42], 1)
	binary.BigEndian.PutUint16(entryBody[74:76], 0x0018)
	binary.BigEndian.PutUint16(entryBody[76:78], 0xFFFF)
	entryBody = append(entryBody, sinf...)
	entry := box("encv", entryBody)

	stsdP := make([]byte, 8+len(entry))
	binary.BigEndian.PutUint32(stsdP[4:8], 1)
	copy(stsdP[8:], entry)
	emptyTable := make([]byte, 8)
	stbl := box("stbl", bytes.Join([][]byte{
		box("stsd", stsdP),
		box("stts", emptyTable),
		box("stsc", emptyTable),
		box("stsz", make([]byte, 12)),
		box("stco", emptyTable),
	}, nil))
	drefP := make([]byte, 8)
	binary.BigEndian.PutUint32(drefP[4:8], 1)
	dinf := box("dinf", box("dref", append(drefP, box("url ", []byte{0, 0, 0, 1})...)))
	minf := box("minf", bytes.Join([][]byte{box("vmhd", make([]byte, 12)), dinf, stbl}, nil))
	mdia := box("mdia", bytes.Join([][]byte{box("mdhd", mdhd), box("hdlr", hdlr), minf}, nil))
	trak := box("trak", bytes.Join([][]byte{box("tkhd", tkhd), mdia}, nil))
	trex := make([]byte, 24)
	binary.BigEndian.PutUint32(trex[4:8], 1)
	binary.BigEndian.PutUint32(trex[8:12], 1)
	binary.BigEndian.PutUint32(trex[12:16], 24000)
	moov := box("moov", bytes.Join([][]byte{box("mvhd", mvhd), trak, box("mvex", box("trex", trex))}, nil))

	return bytes.Join([][]byte{ftyp, moov}, nil), testBuildSyntheticFMP4Fragment(1, 0, 24000, cipherSample)
}

func TestBuiltInFairPlayHLSMusicVideoWithoutExternalKeys(t *testing.T) {
	t.Parallel()

	videoKey := bytes.Repeat([]byte{0x41}, 16)
	videoIV := bytes.Repeat([]byte{0x52}, 16)
	audioKey := bytes.Repeat([]byte{0x63}, 16)
	audioIV := bytes.Repeat([]byte{0x74}, 16)

	plainVideo := bytes.Repeat([]byte("FAIRPLAY-HEVC108"), 4) // 64 bytes
	videoInit, videoFrag := testBuildCBCSVideoFMP4(t, 1920, 1080, plainVideo, videoKey, videoIV)
	audioInit, audioFrag := testBuildSyntheticFMP4("soun", "mp4a", 48000, 0, 0, bytes.Repeat([]byte("FAIRPLAY-AUDIO16"), 2))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-aac-256",NAME="AAC",DEFAULT=YES,AUTOSELECT=YES,URI="audio.m3u8"`,
				`#EXT-X-STREAM-INF:BANDWIDTH=21000000,RESOLUTION=3840x2160,CODECS="hvc1.2.4.L150.B0,mp4a.40.2",VIDEO-RANGE=PQ,HDCP-LEVEL=TYPE-1,ALLOWED-CPC="com.apple.streamingkeydelivery:AppleMain",AUDIO="audio-aac-256"`,
				"video-4k.m3u8",
				`#EXT-X-STREAM-INF:BANDWIDTH=9000000,RESOLUTION=1920x1080,CODECS="hvc1.2.4.L120.B0,mp4a.40.2",VIDEO-RANGE=PQ,HDCP-LEVEL=TYPE-0,ALLOWED-CPC="com.apple.streamingkeydelivery:AppleBaseline",AUDIO="audio-aac-256"`,
				"video-1080p.m3u8",
			}, "\n"))
		case "/video-1080p.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://mv-video-key",KEYFORMAT="com.apple.streamingkeydelivery",KEYFORMATVERSIONS="1"`,
				`#EXT-X-MAP:URI="video-init.mp4"`,
				"#EXTINF:1.0,",
				"video-seg1.m4s",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/audio.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://mv-audio-key",KEYFORMAT="com.apple.streamingkeydelivery",KEYFORMATVERSIONS="1"`,
				`#EXT-X-MAP:URI="audio-init.mp4"`,
				"#EXTINF:1.0,",
				"audio-seg1.m4s",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/video-init.mp4":
			_, _ = w.Write(videoInit)
		case "/video-seg1.m4s":
			_, _ = w.Write(videoFrag)
		case "/audio-init.mp4":
			_, _ = w.Write(audioInit)
		case "/audio-seg1.m4s":
			_, _ = w.Write(audioFrag)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	const wantKeyServer = "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/acquireWebPlaybackLicense"
	const wantCertURL = "https://itunes.apple.com/WebObjects/MZPlay.woa/wa/fpsCert"

	live := &fakeFairPlayDRMLiveProvider{
		fakeDRMLiveProvider: fakeDRMLiveProvider{masterURL: srv.URL + "/master.m3u8", hc: srv.Client()},
		keyServerURL:        wantKeyServer,
		keyCertURL:          wantCertURL,
		onFairPlay: func(_ context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
			if adamID != "1802871614" {
				t.Errorf("adamID = %q, want 1802871614", adamID)
			}
			if opts.KeyServerURL != wantKeyServer || opts.KeyCertURL != wantCertURL {
				t.Errorf("fairplay opts = %+v, want server=%q cert=%q", opts, wantKeyServer, wantCertURL)
			}
			switch keyURI {
			case "skd://mv-video-key":
				k, err := fairplay.NewKey(videoKey, videoIV)
				if err != nil {
					return nil, err
				}
				return &amcore.KeyMaterial{Key: k, KeyURI: keyURI, ContentIV: videoIV, Extended: true}, nil
			case "skd://mv-audio-key":
				k, err := fairplay.NewKey(audioKey, audioIV)
				if err != nil {
					return nil, err
				}
				return &amcore.KeyMaterial{Key: k, KeyURI: keyURI, ContentIV: audioIV}, nil
			default:
				return nil, fmt.Errorf("unexpected fairplay keyURI %q", keyURI)
			}
		},
	}

	drmStore, err := drm.NewStore(filepath.Join(t.TempDir(), "drm"), nil)
	if err != nil {
		t.Fatalf("drm.NewStore: %v", err)
	}
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.EmbedCover = false
	cfg.Download.MusicVideoQuality = "2160p" // 4K must stay gated without SL3000/L1 key
	cfg.Download.MusicVideoCodec = config.MusicVideoCodecHEVC
	cfg.Download.MusicVideoDynamicRange = config.MusicVideoRangeHDR
	cfg.Download.MusicVideoAudio = config.MusicVideoAudioAAC

	mv := applemusic.Song{ID: "1802871614", Kind: applemusic.TypeVideo, Name: "FairPlay Test", ArtistName: "Artist", DurationInMillis: 1000}
	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper},
		http:    srv.Client(),
	})
	d.SetDRM(drmStore, live)

	// 1) ProcessJob succeeds at 1080p HEVC HDR via built-in FairPlay without any
	//    external key, decrypts CBCS video using the out-of-band ContentIV, and
	//    runs unified container integrity verification (Progress.Verified == true).
	job := domain.Job{
		ID:           "job-mv-fairplay",
		Input:        "https://music.apple.com/jp/music-video/fairplay/1802871614",
		CanonicalKey: "music-video:jp:1802871614",
	}
	reporter := &recordingReporter{}
	if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
		t.Fatalf("ProcessJob(fairplay): %v", err)
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemCompleted || final.Codec != "hevc" || !final.Progress.Verified || !final.Progress.Remuxed || !final.Progress.Tagged || !final.Progress.Saved {
		t.Fatalf("unexpected FairPlay MV final item: %+v", final)
	}
	if !strings.HasSuffix(final.OutputPath, ".mp4") {
		t.Fatalf("expected .mp4 output path, got %q", final.OutputPath)
	}
	muxed, err := os.ReadFile(final.OutputPath)
	if err != nil {
		t.Fatalf("read muxed mp4: %v", err)
	}
	if !bytes.Contains(muxed, plainVideo) {
		t.Fatalf("decrypted muxed MP4 does not contain expected plaintext video sample (ContentIV was not applied)")
	}

	// 2) ResolveHLSVideo + mvstream.Open decrypts via VideoTrack.IV and keeps 2160p gated.
	resolved, err := d.ResolveHLSVideo(mvstream.WithCatalog(t.Context(), &mvstream.Catalog{}), mvstream.Request{
		VideoID:  "1802871614",
		Quality:  "best",
		Enhanced: true,
	}, cfg.Download)
	if err != nil {
		t.Fatalf("ResolveHLSVideo(fairplay best): %v", err)
	}
	if resolved.Protocol != "hls" || resolved.Quality != "1080p" || resolved.Codec != "hevc" || resolved.HLS == nil {
		t.Fatalf("unexpected resolved FairPlay HLS plan: %+v", resolved)
	}
	if !bytes.Equal(resolved.HLS.Video.IV, videoIV) {
		t.Fatalf("resolved video IV = %x, want %x", resolved.HLS.Video.IV, videoIV)
	}
	reader, err := mvstream.Open(t.Context(), srv.Client(), resolved.HLS)
	if err != nil {
		t.Fatalf("mvstream.Open(fairplay): %v", err)
	}
	vFrag, _, err := reader.ReadSegmentPair(t.Context(), 0, 0)
	if err != nil {
		t.Fatalf("ReadSegmentPair(0): %v", err)
	}
	if !bytes.Contains(vFrag, plainVideo) {
		t.Fatalf("decrypted playback segment does not contain plaintext video sample")
	}

	// 3) Explicit 2160p request stays rejected without an SL3000/L1 key.
	if _, err := d.ResolveHLSVideo(mvstream.WithCatalog(t.Context(), &mvstream.Catalog{}), mvstream.Request{
		VideoID:  "1802871614",
		Quality:  "2160p",
		Enhanced: true,
	}, cfg.Download); err == nil {
		t.Fatalf("expected 2160p request without 4K hardware key to fail")
	}

	// 4) Raw stream discovery lists the obtainable 1080p stream with StreamID,
	//    and selecting it by exact StreamID resolves directly.
	disc, err := d.ResolveHLSVideo(mvstream.WithCatalog(t.Context(), &mvstream.Catalog{}), mvstream.Request{
		VideoID:      "1802871614",
		Enhanced:     true,
		DiscoverOnly: true,
	}, cfg.Download)
	if err != nil || len(disc.Streams) != 1 || !strings.HasPrefix(disc.Streams[0].ID, "hls:") {
		t.Fatalf("DiscoverOnly streams = (%+v, %v), want 1 FairPlay 1080p raw stream", disc.Streams, err)
	}
	exact, err := d.ResolveHLSVideo(mvstream.WithCatalog(t.Context(), &mvstream.Catalog{}), mvstream.Request{
		VideoID:  "1802871614",
		StreamID: disc.Streams[0].ID,
		Enhanced: true,
	}, cfg.Download)
	if err != nil || exact.StreamID != disc.Streams[0].ID || exact.Protocol != "hls" {
		t.Fatalf("exact StreamID resolve = (%+v, %v)", exact, err)
	}
}

func TestDetectContiguousSingleFileHLSAndHeadPadding(t *testing.T) {
	t.Parallel()
	plURL := "https://mvod.itunes.apple.com/path/video.m3u8?accessKey=tok"
	segURL := "https://mvod.itunes.apple.com/path/video.mp4"
	contiguous := hls.EncryptedMediaPlaylist{
		InitURI:   segURL,
		InitRange: &hls.ByteRange{Offset: 0, Length: 1024},
		Segments: []hls.Segment{
			{URI: segURL, ByteRange: &hls.ByteRange{Offset: 1024, Length: 10 << 20}},
			{URI: segURL, ByteRange: &hls.ByteRange{Offset: 1024 + (10 << 20), Length: 10 << 20}},
		},
	}
	spec, ok := contiguous.ContiguousSingleFile(plURL, defaultMinSegmentedBytes)
	if !ok || spec.InitLen != 1024 || spec.TotalSize != 1024+(20<<20) || !strings.Contains(spec.URL, "accessKey=tok") {
		t.Fatalf("contiguous single-file detection = (%+v, %v)", spec, ok)
	}
	// Below threshold falls back to in-memory byte-range path.
	if _, ok := contiguous.ContiguousSingleFile(plURL, 32<<20); ok {
		t.Fatal("expected below-threshold byte-range playlist to stay on multi-segment path")
	}
	// Gap between init and first segment rejects contiguous fast path.
	gapped := contiguous
	gapped.Segments = []hls.Segment{{URI: segURL, ByteRange: &hls.ByteRange{Offset: 2048, Length: 20 << 20}}}
	if _, ok := gapped.ContiguousSingleFile(plURL, defaultMinSegmentedBytes); ok {
		t.Fatal("expected gapped byte-range playlist to be rejected")
	}
	// Single whole-file segment with no separate init URI always matches.
	whole := hls.EncryptedMediaPlaylist{
		Segments: []hls.Segment{{URI: segURL}},
	}
	spec, ok = whole.ContiguousSingleFile(plURL, defaultMinSegmentedBytes)
	if !ok || spec.InitLen != 0 || spec.TotalSize != 0 || !strings.Contains(spec.URL, "video.mp4?accessKey=tok") {
		t.Fatalf("whole-file single segment detection = (%+v, %v)", spec, ok)
	}

	if got := hlsMuxHeadPadding(false, 500<<10); got != 32<<10 {
		t.Fatalf("hlsMuxHeadPadding(false) = %d, want 32 KiB", got)
	}
	if got := hlsMuxHeadPadding(true, 500<<10); got != (500<<10)+(64<<10) {
		t.Fatalf("hlsMuxHeadPadding(true, 500KiB) = %d, want 564 KiB", got)
	}
	if got := hlsMuxHeadPadding(true, 100<<20); got != 64<<20 {
		t.Fatalf("hlsMuxHeadPadding clamp = %d, want 64 MiB", got)
	}
}

func TestHLSSegmentRetrySingleFileAndCoverInPlace(t *testing.T) {
	t.Parallel()
	videoInit, videoFrag1 := testBuildSyntheticFMP4("vide", "hvc1", 24000, 3840, 2160, bytes.Repeat([]byte("VID-SEG1-DATA"), 4))
	videoFrag2 := testBuildSyntheticFMP4Fragment(2, 24000, 24000, bytes.Repeat([]byte("VID-SEG2-DATA"), 4))
	audioInit, audioFrag := testBuildSyntheticFMP4("soun", "mp4a", 48000, 0, 0, bytes.Repeat([]byte("AUD-SEG1-DATA"), 4))
	var videoCK []byte

	// 1) Multi-segment retry recovers from transient 503 on attempt 1 for seg2.
	var seg2Attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v-init.mp4":
			_, _ = w.Write(videoInit)
		case "/v-1.m4s":
			_, _ = w.Write(videoFrag1)
		case "/v-2.m4s":
			if seg2Attempts.Add(1) == 1 {
				http.Error(w, "edge blip", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write(videoFrag2)
		case "/combined.mp4":
			combined := append(append(append([]byte(nil), videoInit...), videoFrag1...), videoFrag2...)
			http.ServeContent(w, r, "combined.mp4", time.Time{}, bytes.NewReader(combined))
		case "/a-init.mp4":
			_, _ = w.Write(audioInit)
		case "/a-1.m4s":
			_, _ = w.Write(audioFrag)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := newTestDownloader(&Downloader{
		cfg:  config.Default(),
		http: srv.Client(),
	})

	tmpDir := t.TempDir()
	multiVideoPath := filepath.Join(tmpDir, "multi-video.mp4")
	audioPath := filepath.Join(tmpDir, "audio.mp4")
	videoPL := hls.EncryptedMediaPlaylist{
		InitURI: srv.URL + "/v-init.mp4",
		Segments: []hls.Segment{
			{URI: srv.URL + "/v-1.m4s", Duration: 1},
			{URI: srv.URL + "/v-2.m4s", Duration: 1},
		},
	}
	audioPL := hls.EncryptedMediaPlaylist{
		InitURI:  srv.URL + "/a-init.mp4",
		Segments: []hls.Segment{{URI: srv.URL + "/a-1.m4s", Duration: 1}},
	}

	var lastFrac float64
	var progressCalls atomic.Int32
	if err := d.downloadHLSAVPair(
		t.Context(),
		srv.URL+"/video.m3u8", videoPL, videoCK, nil, multiVideoPath,
		srv.URL+"/audio.m3u8", audioPL, nil, nil, audioPath,
		func(frac float64, _ int64) {
			lastFrac = frac
			progressCalls.Add(1)
		},
	); err != nil {
		t.Fatalf("downloadHLSAVPair with transient 503 failed: %v", err)
	}
	if seg2Attempts.Load() != 2 {
		t.Fatalf("seg2 attempts = %d, want 2 (1 transient 503 + 1 retry)", seg2Attempts.Load())
	}
	if progressCalls.Load() == 0 || lastFrac <= 0 {
		t.Fatalf("expected progress callbacks, got calls=%d lastFrac=%f", progressCalls.Load(), lastFrac)
	}

	// 2) Single-file segmented fast path produces byte-identical decrypted video.
	singleVideoPath := filepath.Join(tmpDir, "single-video.mp4")
	spec := hls.SingleFileSpec{
		URL:       srv.URL + "/combined.mp4",
		InitLen:   int64(len(videoInit)),
		TotalSize: int64(len(videoInit) + len(videoFrag1) + len(videoFrag2)),
	}
	if err := d.downloadAndDecryptSingleFileHLS(t.Context(), spec, videoCK, nil, singleVideoPath, nil); err != nil {
		t.Fatalf("downloadAndDecryptSingleFileHLS: %v", err)
	}
	multiBytes, err := os.ReadFile(multiVideoPath)
	if err != nil {
		t.Fatal(err)
	}
	singleBytes, err := os.ReadFile(singleVideoPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(multiBytes, singleBytes) {
		t.Fatalf("single-file decrypted output (%d bytes) differs from multi-segment output (%d bytes)", len(singleBytes), len(multiBytes))
	}

	// 3) Streaming decrypt-while-muxing skips writing an intermediate plaintext
	//    video file and produces byte-identical output to two-step decrypt + mux.
	deferredDst := filepath.Join(tmpDir, "deferred-video.mp4")
	deferredResume := hlsResumeSpec{dir: tmpDir, owner: "owner-c5", key: "single-c5"}
	deferredSrc, err := d.downloadSingleFileHLSForMux(t.Context(), spec, videoCK, nil, deferredDst, deferredResume, true, nil)
	if err != nil {
		t.Fatalf("downloadSingleFileHLSForMux(deferDecrypt): %v", err)
	}
	if !deferredSrc.encrypted {
		t.Fatal("expected deferred single-file source to remain encrypted")
	}
	if _, statErr := os.Stat(deferredDst); !os.IsNotExist(statErr) {
		t.Fatalf("deferred decrypt unexpectedly created plaintext %s (err=%v)", deferredDst, statErr)
	}
	oneStepMuxedPath := filepath.Join(tmpDir, "muxed-onestep.mp4")
	bigCover := bytes.Repeat([]byte{0xFF, 0xD8, 0xFF, 0xE0}, 45<<10) // 180 KiB
	muxOpts := ammp4.InterleavedMuxOptions{
		MajorBrand:  "mp42",
		HeadPadding: hlsMuxHeadPadding(true, len(bigCover)),
	}
	if _, err := muxInterleavedHLSTracks(t.Context(), deferredSrc, hlsMuxTrackSource{path: audioPath}, oneStepMuxedPath, muxOpts); err != nil {
		t.Fatalf("muxInterleavedHLSTracks(oneStep): %v", err)
	}

	// 4) Two-step mux with cover-sized HeadPadding must match OneStep byte-for-byte
	//    and let WriteTags commit a 180 KiB cover in-place without moving mdat.
	muxedPath := filepath.Join(tmpDir, "muxed.mp4")
	if _, err := ammp4.MuxInterleavedMP4File(t.Context(), singleVideoPath, audioPath, muxedPath, muxOpts); err != nil {
		t.Fatalf("MuxInterleavedMP4File: %v", err)
	}
	oneStepBytes, err := os.ReadFile(oneStepMuxedPath)
	if err != nil {
		t.Fatal(err)
	}
	twoStepBytes, err := os.ReadFile(muxedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(oneStepBytes, twoStepBytes) {
		t.Fatalf("streaming decrypt-while-muxing output (%d bytes) differs from two-step output (%d bytes)", len(oneStepBytes), len(twoStepBytes))
	}
	// Also verify bounded SectionReader path when raw file has trailing bytes past spec.TotalSize.
	boundedRaw := filepath.Join(tmpDir, "bounded-video.raw")
	origRaw, err := os.ReadFile(deferredSrc.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(boundedRaw, append(origRaw, bytes.Repeat([]byte{0xEE}, 1024)...), 0o600); err != nil {
		t.Fatal(err)
	}
	boundedSrc := deferredSrc
	boundedSrc.path = boundedRaw
	boundedMuxed := filepath.Join(tmpDir, "muxed-bounded.mp4")
	if _, err := muxInterleavedHLSTracks(t.Context(), boundedSrc, hlsMuxTrackSource{path: audioPath}, boundedMuxed, muxOpts); err != nil {
		t.Fatalf("muxInterleavedHLSTracks(bounded): %v", err)
	}
	boundedBytes, err := os.ReadFile(boundedMuxed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(boundedBytes, twoStepBytes) {
		t.Fatalf("bounded streaming decrypt-while-muxing output (%d bytes) differs from two-step output (%d bytes)", len(boundedBytes), len(twoStepBytes))
	}
	// Truncated single-file HLS (shorter than playlist TotalSize) must fail with io.ErrUnexpectedEOF.
	truncSpec := spec
	truncSpec.TotalSize = int64(len(origRaw)) + 4096
	if _, err := d.downloadSingleFileHLSForMux(t.Context(), truncSpec, videoCK, nil, filepath.Join(tmpDir, "trunc.mp4"), hlsResumeSpec{dir: tmpDir, owner: "owner-c5", key: "trunc-c5"}, true, nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("downloadSingleFileHLSForMux(truncated) err = %v, want io.ErrUnexpectedEOF", err)
	}
	beforeSize := mustStatSize(t, muxedPath)
	if err := ammp4.WriteTags(t.Context(), muxedPath, ammp4.TrackTags{
		MediaType: ammp4.MediaTypeMusicVideo,
		Title:     "HeadPadding Test",
		Pictures:  []ammp4.TrackPicture{{Data: bigCover, Format: ammp4.ImageJPEG}},
	}, ammp4.TagWriteOptions{}); err != nil {
		t.Fatalf("WriteTags(180KiB cover): %v", err)
	}
	afterSize := mustStatSize(t, muxedPath)
	if afterSize != beforeSize {
		t.Fatalf("WriteTags rewrote file size (%d -> %d); HeadPadding was not sufficient for in-place tagging", beforeSize, afterSize)
	}
}

func mustStatSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func TestHLSMultiSegmentRespectsPoolAndBandwidthGate(t *testing.T) {
	t.Parallel()
	videoInit, videoFrag := testBuildSyntheticFMP4("vide", "hvc1", 24000, 1920, 1080, bytes.Repeat([]byte("VSEG"), 16))
	const totalSegs = 6

	var active, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v-init.mp4" {
			_, _ = w.Write(videoInit)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v-seg-") {
			cur := active.Add(1)
			for {
				p := peak.Load()
				if cur <= p || peak.CompareAndSwap(p, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			active.Add(-1)
			_, _ = w.Write(videoFrag)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	// Suppress bandwidthGate extra connections to 0: multi-segment HLS must
	// strictly throttle to 1 active primary connection instead of spawning 8.
	pool := newSegmentPoolFor(2, true)
	defer pool.bandwidth.close()
	pool.bandwidth.mu.Lock()
	pool.bandwidth.resize(0)
	pool.bandwidth.mu.Unlock()

	d := newTestDownloader(&Downloader{
		cfg:  config.Default(),
		http: srv.Client(),
	})
	d.segmentPool = pool
	segs := make([]hls.Segment, totalSegs)
	for i := range totalSegs {
		segs[i] = hls.Segment{URI: fmt.Sprintf("%s/v-seg-%d.m4s", srv.URL, i), Duration: 1}
	}
	pl := hls.EncryptedMediaPlaylist{InitURI: srv.URL + "/v-init.mp4", Segments: segs}
	dst := filepath.Join(t.TempDir(), "throttled.mp4")
	if err := d.downloadAndDecryptMultiSegmentHLS(t.Context(), srv.URL+"/v.m3u8", pl, nil, nil, dst, nil); err != nil {
		t.Fatalf("downloadAndDecryptMultiSegmentHLS: %v", err)
	}
	if got := peak.Load(); got != 1 {
		t.Fatalf("peak concurrent segment fetches with suppressed extraConns = %d, want 1", got)
	}
	if st := pool.bandwidth.snapshot(); st.Primary != 0 {
		t.Fatalf("bandwidthGate primary leaked: %+v", st)
	}
}

func TestHLSMVSingleFileCheckpointResume(t *testing.T) {
	t.Parallel()
	// Make payload > 64 KiB so a half-transfer checkpoint is realistic.
	videoInit, videoFrag1 := testBuildSyntheticFMP4("vide", "hvc1", 24000, 1920, 1080, bytes.Repeat([]byte("RESUME-HLS-0001!"), 4096))
	videoFrag2 := testBuildSyntheticFMP4Fragment(2, 24000, 24000, bytes.Repeat([]byte("RESUME-HLS-0002!"), 4096))
	combined := append(append(append([]byte(nil), videoInit...), videoFrag1...), videoFrag2...)

	var (
		mu             sync.Mutex
		rangeHeaders   []string
		bytesServedRun int64
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/single.mp4" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		rangeHeaders = append(rangeHeaders, r.Header.Get("Range"))
		mu.Unlock()
		w.Header().Set("ETag", `"mv-single-v1"`)
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Type", "video/mp4")
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			var start, end int64
			end = int64(len(combined)) - 1
			spec := strings.TrimPrefix(rng, "bytes=")
			parts := strings.SplitN(spec, "-", 2)
			_, _ = fmt.Sscanf(parts[0], "%d", &start)
			if len(parts) > 1 && parts[1] != "" {
				_, _ = fmt.Sscanf(parts[1], "%d", &end)
			}
			if end >= int64(len(combined)) {
				end = int64(len(combined)) - 1
			}
			chunk := combined[start : end+1]
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(combined)))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(chunk)))
			w.WriteHeader(http.StatusPartialContent)
			n, _ := w.Write(chunk)
			mu.Lock()
			bytesServedRun += int64(n)
			mu.Unlock()
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(combined)))
		w.WriteHeader(http.StatusOK)
		n, _ := w.Write(combined)
		mu.Lock()
		bytesServedRun += int64(n)
		mu.Unlock()
	}))
	defer srv.Close()

	tempDir := t.TempDir()
	resume := hlsResumeSpec{dir: tempDir, owner: "job-mv-resume", key: "/out/video.mp4#hls-video:2160p"}
	rawPath, metaPath := resume.paths()
	if err := os.MkdirAll(filepath.Dir(rawPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed a 50% partial checkpoint as if an earlier run was paused/restarted.
	prefixLen := int64(len(combined) / 2)
	if err := os.WriteFile(rawPath, combined[:prefixLen], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeResumeMetadata(metaPath, resumeMetadata{
		Version:    resumeMetadataVersion,
		SourceHash: sourceFingerprint(srv.URL + "/single.mp4"),
		Total:      int64(len(combined)),
		Synced:     prefixLen,
		ETag:       `"mv-single-v1"`,
	}); err != nil {
		t.Fatal(err)
	}

	d := newTestDownloader(&Downloader{
		cfg:  config.Default(),
		http: srv.Client(),
	})
	dst := filepath.Join(t.TempDir(), "resumed-video.mp4")
	spec := hls.SingleFileSpec{
		URL:       srv.URL + "/single.mp4",
		InitLen:   int64(len(videoInit)),
		TotalSize: int64(len(combined)),
	}
	if err := d.downloadAndDecryptSingleFileHLSWithResume(t.Context(), spec, nil, nil, dst, resume, nil); err != nil {
		t.Fatalf("downloadAndDecryptSingleFileHLSWithResume: %v", err)
	}
	// Drain in-flight HTTP handler goroutines before inspecting counters.
	srv.Close()

	mu.Lock()
	served := bytesServedRun
	ranges := append([]string(nil), rangeHeaders...)
	mu.Unlock()
	if served != int64(len(combined))-prefixLen {
		t.Fatalf("resumed run transferred %d bytes, want only suffix %d (ranges=%v)", served, int64(len(combined))-prefixLen, ranges)
	}
	if len(ranges) == 0 || !strings.HasPrefix(ranges[0], fmt.Sprintf("bytes=%d-", prefixLen)) {
		t.Fatalf("expected Range request starting at %d, got %v", prefixLen, ranges)
	}
	gotBytes, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, combined) {
		t.Fatalf("resumed decrypted file (%d bytes) differs from expected (%d bytes)", len(gotBytes), len(combined))
	}
	// Checkpoint remains intact until caller cleans it up after final commit.
	if _, err := os.Stat(rawPath); err != nil {
		t.Fatalf("checkpoint was deleted prematurely before caller commit: %v", err)
	}
	resume.cleanup()
	if _, err := os.Stat(rawPath); !os.IsNotExist(err) {
		t.Fatalf("resume.cleanup did not remove checkpoint %q", rawPath)
	}
}

func TestHLSMVMonotonicProgressStagesAndContainerIntegrity(t *testing.T) {
	t.Parallel()

	videoKey := bytes.Repeat([]byte{0x41}, 16)
	videoIV := bytes.Repeat([]byte{0x52}, 16)
	plainVideo := bytes.Repeat([]byte("MONOTONIC-HEVC16"), 4)
	videoInit, videoFrag := testBuildCBCSVideoFMP4(t, 1920, 1080, plainVideo, videoKey, videoIV)
	audioInit, audioFrag := testBuildSyntheticFMP4("soun", "mp4a", 48000, 0, 0, bytes.Repeat([]byte("MONOTONIC-AUD-16"), 2))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-aac-256",NAME="AAC",DEFAULT=YES,AUTOSELECT=YES,URI="audio.m3u8"`,
				`#EXT-X-STREAM-INF:BANDWIDTH=9000000,RESOLUTION=1920x1080,CODECS="hvc1.2.4.L120.B0,mp4a.40.2",VIDEO-RANGE=SDR,HDCP-LEVEL=TYPE-0,ALLOWED-CPC="com.apple.streamingkeydelivery:AppleBaseline",AUDIO="audio-aac-256"`,
				"video-1080p.m3u8",
			}, "\n"))
		case "/video-1080p.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://mv-video-key",KEYFORMAT="com.apple.streamingkeydelivery",KEYFORMATVERSIONS="1"`,
				`#EXT-X-MAP:URI="video-init.mp4"`,
				"#EXTINF:1.0,",
				"video-seg1.m4s",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/audio.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				`#EXT-X-MAP:URI="audio-init.mp4"`,
				"#EXTINF:1.0,",
				"audio-seg1.m4s",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/video-init.mp4":
			_, _ = w.Write(videoInit)
		case "/video-seg1.m4s":
			_, _ = w.Write(videoFrag)
		case "/audio-init.mp4":
			_, _ = w.Write(audioInit)
		case "/audio-seg1.m4s":
			_, _ = w.Write(audioFrag)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	live := &fakeFairPlayDRMLiveProvider{
		fakeDRMLiveProvider: fakeDRMLiveProvider{masterURL: srv.URL + "/master.m3u8", hc: srv.Client()},
		onFairPlay: func(_ context.Context, _, keyURI string, _ amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
			k, err := fairplay.NewKey(videoKey, videoIV)
			if err != nil {
				return nil, err
			}
			return &amcore.KeyMaterial{Key: k, KeyURI: keyURI, ContentIV: videoIV, Extended: true}, nil
		},
	}

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.EmbedCover = false
	cfg.Download.CheckIntegrity = true
	cfg.Download.MaxParallelDownloads = 1

	mv := applemusic.Song{ID: "1802871699", Kind: applemusic.TypeVideo, Name: "Monotonic", ArtistName: "Artist", DurationInMillis: 1000}
	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper},
		http:    srv.Client(),
	})
	d.decryptLimit = limits.NewSemaphore(1)
	d.SetDRM(nil, live)

	// Hold the decrypt slot briefly so ItemWaitingDecrypt is also exercised.
	releaseHeldDecrypt, err := d.decryptLimit.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		releaseHeldDecrypt()
	}()

	job := domain.Job{
		ID:           "job-mv-monotonic",
		Input:        "https://music.apple.com/jp/music-video/monotonic/1802871699",
		CanonicalKey: "music-video:jp:1802871699",
	}
	reporter := &recordingReporter{}
	if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
		t.Fatalf("ProcessJob: %v", err)
	}

	var maxDownload, maxDecrypt float64
	seenStatus := make(map[domain.ItemStatus]bool)
	for i, it := range reporter.items {
		seenStatus[it.Status] = true
		if it.Progress.Download < maxDownload {
			t.Fatalf("item snapshot %d (%s): Download regressed %.3f -> %.3f", i, it.Status, maxDownload, it.Progress.Download)
		}
		if it.Progress.Decrypt < maxDecrypt {
			t.Fatalf("item snapshot %d (%s): Decrypt regressed %.3f -> %.3f", i, it.Status, maxDecrypt, it.Progress.Decrypt)
		}
		maxDownload = it.Progress.Download
		maxDecrypt = it.Progress.Decrypt
	}
	for _, want := range []domain.ItemStatus{domain.ItemDownloading, domain.ItemRemuxing, domain.ItemSaving, domain.ItemTagging, domain.ItemCompleted} {
		if !seenStatus[want] {
			t.Errorf("missing expected lifecycle status %q in HLS MV snapshots", want)
		}
	}
	final := reporter.items[len(reporter.items)-1]
	if !final.Progress.Verified || !final.Progress.Remuxed || !final.Progress.Tagged || !final.Progress.Saved {
		t.Fatalf("final progress flags incomplete: %+v", final.Progress)
	}
	if ds := d.diskSnapshot(); ds.Post != 0 || ds.CheckpointBytes != 0 {
		t.Fatalf("diskPressure leaked after HLS MV completion: %+v", ds)
	}

	// Verify that verifyMP4VideoContainer catches a truncated MP4 file.
	raw, err := os.ReadFile(final.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyMP4VideoContainer(final.OutputPath, true); err != nil {
		t.Fatalf("verifyMP4VideoContainer(valid): %v", err)
	}
	truncPath := filepath.Join(t.TempDir(), "truncated.mp4")
	if err := os.WriteFile(truncPath, raw[:len(raw)-32], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyMP4VideoContainer(truncPath, false); err == nil {
		t.Fatal("verifyMP4VideoContainer accepted truncated MP4")
	}
}

func TestMusicVideoCrossExtensionAdoptionAndResetUpgrade(t *testing.T) {
	t.Parallel()

	videoKey := bytes.Repeat([]byte{0x41}, 16)
	videoIV := bytes.Repeat([]byte{0x52}, 16)
	plainVideo := bytes.Repeat([]byte("UPGRADE-HEVC-16!"), 4)
	videoInit, videoFrag := testBuildCBCSVideoFMP4(t, 1920, 1080, plainVideo, videoKey, videoIV)
	audioInit, audioFrag := testBuildSyntheticFMP4("soun", "mp4a", 48000, 0, 0, bytes.Repeat([]byte("UPGRADE-AUD-16!!"), 2))

	var webPlaybackCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-aac-256",NAME="AAC",DEFAULT=YES,AUTOSELECT=YES,URI="audio.m3u8"`,
				`#EXT-X-STREAM-INF:BANDWIDTH=9000000,RESOLUTION=1920x1080,CODECS="hvc1.2.4.L120.B0,mp4a.40.2",VIDEO-RANGE=SDR,HDCP-LEVEL=TYPE-0,ALLOWED-CPC="com.apple.streamingkeydelivery:AppleBaseline",AUDIO="audio-aac-256"`,
				"video-1080p.m3u8",
			}, "\n"))
		case "/video-1080p.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://mv-video-key",KEYFORMAT="com.apple.streamingkeydelivery",KEYFORMATVERSIONS="1"`,
				`#EXT-X-MAP:URI="video-init.mp4"`,
				"#EXTINF:1.0,",
				"video-seg1.m4s",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/audio.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				`#EXT-X-MAP:URI="audio-init.mp4"`,
				"#EXTINF:1.0,",
				"audio-seg1.m4s",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/video-init.mp4":
			_, _ = w.Write(videoInit)
		case "/video-seg1.m4s":
			_, _ = w.Write(videoFrag)
		case "/audio-init.mp4":
			_, _ = w.Write(audioInit)
		case "/audio-seg1.m4s":
			_, _ = w.Write(audioFrag)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	live := &fakeFairPlayDRMLiveProvider{
		fakeDRMLiveProvider: fakeDRMLiveProvider{masterURL: srv.URL + "/master.m3u8", hc: srv.Client()},
		onFairPlay: func(_ context.Context, _, keyURI string, _ amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
			k, err := fairplay.NewKey(videoKey, videoIV)
			if err != nil {
				return nil, err
			}
			return &amcore.KeyMaterial{Key: k, KeyURI: keyURI, ContentIV: videoIV, Extended: true}, nil
		},
	}

	mv := applemusic.Song{ID: "1802871700", Kind: applemusic.TypeVideo, Name: "Cross Ext", ArtistName: "Artist", DurationInMillis: 1000}

	// Case 1: overwrite_existing=false with an existing .m4v adopts the .m4v
	// without downloading a duplicate .mp4.
	t.Run("adopt_existing_m4v_without_duplicate_mp4", func(t *testing.T) {
		t.Parallel()
		dlDir := t.TempDir()
		cfg := config.Default()
		cfg.Download.DownloadsDir = dlDir
		cfg.Download.TempDir = t.TempDir()
		cfg.Download.OverwriteExisting = false
		cfg.Download.EmbedCover = false

		d := newTestDownloader(&Downloader{
			cfg:     cfg,
			catalog: fakeMusicVideoCatalog{mv: mv},
			wrapper: fakeDownloaderWrapper{status: readyWrapper},
			http:    srv.Client(),
		})
		countingLive := &countingWebPlaybackLive{
			fakeFairPlayDRMLiveProvider: live,
			calls:                       &webPlaybackCalls,
		}
		d.SetDRM(nil, countingLive)

		// Compute the canonical .m4v path and pre-populate it.
		m4vPath := outputPath(cfg, mv, applemusic.TypeVideo, 1, mv.Name, mv.ID, "m4v", "")
		m4vPath = videoPathWithExt(m4vPath, ".m4v")
		if err := os.MkdirAll(filepath.Dir(m4vPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m4vPath, []byte("existing-classic-m4v"), 0o644); err != nil {
			t.Fatal(err)
		}

		job := domain.Job{
			ID:           "job-mv-adopt-m4v",
			Input:        "https://music.apple.com/jp/music-video/cross-ext/1802871700",
			CanonicalKey: "music-video:jp:1802871700",
		}
		reporter := &recordingReporter{}
		if err := d.ProcessJob(t.Context(), job, reporter); err != nil {
			t.Fatalf("ProcessJob(adopt .m4v): %v", err)
		}
		final := reporter.items[len(reporter.items)-1]
		if final.Status != domain.ItemSkipped || filepath.Clean(final.OutputPath) != filepath.Clean(m4vPath) {
			t.Fatalf("final = %+v, want ItemSkipped adopting %q", final, m4vPath)
		}
		mp4Path := videoPathWithExt(m4vPath, ".mp4")
		if _, err := os.Stat(mp4Path); !os.IsNotExist(err) {
			t.Fatalf("duplicate .mp4 created alongside adopted .m4v: %q", mp4Path)
		}
		if webPlaybackCalls.Load() != 0 {
			t.Fatalf("webPlayback called %d times despite existing .m4v adoption", webPlaybackCalls.Load())
		}
	})

	// Case 2: Resetting a .m4v slot (replace=true, fixedPath=*.m4v) and
	// upgrading to HLS HEVC must write to .mp4 (never writing HEVC into .m4v)
	// and schedule removal of the old .m4v.
	t.Run("reset_m4v_upgrade_to_hls_writes_mp4_not_m4v", func(t *testing.T) {
		t.Parallel()
		dlDir := t.TempDir()
		cfg := config.Default()
		cfg.Download.DownloadsDir = dlDir
		cfg.Download.TempDir = t.TempDir()
		cfg.Download.OverwriteExisting = false
		cfg.Download.EmbedCover = false

		d := newTestDownloader(&Downloader{
			cfg:     cfg,
			catalog: fakeMusicVideoCatalog{mv: mv},
			wrapper: fakeDownloaderWrapper{status: readyWrapper},
			http:    srv.Client(),
		})
		d.SetDRM(nil, live)

		oldM4V := filepath.Join(dlDir, "Artist - Cross Ext.m4v")
		if err := os.WriteFile(oldM4V, []byte("old-classic-m4v"), 0o644); err != nil {
			t.Fatal(err)
		}

		reporter := &recordingReporter{}
		job := domain.Job{ID: "job-mv-reset-upgrade", Storefront: "jp"}
		item := domain.JobItem{ID: "item-1", JobID: job.ID, AdamID: mv.ID, Kind: string(applemusic.TypeVideo)}
		target := trackTarget{
			storefront:     "jp",
			collectionType: applemusic.TypeVideo,
			fixedPath:      oldM4V,
			replace:        true,
		}
		run := d.newTrackRun(job, item, mv, target, newTrackMetadataResolver(d, "jp"), reporter)
		run.song = mv
		run.slot = &jobs.PlannedSlot{FileKey: domain.FileKey{SongID: mv.ID, Slot: domain.SlotMain}, FixedPath: oldM4V, Replace: true}
		run.record = &detachTestRecordReporter{}
		if err := run.runMusicVideo(t.Context(), run.stageSetter(t.Context())); err != nil {
			t.Fatalf("runMusicVideo(reset upgrade): %v", err)
		}

		wantMP4 := filepath.Join(dlDir, "Artist - Cross Ext.mp4")
		if filepath.Clean(run.item.OutputPath) != filepath.Clean(wantMP4) {
			t.Fatalf("OutputPath = %q, want %q (must not write HEVC into .m4v)", run.item.OutputPath, wantMP4)
		}
		if run.item.Codec != "hevc" || !run.item.Progress.Verified {
			t.Fatalf("upgraded item = %+v, want hevc + verified", run.item)
		}
		if filepath.Clean(run.replaceOldPath) != filepath.Clean(oldM4V) {
			t.Fatalf("replaceOldPath = %q, want %q", run.replaceOldPath, oldM4V)
		}
		if _, err := os.Stat(wantMP4); err != nil {
			t.Fatalf("expected upgraded .mp4 at %q: %v", wantMP4, err)
		}
		// Old .m4v stays intact until record_run commits SlotDone (and was not overwritten with HEVC).
		oldRaw, err := os.ReadFile(oldM4V)
		if err != nil || string(oldRaw) != "old-classic-m4v" {
			t.Fatalf("old .m4v was clobbered before SlotDone: (%q, %v)", string(oldRaw), err)
		}
	})
}

type countingWebPlaybackLive struct {
	*fakeFairPlayDRMLiveProvider
	calls *atomic.Int32
}

func (c *countingWebPlaybackLive) WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
	c.calls.Add(1)
	return c.fakeFairPlayDRMLiveProvider.WebPlaybackMusicVideo(ctx, adamID)
}

func TestMultiSegmentHLSSingleSegmentShortReadRetryNoDuplicateOrProgressRegression(t *testing.T) {
	t.Parallel()

	plainPayload := bytes.Repeat([]byte("SINGLE-SEG-RETRY"), (hlsProgressStepBytes/16)+4096) // >256 KiB so progress fires mid-attempt
	initBytes, segBytes := testBuildSyntheticFMP4("soun", "mp4a", 48000, 0, 0, plainPayload)
	var segAttempts atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/init.mp4":
			w.Header().Set("Content-Length", strconv.Itoa(len(initBytes)))
			_, _ = w.Write(initBytes)
		case "/seg1.m4s":
			attempt := segAttempts.Add(1)
			if attempt == 1 {
				// Advertise full Content-Length, write >256 KiB (triggering mid-attempt
				// progress callback), then abruptly close the TCP connection so
				// mvstream.Stream sees a real short read (io.ErrUnexpectedEOF).
				partialLen := hlsProgressStepBytes + 8192
				hj, ok := w.(http.Hijacker)
				if !ok {
					http.Error(w, "no hijacker", http.StatusInternalServerError)
					return
				}
				conn, bw, err := hj.Hijack()
				if err != nil {
					return
				}
				fmt.Fprintf(bw, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", len(segBytes))
				_, _ = bw.Write(segBytes[:partialLen])
				_ = bw.Flush()
				_ = conn.Close()
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(segBytes)))
			_, _ = w.Write(segBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.MaxAttempts = 3
	d := newTestDownloader(&Downloader{
		cfg:  cfg,
		http: srv.Client(),
	})

	pl := hls.EncryptedMediaPlaylist{
		InitURI: srv.URL + "/init.mp4",
		Segments: []hls.Segment{
			{URI: srv.URL + "/seg1.m4s"},
		},
	}

	var (
		progMu        sync.Mutex
		doneSnapshots []int64
		fracSnapshots []float64
	)
	dstPath := filepath.Join(t.TempDir(), "single-seg.mp4")
	err := d.downloadAndDecryptMultiSegmentHLS(
		t.Context(),
		srv.URL+"/stream.m3u8",
		pl,
		nil, nil,
		dstPath,
		func(doneBytes, _ int64, segFrac float64) {
			progMu.Lock()
			doneSnapshots = append(doneSnapshots, doneBytes)
			fracSnapshots = append(fracSnapshots, segFrac)
			progMu.Unlock()
		},
	)
	if err != nil {
		t.Fatalf("downloadAndDecryptMultiSegmentHLS: %v", err)
	}
	if got := segAttempts.Load(); got != 2 {
		t.Fatalf("segment attempts = %d, want 2", got)
	}

	gotOut, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", dstPath, err)
	}
	wantOut := append(append([]byte(nil), initBytes...), segBytes...)
	if !bytes.Equal(gotOut, wantOut) {
		t.Fatalf("output mismatch after short-read retry: got %d bytes, want %d bytes", len(gotOut), len(wantOut))
	}

	if len(doneSnapshots) < 2 {
		t.Fatalf("expected >=2 progress callbacks, got %v", doneSnapshots)
	}
	for i := 1; i < len(doneSnapshots); i++ {
		if doneSnapshots[i] < doneSnapshots[i-1] {
			t.Fatalf("progress bytes regressed at step %d: %d -> %d (all=%v)", i, doneSnapshots[i-1], doneSnapshots[i], doneSnapshots)
		}
		if fracSnapshots[i] < fracSnapshots[i-1] {
			t.Fatalf("progress frac regressed at step %d: %.4f -> %.4f", i, fracSnapshots[i-1], fracSnapshots[i])
		}
	}
	if last := doneSnapshots[len(doneSnapshots)-1]; last != int64(len(wantOut)) {
		t.Fatalf("final doneBytes = %d, want %d", last, len(wantOut))
	}
}

type countingMediaCDNSelector struct {
	opened atomic.Int64
	closed atomic.Int64
}

func (s *countingMediaCDNSelector) CurrentMediaCDNRoute() string { return "" }
func (s *countingMediaCDNSelector) BeginMediaCDNPlaylist() (string, func(error)) {
	return "", func(error) {}
}
func (s *countingMediaCDNSelector) BeginMediaCDNTransfer() (string, func(cdnhttp.DownloadResult, error)) {
	s.opened.Add(1)
	return "", func(cdnhttp.DownloadResult, error) {
		s.closed.Add(1)
	}
}

func TestSingleFileHLSResumeMkdirAllFailureNoCDNTransferLeak(t *testing.T) {
	t.Parallel()

	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}

	sel := &countingMediaCDNSelector{}
	d := newTestDownloader(&Downloader{
		cfg: config.Default(),
	})
	d.SetMediaCDNSelector(sel)

	err := d.downloadAndDecryptSingleFileHLSWithResume(
		t.Context(),
		hls.SingleFileSpec{
			URL:     "https://aod.itunes.apple.com/itunes-assets/test/video.mp4",
			InitLen: 64,
		},
		nil, nil,
		filepath.Join(t.TempDir(), "out.mp4"),
		hlsResumeSpec{dir: blocker, owner: "job-1", key: "video-key"},
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "create hls resume dir") {
		t.Fatalf("downloadAndDecryptSingleFileHLSWithResume err = %v, want create hls resume dir error", err)
	}
	if sel.opened.Load() != sel.closed.Load() {
		t.Fatalf("CDN active transfer count leaked: opened=%d closed=%d", sel.opened.Load(), sel.closed.Load())
	}
}

func TestVerifyMP4VideoContainerRejectsAudioLessWhenExpected(t *testing.T) {
	t.Parallel()

	// Build a minimal valid video-only MP4 (ftyp + moov[vide avc1 trak] + mdat)
	// with valid sample tables pointing inside mdat and zero audio tracks.
	videoPayload := bytes.Repeat([]byte{0x00, 0x00, 0x00, 0x04, 0x65, 0x88, 0x84, 0x21}, 8)

	avc1Entry := make([]byte, 86)
	binary.BigEndian.PutUint32(avc1Entry[0:4], uint32(len(avc1Entry)))
	copy(avc1Entry[4:8], "avc1")
	binary.BigEndian.PutUint16(avc1Entry[14:16], 1)    // data_reference_index
	binary.BigEndian.PutUint16(avc1Entry[32:34], 1920) // width
	binary.BigEndian.PutUint16(avc1Entry[34:36], 1080) // height

	stsdBody := make([]byte, 8+len(avc1Entry))
	binary.BigEndian.PutUint32(stsdBody[4:8], 1)
	copy(stsdBody[8:], avc1Entry)
	stsd := mp4Box("stsd", stsdBody)

	stts := mp4Box("stts", make([]byte, 8))
	stscBody := make([]byte, 20)
	binary.BigEndian.PutUint32(stscBody[4:8], 1)   // entry_count
	binary.BigEndian.PutUint32(stscBody[8:12], 1)  // first_chunk
	binary.BigEndian.PutUint32(stscBody[12:16], 1) // samples_per_chunk
	binary.BigEndian.PutUint32(stscBody[16:20], 1) // sample_description_index
	stsc := mp4Box("stsc", stscBody)

	stszBody := make([]byte, 16)
	binary.BigEndian.PutUint32(stszBody[8:12], 1)                          // sample_count
	binary.BigEndian.PutUint32(stszBody[12:16], uint32(len(videoPayload))) // sample_size[0]
	stsz := mp4Box("stsz", stszBody)

	buildVideoOnlyMP4 := func(chunkOffset uint32) []byte {
		ftyp := mp4Box("ftyp", []byte("mp42\x00\x00\x00\x00mp42isom"))
		stcoBody := make([]byte, 12)
		binary.BigEndian.PutUint32(stcoBody[4:8], 1)
		binary.BigEndian.PutUint32(stcoBody[8:12], chunkOffset)
		stco := mp4Box("stco", stcoBody)

		stbl := mp4Box("stbl", bytes.Join([][]byte{stsd, stts, stsc, stsz, stco}, nil))
		minf := mp4Box("minf", stbl)
		hdlrBody := make([]byte, 25)
		copy(hdlrBody[8:12], "vide")
		hdlr := mp4Box("hdlr", hdlrBody)
		mdia := mp4Box("mdia", append(hdlr, minf...))
		trak := mp4Box("trak", mdia)
		moov := mp4Box("moov", trak)
		mdat := mp4Box("mdat", videoPayload)
		return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
	}

	// First pass computes exact offset of mdat payload.
	draft := buildVideoOnlyMP4(0)
	mdatBodyOffset := uint32(len(draft) - len(videoPayload))
	raw := buildVideoOnlyMP4(mdatBodyOffset)

	path := filepath.Join(t.TempDir(), "video-only.mp4")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := verifyMP4VideoContainer(path, true); err == nil {
		t.Fatal("verifyMP4VideoContainer(video-only, expectAudio=true) succeeded, want error")
	} else if !strings.Contains(err.Error(), "no audio track") {
		t.Fatalf("verifyMP4VideoContainer(video-only, expectAudio=true) err = %v, want no audio track error", err)
	}
	if _, err := verifyMP4VideoContainer(path, false); err != nil {
		t.Fatalf("verifyMP4VideoContainer(video-only, expectAudio=false) = %v, want nil", err)
	}
}

func TestHLSMusicVideoTerminalSSECarriesQualityLabel(t *testing.T) {
	t.Parallel()

	videoKey := bytes.Repeat([]byte{0x61}, 16)
	videoIV := bytes.Repeat([]byte{0x72}, 16)
	plainVideo := bytes.Repeat([]byte("QUALITY-SSE-16!!"), 4)
	videoInit, videoFrag := testBuildCBCSVideoFMP4(t, 1920, 1080, plainVideo, videoKey, videoIV)
	audioInit, audioFrag := testBuildSyntheticFMP4("soun", "mp4a", 48000, 0, 0, bytes.Repeat([]byte("QUALITY-AUD-16!!"), 2))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-atmos",NAME="Dolby Atmos",DEFAULT=YES,AUTOSELECT=YES,URI="audio.m3u8"`,
				`#EXT-X-STREAM-INF:BANDWIDTH=9000000,RESOLUTION=1920x1080,CODECS="hvc1.2.4.L120.B0,mp4a.40.2",VIDEO-RANGE=PQ,HDCP-LEVEL=TYPE-0,ALLOWED-CPC="com.apple.streamingkeydelivery:AppleBaseline",AUDIO="audio-atmos"`,
				"video-1080p.m3u8",
			}, "\n"))
		case "/video-1080p.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://mv-sse-key",KEYFORMAT="com.apple.streamingkeydelivery",KEYFORMATVERSIONS="1"`,
				`#EXT-X-MAP:URI="video-init.mp4"`,
				"#EXTINF:1.0,",
				"video-seg1.m4s",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/audio.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				`#EXT-X-MAP:URI="audio-init.mp4"`,
				"#EXTINF:1.0,",
				"audio-seg1.m4s",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/video-init.mp4":
			_, _ = w.Write(videoInit)
		case "/video-seg1.m4s":
			_, _ = w.Write(videoFrag)
		case "/audio-init.mp4":
			_, _ = w.Write(audioInit)
		case "/audio-seg1.m4s":
			_, _ = w.Write(audioFrag)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	live := &fakeFairPlayDRMLiveProvider{
		fakeDRMLiveProvider: fakeDRMLiveProvider{masterURL: srv.URL + "/master.m3u8", hc: srv.Client()},
		onFairPlay: func(_ context.Context, _, keyURI string, _ amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
			k, err := fairplay.NewKey(videoKey, videoIV)
			if err != nil {
				return nil, err
			}
			return &amcore.KeyMaterial{Key: k, KeyURI: keyURI, ContentIV: videoIV, Extended: true}, nil
		},
	}
	mv := applemusic.Song{
		ID:               "1802871705",
		Kind:             applemusic.TypeVideo,
		Name:             "Quality SSE",
		ArtistName:       "Artist",
		DurationInMillis: 1000,
	}

	dlDir := t.TempDir()
	cfg := config.Default()
	cfg.Download.DownloadsDir = dlDir
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.OverwriteExisting = false
	cfg.Download.EmbedCover = false
	cfg.Download.CheckIntegrity = true
	cfg.Download.MusicVideoDynamicRange = "hdr"

	d := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeMusicVideoCatalog{mv: mv},
		wrapper: fakeDownloaderWrapper{status: readyWrapper},
		http:    srv.Client(),
	})
	d.SetDRM(nil, live)

	// 1. Download completion emits EventItemCompleted with populated QualityLabel.
	rep1 := &recordingReporter{}
	if err := d.ProcessJob(t.Context(), domain.Job{
		ID:           "job-mv-sse-done",
		Input:        "https://music.apple.com/jp/music-video/quality-sse/1802871705",
		CanonicalKey: "music-video:jp:1802871705",
	}, rep1); err != nil {
		t.Fatalf("ProcessJob(download): %v", err)
	}
	wantCompletedLabel := "1080p HDR10 · Atmos"
	var completedEV *domain.Event
	for i := range rep1.events {
		if rep1.events[i].Type == domain.EventItemCompleted {
			completedEV = &rep1.events[i]
		}
	}
	if completedEV == nil {
		t.Fatal("missing EventItemCompleted")
	}
	var completedItem domain.JobItem
	if err := json.Unmarshal(completedEV.Payload, &completedItem); err != nil {
		t.Fatalf("unmarshal EventItemCompleted payload: %v", err)
	}
	if completedItem.QualityLabel != wantCompletedLabel {
		t.Fatalf("EventItemCompleted QualityLabel = %q, want %q", completedItem.QualityLabel, wantCompletedLabel)
	}
	if final1 := rep1.items[len(rep1.items)-1]; final1.QualityLabel != wantCompletedLabel {
		t.Fatalf("final in-memory JobItem.QualityLabel = %q, want %q", final1.QualityLabel, wantCompletedLabel)
	}

	// 2. Re-running without overwrite adopts the existing MP4 and emits
	// EventItemSkipped with probed QualityLabel.
	rep2 := &recordingReporter{}
	if err := d.ProcessJob(t.Context(), domain.Job{
		ID:           "job-mv-sse-skip",
		Input:        "https://music.apple.com/jp/music-video/quality-sse/1802871705",
		CanonicalKey: "music-video:jp:1802871705",
	}, rep2); err != nil {
		t.Fatalf("ProcessJob(skip): %v", err)
	}
	var skippedEV *domain.Event
	for i := range rep2.events {
		if rep2.events[i].Type == domain.EventItemSkipped {
			skippedEV = &rep2.events[i]
		}
	}
	if skippedEV == nil {
		t.Fatal("missing EventItemSkipped")
	}
	var skippedItem domain.JobItem
	if err := json.Unmarshal(skippedEV.Payload, &skippedItem); err != nil {
		t.Fatalf("unmarshal EventItemSkipped payload: %v", err)
	}
	if skippedItem.QualityLabel != "1080p" {
		t.Fatalf("EventItemSkipped QualityLabel = %q, want %q", skippedItem.QualityLabel, "1080p")
	}
	if final2 := rep2.items[len(rep2.items)-1]; final2.QualityLabel != "1080p" {
		t.Fatalf("skipped in-memory JobItem.QualityLabel = %q, want %q", final2.QualityLabel, "1080p")
	}
}

func TestMultiSegmentHLSCancellationWithZeroExtraConnsDoesNotDeadlock(t *testing.T) {
	t.Parallel()

	initSeg, fragSeg := testBuildSyntheticFMP4("vide", "avc1", 90000, 1920, 1080, bytes.Repeat([]byte("A"), 256))
	for iter := range 15 {
		seg0Started := make(chan struct{})
		var startedOnce sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/init.mp4" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(initSeg)
				return
			}
			if r.URL.Path == "/seg0.m4s" {
				startedOnce.Do(func() { close(seg0Started) })
				<-r.Context().Done()
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(fragSeg)
		}))

		segs := make([]hls.Segment, 8)
		for i := range segs {
			segs[i] = hls.Segment{URI: fmt.Sprintf("%s/seg%d.m4s", srv.URL, i), Duration: 1}
		}
		pl := hls.EncryptedMediaPlaylist{InitURI: srv.URL + "/init.mp4", Segments: segs}

		cfg := config.Default()
		cfg.Download.TempDir = t.TempDir()
		d := newTestDownloader(&Downloader{
			cfg:  cfg,
			http: srv.Client(),
		})
		d.segmentPool = &segmentPool{
			extraConns: ampapi.NewSemaphore(0),
		}

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- d.downloadAndDecryptMultiSegmentHLS(ctx, srv.URL+"/pl.m3u8", pl, nil, nil, filepath.Join(t.TempDir(), "out.mp4"), nil)
		}()

		select {
		case <-seg0Started:
		case <-time.After(3 * time.Second):
			cancel()
			srv.Close()
			t.Fatalf("iter %d: seg0 never started", iter)
		}
		cancel()

		select {
		case err := <-done:
			if err == nil {
				srv.Close()
				t.Fatalf("iter %d: expected cancellation error, got nil", iter)
			}
		case <-time.After(3 * time.Second):
			srv.Close()
			t.Fatalf("iter %d: multi-segment HLS cancel deadlocked", iter)
		}
		srv.Close()
	}
}

func TestDownloadHLSAVPairConcurrentProgressBytesNeverRegress(t *testing.T) {
	t.Parallel()

	vInit, vFrag := testBuildSyntheticFMP4("vide", "avc1", 90000, 1920, 1080, bytes.Repeat([]byte("V"), 512))
	aInit, aFrag := testBuildSyntheticFMP4("soun", "mp4a", 48000, 0, 0, bytes.Repeat([]byte("A"), 256))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v-init.mp4":
			_, _ = w.Write(vInit)
		case r.URL.Path == "/a-init.mp4":
			_, _ = w.Write(aInit)
		case strings.HasPrefix(r.URL.Path, "/v-"):
			_, _ = w.Write(vFrag)
		default:
			_, _ = w.Write(aFrag)
		}
	}))
	defer srv.Close()

	makePL := func(prefix, initURI string, count int) hls.EncryptedMediaPlaylist {
		segs := make([]hls.Segment, count)
		for i := range segs {
			segs[i] = hls.Segment{URI: fmt.Sprintf("%s/%s-%d.m4s", srv.URL, prefix, i), Duration: 1}
		}
		return hls.EncryptedMediaPlaylist{InitURI: srv.URL + "/" + initURI, Segments: segs}
	}

	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	d := newTestDownloader(&Downloader{
		cfg:  cfg,
		http: srv.Client(),
	})

	var prevBytes int64
	var prevFrac float64
	var calls int
	tmp := t.TempDir()
	_, err := d.downloadHLSAVPairWithResume(
		t.Context(),
		srv.URL+"/v.m3u8", makePL("v", "v-init.mp4", 64), nil, nil, filepath.Join(tmp, "v.mp4"), hlsResumeSpec{},
		srv.URL+"/a.m3u8", makePL("a", "a-init.mp4", 64), nil, nil, filepath.Join(tmp, "a.mp4"), hlsResumeSpec{},
		func(frac float64, doneBytes int64) {
			calls++
			if doneBytes < prevBytes {
				t.Errorf("progress bytes regressed: %d -> %d", prevBytes, doneBytes)
			}
			if frac < prevFrac {
				t.Errorf("progress frac regressed: %f -> %f", prevFrac, frac)
			}
			prevBytes = doneBytes
			prevFrac = frac
		},
	)
	if err != nil {
		t.Fatalf("downloadHLSAVPairWithResume: %v", err)
	}
	if calls == 0 || prevBytes == 0 {
		t.Fatalf("expected progress updates, got calls=%d bytes=%d", calls, prevBytes)
	}
}

func TestIsRetryableHLSSegmentErrUsesTypedErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "hls 429", err: &hls.HTTPStatusError{StatusCode: http.StatusTooManyRequests, RetryAfter: 3 * time.Second}, want: true},
		{name: "hls 503", err: &hls.HTTPStatusError{StatusCode: http.StatusServiceUnavailable}, want: true},
		{name: "hls 408", err: &hls.HTTPStatusError{StatusCode: http.StatusRequestTimeout}, want: true},
		{name: "hls 400", err: &hls.HTTPStatusError{StatusCode: http.StatusBadRequest}, want: false},
		{name: "hls 403", err: &hls.HTTPStatusError{StatusCode: http.StatusForbidden}, want: false},
		{name: "hls 404", err: &hls.HTTPStatusError{StatusCode: http.StatusNotFound}, want: false},
		{name: "hls 410", err: &hls.HTTPStatusError{StatusCode: http.StatusGone}, want: false},
		{name: "cdn 429", err: &cdnhttp.HTTPError{StatusCode: http.StatusTooManyRequests}, want: true},
		{name: "cdn 502", err: &cdnhttp.HTTPError{StatusCode: http.StatusBadGateway}, want: true},
		{name: "cdn 403", err: &cdnhttp.HTTPError{StatusCode: http.StatusForbidden}, want: false},
		{name: "unexpected eof", err: fmt.Errorf("short read: %w", io.ErrUnexpectedEOF), want: true},
		{name: "video stalled", err: fmt.Errorf("segment stalled: %w", hls.ErrVideoStalled), want: true},
		{name: "transfer stalled", err: errTransferStalled, want: true},
		{name: "canceled", err: context.Canceled, want: false},
		{name: "deadline", err: context.DeadlineExceeded, want: false},
		// Plain text errors must not trigger HTTP or incomplete-read string matching.
		{name: "untyped HTTP 429 string", err: errors.New("HTTP 429"), want: false},
		{name: "untyped incomplete string", err: errors.New("incomplete payload"), want: false},
	}
	for _, tc := range cases {
		if got := isRetryableHLSSegmentErr(tc.err); got != tc.want {
			t.Errorf("%s: isRetryableHLSSegmentErr(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestStreamHLSSegmentWithRetryHonors429RetryAfterShortReadAndStall(t *testing.T) {
	t.Parallel()
	const secretURL = "https://mvod.itunes.apple.com/seg1.m4s?accessKey=secret-hls-token"

	t.Run("429 Retry-After delay honored", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var hits atomic.Int32
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if hits.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Status:     "429 Too Many Requests",
						Header:     http.Header{"Retry-After": {"2"}},
						Body:       io.NopCloser(strings.NewReader("slow down")),
						Request:    req,
					}, nil
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					Status:        "200 OK",
					ContentLength: 5,
					Body:          io.NopCloser(strings.NewReader("hello")),
					Request:       req,
				}, nil
			})}

			var out bytes.Buffer
			start := time.Now()
			n, err := streamHLSSegmentWithRetry(t.Context(), client, secretURL, nil, 0, 2, nil, nil, func() (io.Writer, func(bool) error, error) {
				out.Reset()
				return &out, func(bool) error { return nil }, nil
			})
			if err != nil {
				t.Fatalf("streamHLSSegmentWithRetry(429): %v", err)
			}
			if n != 5 || out.String() != "hello" || hits.Load() != 2 {
				t.Fatalf("got n=%d body=%q hits=%d, want 5/hello/2", n, out.String(), hits.Load())
			}
			if elapsed := time.Since(start); elapsed < 2*time.Second {
				t.Fatalf("retry waited %v, want >= 2s from Retry-After header", elapsed)
			}
		})
	})

	t.Run("short read retries via io.ErrUnexpectedEOF", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var hits atomic.Int32
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if hits.Add(1) == 1 {
					return &http.Response{
						StatusCode:    http.StatusOK,
						Status:        "200 OK",
						ContentLength: 10,
						Body:          io.NopCloser(strings.NewReader("part")),
						Request:       req,
					}, nil
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					Status:        "200 OK",
					ContentLength: 10,
					Body:          io.NopCloser(strings.NewReader("0123456789")),
					Request:       req,
				}, nil
			})}

			var out bytes.Buffer
			n, err := streamHLSSegmentWithRetry(t.Context(), client, secretURL, nil, 0, 2, nil, nil, func() (io.Writer, func(bool) error, error) {
				out.Reset()
				return &out, func(bool) error { return nil }, nil
			})
			if err != nil || n != 10 || out.String() != "0123456789" || hits.Load() != 2 {
				t.Fatalf("short-read retry = (n=%d, body=%q, hits=%d, err=%v)", n, out.String(), hits.Load(), err)
			}
		})
	})

	t.Run("stall timeout triggers ErrVideoStalled and retries", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var hits atomic.Int32
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if hits.Add(1) == 1 {
					return &http.Response{
						StatusCode:    http.StatusOK,
						Status:        "200 OK",
						ContentLength: 10,
						Body:          &stallBody{ctx: req.Context(), first: []byte("ab")},
						Request:       req,
					}, nil
				}
				return &http.Response{
					StatusCode:    http.StatusOK,
					Status:        "200 OK",
					ContentLength: 10,
					Body:          io.NopCloser(strings.NewReader("0123456789")),
					Request:       req,
				}, nil
			})}

			var stalledRetries int
			var out bytes.Buffer
			n, err := streamHLSSegmentWithRetry(t.Context(), client, secretURL, nil, 100*time.Millisecond, 2, nil, func(stalled bool) {
				if stalled {
					stalledRetries++
				}
			}, func() (io.Writer, func(bool) error, error) {
				out.Reset()
				return &out, func(bool) error { return nil }, nil
			})
			if err != nil || n != 10 || out.String() != "0123456789" || stalledRetries != 1 {
				t.Fatalf("stall retry = (n=%d, body=%q, stalledRetries=%d, err=%v)", n, out.String(), stalledRetries, err)
			}
		})
	})

	t.Run("403 stops immediately with redacted HTTPStatusError", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Status:     "403 Forbidden",
				Header:     http.Header{"Retry-After": {"5"}},
				Body:       io.NopCloser(strings.NewReader("denied")),
				Request:    req,
			}, nil
		})}

		var out bytes.Buffer
		_, err := streamHLSSegmentWithRetry(t.Context(), client, secretURL, nil, 0, 3, nil, nil, func() (io.Writer, func(bool) error, error) {
			out.Reset()
			return &out, func(bool) error { return nil }, nil
		})
		if err == nil || hits.Load() != 1 {
			t.Fatalf("403 attempts=%d err=%v, want 1 attempt error", hits.Load(), err)
		}
		var hlsErr *hls.HTTPStatusError
		if !errors.As(err, &hlsErr) || hlsErr.StatusCode != http.StatusForbidden || hlsErr.RetryDelay() != 5*time.Second {
			t.Fatalf("err = %T (%v), want *hls.HTTPStatusError 403 with 5s RetryDelay", err, err)
		}
		if strings.Contains(err.Error(), "secret-hls-token") {
			t.Fatalf("error leaked signed query string: %v", err)
		}
	})
}
