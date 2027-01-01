package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type goldenPCMEntry struct {
	AdamID      string  `json:"adam_id,omitempty"`
	Codec       string  `json:"codec"`
	SampleRate  int     `json:"sample_rate"`
	Channels    int     `json:"channels"`
	DurationSec float64 `json:"duration_sec"`
	PCMSHA256   string  `json:"pcm_sha256"`
}

type pcmTarget struct {
	Path   string
	AdamID string
	Codec  string
}

type pcmReport struct {
	Mode       string   `json:"mode"` // "full" or "sample"
	TotalFiles int      `json:"total_files"`
	Checked    int      `json:"checked"`
	Decoded    int      `json:"decoded"`
	Matched    int      `json:"matched"`
	Missing    int      `json:"missing"`
	Mismatched int      `json:"mismatched"`
	DecodeErrs int      `json:"decode_errors"`
	Errors     []string `json:"errors,omitempty"`
}

type pcmIndex struct {
	byAdamCodec map[string]string // "<adamID>|<codec>" -> sha256
	byStemCodec map[string]string // "<stem>|<codec>" -> sha256
}

func loadGoldenPCMIndex(path string) (*pcmIndex, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries map[string]goldenPCMEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("parse golden-pcm.json: %w", err)
	}
	return buildGoldenPCMIndex(entries), nil
}

func buildGoldenPCMIndex(entries map[string]goldenPCMEntry) *pcmIndex {
	idx := &pcmIndex{
		byAdamCodec: make(map[string]string, len(entries)*2),
		byStemCodec: make(map[string]string, len(entries)*2),
	}
	for k, v := range entries {
		if v.PCMSHA256 == "" || v.Codec == "" {
			continue
		}
		codec := strings.ToLower(strings.TrimSpace(v.Codec))
		if v.AdamID != "" {
			idx.byAdamCodec[v.AdamID+"|"+codec] = v.PCMSHA256
			if codec == "alac" {
				// Lossless ALAC -> FLAC transcoding preserves bit-exact PCM.
				idx.byAdamCodec[v.AdamID+"|flac"] = v.PCMSHA256
			}
		}
		parts := strings.Split(k, "/")
		fname := parts[len(parts)-1]
		stem := strings.TrimSuffix(fname, filepath.Ext(fname))
		if stem != "" {
			idx.byStemCodec[stem+"|"+codec] = v.PCMSHA256
			if codec == "alac" {
				idx.byStemCodec[stem+"|flac"] = v.PCMSHA256
			}
		}
	}
	return idx
}

func (idx *pcmIndex) lookup(adamID, filePath, codec string) (string, bool) {
	if idx == nil {
		return "", false
	}
	c := strings.ToLower(strings.TrimSpace(codec))
	if adamID != "" {
		if h, ok := idx.byAdamCodec[adamID+"|"+c]; ok {
			return h, true
		}
	}
	stem := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	if h, ok := idx.byStemCodec[stem+"|"+c]; ok {
		return h, true
	}
	return "", false
}

