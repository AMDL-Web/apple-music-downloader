package media

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"amdl/internal/applemusic"
	amhls "github.com/SyngUp/amcore-hiro-go/hls"
)

const (
	// maxMotionCoverBytes bounds one downloaded motion cover MP4 on disk.
	// Real Apple Music 2160x2160 HEVC loops measure up to ~65 MiB; 256 MiB
	// leaves wide headroom while protecting temp_dir from runaway playlists.
	maxMotionCoverBytes int64 = 256 << 20

	// motionCoverBalancedShortPx targets ~768x768 for 1:1 square covers and
	// ~664x886 for 3:4 tall covers (~5-6 MiB each) under the "balanced" tier.
	motionCoverBalancedShortPx = 640
)

type motionCoverTarget struct {
	variant string
	path    string
}

func motionCoverFilename(variant string) (string, error) {
	switch variant {
	case "square":
		return "cover.mp4", nil
	case "tall":
		return "cover_tall.mp4", nil
	default:
		return "", fmt.Errorf("unsupported motion cover variant %q", variant)
	}
}

func motionCoverURL(art applemusic.MotionArtwork, variant string) string {
	switch variant {
	case "square":
		return art.Square
	case "tall":
		return art.Tall
	default:
		return ""
	}
}

// saveAlbumMotionCovers saves the configured animated cover variants (cover.mp4
// and/or cover_tall.mp4) into albumDir. It is independent of
// catalog.motion_artwork_enabled and never fails audio downloads.
func (d *Downloader) saveAlbumMotionCovers(ctx context.Context, storefront, albumID, albumDir string, replace bool) error {
	if albumID == "" || albumDir == "" || len(d.cfg.Download.MotionCoverFiles) == 0 {
		return nil
	}
	return d.saveMotionCovers(ctx, albumDir, replace, func(resolveCtx context.Context) (applemusic.MotionArtwork, error) {
		return d.catalog.MotionArtworkViaWebToken(resolveCtx, storefront, albumID)
	})
}

// savePlaylistMotionCovers saves the configured animated cover variants into
// playlistDir for Apple Music catalog playlists that carry editorialVideo.
func (d *Downloader) savePlaylistMotionCovers(ctx context.Context, storefront, playlistID, playlistDir string, replace bool) error {
	if playlistID == "" || playlistDir == "" || len(d.cfg.Download.MotionCoverFiles) == 0 {
		return nil
	}
	return d.saveMotionCovers(ctx, playlistDir, replace, func(resolveCtx context.Context) (applemusic.MotionArtwork, error) {
		return d.catalog.PlaylistMotionArtworkViaWebToken(resolveCtx, storefront, playlistID)
	})
}

func (d *Downloader) saveMotionCovers(
	ctx context.Context,
	dir string,
	replace bool,
	resolve func(context.Context) (applemusic.MotionArtwork, error),
) error {
	targets := make([]motionCoverTarget, 0, len(d.cfg.Download.MotionCoverFiles))
	needsWork := false
	for _, variant := range d.cfg.Download.MotionCoverFiles {
		name, err := motionCoverFilename(variant)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		targets = append(targets, motionCoverTarget{variant: variant, path: path})
		if d.standaloneCoverState != nil && d.standaloneCoverState.wasHandled(path) {
			continue
		}
		if !replace {
			if _, err := os.Stat(path); err == nil {
				if d.standaloneCoverState != nil {
					d.standaloneCoverState.markHandled(path)
				}
				continue
			}
		}
		needsWork = true
	}
	if !needsWork {
		return nil
	}

	art, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (applemusic.MotionArtwork, error) {
		return resolve(ctx)
	}, nil)
	if err != nil {
		// Record the failure as handled for this job so remaining tracks of the
		// same album do not hammer amp-api after exhausting the retry budget.
		if d.standaloneCoverState != nil && ctx.Err() == nil {
			for _, t := range targets {
				d.standaloneCoverState.markHandled(t.path)
			}
		}
		return fmt.Errorf("resolve motion cover: %w", err)
	}
	if art.IsZero() {
		if d.standaloneCoverState != nil {
			for _, t := range targets {
				d.standaloneCoverState.markHandled(t.path)
			}
		}
		return nil
	}

	var saveErrors []error
	for _, t := range targets {
		masterURL := motionCoverURL(art, t.variant)
		if err := d.ensureMotionCover(ctx, t.path, masterURL, replace); err != nil {
			saveErrors = append(saveErrors, fmt.Errorf("save motion cover (%s): %w", t.variant, err))
		}
	}
	return errors.Join(saveErrors...)
}

