// Package convert makes lossy or lossless copies of downloaded songs for
// players that cannot use the originals, such as classic iPods and old iTunes
// versions. It never writes to the source library and records nothing in
// amdl.db: the copies belong to the user, not to the download engine.
//
// Encoding uses the tools of macOS (afconvert) and, for MP3, an installed
// lame. Elsewhere Formats is empty and the feature stays hidden.
package convert

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Format is an output format.
type Format string

// The output formats. Classic iPods play AAC, MP3, ALAC, AIFF and WAV; iTunes
// shows no tags for WAV. FLAC and HE-AAC are for other players: iPods and
// iTunes do not open FLAC, and older ones play HE-AAC without its high band.
const (
	AAC   Format = "aac"
	HEAAC Format = "he-aac"
	MP3   Format = "mp3"
	ALAC  Format = "alac"
	FLAC  Format = "flac"
	AIFF  Format = "aiff"
	WAV   Format = "wav"
)

var allFormats = []Format{AAC, HEAAC, MP3, ALAC, FLAC, AIFF, WAV}

// Lossy reports whether f takes a bitrate.
func (f Format) Lossy() bool { return f == AAC || f == HEAAC || f == MP3 }

func (f Format) ext() string {
	switch f {
	case MP3:
		return ".mp3"
	case FLAC:
		return ".flac"
	case WAV:
		return ".wav"
	case AIFF:
		return ".aiff"
	}
	return ".m4a"
}

// Profile is what every copy of a run is encoded as. Lossless copies are
// 16-bit, the most every iPod plays.
type Profile struct {
	Format     Format
	Bitrate    int // kbps, for lossy formats
	SampleRate int // Hz
	Channels   int // 1 or 2
}

// DefaultProfile plays on every iPod with a dock connector or later and on
// every iTunes since version 4.
var DefaultProfile = Profile{Format: AAC, Bitrate: 128, SampleRate: 44100, Channels: 2}

// SampleRates lists the rates every format takes and iPods play.
var SampleRates = []int{48000, 44100, 32000, 22050}

// Bitrates lists the constant bitrates the encoder of p.Format accepts at
// p.SampleRate and p.Channels, in kbps, ascending.
func (p Profile) Bitrates() []int {
	switch p.Format {
	case AAC:
		// What Apple's AAC-LC encoder accepts; it refuses others outright.
		mono, stereo := []int{32, 64, 96, 128, 160, 192, 256}, []int{64, 96, 128, 160, 192, 256, 320}
		switch p.SampleRate {
		case 32000:
			mono, stereo = []int{32, 64, 96}, []int{64, 96, 128, 160, 192}
		case 22050:
			mono, stereo = []int{32, 64}, []int{32, 64, 96, 128}
		}
		if p.Channels == 1 {
			return mono
		}
		return stereo
	case HEAAC:
		// Apple's HE-AAC v1 encoder, likewise.
		mono, stereo := []int{16, 24, 32, 40}, []int{24, 32, 40, 48, 56, 64, 80}
		if p.SampleRate == 22050 {
			mono, stereo = mono[:3], stereo[:6]
		}
		if p.Channels == 1 {
			return mono
		}
		return stereo
	case MP3:
		if p.SampleRate < 32000 { // MPEG-2 Layer III ends at 160 kbps.
			return []int{32, 64, 96, 128, 160}
		}
		return []int{64, 96, 128, 160, 192, 256, 320}
	}
	return nil
}

// Fit returns p with its bitrate moved to the nearest one its other choices
// allow, and unknown values replaced by the defaults.
func (p Profile) Fit() Profile {
	if !slices.Contains(allFormats, p.Format) {
		p.Format = DefaultProfile.Format
	}
	if !slices.Contains(SampleRates, p.SampleRate) {
		p.SampleRate = DefaultProfile.SampleRate
	}
	if p.Channels != 1 && p.Channels != 2 {
		p.Channels = DefaultProfile.Channels
	}
	if p.Bitrate <= 0 {
		p.Bitrate = DefaultProfile.Bitrate
	}
	if rates := p.Bitrates(); len(rates) > 0 {
		best := rates[0]
		for _, r := range rates {
			if max(r-p.Bitrate, p.Bitrate-r) < max(best-p.Bitrate, p.Bitrate-best) {
				best = r
			}
		}
		p.Bitrate = best
	}
	return p
}

