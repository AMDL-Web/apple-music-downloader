package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/logging"
	"amdl/internal/wrapper"
	amlyrics "github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

// trackLyrics holds the tag and sidecars derived from one lyrics request.
type trackLyrics struct {
	embedded string
	lrc      string
	ttml     string
	valid    bool
}

// sidecar is the content of the lyrics sidecar in format; "" writes none.
func (l trackLyrics) sidecar(format string) string {
	if format == "ttml" {
		return l.ttml
	}
	return l.lrc
}

// lyricsNotFoundError is wrapper-lite's answer for a song Apple serves no
// lyrics for. Asking again cannot change it.
type lyricsNotFoundError struct{ error }

func (lyricsNotFoundError) NonRetryable() bool { return true }

func (e lyricsNotFoundError) Unwrap() error { return e.error }

func isLyricsNotFound(err error) bool {
	var reply *wrapper.ReplyError
	// Code is the envelope's status; an HTTP 404 with no envelope is an
	// unknown route, which means the wrapper is not wrapper-lite.
	return errors.As(err, &reply) && reply.Code == http.StatusNotFound
}

// fetchLyricsDocument asks for the word-timed document, which also carries
// line timing, the translation and the romanization (realMedia.lyrics: from
// Apple directly or from the wrapper). When plainOnly is true (Apple
// explicitly reported hasLyrics=true and hasTimeSyncedLyrics=false), it skips
// the word-timed request and asks for plain/line lyrics directly. Otherwise,
// a wrapper 404 asks once more with syllable=0.
func fetchLyricsDocument(ctx context.Context, media mediaBackend, songID string, cfg config.Config, plainOnly bool) (string, error) {
	if plainOnly {
		doc, err := media.lyricsPlain(ctx, songID, cfg.Catalog.Language)
		if isLyricsNotFound(err) {
			return "", lyricsNotFoundError{err}
		}
		return doc, err
	}
	doc, err := media.lyrics(ctx, songID, lyricsRequest(cfg, true))
	if isLyricsNotFound(err) {
		doc, err = media.lyrics(ctx, songID, lyricsRequest(cfg, false))
	}
	if isLyricsNotFound(err) {
		return "", lyricsNotFoundError{err}
	}
	return doc, err
}

func skippedLyricsStatus(hasLyrics bool) domain.LyricsStatus {
	if hasLyrics {
		return domain.LyricsDisabled
	}
	return domain.LyricsNone
}

// fetchLyricsAsync fetches and converts lyrics without touching trackRun's
// mutable state, for concurrent background enrichment.
func fetchLyricsAsync(ctx context.Context, media mediaBackend, cfg config.Config, song applemusic.Song, maxAttempts int) lyricsResult {
	dlCfg := cfg.Download
	if !(dlCfg.EmbedLyrics || len(dlCfg.LyricsFiles) > 0) || !song.HasLyrics {
		return lyricsResult{status: skippedLyricsStatus(song.HasLyrics)}
	}
	var failures []retryFailure
	doc, attempts, err := retryValue(ctx, maxAttempts, retryBackoff, func(_ int) (string, error) {
		return fetchLyricsDocument(ctx, media, song.ID, cfg, song.PlainLyricsOnly)
	}, func(failure retryFailure) {
		failures = append(failures, failure)
	})
	if err != nil {
		return lyricsResult{status: domain.LyricsFailed, attempts: attempts, failures: failures, err: err}
	}
	lyrics, convertErr := renderLyrics(doc, dlCfg, cfg.Catalog.Language)
	if convertErr != nil {
		return lyricsResult{status: domain.LyricsFailed, attempts: attempts, failures: failures, err: convertErr}
	}
	if !lyrics.valid {
		return lyricsResult{status: domain.LyricsFailed, attempts: attempts, failures: failures}
	}
	return lyricsResult{
		lyrics:   lyrics,
		status:   domain.LyricsFetched,
		attempts: attempts,
		failures: failures,
	}
}

