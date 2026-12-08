package media

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// Test-only MP4 fixture and external ffmpeg oracle helpers shared across
// internal/media tests (progressive_mux_test.go, progressive_decrypt_test.go,
// aaclc_test.go, audio_verify_test.go, integrity_test.go, track_lifecycle_test.go).

// fragmentedAAC is a fragmented AAC file ffmpeg writes with extra, encrypted
// with CENC when extra asks for it.
func fragmentedAAC(t *testing.T, seconds string, extra ...string) []byte {
	t.Helper()
	args := []string{"-y", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=" + seconds, "-c:a", "aac", "-b:a", "128k"}
	args = append(args, extra...)
	args = append(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof")
	key := "frag-aac-128k-" + seconds + "-" + strings.Join(extra, "_")
	return cachedFFmpegFixture(t, key, ".mp4", args...)
}

// identityKeySource returns a SampleDecrypter that leaves samples unchanged:
// the input is plaintext, or only the container is under test.
func identityKeySource(_ int, _ bool) (ammp4.SampleDecrypter, error) {
	return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
}

// encryptedFixture pairs the raw bytes of a genuinely CENC-encrypted
// fragmented MP4 with the per-sample IVs used to encrypt it.
type encryptedFixture struct {
	raw         []byte
	fragmentIVs [][]mp4.InitializationVector // per fragment, per sample
}

// buildEncryptedFixture takes a plain fragmented MP4 produced by ffmpeg and
// re-encrypts it using mp4ff's CENC protect helpers (InitProtect + EncryptFragment).
func buildEncryptedFixture(t testing.TB, plain []byte, key, iv []byte, kid mp4.UUID) encryptedFixture {
	t.Helper()
	file, err := mp4.DecodeFile(bytes.NewReader(plain))
	if err != nil {
		t.Fatalf("decode plain fixture: %v", err)
	}
	if file.Init == nil || file.Init.Moov == nil {
		t.Fatalf("plain fixture missing init segment")
	}
	ipd, err := mp4.InitProtect(file.Init, key, iv, "cenc", kid, nil)
	if err != nil {
		t.Fatalf("InitProtect: %v", err)
	}
	return encryptAndEncode(t, file, key, iv, ipd)
}

func encryptAndEncode(t testing.TB, file *mp4.File, key, iv []byte, ipd *mp4.InitProtectData) encryptedFixture {
	t.Helper()
	var allIVs [][]mp4.InitializationVector
	for _, seg := range file.Segments {
		for _, frag := range seg.Fragments {
			nextIV, err := mp4.EncryptFragment(frag, key, iv, ipd)
			if err != nil {
				t.Fatalf("EncryptFragment: %v", err)
			}
			iv = nextIV
			senc := frag.Moof.Trafs[0].Senc
			ivs := make([]mp4.InitializationVector, len(senc.IVs))
			copy(ivs, senc.IVs)
			allIVs = append(allIVs, ivs)
		}
	}
	var buf bytes.Buffer
	if err := file.Encode(&buf); err != nil {
		t.Fatalf("encode encrypted fixture: %v", err)
	}
	return encryptedFixture{raw: buf.Bytes(), fragmentIVs: allIVs}
}

// ffmpegFlattenPipe pipes plaintext fragmented MP4 produced by produce into
// external ffmpeg to build a golden reference progressive M4A in tests.
func ffmpegFlattenPipe(ctx context.Context, outPath string, produce func(io.Writer) error) error {
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-y", "-threads", "1", "-f", "mp4", "-i", "pipe:0",
		"-fflags", "+bitexact", "-map_metadata", "0",
		"-c:a", "copy", "-c:v", "copy", "-f", "mp4", "-brand", "M4A ", outPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return err
	}
	prodErr := produce(stdin)
	closeErr := stdin.Close()
	waitErr := cmd.Wait()
	if prodErr != nil {
		return prodErr
	}
	if closeErr != nil {
		return closeErr
	}
	if waitErr != nil {
		return fmt.Errorf("ffmpeg golden flatten: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// ffmpegDecodeVerify decodes path end-to-end with external ffmpeg as a test-only
// golden oracle verifying that generated .m4a files are standards-compliant.
func ffmpegDecodeVerify(ctx context.Context, path string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-y", "-v", "error", "-threads", "1", "-i", path, "-c:a", "pcm_s16le", "-f", "null", "/dev/null")
	out, err := cmd.CombinedOutput()
	diag := strings.TrimSpace(string(out))
	switch {
	case err != nil && diag != "":
		return fmt.Errorf("ffmpeg decode: %w: %s", err, diag)
	case err != nil:
		return fmt.Errorf("ffmpeg decode: %w", err)
	case diag != "":
		return fmt.Errorf("ffmpeg decode reported errors: %s", diag)
	}
	return nil
}
