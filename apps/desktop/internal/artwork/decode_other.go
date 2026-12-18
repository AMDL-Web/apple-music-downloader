//go:build !js

package artwork

// The native disk cache keeps a single resized copy even at a fixed URL.
// Leave that copy large enough for a future detail view.
func (coverLoad) decodePicture(data []byte, _ int) (picture, error) {
	img, resized, err := decodeAndFitGo(data)
	return picture{img: img, resized: resized}, err
}
