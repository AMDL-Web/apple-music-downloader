package brand

import (
	"bytes"
	"image/png"
	"testing"
)

func TestDockAndMarkPNGs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		data      []byte
		wantWidth int
	}{
		{"darwin light", DockIcon("darwin", false), 512},
		{"darwin dark", DockIcon("darwin", true), 512},
		{"windows light", DockIcon("windows", false), 256},
		{"windows dark", DockIcon("windows", true), 256},
		{"linux light", DockIcon("linux", false), 256},
		{"linux dark", DockIcon("linux", true), 256},
	} {
		cfg, err := png.DecodeConfig(bytes.NewReader(tc.data))
		if err != nil {
			t.Fatalf("%s: decode png: %v", tc.name, err)
		}
		if cfg.Width != tc.wantWidth || cfg.Height != tc.wantWidth {
			t.Errorf("%s: size = %dx%d, want %dx%d", tc.name, cfg.Width, cfg.Height, tc.wantWidth, tc.wantWidth)
		}
	}

	if bytes.Equal(DockIcon("darwin", false), DockIcon("darwin", true)) {
		t.Error("darwin light and dark Dock icons must differ")
	}
	if bytes.Equal(MarkPNG(false), MarkPNG(true)) {
		t.Error("light and dark mark PNGs must differ")
	}
}

func TestWordmarkPNGs(t *testing.T) {
	t.Parallel()

	if NormalizeWordmarkStyle(0) != DefaultWordmark || NormalizeWordmarkStyle(-1) != DefaultWordmark || NormalizeWordmarkStyle(99) != DefaultWordmark {
		t.Fatalf("unexpected NormalizeWordmarkStyle fallback (want %d)", DefaultWordmark)
	}
	cur := DefaultWordmark
	seen := map[int]bool{}
	for range WordmarkCount {
		seen[cur] = true
		cur = NextWordmarkStyle(cur)
	}
	if len(seen) != WordmarkCount || cur != DefaultWordmark {
		t.Fatalf("NextWordmarkStyle cycle incomplete: seen=%v end=%d", seen, cur)
	}

	lightSamples := make([][]byte, WordmarkCount)
	for style := 1; style <= WordmarkCount; style++ {
		light := WordmarkPNG(style, false)
		dark := WordmarkPNG(style, true)
		for _, pair := range []struct {
			label string
			data  []byte
		}{{"light", light}, {"dark", dark}} {
			cfg, err := png.DecodeConfig(bytes.NewReader(pair.data))
			if err != nil {
				t.Fatalf("wordmark %d %s: decode png: %v", style, pair.label, err)
			}
			if cfg.Width != WordmarkWidth || cfg.Height != WordmarkHeight {
				t.Errorf("wordmark %d %s: size = %dx%d, want %dx%d", style, pair.label, cfg.Width, cfg.Height, WordmarkWidth, WordmarkHeight)
			}
		}
		if bytes.Equal(light, dark) {
			t.Errorf("wordmark %d light and dark PNGs must differ", style)
		}
		for prev := 0; prev < style-1; prev++ {
			if bytes.Equal(light, lightSamples[prev]) {
				t.Errorf("wordmark %d duplicates wordmark %d", style, prev+1)
			}
		}
		lightSamples[style-1] = light
	}
}