// ensureMotionCover writes the motion cover MP4 at path unless a file is
// already there, or overwrites it when replace is true. Like
// ensureStandaloneCover, it serializes concurrent writers targeting the same
// path via processOutputLocks and marks every outcome handled for the job.
func (d *Downloader) ensureMotionCover(ctx context.Context, path, masterURL string, replace bool) error {
	unlock, err := processOutputLocks.acquireContext(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()

	if d.standaloneCoverState != nil {
		if d.standaloneCoverState.wasHandled(path) {
			return nil
		}
		defer d.standaloneCoverState.markHandled(path)
	}
	if !replace {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if masterURL == "" {
		return nil
	}
	backend := d.backend()
	quality := d.cfg.Download.MotionCoverQuality
	_, _, err = retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (struct{}, error) {
		return struct{}{}, backend.downloadMotionCover(ctx, masterURL, path, quality)
	}, nil)
	return err
}

// selectMotionVariant chooses one video rendition from a parsed HLS master
// playlist according to download.motion_cover_quality:
//   - "hevc": highest-resolution HEVC (hvc1/hev1) rendition, falling back to
//     highest H.264 (avc1) when no HEVC stream is advertised.
//   - "h264": highest-resolution H.264 (avc1) rendition.
//   - "balanced": mid-resolution H.264 rendition targeting ~768p square /
//     ~664x886 tall via amcore-go/hls.PickVideoByShortSide.
func selectMotionVariant(variants []amhls.VideoVariant, quality string) (amhls.VideoVariant, bool) {
	valid := make([]amhls.VideoVariant, 0, len(variants))
	for _, v := range variants {
		if v.URI != "" && v.Width > 0 && v.Height > 0 {
			valid = append(valid, v)
		}
	}
	if len(valid) == 0 {
		return amhls.VideoVariant{}, false
	}
	switch quality {
	case "balanced":
		avc := filterVideoCodec(valid, isAVCVideoCodec)
		if len(avc) == 0 {
			return amhls.VideoVariant{}, false
		}
		return amhls.PickVideoByShortSide(avc, motionCoverBalancedShortPx)
	case "h264":
		avc := filterVideoCodec(valid, isAVCVideoCodec)
		if len(avc) == 0 {
			return amhls.VideoVariant{}, false
		}
		return pickHighestVideoVariant(avc), true
	default: // "hevc"
		if hevc := filterVideoCodec(valid, isHEVCVideoCodec); len(hevc) > 0 {
			return pickHighestVideoVariant(hevc), true
		}
		if avc := filterVideoCodec(valid, isAVCVideoCodec); len(avc) > 0 {
			return pickHighestVideoVariant(avc), true
		}
		return pickHighestVideoVariant(valid), true
	}
}

func filterVideoCodec(variants []amhls.VideoVariant, match func(string) bool) []amhls.VideoVariant {
	var out []amhls.VideoVariant
	for _, v := range variants {
		if match(v.Codecs) {
			out = append(out, v)
		}
	}
	return out
}

func hasCodecPrefix(codecs string, prefixes ...string) bool {
	for _, part := range strings.Split(codecs, ",") {
		tok := strings.ToLower(strings.TrimSpace(part))
		for _, p := range prefixes {
			if strings.HasPrefix(tok, p) {
				return true
			}
		}
	}
	return false
}

func isHEVCVideoCodec(codecs string) bool { return hasCodecPrefix(codecs, "hvc1", "hev1") }
func isAVCVideoCodec(codecs string) bool  { return hasCodecPrefix(codecs, "avc1", "avc3") }

func pickHighestVideoVariant(variants []amhls.VideoVariant) amhls.VideoVariant {
	best := variants[0]
	for _, v := range variants[1:] {
		pa, pb := v.Width*v.Height, best.Width*best.Height
		if pa != pb {
			if pa > pb {
				best = v
			}
			continue
		}
		if v.Bandwidth != best.Bandwidth {
			if v.Bandwidth > best.Bandwidth {
				best = v
			}
			continue
		}
		if v.FrameRate > best.FrameRate {
			best = v
		}
	}
	return best
}

type motionNonRetryableError struct{ err error }

func (e motionNonRetryableError) Error() string      { return e.err.Error() }
func (e motionNonRetryableError) Unwrap() error      { return e.err }
func (e motionNonRetryableError) NonRetryable() bool { return true }

// downloadMotionCoverFile resolves masterURL via amcore-go/hls, streams the
// selected unencrypted fMP4 rendition into temp_dir, and commits it atomically
// to destPath.
func (d *Downloader) downloadMotionCoverFile(ctx context.Context, masterURL, destPath, quality string) error {
	httpClient := d.http
	if httpClient == nil {
		httpClient = newHTTPClient()
	}
	masterBody, err := downloadText(ctx, httpClient, masterURL, d.requestGate)
	if err != nil {
		return fmt.Errorf("fetch motion master playlist: %w", err)
	}
	variants, err := amhls.ParseVideoMaster(masterBody, masterURL)
	if err != nil {
		return motionNonRetryableError{fmt.Errorf("parse motion master playlist: %w", err)}
	}
	selected, ok := selectMotionVariant(variants, quality)
	if !ok {
		return motionNonRetryableError{errors.New("motion master playlist has no playable video rendition")}
	}
	mediaBody, err := downloadText(ctx, httpClient, selected.URI, d.requestGate)
	if err != nil {
		return fmt.Errorf("fetch motion media playlist: %w", err)
	}
	media, err := amhls.ParseVideoMedia(mediaBody, selected.URI)
	if err != nil {
		return motionNonRetryableError{fmt.Errorf("parse motion media playlist: %w", err)}
	}

	tempDir := d.cfg.Download.TempDir
	if tempDir == "" {
		tempDir = filepath.Dir(destPath)
	}
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return fmt.Errorf("create motion cover temp dir: %w", err)
	}
	tmp, err := os.CreateTemp(tempDir, "motion-*.mp4")
	if err != nil {
		return fmt.Errorf("create motion cover temp file: %w", err)
	}
	tmpPath := tmp.Name()
	// Always remove tmpPath on return: on same-FS rename it is already gone
	// (ENOENT), while on cross-FS copyIntoPlace the source temp file stays
	// behind and must be cleaned up here.
	defer os.Remove(tmpPath)

	if d.downloadLimit != nil {
		release, err := d.downloadLimit.Acquire(ctx)
		if err != nil {
			_ = tmp.Close()
			return err
		}
		defer release()
	}

	bw := bufio.NewWriterSize(tmp, transferBufferBytes)
	var written int64
	for _, piece := range media.Pieces {
		n, err := copyMotionPiece(ctx, httpClient, bw, piece, maxMotionCoverBytes-written)
		if err != nil {
			_ = tmp.Close()
			return err
		}
		written += n
	}
	if written == 0 {
		_ = tmp.Close()
		return errors.New("motion cover download produced empty file")
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("flush motion cover temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync motion cover temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close motion cover temp file: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return fmt.Errorf("create motion cover dir: %w", err)
	}
	if err := finalizeToOutputWithLimit(tmpPath, destPath, d.commitLimit); err != nil {
		return fmt.Errorf("commit motion cover: %w", err)
	}
	return nil
}

func validatePartialContentRange(header string, offset, length int64) error {
	if length < 0 {
		return nil
	}
	spec, ok := strings.CutPrefix(strings.TrimSpace(header), "bytes ")
	if !ok {
		return fmt.Errorf("missing or invalid Content-Range %q", header)
	}
	rangePart, _, ok := strings.Cut(spec, "/")
	if !ok {
		return fmt.Errorf("invalid Content-Range %q", header)
	}
	startStr, endStr, ok := strings.Cut(rangePart, "-")
	if !ok {
		return fmt.Errorf("invalid Content-Range %q", header)
	}
	start, err1 := parseNonNegativeInt64(startStr)
	end, err2 := parseNonNegativeInt64(endStr)
	wantEnd := offset + length - 1
	if err1 != nil || err2 != nil || start != offset || end != wantEnd {
		return fmt.Errorf("unexpected Content-Range %q, want bytes %d-%d/*", header, offset, wantEnd)
	}
	return nil
}

func parseNonNegativeInt64(s string) (int64, error) {
	if s == "" {
		return 0, errors.New("empty integer")
	}
	var v int64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid digit %q", c)
		}
		if v > (1<<63-1-int64(c-'0'))/10 {
			return 0, errors.New("overflow")
		}
		v = v*10 + int64(c-'0')
	}
	return v, nil
}

