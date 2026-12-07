package media

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/wrapper"
)

// TTML-to-LRC conversion and sidecar filtering are tested in amcore-go/lyrics.
// This test covers amdl-owned fetchLyricsDocument fallback (syllable=true 404 ->
// syllable=false) and non-retryable lyricsNotFoundError handling.
func TestFetchLyricsAsksForPlainTextOnceAfterAWordTimedMiss(t *testing.T) {
	t.Parallel()
	notFound := &wrapper.ReplyError{Endpoint: "/lyrics", HTTPStatus: http.StatusOK, Code: http.StatusNotFound, Msg: "lyrics not found"}
	cases := []struct {
		name  string
		plain string
		want  domain.LyricsStatus
	}{
		{name: "plain text", plain: "first line\nsecond line", want: domain.LyricsFetched},
		{name: "no lyrics", want: domain.LyricsFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var syllables []bool
				cfg := realEnrichAACLCConfig(t)
				cfg.Download.MaxAttempts = 3
				cfg.Download.EmbedCover = false
				downloader := newTestDownloader(&Downloader{
					cfg:     cfg,
					catalog: fakeDownloaderCatalog{song: applemusic.Song{ID: "song-1", Name: "One", HasLyrics: true}},
					wrapper: fakeDownloaderWrapper{lyricsFor: func(opts wrapper.LyricsRequestOptions) (string, error) {
						syllables = append(syllables, opts.Syllable)
						if opts.Syllable || tc.plain == "" {
							return "", notFound
						}
						return tc.plain, nil
					}},
				})
				reporter := &recordingReporter{}
				item := domain.JobItem{ID: "item-1", JobID: "job-1", AdamID: "song-1"}
				if err := downloader.processTrackWithRealEnrich(context.Background(), domain.Job{ID: "job-1"}, item, applemusic.Song{ID: "song-1"}, "cn", applemusic.TypeAlbum, "Album", "album-1", 1, reporter); err != nil {
					t.Fatalf("processTrackWithRealEnrich = %v, want track to complete", err)
				}
				if want := []bool{true, false}; !slices.Equal(syllables, want) {
					t.Fatalf("requests by syllable = %v, want %v", syllables, want)
				}
				last := reporter.items[len(reporter.items)-1]
				if last.Status != domain.ItemCompleted || last.LyricsStatus != tc.want {
					t.Fatalf("status=%s lyrics_status=%q, want completed / %q", last.Status, last.LyricsStatus, tc.want)
				}
			})
		})
	}
}
