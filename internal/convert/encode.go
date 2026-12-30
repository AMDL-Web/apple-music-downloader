//go:build !js

package convert

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"amdl/internal/sysproc"
)

// encodeFile encodes the audio of src as p into the new file out. scratch is
// where an external encoder's input goes.
func (e encoders) encodeFile(ctx context.Context, p Profile, src, scratch, out string) error {
	in, err := openSource(src)
	if err != nil {
		return err
	}
	defer in.close()
	p = p.forSource(in.channels)

	external := p.Format == HEAAC || p.Format == ALAC || p.Format == AAC && e.afconvert != "" || p.Format == MP3 && e.lame != ""
	if !external {
		return render(ctx, in, p, out, newSink)
	}
	defer os.Remove(scratch)
	depth := 24
	if !p.Format.Lossy() {
		depth = 16
	}
	err = render(ctx, in, p, scratch, func(f *os.File, p Profile) (sink, error) { return newPCMSink(f, p, depth, false) })
	if err != nil {
		return err
	}
	return e.encodeWAV(ctx, p, scratch, out)
}

func newSink(f *os.File, p Profile) (sink, error) {
	switch p.Format {
	case AAC:
		return newAACSink(f, p)
	case MP3:
		return newMP3Sink(f, p)
	case FLAC:
		return newFLACSink(f, p)
	case AIFF, WAV:
		return newPCMSink(f, p, 16, p.Format == AIFF)
	}
	return nil, errNoEncoder
}

// render mixes and resamples in to p's channels and rate into a new sink at path.
func render(ctx context.Context, in *source, p Profile, path string, open func(*os.File, Profile) (sink, error)) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	out, err := open(f, p)
	if err != nil {
		return err
	}
	mix := mixer(in.channels, p.Channels)
	var rs *resampler
	if in.rate != p.SampleRate {
		rs = newResampler(in.rate, p.SampleRate, p.Channels)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		block, err := in.read()
		if err != nil && err != io.EOF {
			return err
		}
		if err == io.EOF {
			block = nil
		} else {
			block = mix(block)
		}
		if rs != nil {
			block = rs.push(block)
		}
		if len(block) > 0 && len(block[0]) > 0 {
			if err := out.write(block); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
	}
	if err := out.close(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if s, ok := out.(interface{ finish() error }); ok {
		return s.finish()
	}
	return nil
}

func (e encoders) encodeWAV(ctx context.Context, p Profile, wav, out string) error {
	bps := strconv.Itoa(p.Bitrate * 1000)
	var args []string
	switch p.Format {
	case AAC:
		args = []string{"-f", "m4af", "-d", "aac", "-b", bps, "-s", "0", "-q", "127"}
	case HEAAC:
		args = []string{"-f", "m4af", "-d", "aach", "-b", bps, "-s", "0", "-q", "127"}
	case ALAC:
		args = []string{"-f", "m4af", "-d", "alac"}
	case MP3:
		mode := "j"
		if p.Channels == 1 {
			mode = "m"
		}
		return runTool(ctx, e.lame, "--silent", "--cbr", "-b", strconv.Itoa(p.Bitrate), "-q", "2", "-m", mode, wav, out)
	default:
		return errNoEncoder
	}
	switch {
	case p.Channels != surround:
		args = append(args, "--soundcheck-generate") // measures at most two channels
	case p.Format != ALAC:
		args = append(args, "-l", "MPEG_5_1_D") // refused without the AAC channel order
	}
	return runTool(ctx, e.afconvert, append(args, wav, out)...)
}

func runTool(ctx context.Context, tool string, args ...string) error {
	cmd := exec.CommandContext(ctx, tool, args...)
	sysproc.NoConsole(cmd)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if line == "" {
		return fmt.Errorf("%s: %w", filepath.Base(tool), err)
	}
	return errors.New(filepath.Base(tool) + ": " + line)
}