func copyMotionPiece(ctx context.Context, client *http.Client, w io.Writer, piece amhls.VideoPiece, limit int64) (int64, error) {
	if limit <= 0 {
		return 0, motionNonRetryableError{fmt.Errorf("motion cover exceeded size limit of %d bytes", maxMotionCoverBytes)}
	}
	if piece.Length >= 0 && piece.Length > limit {
		return 0, motionNonRetryableError{fmt.Errorf("motion cover piece (%d bytes) exceeded size limit of %d bytes", piece.Length, maxMotionCoverBytes)}
	}
	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, piece.URI, nil)
	if err != nil {
		return 0, err
	}
	if piece.Length >= 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", piece.Offset, piece.Offset+piece.Length-1))
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	// Start the stall timer before draining any error body or reading payload
	// bytes so a stalled non-2xx response can never block indefinitely.
	stallTimer := time.AfterFunc(mediaStallTimeout, func() { cancel(errTransferStalled) })
	defer stallTimer.Stop()

	body := io.Reader(resp.Body)
	needSkip := int64(0)
	switch {
	case resp.StatusCode == http.StatusPartialContent:
		if err := validatePartialContentRange(resp.Header.Get("Content-Range"), piece.Offset, piece.Length); err != nil {
			drainResponseBody(resp.Body)
			return 0, fmt.Errorf("download motion cover %s: %w", piece.URI, err)
		}
	case resp.StatusCode == http.StatusOK && piece.Length >= 0:
		needSkip = piece.Offset
	case resp.StatusCode == http.StatusOK:
	default:
		drainResponseBody(resp.Body)
		err := fmt.Errorf("download motion cover %s failed: %s", piece.URI, resp.Status)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout && resp.StatusCode != http.StatusTooManyRequests {
			return 0, motionNonRetryableError{err}
		}
		return 0, err
	}

	resetInterval := min(mediaStallTimeout/4, time.Second)
	lastReset := time.Now()

	buf := make([]byte, transferBufferBytes)
	for needSkip > 0 {
		toRead := int64(len(buf))
		if needSkip < toRead {
			toRead = needSkip
		}
		n, readErr := body.Read(buf[:toRead])
		if n > 0 {
			if now := time.Now(); now.Sub(lastReset) >= resetInterval {
				stallTimer.Reset(mediaStallTimeout)
				lastReset = now
			}
			needSkip -= int64(n)
		}
		if readErr != nil {
			if errors.Is(context.Cause(reqCtx), errTransferStalled) {
				return 0, fmt.Errorf("download motion cover %s stalled: no data for %s: %w", piece.URI, mediaStallTimeout, errTransferStalled)
			}
			return 0, fmt.Errorf("skip motion cover offset %d: %w", piece.Offset, readErr)
		}
	}

	want := limit + 1
	if piece.Length >= 0 {
		want = piece.Length
	}
	var total int64
	for total < want {
		toRead := int64(len(buf))
		if rem := want - total; rem < toRead {
			toRead = rem
		}
		n, readErr := body.Read(buf[:toRead])
		if n > 0 {
			if now := time.Now(); now.Sub(lastReset) >= resetInterval {
				stallTimer.Reset(mediaStallTimeout)
				lastReset = now
			}
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return total, writeErr
			}
			total += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if errors.Is(context.Cause(reqCtx), errTransferStalled) {
				return total, fmt.Errorf("download motion cover %s stalled: no data for %s: %w", piece.URI, mediaStallTimeout, errTransferStalled)
			}
			return total, readErr
		}
	}
	if piece.Length < 0 && total > limit {
		return total, motionNonRetryableError{fmt.Errorf("motion cover exceeded size limit of %d bytes", maxMotionCoverBytes)}
	}
	if piece.Length >= 0 && total != piece.Length {
		return total, fmt.Errorf("download motion cover %s truncated: got %d of %d bytes", piece.URI, total, piece.Length)
	}
	return total, nil
}
