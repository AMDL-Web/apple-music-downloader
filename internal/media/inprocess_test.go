package media

import (
	"context"
	"errors"
	"slices"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

const inProcessTestToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// recordingPlayback is a playbackClient that records the requests it got and
// answers with the configured results.
type recordingPlayback struct {
	calls         *callLog
	storefront    string
	storefrontErr error
	lyrics        string
	lyricsErr     error
	// lyricsArgs receives the storefront and language SongLyrics was given.
	lyricsArgs *[2]string
}

func (p recordingPlayback) record(call, token string) {
	if token != inProcessTestToken {
		call += " with another token"
	}
	p.calls.add(call)
}

func (p recordingPlayback) AccountStorefront(_ context.Context, token string) (string, error) {
	p.record("storefront", token)
	return p.storefront, p.storefrontErr
}

func (p recordingPlayback) SongLyrics(_ context.Context, token, storefront, _, language string) (string, error) {
	p.record("lyrics", token)
	if p.lyricsArgs != nil {
		*p.lyricsArgs = [2]string{storefront, language}
	}
	return p.lyrics, p.lyricsErr
}

type tokenRejected struct{}

func (tokenRejected) Error() string           { return "token rejected" }
func (tokenRejected) UserTokenRejected() bool { return true }
func (tokenRejected) NonRetryable() bool      { return true }

type notFound struct{}

func (notFound) Error() string      { return "404" }
func (notFound) NotFound() bool     { return true }
func (notFound) NonRetryable() bool { return true }

var errApple5xx = errors.New("Apple Music request failed: 503 Service Unavailable")

func inProcessDownloader(token string, playback playbackClient, calls *callLog) *Downloader {
	cfg := config.Default()
	cfg.Catalog.Language = "ja"
	return newTestDownloader(&Downloader{
		cfg:      cfg,
		tokens:   usertoken.NewReading(func(string) (string, error) { return token, nil }),
		playback: playback,
		wrapper: fakeDownloaderWrapper{
			lyrics: "wrapper lyrics doc",
			calls:  calls,
		},
	})
}

func TestInProcessRequestsPickTheirRoute(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		token    string
		playback func(*callLog) playbackClient
		want     []string
		// wantErr names the error lyrics returns.
		wantErr error
	}{
		{
			name:  "no media-user-token goes to the wrapper",
			token: "",
			playback: func(calls *callLog) playbackClient {
				return recordingPlayback{calls: calls}
			},
			want: []string{"wrapper lyrics"},
		},
		{
			name:     "no in-process client goes to the wrapper",
			token:    inProcessTestToken,
			playback: func(*callLog) playbackClient { return nil },
			want:     []string{"wrapper lyrics"},
		},
		{
			name:  "a media-user-token asks Apple directly",
			token: inProcessTestToken,
			playback: func(calls *callLog) playbackClient {
				return recordingPlayback{calls: calls, storefront: "cn", lyrics: "<tt/>"}
			},
			want: []string{"storefront", "lyrics"},
		},
		{
			name:  "a rejected token falls back to the wrapper",
			token: inProcessTestToken,
			playback: func(calls *callLog) playbackClient {
				return recordingPlayback{calls: calls, storefront: "cn", lyricsErr: tokenRejected{}}
			},
			want: []string{"storefront", "lyrics", "wrapper lyrics"},
		},
		{
			name:  "a transient Apple failure is returned for the pipeline's retries",
			token: inProcessTestToken,
			playback: func(calls *callLog) playbackClient {
				return recordingPlayback{calls: calls, storefront: "cn", lyricsErr: errApple5xx}
			},
			want:    []string{"storefront", "lyrics"},
			wantErr: errApple5xx,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := &callLog{}
			d := inProcessDownloader(tc.token, tc.playback(calls), calls)
			ctx := context.Background()
			if _, err := (realMedia{d: d}).lyrics(ctx, "1", lyricsRequest(d.cfg, true)); !errors.Is(err, tc.wantErr) {
				t.Fatalf("lyrics error = %v, want %v", err, tc.wantErr)
			}
			if !slices.Equal(calls.list(), tc.want) {
				t.Fatalf("requests = %q, want %q", calls.list(), tc.want)
			}
		})
	}
}

