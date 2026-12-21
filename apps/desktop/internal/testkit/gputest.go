//go:build !js

package testkit

import (
	"image"
	"image/color"
	"os"
	"sync"
	"testing"

	"github.com/egoist/mygo/plugins/render"
	"github.com/egoist/mygo/ui"
)

// SkipGPUTestsEnv is the explicit opt-out set by headless cloud CI runners
// that have no hardware GPU. When unset, every visual/pixel test requires a
// real hardware GPU and fails loudly rather than falling back to CPU.
const SkipGPUTestsEnv = "AMDL_SKIP_GPU_TESTS"

var (
	gpuOnce   sync.Once
	gpuTester *render.Tester
	gpuErr    error
)

// RequireGPU skips the test only when AMDL_SKIP_GPU_TESTS=1 is explicitly set,
// and otherwise opens (and caches) the shared hardware-only GPU offscreen
// renderer, failing the test immediately if no hardware GPU is available.
func RequireGPU(t testing.TB) *render.Tester {
	t.Helper()
	if os.Getenv(SkipGPUTestsEnv) == "1" {
		t.Skip("GPU visual test explicitly skipped (" + SkipGPUTestsEnv + "=1)")
	}
	gpuOnce.Do(func() {
		gpuTester, gpuErr = render.NewTester()
	})
	if gpuErr != nil {
		t.Fatalf("hardware GPU required for visual/pixel test (no CPU fallback): %v", gpuErr)
	}
	return gpuTester
}

// RenderImage renders tt's last frame on the hardware GPU.
func RenderImage(t testing.TB, tt *ui.Tester) *image.RGBA {
	t.Helper()
	rt := RequireGPU(t)
	img, err := rt.Image(tt)
	if err != nil {
		t.Fatalf("GPU frame render failed: %v", err)
	}
	return img
}

// RenderRegion renders tt's last frame on the hardware GPU and returns the
// sub-image inside rect in device-pixel coordinates.
func RenderRegion(t testing.TB, tt *ui.Tester, rect image.Rectangle) *image.RGBA {
	t.Helper()
	rt := RequireGPU(t)
	img, err := rt.ImageRegion(tt, rect)
	if err != nil {
		t.Fatalf("GPU region render failed: %v", err)
	}
	return img
}

// RenderPixel samples pixel (x, y) from tt's last frame rendered on the
// hardware GPU.
func RenderPixel(t testing.TB, tt *ui.Tester, x, y int) color.RGBA {
	t.Helper()
	img := RenderRegion(t, tt, image.Rect(x-8, y-8, x+8, y+8))
	if !image.Pt(x, y).In(img.Bounds()) {
		t.Fatalf("probe (%d,%d) outside the frame", x, y)
	}
	return img.RGBAAt(x, y)
}
