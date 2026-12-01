package local

import (
	"os/exec"

	localffmpeg "amdl/internal/local/ffmpeg"
)

// FFmpegDir holds the app-managed FFmpeg binary downloaded by AMDL Desktop.
func (d Dirs) FFmpegDir() string { return localffmpeg.Dir(d.Data) }

// ManagedFFmpeg returns the active app-managed FFmpeg binary path and record
// under Dirs.Data, when installed and present on disk.
func (d Dirs) ManagedFFmpeg() (string, localffmpeg.Record, bool) {
	return localffmpeg.Current(d.Data)
}

// ResolveFFmpeg resolves tools.ffmpeg for local CLI and backend commands:
// explicit non-default paths keep priority, while default ("ffmpeg") or stale
// managed paths resolve to the active managed binary before falling back to PATH.
func (d Dirs) ResolveFFmpeg(configured string) (string, bool, error) {
	return localffmpeg.Resolve(d.Data, configured, exec.LookPath)
}
