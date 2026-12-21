package media

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/internal/logging"
	"amdl/internal/mvstream"
)

// extractMVSubtitles collects subtitle/closed-caption tracks for a downloaded
// HLS music video: first from in-stream clcp/c608 or H.264/HEVC SEI captions
// inside the decrypted video file (zero extra network), then from any external
// #EXT-X-MEDIA TYPE=SUBTITLES WebVTT renditions declared in master.
func (d *Downloader) extractMVSubtitles(
	ctx context.Context,
	master *hls.MasterPlaylist,
	variant hls.VideoVariant,
	videoDecPath string,
) []subtitles.Track {
	var (
		tracks      []subtitles.Track
		mediaOrigin *time.Duration
	)

	if videoDecPath != "" {
		if f, err := os.Open(videoDecPath); err == nil {
			if orig, ok := subtitles.MP4PresentationOrigin(f); ok {
				o := orig
				mediaOrigin = &o
			}
			extracted, exErr := subtitles.ExtractFromMP4(f)
			_ = f.Close()
			if exErr != nil {
				logging.FromContext(ctx, d.logger).Warn("extract MV in-stream captions failed", "error", exErr)
			} else if len(extracted) > 0 {
				ccs := master.ClosedCaptionRenditions(variant.ClosedCaptions)
				if len(ccs) == 0 && master != nil {
					ccs = master.ClosedCaptionRenditions("")
				}
				for i := range extracted {
					if i < len(ccs) {
						if ccs[i].Language != "" {
							extracted[i].Language = ccs[i].Language
						}
						if ccs[i].Name != "" {
							extracted[i].Name = ccs[i].Name
						}
						extracted[i].Forced = ccs[i].Forced
					}
				}
				tracks = append(tracks, extracted...)
			}
		}
	}

	if master != nil {
		subs := master.SubtitleRenditions(variant.Subtitles)
		if len(subs) == 0 {
			subs = master.SubtitleRenditions("")
		}
		for _, rend := range subs {
			if ctx.Err() != nil {
				break
			}
			cues, err := d.fetchHLSWebVTTTrack(ctx, rend.URI, mediaOrigin)
			if err != nil {
				logging.FromContext(ctx, d.logger).Warn("fetch MV WebVTT subtitle rendition failed", "uri", rend.URI, "error", err)
				continue
			}
			if len(cues) == 0 {
				continue
			}
			tracks = append(tracks, subtitles.Track{
				Language: rend.Language,
				Name:     rend.Name,
				Kind:     subtitles.KindWebVTT,
				Forced:   rend.Forced,
				Cues:     cues,
			})
		}
	}

	return tracks
}

func (d *Downloader) fetchMVSubtitleSegment(ctx context.Context, segURL string, br *hls.ByteRange) (string, error) {
	if br == nil || br.Length <= 0 {
		return d.fetchMVPlaylistText(ctx, segURL)
	}
	reqCtx, cancel := context.WithTimeout(ctx, playlistRequestTimeout)
	defer cancel()
	if fg := mvstream.HTTPClientFromContext(ctx); fg != nil {
		raw, err := mvstream.Fetch(reqCtx, fg, segURL, br)
		return string(raw), err
	}
	hc, finish := d.beginHLSStreamTransfer(segURL)
	raw, err := mvstream.Fetch(reqCtx, hc, segURL, br)
	if finish != nil {
		if ctx.Err() != nil {
			finish(cdnhttp.DownloadResult{}, context.Canceled)
		} else {
			finish(cdnhttp.DownloadResult{Written: int64(len(raw)), Total: int64(len(raw))}, err)
		}
	}
	return string(raw), err
}

func (d *Downloader) fetchHLSWebVTTTrack(ctx context.Context, playlistURL string, mediaOrigin *time.Duration) ([]subtitles.Cue, error) {
	body, err := d.fetchMVPlaylistText(ctx, playlistURL)
	if err != nil {
		return nil, err
	}
	opts := subtitles.WebVTTOptions{MediaOrigin: mediaOrigin}
	if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(body, "\uFEFF")), "WEBVTT") {
		return subtitles.ParseWebVTTWithOptions(body, opts), nil
	}
	pl, err := hls.ParseEncryptedMediaPlaylist(body, playlistURL)
	if err != nil {
		return nil, err
	}
	if len(pl.Segments) == 0 {
		return nil, nil
	}
	segments := make([]string, 0, len(pl.Segments))
	for _, seg := range pl.Segments {
		segURL := mvstream.ResourceURL(playlistURL, seg.URI)
		text, err := d.fetchMVSubtitleSegment(ctx, segURL, seg.ByteRange)
		if err != nil {
			return nil, err
		}
		segments = append(segments, text)
	}
	return subtitles.MergeWebVTTSegmentsWithOptions(segments, opts), nil
}

