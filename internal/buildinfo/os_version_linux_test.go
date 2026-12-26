//go:build linux

package buildinfo

import (
	"slices"
	"testing"
)

func TestFormatLinuxPlatformDetails(t *testing.T) {
	t.Parallel()

	got := formatLinuxPlatformDetails(
		"7.2.15-1-omarchy",
		"NAME=\"Omarchy\"\nID=omarchy\nVERSION_ID=\"4.5.0\"\n",
		false,
		false,
	)
	if want := []string{"Linux 7.2.15", "omarchy 4.5.0"}; !slices.Equal(got, want) {
		t.Fatalf("omarchy details = %v, want %v", got, want)
	}

	gotDocker := formatLinuxPlatformDetails(
		"6.12.8-0-lts",
		"ID=alpine\nVERSION_ID=3.24\n",
		true,
		false,
	)
	if want := []string{"Linux 6.12.8", "alpine 3.24", "docker"}; !slices.Equal(gotDocker, want) {
		t.Fatalf("docker details = %v, want %v", gotDocker, want)
	}

	gotWSL := formatLinuxPlatformDetails(
		"5.15.167.4-microsoft-standard-WSL2",
		"ID=ubuntu\nVERSION_ID=\"24.04\"\n",
		false,
		false,
	)
	if want := []string{"Linux 5.15.167.4", "ubuntu 24.04", "wsl"}; !slices.Equal(gotWSL, want) {
		t.Fatalf("wsl details = %v, want %v", gotWSL, want)
	}
}
