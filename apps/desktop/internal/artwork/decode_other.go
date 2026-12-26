//go:build !js

package artwork

import "github.com/egoist/mygo/ui"

// Decode covers bounded to the requested bucket limit so fixed-URL thumbnails
// do not over-decode to 1200px while the original stays in disk/raw cache for
// clean upgrades when a larger detail view holds the same URL.
func (c coverLoad) decodePicture(data []byte, limit int) (picture, error) {
	img, full, err := decodeAndFitGo(data, limit)
	// Make the same box-filtered levels the first paint will need.
	// Do this while the worker still owns the bitmap exclusively. Matches
	// that join this decode can already be painting once it returns.
	if bm, ok := img.(*ui.Bitmap); ok && err == nil {
		bm.PrepareSize(c.fit, c.fit)
	}
	return picture{img: img, full: full}, err
}
