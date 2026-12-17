package updater

import (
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
			name:    "github 403 rate limit maps to rate limit",
			err:     fmt.Errorf("%w (403 Forbidden)", errGitHubRateLimit),
			stage:   stageCheck,
			current: "v2.6.0",
			wantSub: "rate limit",
			forbid:  []string{"HTTP 403"},
		},
		{
			name:    "plain 403 maps to refused",
			err:     errors.New("GitHub returned 403 Forbidden"),
			stage:   stageCheck,
			current: "v2.6.0",
			wantSub: "HTTP 403",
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