func toMP4SubtitleInputs(tracks []subtitles.Track) []ammp4.SubtitleTrackInput {
	if len(tracks) == 0 {
		return nil
	}
	out := make([]ammp4.SubtitleTrackInput, 0, len(tracks))
	for _, tr := range tracks {
		if len(tr.Cues) == 0 {
			continue
		}
		cues := make([]ammp4.SubtitleCue, len(tr.Cues))
		for i, c := range tr.Cues {
			cues[i] = ammp4.SubtitleCue{Start: c.Start, End: c.End, Text: c.Text}
		}
		out = append(out, ammp4.SubtitleTrackInput{
			Language: tr.Language,
			Name:     tr.Name,
			Forced:   tr.Forced,
			Cues:     cues,
		})
	}
	return out
}

type sidecarBlob struct {
	path string
	data []byte
}

func mvSubtitleSidecarBlobs(outPath string, tracks []subtitles.Track, formats []string) []sidecarBlob {
	if outPath == "" || len(tracks) == 0 || len(formats) == 0 {
		return nil
	}
	wantSRT := slices.Contains(formats, "srt")
	wantVTT := slices.Contains(formats, "vtt")
	if !wantSRT && !wantVTT {
		return nil
	}
	base := strings.TrimSuffix(outPath, filepath.Ext(outPath))
	usedSuffix := make(map[string]int, len(tracks))
	blobs := make([]sidecarBlob, 0, len(tracks)*2)
	for i, tr := range tracks {
		if len(tr.Cues) == 0 {
			continue
		}
		stem := base
		if i > 0 {
			lang := strings.ToLower(strings.TrimSpace(tr.Language))
			if lang == "" {
				lang = fmt.Sprintf("track%d", i+1)
			}
			usedSuffix[lang]++
			if usedSuffix[lang] > 1 {
				lang = fmt.Sprintf("%s-%d", lang, usedSuffix[lang])
			}
			stem = base + "." + lang
		}
		if wantSRT {
			if body := subtitles.FormatSRT(tr.Cues); body != "" {
				blobs = append(blobs, sidecarBlob{path: stem + ".srt", data: []byte(body)})
			}
		}
		if wantVTT {
			if body := subtitles.FormatWebVTT(tr.Cues); body != "" {
				blobs = append(blobs, sidecarBlob{path: stem + ".vtt", data: []byte(body)})
			}
		}
	}
	return blobs
}

// writeMVSubtitleSidecars stages and atomically installs optional .srt and/or
// .vtt sidecar subtitle files alongside a committed music video file using the
// same 0644 + fsync + rollback-safe staging primitive as lyrics sidecars.
func writeMVSubtitleSidecars(outPath string, tracks []subtitles.Track, formats []string) error {
	blobs := mvSubtitleSidecarBlobs(outPath, tracks, formats)
	if len(blobs) == 0 {
		return nil
	}
	var sidecars stagedSidecars
	defer sidecars.discard()
	for _, b := range blobs {
		install, discard, err := stageFileAtomic(b.path, b.data)
		if err != nil {
			return fmt.Errorf("stage subtitle sidecar %s: %w", filepath.Base(b.path), err)
		}
		sidecars.installs = append(sidecars.installs, install)
		sidecars.discards = append(sidecars.discards, discard)
	}
	if err := sidecars.install(); err != nil {
		return fmt.Errorf("install subtitle sidecar: %w", err)
	}
	return nil
}

// extractClassicMVSubtitleSidecars reads any clcp/c608 closed-caption track
// from a committed Classic .m4v file and exports requested sidecar files.
func extractClassicMVSubtitleSidecars(ctx context.Context, outPath string, formats []string, logger *Downloader) {
	if outPath == "" || len(formats) == 0 {
		return
	}
	f, err := os.Open(outPath)
	if err != nil {
		return
	}
	tracks, err := subtitles.ExtractFromMP4(f)
	_ = f.Close()
	if err != nil {
		if logger != nil {
			logging.FromContext(ctx, logger.logger).Warn("extract classic MV captions failed", "error", err)
		}
		return
	}
	if len(tracks) == 0 {
		return
	}
	if err := writeMVSubtitleSidecars(outPath, tracks, formats); err != nil && logger != nil {
		logging.FromContext(ctx, logger.logger).Warn("write classic MV subtitle sidecars failed", "error", err)
	}
}
