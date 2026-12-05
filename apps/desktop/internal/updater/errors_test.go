package updater

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"
)

func TestIsPrerelease(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ver  string
		want bool
	}{
		{"v2.2.0-rc.2", true},
		{"2.2.0-beta.1+meta", true},
		{"v2.1.2", false},
		{"2.1.2", false},
		{"dev", false},
		{"v2.1.2-dirty", false},
		{"v2.1.2-3-g601edd34", false},
	}
	for _, tc := range cases {
		if got := isPrerelease(tc.ver); got != tc.want {
			t.Errorf("isPrerelease(%q) = %v, want %v", tc.ver, got, tc.want)
		}
	}
}

func TestFormatUpdateError(t *testing.T) {
	t.Parallel()
	const raw404 = "mygo: checking for updates: GET https://github.com/AMDL-Web/apple-music-downloader/releases/latest/download/update-darwin-arm64.json: 404 Not Found"

	var synErr *json.SyntaxError
	errJSON := json.Unmarshal([]byte("{"), &struct{}{})
	if !errors.As(errJSON, &synErr) {
		t.Fatalf("expected *json.SyntaxError, got %T", errJSON)
	}
	errJSONv2Trunc := jsonv2.UnmarshalRead(strings.NewReader("{"), &struct{}{})

	tests := []struct {
		name        string
		err         error
		stage       errStage
		current     string
		prereleases bool
		wantSub     string
		forbid      []string
	}{
		{
			name:        "404 on prerelease with prereleases off",
			err:         errors.New(raw404),
			stage:       stageCheck,
			current:     "v2.2.0-rc.2",
			prereleases: false,
			wantSub:     "Enable Include prereleases",
			forbid:      []string{"mygo:", "https://"},
		},
		{
			name:        "404 on stable release",
			err:         errors.New(raw404),
			stage:       stageCheck,
			current:     "v2.1.2",
			prereleases: false,
			wantSub:     "HTTP 404",
			forbid:      []string{"Include prereleases", "mygo:", "https://"},
		},
		{
			name:    "invalid json manifest",
			err:     fmt.Errorf("mygo: checking for updates: %w", errJSON),
			stage:   stageCheck,
			current: "v2.1.2",
			wantSub: "invalid update manifest",
		},
		{
			name:    "json v2 truncated manifest",
			err:     fmt.Errorf("mygo: checking for updates: %w", errJSONv2Trunc),
			stage:   stageCheck,
			current: "v2.1.2",
			wantSub: "invalid update manifest",
		},
		{
			name:    "signature verification failure",
			err:     errors.New("mygo: installing the update: invalid signature"),
			stage:   stageInstall,
			current: "v2.1.2",
			wantSub: "verification failed",
		},
		{
			name:    "permission error",
			err:     fmt.Errorf("mygo: installing the update: cannot write next to the app: %w", fs.ErrPermission),
			stage:   stageInstall,
			current: "v2.1.2",
			wantSub: "Cannot write to the app folder",
		},
		{
			name:    "disk full during staging",
			err:     fmt.Errorf("mygo: installing the update: cannot write next to the app: %w", syscall.ENOSPC),
			stage:   stageInstall,
			current: "v2.1.2",
			wantSub: "Not enough free disk space",
			forbid:  []string{"writable folder"},
		},
		{
			name:    "unknown error strips mygo prefix and url",
			err:     errors.New("mygo: checking for updates: GET https://github.com/AMDL-Web/apple-music-downloader/releases/latest/download/update-darwin-arm64.json: unexpected response"),
			stage:   stageCheck,
			current: "v2.1.2",
			wantSub: "Unexpected response",
			forbid:  []string{"mygo:", "https://"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := formatUpdateError(tc.err, tc.stage, tc.current, tc.prereleases)
			if got == "" {
				t.Fatal("got empty error message")
			}
			if !strings.Contains(got, tc.wantSub) {
				t.Errorf("formatUpdateError() = %q, want substring %q", got, tc.wantSub)
			}
			for _, bad := range tc.forbid {
				if strings.Contains(got, bad) {
					t.Errorf("formatUpdateError() = %q, must not contain %q", got, bad)
				}
			}
		})
	}
}

func TestUpdaterFormatsCheckAndInstallErrors(t *testing.T) {
	t.Parallel()
	const raw404 = "mygo: checking for updates: GET https://github.com/AMDL-Web/apple-music-downloader/releases/latest/download/update-darwin-arm64.json: 404 Not Found"

	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.2.0-rc.2" },
		Check: func(context.Context) (*Release, error) {
			return nil, errors.New(raw404)
		},
	})
	h.onUI(func(u *Updater) { u.CheckNow() })
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseFailed })
	h.onUI(func(u *Updater) {
		if strings.Contains(u.Err, "mygo:") || strings.Contains(u.Err, "https://") {
			t.Fatalf("expected friendly error, got %q", u.Err)
		}
		if !strings.Contains(u.Err, "Include prereleases") {
			t.Fatalf("expected prerelease hint for rc build 404, got %q", u.Err)
		}
	})

	h2 := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.1.2" },
		Check: func(context.Context) (*Release, error) {
			return &Release{
				Version: "2.2.0",
				Install: func(context.Context, func(int64, int64)) error {
					return errors.New("mygo: installing the update: invalid signature")
				},
			}, nil
		},
	})
	h2.onUI(func(u *Updater) { u.CheckNow() })
	h2.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })
	h2.onUI(func(u *Updater) { u.Install() })
	h2.waitFor(t, func(u *Updater) bool { return u.State == PhaseFailed })
	h2.onUI(func(u *Updater) {
		if !strings.Contains(u.Err, "verification failed") {
			t.Fatalf("expected verification failed message, got %q", u.Err)
		}
	})
}