// Apple answers a rejected token on syllable-lyrics with the same 404 as a
// song without lyrics, so a 404, an empty answer or an unreadable account
// storefront all leave the lyrics to the wrapper.
func TestInProcessLyricsFallBackToTheWrapper(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		playback recordingPlayback
		want     []string
	}{
		{"not found", recordingPlayback{storefront: "cn", lyricsErr: notFound{}}, []string{"storefront", "lyrics", "wrapper lyrics"}},
		{"no document", recordingPlayback{storefront: "cn", lyricsErr: applemusic.ErrNoLyrics}, []string{"storefront", "lyrics", "wrapper lyrics"}},
		{"storefront unreadable", recordingPlayback{storefrontErr: errApple5xx}, []string{"storefront", "wrapper lyrics"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := &callLog{}
			tc.playback.calls = calls
			d := inProcessDownloader(inProcessTestToken, tc.playback, calls)
			doc, err := (realMedia{d: d}).lyrics(context.Background(), "1", lyricsRequest(d.cfg, true))
			if err != nil || doc != "wrapper lyrics doc" {
				t.Fatalf("lyrics = (%q, %v), want the wrapper's document", doc, err)
			}
			if !slices.Equal(calls.list(), tc.want) {
				t.Fatalf("requests = %q, want %q", calls.list(), tc.want)
			}
		})
	}
}

func TestInProcessLyricsUseTheAccountStorefrontAndCatalogLanguage(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	var args [2]string
	d := inProcessDownloader(inProcessTestToken, recordingPlayback{calls: calls, storefront: "jp", lyrics: "<tt/>", lyricsArgs: &args}, calls)
	if _, err := (realMedia{d: d}).lyrics(context.Background(), "1", lyricsRequest(d.cfg, true)); err != nil {
		t.Fatal(err)
	}
	if args != [2]string{"jp", "ja"} {
		t.Fatalf("SongLyrics got storefront and language %q, want the account's jp and catalog.language ja", args)
	}

	// Default empty catalog.language forwards "" so SongLyrics follows the account storefront.
	d.cfg.Catalog.Language = ""
	if _, err := (realMedia{d: d}).lyrics(context.Background(), "1", lyricsRequest(d.cfg, true)); err != nil {
		t.Fatal(err)
	}
	if args != [2]string{"jp", ""} {
		t.Fatalf("SongLyrics got storefront and language %q, want empty language to follow storefront", args)
	}
}

// The syllable=0 request only follows a wrapper 404 for the word-timed one,
// so it always goes to the wrapper.
func TestLineTimedLyricsRequestGoesToTheWrapper(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	d := inProcessDownloader(inProcessTestToken, recordingPlayback{calls: calls, storefront: "cn", lyrics: "<tt/>"}, calls)
	if _, err := (realMedia{d: d}).lyrics(context.Background(), "1", lyricsRequest(d.cfg, false)); err != nil {
		t.Fatal(err)
	}
	if want := []string{"wrapper lyrics"}; !slices.Equal(calls.list(), want) {
		t.Fatalf("requests = %q, want %q", calls.list(), want)
	}
}

type storefrontLangPlayback struct {
	recordingPlayback
	langs   map[string]string
	langErr error
	lookups *[]string
}

func (p storefrontLangPlayback) StorefrontDefaultLanguage(_ context.Context, storefront string) (string, error) {
	if p.lookups != nil {
		*p.lookups = append(*p.lookups, storefront)
	}
	if p.langErr != nil {
		return "", p.langErr
	}
	return p.langs[storefront], nil
}

