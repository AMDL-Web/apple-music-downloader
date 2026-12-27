//go:build !js

package app

import (
	"testing"

	"github.com/egoist/mygo/plugins/render"
)

func TestParsePreviewOptions(t *testing.T) {
	t.Parallel()

	scenes, listOnly, err := parsePreviewScenes("")
	if err != nil || listOnly || len(scenes) != 2 {
		t.Fatalf("default scenes = (%d, list=%v, err=%v), want 2 default scenes", len(scenes), listOnly, err)
	}
	if scenes[0].ID != "queue-hero-to-detail" || scenes[1].ID != "detail-to-queue-hero" {
		t.Fatalf("unexpected default scene IDs: %q, %q", scenes[0].ID, scenes[1].ID)
	}

	allScenes, listOnly, err := parsePreviewScenes("all")
	if err != nil || listOnly || len(allScenes) != len(previewSceneRegistry) {
		t.Fatalf("all scenes = (%d, list=%v, err=%v), want %d", len(allScenes), listOnly, err, len(previewSceneRegistry))
	}

	bandingScenes, listOnly, err := parsePreviewScenes("banding")
	if err != nil || listOnly || len(bandingScenes) != 8 {
		t.Fatalf("banding scenes = (%d, list=%v, err=%v), want 8", len(bandingScenes), listOnly, err)
	}

	_, listOnly, err = parsePreviewScenes("list")
	if err != nil || !listOnly {
		t.Fatalf("list scenes = (list=%v, err=%v), want list=true", listOnly, err)
	}

	if _, _, err := parsePreviewScenes("nonexistent-scene"); err == nil {
		t.Fatal("expected error for unknown scene ID")
	}

	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "png", false},
		{"PNG", "png", false},
		{"jpg", "jpg", false},
		{"jpeg", "jpg", false},
		{"webp", "", true},
	} {
		got, err := parsePreviewFormat(tc.in)
		if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
			t.Errorf("parsePreviewFormat(%q) = (%q, %v), want (%q, err=%v)", tc.in, got, err, tc.want, tc.wantErr)
		}
	}

	for _, tc := range []struct {
		in      string
		want    render.Renderer
		wantErr bool
	}{
		{"", render.Auto, false},
		{"auto", render.Auto, false},
		{"gpu", render.GPU, false},
		{"cpu", render.CPU, false},
		{"metal", render.Auto, true},
	} {
		got, err := parsePreviewRenderer(tc.in)
		if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
			t.Errorf("parsePreviewRenderer(%q) = (%v, %v), want (%v, err=%v)", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

func diffByte(x, y byte) byte {
	if x > y {
		return x - y
	}
	return y - x
}
