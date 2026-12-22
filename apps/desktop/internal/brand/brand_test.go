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