func TestWrapperOnlyLyricsResolvesStorefrontDefaultLanguage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Wrapper-lite without GET /token serving a non-English storefront ("cn")
	// with blank catalog.language ("follow storefront") resolves "zh-Hans-CN".
	var gotOpts []wrapper.LyricsRequestOptions
	var lookups []string
	cfg := config.Default()
	cfg.Catalog.Language = ""
	d := newTestDownloader(&Downloader{
		cfg: cfg,
		playback: storefrontLangPlayback{
			recordingPlayback: recordingPlayback{calls: &callLog{}},
			langs:             map[string]string{"cn": "zh-Hans-CN", "jp": "ja"},
			lookups:           &lookups,
		},
		wrapper: fakeDownloaderWrapper{
			status: wrapper.Status{Ready: true, LoggedIn: true, Regions: []string{"cn"}},
			lyricsFor: func(opts wrapper.LyricsRequestOptions) (string, error) {
				gotOpts = append(gotOpts, opts)
				return "<tt/>", nil
			},
		},
	})
	if _, err := (realMedia{d: d}).lyrics(ctx, "1", lyricsRequest(d.cfg, true)); err != nil {
		t.Fatal(err)
	}
	if _, err := (realMedia{d: d}).lyricsPlain(ctx, "1", d.cfg.Catalog.Language); err != nil {
		t.Fatal(err)
	}
	if len(gotOpts) != 2 || gotOpts[0].Language != "zh-Hans-CN" || !gotOpts[0].Syllable || gotOpts[1].Language != "zh-Hans-CN" || gotOpts[1].Syllable {
		t.Fatalf("wrapper lyrics opts = %+v, want zh-Hans-CN for both syllable and plain", gotOpts)
	}

	// Explicit catalog.language overrides storefront lookup completely.
	lookups = nil
	gotOpts = nil
	d.cfg.Catalog.Language = "en-US"
	if _, err := (realMedia{d: d}).lyrics(ctx, "1", lyricsRequest(d.cfg, true)); err != nil {
		t.Fatal(err)
	}
	if len(lookups) != 0 || len(gotOpts) != 1 || gotOpts[0].Language != "en-US" {
		t.Fatalf("explicit override got lookups=%v opts=%+v, want no lookup and en-US", lookups, gotOpts)
	}

	// In-process fallback after a rejected token also forwards the storefront default.
	gotOpts = nil
	d.cfg.Catalog.Language = ""
	d.tokens = usertoken.NewReading(func(string) (string, error) { return inProcessTestToken, nil })
	d.playback = storefrontLangPlayback{
		recordingPlayback: recordingPlayback{calls: &callLog{}, storefront: "jp", lyricsErr: tokenRejected{}},
		langs:             map[string]string{"jp": "ja"},
	}
	if _, err := (realMedia{d: d}).lyrics(ctx, "1", lyricsRequest(d.cfg, true)); err != nil {
		t.Fatal(err)
	}
	if len(gotOpts) != 1 || gotOpts[0].Language != "ja" {
		t.Fatalf("fallback wrapper lyrics opts = %+v, want ja", gotOpts)
	}

	// Storefront language lookup errors degrade cleanly to "" without failing lyrics.
	gotOpts = nil
	d.tokens = nil
	d.playback = storefrontLangPlayback{
		recordingPlayback: recordingPlayback{calls: &callLog{}},
		langErr:           errApple5xx,
	}
	if _, err := (realMedia{d: d}).lyrics(ctx, "1", lyricsRequest(d.cfg, true)); err != nil {
		t.Fatal(err)
	}
	if len(gotOpts) != 1 || gotOpts[0].Language != "" {
		t.Fatalf("lookup-error fallback opts = %+v, want empty language", gotOpts)
	}
}

type rejectingLyrics struct{ recordingPlayback }
type lyricsKey struct{}

func (r rejectingLyrics) SongLyrics(ctx context.Context, token, _, _, _ string) (string, error) {
	r.record("lyrics", token)
	if pass := usertoken.BoundPass(ctx, token); pass != nil {
		// The SDK passes request-scoped rejection information into renewal.
		if _, err := pass.Refresh(context.WithValue(ctx, lyricsKey{}, true), token); err != nil {
			return "", err
		}
	}
	return "", tokenRejected{}
}
func TestLyricsRefusalDoesNotRestartNativeExchangeInWrapper(t *testing.T) {
	t.Parallel()
	calls := &callLog{}
	d := inProcessDownloader("", rejectingLyrics{recordingPlayback{calls: calls, storefront: "jp"}}, calls)
	tokens := usertoken.New()
	defer tokens.Close()
	tokens.UseNative(usertoken.NativeSource{Fetch: func(ctx context.Context, _ string, force bool) (wrapper.TokenReply, error) {
		if force {
			if ctx.Value(lyricsKey{}) != true {
				t.Error("renewal lost rejection metadata")
			}
			calls.add("renew")
			return wrapper.TokenReply{MusicToken: inProcessTestToken + "B"}, nil
		}
		return wrapper.TokenReply{MusicToken: inProcessTestToken}, nil
	}})
	d.tokens = tokens
	_, err := (realMedia{d: d}).lyrics(t.Context(), "1", lyricsRequest(d.cfg, true))
	if !applemusic.IsUserTokenRejected(err) || !slices.Equal(calls.list(), []string{"storefront", "lyrics", "renew"}) {
		t.Fatalf("calls=%v err=%v", calls.list(), err)
	}
	if token, _ := tokens.Snapshot(tokens.DefaultAccount()); token.Value != "" {
		t.Fatal("second refused credential is still available")
	}
}
