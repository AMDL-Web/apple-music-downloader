//go:build js

package testkit

import (
	"image"
	"image/color"
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

const SkipGPUTestsEnv = "AMDL_SKIP_GPU_TESTS"

func RequireGPU(t testing.TB) {
	t.Helper()
	if os.Getenv(SkipGPUTestsEnv) == "1" {
		t.Skip("GPU visual test explicitly skipped (" + SkipGPUTestsEnv + "=1)")
	}
	t.Fatal("hardware GPU offscreen tester is unavailable under GOOS=js")
}

func RenderImage(t testing.TB, _ *ui.Tester) *image.RGBA {
	t.Helper()
	RequireGPU(t)
	return nil
}

func RenderRegion(t testing.TB, _ *ui.Tester, _ image.Rectangle) *image.RGBA {
	t.Helper()
	RequireGPU(t)
	return nil
}

func RenderPixel(t testing.TB, _ *ui.Tester, _, _ int) color.RGBA {
	t.Helper()
	RequireGPU(t)
	return color.RGBA{}
}
