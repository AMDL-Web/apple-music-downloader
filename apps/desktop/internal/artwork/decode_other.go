//go:build !js

package artwork

import "github.com/egoist/mygo/ui"

// The native disk cache keeps a single resized copy even at a fixed URL.
// Leave that copy large enough for a future detail view.
func (c coverLoad) decodePicture(data []byte, _ int) (picture, error) {
	img, resized, err := decodeAndFitGo(data)
	// Make the same box-filtered levels the first paint will need.
	// Do this while the worker still owns the bitmap exclusively. Matches
	// that join this decode can already be painting once it returns.
	if bm, ok := img.(*ui.Bitmap); ok && err == nil {
		bm.PrepareSize(c.fit, c.fit)
	}
	return picture{img: img, resized: resized}, err
}
