package hooks

import (
	"context"
	"strings"
	"testing"

	"amdl/internal/domain"
)

// Public ATDD acceptance tests for smooth legacy hook job_types compatibility.
// Canonical job types are album, playlist, music-video (plus station minimal
// compat). Legacy "song" and "artist" entries remain accepted on load/dispatch
// with exact matching scope (no silent widening to unrelated jobs).
func TestLegacyHookJobTypesSmoothExactCompatibility(t *testing.T) {
	t.Parallel()

	rawYAML := []byte(`
enabled: true
entries:
  - name: legacy-song
    type: exec
    events: [job_finished]
    job_types: [song]
    command: "true"
  - name: legacy-artist
    type: exec
    events: [job_finished]
    job_types: [artist]
    command: "true"
  - name: mixed-album-song
    type: exec
    events: [job_finished]
    job_types: [album, song]
    command: "true"
  - name: albums-only
    type: exec
    events: [job_finished]
    job_types: [album]
    command: "true"
  - name: mv-only
    type: exec
    events: [job_finished]
    job_types: [music-video]
    command: "true"
  - name: stations-only
    type: exec
    events: [job_finished]
    job_types: [station]
    command: "true"
`)
	cfg, err := ParseConfig(rawYAML)
	if err != nil {
		t.Fatalf("ParseConfig rejected legacy song/artist job_types: %v", err)
	}
	for i := range cfg.Entries {
		cfg.Entries[i].Type = "run-test"
	}

	albumRes := &ResourcePayload{Kind: "album", ID: "alb-1", State: "complete"}
	mvRes := &ResourcePayload{Kind: "music-video", ID: "mv-1", State: "complete"}

	cases := []struct {
		name string
		job  domain.Job
		run  RunContext
		want string
	}{
		{
			name: "partial single-song album matches album and legacy song once each",
			job:  domain.Job{ID: "j-1", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-1", CompletedItems: 1},
			run:  RunContext{Resource: albumRes, WantedAll: false},
			want: "albums-only,legacy-song,mixed-album-song",
		},
		{
			name: "whole manual album does not widen legacy song or legacy artist",
			job:  domain.Job{ID: "j-2", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-1", CompletedItems: 10},
			run:  RunContext{Resource: albumRes, WantedAll: true},
			want: "albums-only,mixed-album-song",
		},
		{
			name: "artist-triggered album matches legacy artist and album",
			job:  domain.Job{ID: "j-3", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "alb-1", Trigger: domain.TriggerArtist, CompletedItems: 10},
			run:  RunContext{Resource: albumRes, WantedAll: true},
			want: "albums-only,legacy-artist,mixed-album-song",
		},
		{
			name: "artist-triggered music video matches legacy artist and music-video",
			job:  domain.Job{ID: "j-4", Type: "music-video", ResourceKind: domain.ResourceMusicVideo, ResourceID: "mv-1", Trigger: domain.TriggerArtist, CompletedItems: 1},
			run:  RunContext{Resource: mvRes, WantedAll: true},
			want: "legacy-artist,mv-only",
		},
		{
			name: "manual music video does not trigger legacy artist",
			job:  domain.Job{ID: "j-5", Type: "music-video", ResourceKind: domain.ResourceMusicVideo, ResourceID: "mv-1", Trigger: domain.TriggerManual, CompletedItems: 1},
			run:  RunContext{Resource: mvRes, WantedAll: true},
			want: "mv-only",
		},
		{
			name: "station minimal compat matches station only",
			job:  domain.Job{ID: "j-6", Type: "station", CompletedItems: 1},
			run:  RunContext{},
			want: "stations-only",
		},
		{
			name: "legacy 1.x song job matches legacy song without resource",
			job:  domain.Job{ID: "j-7", Type: "song", CompletedItems: 1},
			run:  RunContext{},
			want: "legacy-song,mixed-album-song",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &payloadRunner{}
			d := NewDispatcher(cfg, nil, discardLogger())
			d.runner = runner
			if !d.WouldDispatch(string(domain.EventJobFinished), tc.job) {
				t.Fatalf("WouldDispatch returned false for %s", tc.name)
			}
			d.DispatchRun(string(domain.EventJobFinished), tc.job, nil, tc.run)
			if err := d.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := strings.Join(runner.names(), ",")
			if got != tc.want {
				t.Fatalf("dispatched hooks = %q, want %q", got, tc.want)
			}
		})
	}
}
