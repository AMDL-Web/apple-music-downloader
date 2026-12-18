//go:build js

package artwork

import (
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/browserimage"
)

// Decode uploads for the view that is asking. Keeping the 1200px version
// of each 40 DIP row displaces whole pages of album covers. The browser
// doesn't need a re-encoded JPEG for the native disk cache.
func (c coverLoad) decodePicture(data []byte, limit int) (picture, error) {
	ib, err := browserimage.Decode(data, limit)
	if err == nil {
		defer ib.Close()
		if img, err := ib.Fit(limit); err == nil {
			full := ui.NewBitmap(img)
			pic := picture{img: full}
			if max(img.Rect.Dx(), img.Rect.Dy()) <= previewSide {
				pic.thumb = full
			} else if c.thumb != nil {
				pic.thumb = c.thumb
			} else if small, err := ib.Fit(previewSide); err == nil {
				pic.thumb = ui.NewBitmap(small)
			}
			return pic, nil
		}
	}
	img, err := ui.DecodeBitmapScaled(data, limit)
	if err != nil {
		// An SVG has no bitmap dimensions to fit.
		source, err := ui.DecodeImage(data)
		return picture{img: source}, err
	}
	return picture{img: img}, nil
}
