package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/wrapper"
	amlyrics "github.com/SyngUp/amcore-hiro-go/lyrics"
)

// trackLyrics is one track's lyrics in the forms its outputs take: lrc for
// the tag and the .lrc sidecar, ttml for the .ttml sidecar. ttml is empty
// when Apple only had plain text, which comes either as a bare string or as
// a TTML document with itunes:timing="None".
type trackLyrics struct {
	lrc  string
	ttml string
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
	lrc, convertErr := lyricsLRC(doc, dlCfg.LyricsTiming == "word", dlCfg.LyricsExtras)
	if convertErr != nil {
		return lyricsResult{status: domain.LyricsFailed, attempts: attempts, failures: failures, err: convertErr}
	}
	if lrc == "" {
		return lyricsResult{status: domain.LyricsFailed, attempts: attempts, failures: failures}
	}
	return lyricsResult{
		lyrics:   trackLyrics{lrc: lrc, ttml: ttmlSidecar(doc)},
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
	doc, lyricsAttempts, err := retryValue(ctx, r.maxAttempts(), retryBackoff, func(attempt int) (string, error) {
		d.setItemAttempt(ctx, r.reporter, item, "lyrics", attempt, attempts, fmt.Sprintf("Fetching lyrics (%d/%d)", attempt, attempts))
		return fetchLyricsDocument(ctx, r.media, r.song.ID, d.cfg, r.song.PlainLyricsOnly)
	}, func(failure retryFailure) {
		d.setRetryFailure(ctx, r.reporter, item, "lyrics", "lyrics", failure)
		d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "lyrics", "", failure)
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		item.LyricsStatus = domain.LyricsFailed
		if errors.As(err, new(lyricsNotFoundError)) {
			item.StatusMessage = "The wrapper found no lyrics for this track; continuing without lyrics"
		} else {
			item.StatusMessage = "Lyrics fetch retries exhausted; continuing without embedded lyrics: " + err.Error()
		}
		_ = r.reporter.UpdateItem(ctx, item)
		return nil
	}
	lrc, convertErr := lyricsLRC(doc, cfg.LyricsTiming == "word", cfg.LyricsExtras)
	switch {
	case convertErr != nil:
		item.LyricsStatus = domain.LyricsFailed
		item.StatusMessage = "Lyrics conversion failed; continuing without embedded lyrics: " + convertErr.Error()
		_ = r.reporter.UpdateItem(ctx, item)
	case lrc == "":
		item.LyricsStatus = domain.LyricsFailed
		item.StatusMessage = "Lyrics fetch returned an empty document; continuing without embedded lyrics"
		_ = r.reporter.UpdateItem(ctx, item)
	default:
		r.lyrics = trackLyrics{lrc: lrc}
		r.lyrics.ttml = ttmlSidecar(doc)
		item.LyricsStatus = domain.LyricsFetched
		_ = r.reporter.UpdateItem(ctx, item)
		if lyricsAttempts > 1 {
			d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "lyrics", "", lyricsAttempts)
		}
	}
	return nil
}

// ttmlSidecar is the document the .ttml sidecar holds: doc itself when it is
// TTML with timing, "" for plain text, whether bare or wrapped in TTML that
// declares itunes:timing="None", which has nothing to sync.
func ttmlSidecar(doc string) string {
	return amlyrics.TTMLSidecar(doc)
}

// lyricsLRC renders the lyrics document as LRC via amcore-go/lyrics.
func lyricsLRC(doc string, word bool, extras []string) (string, error) {
	return amlyrics.ToLRC(doc, amlyrics.LRCOptions{
		WordTiming:    word,
		Translation:   slices.Contains(extras, "translation"),
		Pronunciation: slices.Contains(extras, "pronunciation"),
	})
}
