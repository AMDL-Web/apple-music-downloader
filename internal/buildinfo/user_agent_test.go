package buildinfo

import (
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

func TestFormatWrapperUserAgent(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   wrapperUAInput
		want string
	}{
		{
			name: "full macOS desktop release",
			in: wrapperUAInput{
				Build: Info{
					Version:   "v2.8.0",
					Commit:    "6ae79e3",
					BuildDate: "2026-12-26T00:00:00Z",
				},
				App:             "desktop",
				GOOS:            "darwin",
				GOARCH:          "arm64",
				PlatformDetails: []string{"macOS 15.3.1"},
				GoVersion:       "go1.27.5",
				SDKVersion:      "v1.40.0",
			},
			want: "AMDL/2.8.0 (darwin/arm64; macOS 15.3.1; desktop; go1.27.5; commit 6ae79e3; built 2026-12-26T00:00:00Z) amcore-hiro-go/1.40.0",
		},
		{
			name: "windows desktop prerelease",
			in: wrapperUAInput{
				Build: Info{
					Version:   "v2.8.1-rc.2",
					Commit:    "abcdef0",
					BuildDate: "2026-12-26T01:02:03Z",
				},
				App:             "desktop",
				GOOS:            "windows",
				GOARCH:          "amd64",
				PlatformDetails: []string{"Windows 10.0.26100"},
				GoVersion:       "go1.27.5",
				SDKVersion:      "v1.40.0",
			},
			want: "AMDL/2.8.1-rc.2 (windows/amd64; Windows 10.0.26100; desktop; go1.27.5; commit abcdef0; built 2026-12-26T01:02:03Z) amcore-hiro-go/1.40.0",
		},
		{
			name: "linux docker server release",
			in: wrapperUAInput{
				Build: Info{
					Version:   "v2.8.0",
					Commit:    "6ae79e3",
					BuildDate: "2026-12-26T00:00:00Z",
				},
				App:             "server",
				GOOS:            "linux",
				GOARCH:          "arm64",
				PlatformDetails: []string{"Linux 6.12.8", "alpine 3.24", "docker"},
				GoVersion:       "go1.27.5",
				SDKVersion:      "v1.40.0",
			},
			want: "AMDL/2.8.0 (linux/arm64; Linux 6.12.8; alpine 3.24; docker; server; go1.27.5; commit 6ae79e3; built 2026-12-26T00:00:00Z) amcore-hiro-go/1.40.0",
		},
		{
			name: "browser standalone wasm dev build",
			in: wrapperUAInput{
				Build:     Info{Version: "dev"},
				App:       "browser-standalone",
				GOOS:      "js",
				GOARCH:    "wasm",
				GoVersion: "go1.27.5",
			},
			want: "AMDL/dev (js/wasm; browser-standalone; go1.27.5)",
		},
		{
			name: "sanitizes control chars and comment delimiters",
			in: wrapperUAInput{
				Build: Info{
					Version:   "v2.8.0\r\nEvil: 1",
					Commit:    "abc(def);123",
					BuildDate: "2026-12-26T00:00:00Z\nX: y",
				},
				App:             "desktop;bad",
				GOOS:            "linux",
				GOARCH:          "amd64",
				PlatformDetails: []string{"Linux 7.2.15 (custom)"},
				GoVersion:       "go1.27.5",
				SDKVersion:      "v1.40.0/extra",
			},
			want: "AMDL/2.8.0 (linux/amd64; Linux 7.2.15 custom; desktopbad; go1.27.5; commit abcdef123; built 2026-12-26T00:00:00Z) amcore-hiro-go/1.40.0extra",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := formatWrapperUserAgent(tc.in)
			if got != tc.want {
				t.Fatalf("formatWrapperUserAgent() =\n  %q\nwant:\n  %q", got, tc.want)
			}
			// Keep comfortably under hiro-manager's 180-byte User-Agent cap.
			if len(got) > 180 {
				t.Fatalf("User-Agent length %d exceeds 180 chars: %q", len(got), got)
			}
		})
	}
}

func TestDepVersion(t *testing.T) {
	t.Parallel()

	bi := &debug.BuildInfo{
		Deps: []*debug.Module{
			{Path: amcoreModulePath, Version: "v1.40.0"},
		},
	}
	if got := depVersion(bi, amcoreModulePath); got != "v1.40.0" {
		t.Fatalf("depVersion(direct) = %q, want v1.40.0", got)
	}

	replaced := &debug.BuildInfo{
		Deps: []*debug.Module{
			{
				Path:    amcoreModulePath,
				Version: "v1.39.0",
				Replace: &debug.Module{Path: "../amcore-hiro-go", Version: "(devel)"},
			},
		},
	}
	if got := depVersion(replaced, amcoreModulePath); got != "v1.39.0" {
		t.Fatalf("depVersion(local devel replace) = %q, want v1.39.0", got)
	}
}

func TestWrapperUserAgentRuntime(t *testing.T) {
	prev := App()
	t.Cleanup(func() { SetApp(prev) })
	SetApp("desktop")

	ua := WrapperUserAgent()
	t.Logf("WrapperUserAgent = %s", ua)
	if !strings.HasPrefix(ua, "AMDL/") {
		t.Fatalf("WrapperUserAgent() = %q, want AMDL/ prefix", ua)
	}
	for _, want := range []string{runtime.GOOS + "/" + runtime.GOARCH, "desktop", runtime.Version()} {
		if !strings.Contains(ua, want) {
			t.Fatalf("WrapperUserAgent() = %q, missing %q", ua, want)
		}
	}
	if strings.Contains(ua, "Go-http-client") {
		t.Fatalf("WrapperUserAgent() = %q, must not contain Go-http-client", ua)
	}

	repairUA := UserAgent("amdl-alac-repair/v2", "mygo-updater\r\nBad: 1", "   ")
	if !strings.HasSuffix(repairUA, " amdl-alac-repair/v2 mygo-updater") {
		t.Fatalf("UserAgent(extra) = %q, want trailing products", repairUA)
	}
	if strings.Contains(repairUA, "amcore-hiro-go/") {
		t.Fatalf("UserAgent(extra) = %q, should not include amcore-hiro-go unless WrapperUserAgent is called", repairUA)
	}
}