// Formats lists the formats this computer can encode.
var Formats = sync.OnceValue(func() []Format {
	if runtime.GOOS != "darwin" || afconvertPath() == "" {
		return nil
	}
	if lamePath() == "" {
		return slices.DeleteFunc(slices.Clone(allFormats), func(f Format) bool { return f == MP3 })
	}
	return allFormats
})

var afconvertPath = sync.OnceValue(func() string { return findTool("afconvert", "/usr/bin") })

// An app started from Finder has no Homebrew directories on its PATH.
var lamePath = sync.OnceValue(func() string { return findTool("lame", "/opt/homebrew/bin", "/usr/local/bin") })

func findTool(name string, dirs ...string) string {
	for _, dir := range dirs {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return p
}

// Errors of a run's setup.
var (
	// ErrInsideLibrary is a destination in the source folder, where the copies
	// would mix with the originals.
	ErrInsideLibrary = errors.New("destination is inside the source folder")
	errNoEncoder     = errors.New("no encoder for this format on this computer")
)

// Request is one conversion run.
type Request struct {
	Root    string // the scanned folder; copies keep their paths below it
	Dest    string
	Tracks  []Track
	Profile Profile
	Replace bool // re-encode copies that already exist
	// CopyTags copies the tags and cover of src onto the new file dst. It is
	// passed in because the browser build shares this package's types but must
	// not link the media package.
	CopyTags func(ctx context.Context, src, dst string) error
}

// Progress is a run's state after one more track.
type Progress struct {
	Total, Done, Skipped, Failed int
	// Current is the track that just finished.
	Current string
	// Err is the first failure's reason.
	Err string
}

// Finished is the number of tracks dealt with.
func (p Progress) Finished() int { return p.Done + p.Skipped + p.Failed }

// Run converts r's tracks, calling report after each one, never concurrently.
// A track that fails does not stop the others. The error is about the run
// itself: a bad destination, or ctx's when it is cancelled.
func Run(ctx context.Context, r Request, report func(Progress)) (Progress, error) {
	p := Progress{Total: len(r.Tracks)}
	if !slices.Contains(Formats(), r.Profile.Format) {
		return p, errNoEncoder
	}
	if st, err := os.Stat(r.Dest); err != nil {
		return p, err
	} else if !st.IsDir() {
		return p, fmt.Errorf("%s is not a folder", r.Dest)
	}
	if inside, err := within(r.Root, r.Dest); err != nil {
		return p, err
	} else if inside {
		return p, ErrInsideLibrary
	}
	scratch, err := os.MkdirTemp("", "amdl-convert-")
	if err != nil {
		return p, err
	}
	defer os.RemoveAll(scratch)

	r.Profile = r.Profile.Fit()
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		queue = make(chan Track)
	)
	for i := range min(max(1, runtime.NumCPU()/2), 4) {
		wg.Go(func() {
			wav := filepath.Join(scratch, strconv.Itoa(i)+".wav")
			for t := range queue {
				skipped, err := convertTrack(ctx, r, t, wav)
				if ctx.Err() != nil {
					continue
				}
				mu.Lock()
				p.Current = t.Rel
				switch {
				case err != nil:
					p.Failed++
					if p.Err == "" {
						p.Err = filepath.Base(t.Rel) + ": " + err.Error()
					}
				case skipped:
					p.Skipped++
				default:
					p.Done++
				}
				if report != nil {
					report(p)
				}
				mu.Unlock()
			}
		})
	}
feed:
	for _, t := range r.Tracks {
		select {
		case queue <- t:
		case <-ctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	return p, ctx.Err()
}

// destPath is where t's copy goes: its path below the scanned folder, without
// amdl's own top "library" folder, with the format's extension.
func destPath(dest string, t Track, f Format) string {
	rel := strings.TrimPrefix(filepath.ToSlash(t.Rel), "library/")
	return filepath.Join(dest, filepath.FromSlash(strings.TrimSuffix(rel, filepath.Ext(rel))+f.ext()))
}

func convertTrack(ctx context.Context, r Request, t Track, wav string) (skipped bool, err error) {
	out := destPath(r.Dest, t, r.Profile.Format)
	if st, err := os.Lstat(out); err == nil {
		if !r.Replace {
			return true, nil
		}
		// A link in the destination must not lead back to an original.
		if src, serr := os.Stat(t.Path); serr != nil || !st.Mode().IsRegular() || os.SameFile(src, st) {
			return false, errors.New("the existing file cannot be replaced")
		}
	}
	channels, err := sourceChannels(ctx, t.Path)
	if err != nil {
		return false, err
	}
	// Resampling and channel mixing go through PCM: afconvert refuses, or
	// silently drops a channel, when asked to do them while encoding.
	depth := "LEI24"
	if !r.Profile.Format.Lossy() {
		depth = "LEI16"
	}
	args := []string{"-f", "WAVE", "-d", depth + "@" + strconv.Itoa(r.Profile.SampleRate), "-c", strconv.Itoa(r.Profile.Channels)}
	if channels > r.Profile.Channels {
		args = append(args, "--mix")
	}
	defer os.Remove(wav)
	if err := run(ctx, afconvertPath(), append(args, t.Path, wav)...); err != nil {
		return false, err
	}

	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return false, err
	}
	// Staged beside its final place, so a cancelled or failed run never leaves
	// a half-written song under its real name.
	stage, err := os.MkdirTemp(filepath.Dir(out), ".amdl-convert-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, "track"+r.Profile.Format.ext())
	if err := encode(ctx, r.Profile, wav, tmp); err != nil {
		return false, err
	}
	if r.CopyTags != nil {
		if err := r.CopyTags(ctx, t.Path, tmp); err != nil {
			return false, err
		}
	}
	return false, os.Rename(tmp, out)
}

func encode(ctx context.Context, p Profile, wav, out string) error {
	bps := strconv.Itoa(p.Bitrate * 1000)
	switch p.Format {
	case AAC:
		return run(ctx, afconvertPath(), "-f", "m4af", "-d", "aac", "-b", bps, "-s", "0", "-q", "127", "--soundcheck-generate", wav, out)
	case HEAAC:
		return run(ctx, afconvertPath(), "-f", "m4af", "-d", "aach", "-b", bps, "-s", "0", "-q", "127", "--soundcheck-generate", wav, out)
	case ALAC:
		return run(ctx, afconvertPath(), "-f", "m4af", "-d", "alac", "--soundcheck-generate", wav, out)
	case FLAC:
		return run(ctx, afconvertPath(), "-f", "flac", "-d", "flac", wav, out)
	case AIFF:
		return run(ctx, afconvertPath(), "-f", "AIFF", "-d", "BEI16", wav, out)
	case WAV:
		return run(ctx, afconvertPath(), "-f", "WAVE", "-d", "LEI16", wav, out)
	case MP3:
		mode := "j"
		if p.Channels == 1 {
			mode = "m"
		}
		return run(ctx, lamePath(), "--silent", "--cbr", "-b", strconv.Itoa(p.Bitrate), "-q", "2", "-m", mode, "--resample", strconv.FormatFloat(float64(p.SampleRate)/1000, 'f', -1, 64), wav, out)
	}
	return errNoEncoder
}

var channelCount = regexp.MustCompile(`Data format:\s+(\d+) ch`)

func sourceChannels(ctx context.Context, path string) (int, error) {
	out, err := exec.CommandContext(ctx, filepath.Join(filepath.Dir(afconvertPath()), "afinfo"), path).Output()
	if err != nil {
		return 0, errors.New("macOS cannot read this file")
	}
	m := channelCount.FindSubmatch(out)
	if m == nil {
		return 0, errors.New("macOS found no audio in this file")
	}
	return strconv.Atoi(string(m[1]))
}

func run(ctx context.Context, tool string, args ...string) error {
	out, err := exec.CommandContext(ctx, tool, args...).CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return fmt.Errorf("%s: %s (%w)", filepath.Base(tool), line, err)
}

// within reports whether dir is root or below it, through links and on
// case-insensitive volumes.
func within(root, dir string) (bool, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return false, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return false, err
	}
	for {
		if st, err := os.Stat(dir); err == nil && os.SameFile(rootInfo, st) {
			return true, nil
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false, nil
		}
		dir = up
	}
}
