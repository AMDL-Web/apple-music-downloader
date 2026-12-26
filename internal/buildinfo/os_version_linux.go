//go:build linux

package buildinfo

import (
	"bytes"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func detectPlatformDetails() []string {
	var uts unix.Utsname
	var release string
	if unix.Uname(&uts) == nil {
		release = unix.ByteSliceToString(uts.Release[:])
	}
	osRelease := readBoundedSmallFile("/etc/os-release", 8<<10)
	inDocker := fileExists("/.dockerenv")
	inContainer := !inDocker && fileExists("/run/.containerenv")
	return formatLinuxPlatformDetails(release, osRelease, inDocker, inContainer)
}

func readBoundedSmallFile(path string, limit int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return ""
	}
	return string(raw)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func formatLinuxPlatformDetails(kernelRelease, osRelease string, inDocker, inContainer bool) []string {
	details := make([]string, 0, 4)
	if kernel := compactKernelRelease(kernelRelease); kernel != "" {
		details = append(details, "Linux "+kernel)
	}
	if distro := parseOSRelease(osRelease); distro != "" {
		details = append(details, distro)
	}
	lowerKernel := strings.ToLower(kernelRelease)
	if strings.Contains(lowerKernel, "microsoft") || strings.Contains(lowerKernel, "wsl") {
		details = append(details, "wsl")
	}
	if inDocker {
		details = append(details, "docker")
	} else if inContainer {
		details = append(details, "container")
	}
	return details
}

// compactKernelRelease extracts the leading numeric kernel version (for example
// "7.2.15-1-omarchy" -> "7.2.15" or "5.15.167.4-microsoft-standard-WSL2" -> "5.15.167.4").
func compactKernelRelease(release string) string {
	release = strings.TrimSpace(release)
	if release == "" {
		return ""
	}
	end := 0
	for end < len(release) {
		c := release[end]
		if (c >= '0' && c <= '9') || c == '.' {
			end++
			continue
		}
		break
	}
	trimmed := strings.TrimRight(release[:end], ".")
	if trimmed != "" {
		return trimmed
	}
	if len(release) > 24 {
		return release[:24]
	}
	return release
}

// parseOSRelease extracts "<id>[ <version_id>]" from /etc/os-release content.
func parseOSRelease(content string) string {
	var id, versionID string
	for line := range bytes.SplitSeq([]byte(content), []byte{'\n'}) {
		s := strings.TrimSpace(string(line))
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case "ID":
			id = strings.ToLower(v)
		case "VERSION_ID":
			versionID = v
		}
	}
	if id == "" {
		return ""
	}
	if versionID != "" {
		return id + " " + versionID
	}
	return id
}