// fetchLyrics fetches and converts the lyrics and records lyrics_status. A
// failure only drops the lyrics; the error it returns is the job's
// cancellation. Used directly by synchronous lyrics-only refresh runs.
func (r *trackRun) fetchLyrics(ctx context.Context) error {
	d, item := r.d, &r.item
	cfg := d.cfg.Download
	if !(cfg.EmbedLyrics || len(cfg.LyricsFiles) > 0) || !r.song.HasLyrics {
		item.LyricsStatus = skippedLyricsStatus(r.song.HasLyrics)
		_ = r.reporter.UpdateItem(ctx, item)
		return nil
	}
	attempts := clampAttempts(r.maxAttempts())
	lyricsStart := time.Now()
	doc, lyricsAttempts, err := retryValue(ctx, r.maxAttempts(), retryBackoff, func(attempt int) (string, error) {
		d.setItemAttempt(ctx, r.reporter, item, "lyrics", attempt, attempts, fmt.Sprintf("Fetching lyrics (%d/%d)", attempt, attempts))
		return fetchLyricsDocument(ctx, r.media, r.song.ID, d.cfg, r.song.PlainLyricsOnly)
	}, func(failure retryFailure) {
		d.setRetryFailure(ctx, r.reporter, item, "lyrics", "lyrics", failure)
		d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "lyrics", "", failure)
	})
	if err != nil {
		logSlowOrFailedLyrics(logging.FromContext(ctx, d.logger), r.job.ID, item.ID, item.AdamID, r.song.PlainLyricsOnly, time.Since(lyricsStart), lyricsAttempts, domain.LyricsFailed, err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		item.LyricsStatus = domain.LyricsFailed
		if errors.As(err, new(lyricsNotFoundError)) {
			item.StatusMessage = "No lyrics available for this track; continuing without lyrics"
		} else {
			item.StatusMessage = "Lyrics fetch retries exhausted; continuing without embedded lyrics: " + err.Error()
		}
		_ = r.reporter.UpdateItem(ctx, item)
		return nil
	}
	lyrics, convertErr := renderLyrics(doc, cfg, d.cfg.Catalog.Language)
	switch {
	case convertErr != nil:
		logSlowOrFailedLyrics(logging.FromContext(ctx, d.logger), r.job.ID, item.ID, item.AdamID, r.song.PlainLyricsOnly, time.Since(lyricsStart), lyricsAttempts, domain.LyricsFailed, convertErr)
		item.LyricsStatus = domain.LyricsFailed
		item.StatusMessage = "Lyrics conversion failed; continuing without embedded lyrics: " + convertErr.Error()
		_ = r.reporter.UpdateItem(ctx, item)
	case !lyrics.valid:
		logSlowOrFailedLyrics(logging.FromContext(ctx, d.logger), r.job.ID, item.ID, item.AdamID, r.song.PlainLyricsOnly, time.Since(lyricsStart), lyricsAttempts, domain.LyricsFailed, nil)
		item.LyricsStatus = domain.LyricsFailed
		item.StatusMessage = "Lyrics fetch returned an empty document; continuing without embedded lyrics"
		_ = r.reporter.UpdateItem(ctx, item)
	default:
		logSlowOrFailedLyrics(logging.FromContext(ctx, d.logger), r.job.ID, item.ID, item.AdamID, r.song.PlainLyricsOnly, time.Since(lyricsStart), lyricsAttempts, domain.LyricsFetched, nil)
		r.lyrics = lyrics
		item.LyricsStatus = domain.LyricsFetched
		_ = r.reporter.UpdateItem(ctx, item)
		if lyricsAttempts > 1 {
			d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "lyrics", "", lyricsAttempts)
		}
	}
	return nil
}

func redactLyricsError(err error) string {
	if err == nil {
		return ""
	}
	return logging.RedactString(playback.RedactURLs(err).Error())
}

func logSlowOrFailedLyrics(log *slog.Logger, jobID, itemID, adamID string, plainOnly bool, elapsed time.Duration, attempts int, status domain.LyricsStatus, err error) {
	if log == nil || (elapsed <= slowLyricsFetchThreshold && err == nil && status != domain.LyricsFailed) {
		return
	}
	attrs := []any{
		"job_id", jobID,
		"item_id", itemID,
		"adam_id", adamID,
		"plain_only", plainOnly,
		"attempts", attempts,
		"status", string(status),
		"dur_ms", elapsed.Milliseconds(),
	}
	if err != nil {
		attrs = append(attrs, "err", redactLyricsError(err))
	}
	log.Debug("lyrics fetch diagnostic", attrs...)
}

// renderLyrics shares the parsed document across both LRC outputs and only
// formats it twice when both are requested with different settings.
func renderLyrics(raw string, cfg config.DownloadConfig, catalogLang string) (trackLyrics, error) {
	doc, err := amlyrics.ParseTTML(raw)
	if err != nil {
		return trackLyrics{}, err
	}
	tag := amlyrics.LRCOptions{
		WordTiming:    cfg.LyricsTiming == "word",
		Translation:   slices.Contains(cfg.LyricsExtras, "translation"),
		Pronunciation: slices.Contains(cfg.LyricsExtras, "pronunciation"),
		Language:      normalizeLyricsLanguage(catalogLang),
	}
	// Without a requested .lrc, format with the defaults as before, including
	// the empty-document and conversion checks for TTML-only jobs.
	file := tag
	if slices.Contains(cfg.LyricsFiles, "lrc") {
		if cfg.LyricsFileTiming != "" {
			file.WordTiming = cfg.LyricsFileTiming == "word"
		}
		if extra := cfg.LyricsFileExtras; extra != "" {
			file.Translation = extra == "translation" || extra == "both"
			file.Pronunciation = extra == "pronunciation" || extra == "both"
		}
	}
	lrc, err := amlyrics.FormatLRC(doc, file)
	if err != nil || lrc == "" {
		return trackLyrics{}, err
	}
	out := trackLyrics{valid: true}
	// Untimed/plain-text lyrics belong in embedded tags only; writing
	// timestamp-less text into a .lrc sidecar breaks strict synced-lyric players
	// (Plex, foobar2000 ESLyric, Walkman/DAPs, VLC) and can shadow embedded tags.
	if !doc.PlainText && doc.Timing != amlyrics.TimingNone {
		out.lrc = lrc
	}
	if cfg.EmbedLyrics {
		out.embedded = lrc
		if file != tag {
			out.embedded, err = amlyrics.FormatLRC(doc, tag)
			if err != nil || out.embedded == "" {
				return trackLyrics{}, err
			}
		}
	}
	if slices.Contains(cfg.LyricsFiles, "ttml") {
		out.ttml = amlyrics.TTMLSidecar(raw)
	}
	return out, nil
}

// normalizeLyricsLanguage converts catalog locale tags (e.g. "zh-Hans_CN",
// "zh_Hant_TW") to BCP-47 and drops trailing region subtags when a 4-letter
// ISO 15924 script subtag is present so script-tagged TTML translations
// ("zh-Hans" vs "zh-Hant") match by script before falling back to primary "zh".
func normalizeLyricsLanguage(raw string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(raw), "_", "-")
	parts := strings.Split(norm, "-")
	if len(parts) >= 3 && len(parts[1]) == 4 {
		return parts[0] + "-" + parts[1]
	}
	return norm
}
