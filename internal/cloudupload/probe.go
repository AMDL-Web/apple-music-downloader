package cloudupload

import (
	"errors"
	"fmt"
	"io"

	"amdl/internal/cloudprobe"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	"github.com/SyngUp/amcore-hiro-go/mp4"
)

func wrapProbeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, cloudprobe.ErrInvalidRequest):
		return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	case errors.Is(err, cloudprobe.ErrUnsupportedFormat):
		return fmt.Errorf("%w: %w", ErrUnsupportedFormat, err)
	default:
		return err
	}
}

func normalizeArtwork(data []byte) ([]byte, error) {
	out, err := cloudprobe.NormalizeArtwork(data)
	return out, wrapProbeError(err)
}

func year(date string) int {
	return cloudprobe.Year(date)
}

func probeAudio(path string, data []byte, strict *bool) (cloudlibrary.UploadRequest, error) {
	req, err := cloudprobe.Audio(path, data, strict)
	return req, wrapProbeError(err)
}

func supportedMP4(r io.ReaderAt, size int64) (mp4.AudioStreamInfo, error) {
	info, err := cloudprobe.SupportedMP4(r, size)
	return info, wrapProbeError(err)
}
