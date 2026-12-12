package media

import (
	"context"
	"os"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// scanNonALACPackets verifies every ec-3, ac-3, and mp4a (AAC) sample listed
// in path's sample tables using amcore-hiro-go/mp4.ScanNonALACPackets without
// spawning external decoders. ALAC tracks are scanned by checkSampleLayout.
func scanNonALACPackets(ctx context.Context, path string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return ammp4.ScanNonALACPackets(ctx, f, info.Size(), "", ammp4.AACAudioConfig{})
}
