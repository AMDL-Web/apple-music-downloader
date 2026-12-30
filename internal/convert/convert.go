// Package convert makes lossy or lossless copies of downloaded songs for
// players that cannot use the originals, such as classic iPods and old iTunes
// versions. It never writes to the source library and records nothing in
// amdl.db: the copies belong to the user, not to the download engine.
//
// The conversion runs in pure Go on every system: decoding, mixing, resampling
// and the AAC, MP3, FLAC, AIFF and WAV encoders. Where they exist, two better
// or additional encoders are used instead: afconvert of macOS for AAC, HE-AAC
// and Apple Lossless, and an installed lame for MP3.
package convert

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	Format Format
	// Bitrate is in kbps, for lossy formats. With Original it is the bitrate
	// of a stereo song; other layouts get the same per channel.
	Bitrate    int
	SampleRate int // Hz
	Channels   int // 1, 2 or Original
}

// Original keeps each song's own mono, stereo or 5.1 layout. Any other layout
// becomes stereo: Apple's ALAC encoder loses channels of 4.0, 6.1 and 7.1.
const Original = -1

const surround = 6 // 5.1

// DefaultProfile plays on every iPod with a dock connector or later and on
// every iTunes since version 4.
var DefaultProfile = Profile{Format: AAC, Bitrate: 128, SampleRate: 44100, Channels: 2}

// encoders are the external encoders of a computer. The zero value has the
// built-in ones only.
type encoders struct{ afconvert, lame string }

var system = sync.OnceValue(func() encoders {
	var e encoders
	if runtime.GOOS == "darwin" {
		e.afconvert = findTool("afconvert", "/usr/bin")
	}
	// An app started from Finder has no Homebrew directories on its PATH.
	e.lame = findTool("lame", "/opt/homebrew/bin", "/usr/local/bin")
	return e
})

// Formats lists the formats this computer can encode.
func Formats() []Format { return system().formats() }

// SampleRates lists the rates this computer can encode f at, in Hz. None is
// above 48000, the most iPods play.
func (f Format) SampleRates() []int { return system().sampleRates(f) }

// Channels lists what Profile.Channels can be for f on this computer.
func (f Format) Channels() []int { return system().channels(f) }

// Bitrates lists the constant bitrates the encoder of p.Format accepts at
// p.SampleRate and p.Channels, in kbps, ascending.
func (p Profile) Bitrates() []int { return p.bitrates() }

// Fit returns p with its bitrate moved to the nearest one its other choices
// allow, and values unknown or impossible for its format replaced by the
// defaults.
func (p Profile) Fit() Profile { return system().fit(p) }

func (e encoders) formats() []Format {
	if e.afconvert == "" {
		return []Format{AAC, MP3, FLAC, AIFF, WAV}
	}
	return []Format{AAC, HEAAC, MP3, ALAC, FLAC, AIFF, WAV}
}

func (e encoders) sampleRates(f Format) []int {
	switch {
	case f == MP3: // MPEG-1 Layer III
		return []int{48000, 44100, 32000}
	case f == AAC && e.afconvert == "":
		return []int{48000, 44100}
	}
	return []int{48000, 44100, 32000, 22050}
}

func (e encoders) channels(f Format) []int {
	if f == MP3 || f == AAC && e.afconvert == "" { // two channels at most
		return []int{2, 1}
	}
	return []int{2, 1, Original}
}

func (e encoders) fit(p Profile) Profile {
	if !slices.Contains(e.formats(), p.Format) {
		p.Format = DefaultProfile.Format
	}
	if !slices.Contains(e.sampleRates(p.Format), p.SampleRate) {
		p.SampleRate = DefaultProfile.SampleRate
	}
	if !slices.Contains(e.channels(p.Format), p.Channels) {
		p.Channels = DefaultProfile.Channels
	}
	if p.Bitrate <= 0 {
		p.Bitrate = DefaultProfile.Bitrate
	}
	return p.nearestBitrate()
}

func (p Profile) bitrates() []int {
	if p.Channels == surround {
		return p.surroundBitrates()
	}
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
		return []int{64, 96, 128, 160, 192, 256, 320}
	}
	return nil
}

func (p Profile) surroundBitrates() []int {
	switch p.Format {
	case AAC:
		switch p.SampleRate {
		case 32000:
			return []int{128, 160, 192, 256, 320, 384, 448}
		case 22050:
			return []int{96, 128, 160, 192, 256, 320}
		}
		return []int{160, 192, 256, 320, 384, 448, 512, 576, 640, 768}
	case HEAAC:
		if p.SampleRate == 22050 {
			return []int{64, 80, 96, 128, 160}
		}
		return []int{80, 96, 128, 160, 192}
	}
	return nil
}

// forSource returns p with Original resolved for a song of n channels.
func (p Profile) forSource(n int) Profile {
	if p.Channels != Original {
		return p
	}
	p.Channels = 2
	if n == 1 || n == surround {
		p.Channels = n
	}
	p.Bitrate = p.Bitrate * p.Channels / 2
	return p.nearestBitrate()
}

func (p Profile) nearestBitrate() Profile {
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
	return system().run(ctx, r, report)
}

func (e encoders) run(ctx context.Context, r Request, report func(Progress)) (Progress, error) {
	p := Progress{Total: len(r.Tracks)}
	if !slices.Contains(e.formats(), r.Profile.Format) {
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

	r.Profile = e.fit(r.Profile)
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		queue = make(chan Track)
	)
	for i := range min(max(1, runtime.NumCPU()/2), 4) {
		wg.Go(func() {
			wav := filepath.Join(scratch, strconv.Itoa(i)+".wav")
			for t := range queue {
				skipped, err := e.convertTrack(ctx, r, t, wav)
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

func (e encoders) convertTrack(ctx context.Context, r Request, t Track, wav string) (skipped bool, err error) {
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
	if err := e.encodeFile(ctx, r.Profile, t.Path, wav, tmp); err != nil {
		return false, err
	}
	if r.CopyTags != nil {
		if err := r.CopyTags(ctx, t.Path, tmp); err != nil {
			return false, err
		}
	}
	return false, os.Rename(tmp, out)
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
