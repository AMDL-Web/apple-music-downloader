package media

import (
	"context"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// FaststartProbeStatus classifies a local M4A/MP4 file for faststart migration.
type FaststartProbeStatus = ammp4.FaststartState

const (
	// FaststartCompliant means moov already precedes all mdat boxes.
	FaststartCompliant FaststartProbeStatus = ammp4.FaststartCompliant
	// FaststartNeedsMigration means the file is a valid progressive MP4 with
	// tail-placed moov (mdat precedes moov) that can be losslessly rewritten to
	// ftyp -> moov -> free (16 KiB) -> mdat.
	FaststartNeedsMigration FaststartProbeStatus = ammp4.FaststartNeedsMigration
	// FaststartUnsupported means the file should not be rewritten (symlink,
	// fragmented moof, encrypted sample entries, malformed boxes, or non-MP4).
	FaststartUnsupported FaststartProbeStatus = ammp4.FaststartUnsupported
)

// FaststartProbeResult describes one file's container layout without reading
// media payload bytes.
type FaststartProbeResult struct {
	Status   FaststartProbeStatus
	Reason   string
	FileSize int64
	MdatSize int64
}

// FaststartMigrateOptions configures MigrateFileToFaststart.
type FaststartMigrateOptions = ammp4.FaststartMigrateOptions

// FaststartMigrateResult summarizes the outcome of MigrateFileToFaststart.
type FaststartMigrateResult struct {
	Migrated bool
	Status   FaststartProbeStatus
	Reason   string
	OldSize  int64
	NewSize  int64
}

// ErrInsufficientDiskSpace is returned when the target volume does not have
// enough free space to safely stage a faststart rewrite beside the source file.
var ErrInsufficientDiskSpace = ammp4.ErrInsufficientDiskSpace

// ProbeFaststart inspects path's top-level MP4 boxes without reading mdat
// payload bytes and reports whether it needs faststart migration.
func ProbeFaststart(path string) (FaststartProbeResult, error) {
	st, err := ammp4.ProbeFaststart(path)
	if err != nil {
		return FaststartProbeResult{}, err
	}
	return FaststartProbeResult{
		Status:   st.State,
		Reason:   st.Reason,
		FileSize: st.FileSize,
		MdatSize: st.MdatSize,
	}, nil
}

// MigrateFileToFaststart losslessly rewrites a tail-moov M4A/MP4 file into
// Apple/ecosystem faststart layout (ftyp -> moov -> free(16 KiB) -> mdat)
// while preserving mdat bytes verbatim and every existing metadata/track atom.
//
// Files already in faststart layout or classified unsupported are left untouched.
// Concurrent writes to the same canonical path are serialized through
// processOutputLocks.
func MigrateFileToFaststart(ctx context.Context, path string, opts FaststartMigrateOptions) (FaststartMigrateResult, error) {
	if err := ctx.Err(); err != nil {
		return FaststartMigrateResult{}, err
	}
	releaseLock, err := processOutputLocks.acquireContext(ctx, path)
	if err != nil {
		return FaststartMigrateResult{}, err
	}
	defer releaseLock()

	res, err := ammp4.MigrateFileToFaststartWithOptions(ctx, path, opts)
	if err != nil {
		return FaststartMigrateResult{}, err
	}
	return FaststartMigrateResult{
		Migrated: res.Migrated,
		Status:   res.Status.State,
		Reason:   res.Status.Reason,
		OldSize:  res.OldSize,
		NewSize:  res.NewSize,
	}, nil
}
