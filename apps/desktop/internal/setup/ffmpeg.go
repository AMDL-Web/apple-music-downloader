package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"amdl/apps/desktop/internal/ffmpeg"
	"amdl/internal/wrapperhost"
)

// FFmpegDownload tracks an in-app download of AMDL's minimal LGPL FFmpeg build.
type FFmpegDownload struct {
	State State
	// Available reports whether a compiled-in pin exists for this platform.
	Available bool
	Size      int64
	Version   string
	Progress  wrapperhost.Progress
	// Rate is the download speed in bytes per second, smoothed.
	Rate float64
	Err  string

	cancel  context.CancelFunc
	sampled time.Time
	sampleN int64
	gen     int
}

func (s *Setup) downloadingFFmpeg() bool {
	return s.FFmpegDL.State == Working
}

func (s *Setup) refreshFFmpegPin() {
	if s.deps.FFmpegPin == nil {
		s.FFmpegDL.Available = false
		return
	}
	pin, plat, ok := s.deps.FFmpegPin(s.deps.GOOS, s.deps.GOARCH)
	s.FFmpegDL.Available = ok && s.deps.DownloadFFmpeg != nil
	if ok {
		s.FFmpegDL.Size = plat.Size
		s.FFmpegDL.Version = pin.Version
	}
}

// CheckFFmpeg checks only ffmpeg and its download pin, leaving QEMU and the
// wrapper guest state untouched.
func (s *Setup) CheckFFmpeg(override string) {
	s.refreshFFmpegPin()
	if !s.running("ffmpeg") && !s.downloadingFFmpeg() {
		s.FFmpeg = s.findFFmpeg(override)
	}
}

func (s *Setup) currentFFmpegOverride(fallback string) string {
	if s.deps.CurrentFFmpegOverride != nil {
		return s.deps.CurrentFFmpegOverride()
	}
	return fallback
}

// DownloadFFmpeg downloads the compiled-in minimal LGPL FFmpeg build for this
// platform, verifies its SHA-256, probes its version, and activates it in the
// user data directory. An interrupted download resumes on the next try.
func (s *Setup) DownloadFFmpeg() {
	if s.FFmpegDL.State == Working || s.running("ffmpeg") || s.deps.DownloadFFmpeg == nil || s.deps.FFmpegPin == nil {
		return
	}
	if s.FFmpeg.InvalidOverride {
		return
	}
	pin, plat, ok := s.deps.FFmpegPin(s.deps.GOOS, s.deps.GOARCH)
	if !ok {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	gen := s.FFmpegDL.gen + 1
	d := &s.FFmpegDL
	*d = FFmpegDownload{
		State:     Working,
		Available: true,
		Size:      plat.Size,
		Version:   pin.Version,
		Progress:  wrapperhost.Progress{Phase: wrapperhost.Downloading, Total: plat.Size},
		cancel:    cancel,
		gen:       gen,
	}
	s.FFmpeg.State = Working

	var last time.Time
	report := func(p wrapperhost.Progress) {
		now := s.deps.Now()
		if p.Phase == wrapperhost.Downloading && p.Done < p.Total && now.Sub(last) < reportEvery {
			return
		}
		last = now
		s.post(func() {
			if d.gen != gen || d.State != Working || d.cancel == nil {
				return
			}
			d.update(p, now)
		})
	}

	go func() {
		_, err := s.deps.DownloadFFmpeg(ctx, s.deps.DataDir, pin, plat, report)
		canceled := errors.Is(ctx.Err(), context.Canceled)
		cancel()
		s.post(func() {
			if d.gen != gen {
				return
			}
			d.cancel = nil
			d.sampled = time.Time{}
			d.sampleN = 0
			d.Rate = 0
			switch {
			case err == nil:
				d.State = Missing
				d.Err = ""
				d.Progress = wrapperhost.Progress{}
				if s.Run != nil && s.Run.Tool == "ffmpeg" && s.Run.State != Working {
					s.Run = nil
				}
				s.Recheck()
				s.Check(s.currentFFmpegOverride(""))
				if s.deps.OnFFmpegChanged != nil {
					s.deps.OnFFmpegChanged()
				}
			case canceled:
				d.State = Missing
				d.Err = ""
				d.Progress = wrapperhost.Progress{}
				s.Recheck()
				s.Check(s.currentFFmpegOverride(""))
			default:
				d.State = Failed
				d.Err = err.Error()
				s.Recheck()
				s.Check(s.currentFFmpegOverride(""))
			}
		})
	}()
}

func (d *FFmpegDownload) update(p wrapperhost.Progress, now time.Time) {
	if p.Phase == wrapperhost.Downloading && !d.sampled.IsZero() {
		if dt := now.Sub(d.sampled).Seconds(); dt > 0 && p.Done >= d.sampleN {
			rate := float64(p.Done-d.sampleN) / dt
			if d.Rate == 0 {
				d.Rate = rate
			} else {
				d.Rate = 0.8*d.Rate + 0.2*rate
			}
		}
	}
	d.Progress, d.sampled, d.sampleN = p, now, p.Done
	if p.Total > 0 {
		d.Size = p.Total
	}
}

// CancelFFmpegDownload stops an in-flight FFmpeg download; the partial archive
// stays on disk so the next DownloadFFmpeg resumes it.
func (s *Setup) CancelFFmpegDownload() {
	if s.FFmpegDL.cancel != nil {
		s.FFmpegDL.cancel()
	}
}

// Close cancels any background setup operations on app exit.
func (s *Setup) Close() {
	s.CancelFFmpegDownload()
	s.CancelGuest()
	s.CancelRun()
}

func ffmpegFileKey(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return path
	}
	return fmt.Sprintf("%s|%d|%d", path, fi.Size(), fi.ModTime().UnixNano())
}

// probeFFmpegVersion queries path -version once per file identity (path, size,
// mtime) off the UI thread so Settings can show the active version and
// outdated-version guidance without blocking frames, while picking up in-place
// upgrades and retrying after failed probes.
func (s *Setup) probeFFmpegVersion(path, key string) {
	if path == "" || s.deps.FFmpegVersion == nil || s.ffmpegVerKey == key {
		return
	}
	s.ffmpegVerKey = key
	s.ffmpegVer = ""
	s.ffmpegOutdated = false
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		v, err := s.deps.FFmpegVersion(ctx, path)
		if err != nil || v == "" {
			s.post(func() {
				if s.ffmpegVerKey == key {
					s.ffmpegVerKey = ""
				}
			})
			return
		}
		outdated := ffmpeg.Outdated(v)
		s.post(func() {
			if s.ffmpegVerKey != key {
				return
			}
			s.ffmpegVer = v
			s.ffmpegOutdated = outdated
			if s.FFmpeg.State == Ready && s.FFmpeg.Path == path {
				s.FFmpeg.Version = v
				s.FFmpeg.Outdated = outdated
			}
		})
	}()
}