// decodeFilePCM probes and decodes mediaPath to s32le PCM via ffprobe/ffmpeg
// and returns the actual stream codec and SHA-256 hex digest of decoded PCM.
func decodeFilePCM(mediaPath string) (goldenPCMEntry, error) {
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return goldenPCMEntry{}, errors.New("ffprobe not found in PATH")
	}
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return goldenPCMEntry{}, errors.New("ffmpeg not found in PATH")
	}

	prCmd := exec.Command(ffprobePath,
		"-v", "error",
		"-show_entries", "stream=codec_name,codec_type,sample_rate,channels:format=duration",
		"-of", "json",
		mediaPath,
	)
	prOut, err := prCmd.Output()
	if err != nil {
		return goldenPCMEntry{}, fmt.Errorf("ffprobe %s: %w", filepath.Base(mediaPath), err)
	}
	var probe struct {
		Streams []struct {
			CodecName  string `json:"codec_name"`
			CodecType  string `json:"codec_type"`
			SampleRate string `json:"sample_rate"`
			Channels   int    `json:"channels"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(prOut, &probe); err != nil {
		return goldenPCMEntry{}, fmt.Errorf("parse ffprobe %s: %w", filepath.Base(mediaPath), err)
	}
	var audioCodec string
	var sr, ch int
	for _, s := range probe.Streams {
		if s.CodecType == "audio" {
			audioCodec = strings.ToLower(strings.TrimSpace(s.CodecName))
			sr, _ = strconv.Atoi(s.SampleRate)
			ch = s.Channels
			break
		}
	}
	if audioCodec == "" {
		return goldenPCMEntry{}, fmt.Errorf("no audio stream in %s", filepath.Base(mediaPath))
	}
	dur, _ := strconv.ParseFloat(probe.Format.Duration, 64)

	decCmd := exec.Command(ffmpegPath, "-v", "error", "-i", mediaPath, "-map", "0:a:0", "-f", "s32le", "-")
	stdout, err := decCmd.StdoutPipe()
	if err != nil {
		return goldenPCMEntry{}, err
	}
	var stderr bytesBuffer
	decCmd.Stderr = &stderr
	if err := decCmd.Start(); err != nil {
		return goldenPCMEntry{}, err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, stdout)
	waitErr := decCmd.Wait()
	if copyErr != nil || waitErr != nil || strings.TrimSpace(stderr.String()) != "" {
		return goldenPCMEntry{}, fmt.Errorf("ffmpeg decode %s failed: %v %s", filepath.Base(mediaPath), waitErr, strings.TrimSpace(stderr.String()))
	}
	return goldenPCMEntry{
		Codec:       audioCodec,
		SampleRate:  sr,
		Channels:    ch,
		DurationSec: dur,
		PCMSHA256:   hex.EncodeToString(h.Sum(nil)),
	}, nil
}

type bytesBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *bytesBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *bytesBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// verifyGoldenPCM decodes targets in parallel and strictly checks every file
// against golden. Zero targets, any decode error, any missing golden baseline,
// or any SHA-256 mismatch returns a non-nil error.
func verifyGoldenPCM(
	targets []pcmTarget,
	golden *pcmIndex,
	sampleLimit int,
	decodeFn func(string) (goldenPCMEntry, error),
) (pcmReport, error) {
	if decodeFn == nil {
		decodeFn = decodeFilePCM
	}
	rep := pcmReport{
		Mode:       "full",
		TotalFiles: len(targets),
	}
	if len(targets) == 0 {
		rep.Errors = append(rep.Errors, "no audio files produced for PCM verification")
		return rep, errors.New("PCM verification failed: zero audio files produced")
	}

	sorted := append([]pcmTarget(nil), targets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	checkList := sorted
	if sampleLimit > 0 && len(sorted) > sampleLimit {
		rep.Mode = "sample"
		half := sampleLimit / 2
		checkList = append(append([]pcmTarget(nil), sorted[:half]...), sorted[len(sorted)-(sampleLimit-half):]...)
	}
	rep.Checked = len(checkList)

	type itemOutcome struct {
		decoded    bool
		matched    bool
		missing    bool
		mismatched bool
		errMsg     string
	}
	outcomes := make([]itemOutcome, len(checkList))
	workers := min(8, runtime.NumCPU())
	if workers < 1 {
		workers = 1
	}
	if workers > len(checkList) {
		workers = len(checkList)
	}

	ch := make(chan int, len(checkList))
	for i := range checkList {
		ch <- i
	}
	close(ch)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range ch {
				tgt := checkList[idx]
				info, err := decodeFn(tgt.Path)
				if err != nil {
					outcomes[idx] = itemOutcome{errMsg: err.Error()}
					continue
				}
				codec := info.Codec
				if codec == "" {
					codec = tgt.Codec
				}
				exp, ok := golden.lookup(tgt.AdamID, tgt.Path, codec)
				if !ok {
					outcomes[idx] = itemOutcome{
						decoded: true,
						missing: true,
						errMsg:  fmt.Sprintf("missing golden PCM baseline for %s (adam_id=%s codec=%s)", filepath.Base(tgt.Path), tgt.AdamID, codec),
					}
					continue
				}
				if info.PCMSHA256 != exp {
					outcomes[idx] = itemOutcome{
						decoded:    true,
						mismatched: true,
						errMsg:     fmt.Sprintf("PCM SHA-256 mismatch on %s (adam_id=%s codec=%s): got %s want %s", filepath.Base(tgt.Path), tgt.AdamID, codec, shortHash(info.PCMSHA256), shortHash(exp)),
					}
					continue
				}
				outcomes[idx] = itemOutcome{decoded: true, matched: true}
			}
		}()
	}
	wg.Wait()

	for _, o := range outcomes {
		if o.decoded {
			rep.Decoded++
		} else {
			rep.DecodeErrs++
		}
		if o.matched {
			rep.Matched++
		}
		if o.missing {
			rep.Missing++
		}
		if o.mismatched {
			rep.Mismatched++
		}
		if o.errMsg != "" && len(rep.Errors) < 20 {
			rep.Errors = append(rep.Errors, o.errMsg)
		}
	}

	var failReasons []string
	if rep.DecodeErrs > 0 {
		failReasons = append(failReasons, fmt.Sprintf("%d decode errors", rep.DecodeErrs))
	}
	if rep.Missing > 0 {
		failReasons = append(failReasons, fmt.Sprintf("%d missing golden baselines", rep.Missing))
	}
	if rep.Mismatched > 0 {
		failReasons = append(failReasons, fmt.Sprintf("%d PCM SHA-256 mismatches", rep.Mismatched))
	}
	if len(failReasons) > 0 {
		return rep, fmt.Errorf("PCM verification failed (%s): %s", strings.Join(failReasons, ", "), strings.Join(rep.Errors, "; "))
	}
	return rep, nil
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
