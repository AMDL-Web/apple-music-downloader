package media

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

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
		raw, err := mvstream.Fetch(ctx, d.hlsHTTPClient(), segURL, seg.ByteRange)
		if err != nil {
			return nil, err
		}
		segments = append(segments, string(raw))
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

// writeMVSubtitleSidecars writes optional .srt and/or .vtt sidecar subtitle
// files alongside a committed music video file.
func writeMVSubtitleSidecars(outPath string, tracks []subtitles.Track, formats []string) error {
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
				if err := writeFileAtomically(stem+".srt", []byte(body)); err != nil {
					return fmt.Errorf("write srt sidecar: %w", err)
				}
			}
		}
		if wantVTT {
			if body := subtitles.FormatWebVTT(tr.Cues); body != "" {
				if err := writeFileAtomically(stem+".vtt", []byte(body)); err != nil {
					return fmt.Errorf("write vtt sidecar: %w", err)
				}
			}
		}
	}
	return nil
}

func writeFileAtomically(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".amdl-sub-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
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
