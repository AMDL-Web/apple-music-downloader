package applemusic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

const testUserToken = "user-token-value-0123456789"

// playbackClient answers every request but a token scrape with respond and
// keeps each request and its JSON body.
func playbackClient(t *testing.T, respond func(*http.Request) *http.Response) (*CatalogClient, *[]*http.Request, *[]map[string]any) {
	t.Helper()
	var reqs []*http.Request
	var bodies []map[string]any
	client := newTestClient(t, libraryConfig, func(req *http.Request) *http.Response {
		if resp, ok := scrapeResponse(req); ok {
			return resp
		}
		reqs = append(reqs, req)
		var body map[string]any
		if req.Body != nil {
			raw, _ := io.ReadAll(req.Body) // a test request body always reads
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Errorf("request body is not JSON: %v", err)
				}
			}
		}
		bodies = append(bodies, body)
		return respond(req)
	})
	return client, &reqs, &bodies
}

// assertNoSecrets fails when err's text repeats the media-user-token or the
// web JWT.
func assertNoSecrets(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if msg := err.Error(); strings.Contains(msg, testUserToken) || strings.Contains(msg, "cached-token") {
		t.Fatalf("error %q repeats a token", msg)
	}
}

func TestSongLyricsRequestShape(t *testing.T) {
	t.Parallel()
	client, reqs, _ := playbackClient(t, func(*http.Request) *http.Response {
		return jsonResponse(http.StatusOK, `{"data":[{"id":"1","type":"syllable-lyrics","attributes":{"ttmlLocalizations":"<tt itunes:timing=\"Word\"/>"}}]}`)
	})
	got, err := client.SongLyrics(context.Background(), testUserToken, "cn", "536115195", "zh-Hans_CN")
	if err != nil || got != `<tt itunes:timing="Word"/>` {
		t.Fatalf("SongLyrics = (%q, %v)", got, err)
	}
	req := (*reqs)[0]
	if req.Method != http.MethodGet || req.URL.Host != libraryHost || req.URL.Path != "/v1/catalog/cn/songs/536115195/syllable-lyrics" {
		t.Fatalf("request = %s %s", req.Method, req.URL)
	}
	q := req.URL.Query()
	if q.Get("l[lyrics]") != "zh-Hans_CN" || q.Get("extend") != "ttmlLocalizations" || q.Get("l[script]") != "en-Latn" {
		t.Fatalf("query = %v", q)
	}
	if req.Header.Get("Media-User-Token") != testUserToken || req.Header.Get("Origin") != libraryOrigin || req.Header.Get("Authorization") != "Bearer cached-token" {
		t.Fatal("syllable-lyrics needs the web JWT, Origin and Media-User-Token")
	}
	// Empty language without a cached account storefront default omits l[lyrics].
	if _, err := client.SongLyrics(context.Background(), testUserToken, "cn", "1", ""); err != nil {
		t.Fatal(err)
	}
	if q2 := (*reqs)[1].URL.Query(); q2.Has("l[lyrics]") || q2.Get("extend") != "ttmlLocalizations" || q2.Get("l[script]") != "en-Latn" {
		t.Fatalf("query with empty language = %v, want l[lyrics] omitted", q2)
	}
}

func TestSongLyricsEmptyLanguageUsesAccountDefaultLanguageTag(t *testing.T) {
	t.Parallel()
	cnToken := testUserToken
	jpToken := "jp-account-media-user-token-01234"
	client, reqs, _ := playbackClient(t, func(req *http.Request) *http.Response {
		if req.URL.Path == "/v1/me/storefront" {
			if req.Header.Get("Media-User-Token") == jpToken {
				return jsonResponse(http.StatusOK, `{"data":[{"id":"jp","type":"storefronts","attributes":{"defaultLanguageTag":"ja"}}]}`)
			}
			return jsonResponse(http.StatusOK, `{"data":[{"id":"cn","type":"storefronts","attributes":{"defaultLanguageTag":"zh-Hans-CN"}}]}`)
		}
		return jsonResponse(http.StatusOK, `{"data":[{"id":"1","type":"syllable-lyrics","attributes":{"ttmlLocalizations":"<tt/>"}}]}`)
	})
	ctx := context.Background()
	sfCN, err := client.AccountStorefront(ctx, cnToken)
	if err != nil || sfCN != "cn" {
		t.Fatalf("AccountStorefront(cn) = (%q, %v)", sfCN, err)
	}
	sfJP, err := client.AccountStorefront(ctx, jpToken)
	if err != nil || sfJP != "jp" {
		t.Fatalf("AccountStorefront(jp) = (%q, %v)", sfJP, err)
	}
	if _, err := client.SongLyrics(ctx, cnToken, sfCN, "1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SongLyrics(ctx, jpToken, sfJP, "1", ""); err != nil {
		t.Fatal(err)
	}
	// An explicit language still overrides the storefront default.
	if _, err := client.SongLyrics(ctx, cnToken, sfCN, "1", "en-US"); err != nil {
		t.Fatal(err)
	}
	if got := (*reqs)[2].URL.Query().Get("l[lyrics]"); got != "zh-Hans-CN" {
		t.Fatalf("cn l[lyrics] = %q, want zh-Hans-CN", got)
	}
	if got := (*reqs)[3].URL.Query().Get("l[lyrics]"); got != "ja" {
		t.Fatalf("jp l[lyrics] = %q, want ja", got)
	}
	if got := (*reqs)[4].URL.Query().Get("l[lyrics]"); got != "en-US" {
		t.Fatalf("explicit override l[lyrics] = %q, want en-US", got)
	}
}

func TestStorefrontDefaultLanguageCachesPerStorefront(t *testing.T) {
	t.Parallel()
	client, reqs, _ := playbackClient(t, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/v1/storefronts/cn":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"cn","type":"storefronts","attributes":{"defaultLanguageTag":"zh-Hans-CN"}}]}`)
		case "/v1/storefronts/jp":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"jp","type":"storefronts","attributes":{"defaultLanguageTag":"ja"}}]}`)
		case "/v1/me/storefront":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"tw","type":"storefronts","attributes":{"defaultLanguageTag":"zh-Hant-TW"}}]}`)
		default:
			return jsonResponse(http.StatusNotFound, `{}`)
		}
	})
	ctx := context.Background()
	if _, err := client.StorefrontDefaultLanguage(ctx, "invalid"); err == nil {
		t.Fatal("StorefrontDefaultLanguage accepted invalid storefront")
	}
	for range 2 {
		if got, err := client.StorefrontDefaultLanguage(ctx, "CN"); err != nil || got != "zh-Hans-CN" {
			t.Fatalf("StorefrontDefaultLanguage(cn) = (%q, %v)", got, err)
		}
		if got, err := client.StorefrontDefaultLanguage(ctx, "jp"); err != nil || got != "ja" {
			t.Fatalf("StorefrontDefaultLanguage(jp) = (%q, %v)", got, err)
		}
	}
	if len(*reqs) != 2 {
		t.Fatalf("requests = %d, want 2 (one per storefront)", len(*reqs))
	}
	// AccountStorefront seeds the storefront language cache too.
	if sf, err := client.AccountStorefront(ctx, testUserToken); err != nil || sf != "tw" {
		t.Fatalf("AccountStorefront = (%q, %v)", sf, err)
	}
	if got, err := client.StorefrontDefaultLanguage(ctx, "tw"); err != nil || got != "zh-Hant-TW" {
		t.Fatalf("StorefrontDefaultLanguage(tw) = (%q, %v)", got, err)
	}
	if len(*reqs) != 3 {
		t.Fatalf("requests = %d, want 3 (tw served from AccountStorefront cache)", len(*reqs))
	}
}

func TestSongLyricsAnswers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		status   int
		body     string
		want     string
		notFound bool
		noLyrics bool
	}{
		{"plain text", http.StatusOK, `{"data":[{"attributes":{"text":"first line"}}]}`, "first line", false, false},
		{"empty", http.StatusOK, `{"data":[{"attributes":{}}]}`, "", false, true},
		{"no data", http.StatusOK, `{"data":[]}`, "", false, true},
		{"404", http.StatusNotFound, `{"errors":[{"status":"404","code":"40403","title":"No related resources"}]}`, "", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, _, _ := playbackClient(t, func(*http.Request) *http.Response {
				return jsonResponse(tc.status, tc.body)
			})
			got, err := client.SongLyrics(context.Background(), testUserToken, "cn", "1", "")
			assertNoSecrets(t, err)
			if got != tc.want || IsNotFound(err) != tc.notFound || errors.Is(err, ErrNoLyrics) != tc.noLyrics {
				t.Fatalf("SongLyrics = (%q, %v)", got, err)
			}
		})
	}
}

func TestAccountStorefrontIsReadOncePerToken(t *testing.T) {
	t.Parallel()
	client, reqs, _ := playbackClient(t, func(req *http.Request) *http.Response {
		if req.URL.Path != "/v1/me/storefront" || req.Header.Get("Media-User-Token") == "" {
			return jsonResponse(http.StatusBadRequest, `{}`)
		}
		return jsonResponse(http.StatusOK, `{"data":[{"id":"cn","type":"storefronts"}]}`)
	})
	ctx := context.Background()
	for _, token := range []string{testUserToken, "another-token-value-01234", testUserToken, "another-token-value-01234"} {
		if got, err := client.AccountStorefront(ctx, token); err != nil || got != "cn" {
			t.Fatalf("AccountStorefront = (%q, %v)", got, err)
		}
	}
	if len(*reqs) != 2 {
		t.Fatalf("requests = %d, want one per distinct token without multi-account thrashing", len(*reqs))
	}
}

func TestSongLyricsFallsBackToLineTimedLyricsEndpoint(t *testing.T) {
	t.Parallel()
	var paths []string
	client, _, _ := playbackClient(t, func(req *http.Request) *http.Response {
		paths = append(paths, req.URL.Path)
		if strings.HasSuffix(req.URL.Path, "/syllable-lyrics") {
			return jsonResponse(http.StatusNotFound, `{"errors":[{"status":"404"}]}`)
		}
		return jsonResponse(http.StatusOK, `{"data":[{"attributes":{"ttml":"<tt><body><p begin=\"0:01.000\">hello</p></body></tt>"}}]}`)
	})
	got, err := client.SongLyrics(context.Background(), testUserToken, "us", "123", "en")
	if err != nil || !strings.Contains(got, "hello") {
		t.Fatalf("SongLyrics fallback = (%q, %v)", got, err)
	}
	if len(paths) != 2 || !strings.HasSuffix(paths[0], "/syllable-lyrics") || !strings.HasSuffix(paths[1], "/lyrics") {
		t.Fatalf("paths = %v, want syllable-lyrics then lyrics", paths)
	}
}

func TestSongLyricsFallbackSurfacesNonMissErrors(t *testing.T) {
	t.Parallel()
	t.Run("404 then 403 surfaces token rejection", func(t *testing.T) {
		client, _, _ := playbackClient(t, func(req *http.Request) *http.Response {
			if strings.HasSuffix(req.URL.Path, "/syllable-lyrics") {
				return jsonResponse(http.StatusNotFound, `{"errors":[{"status":"404"}]}`)
			}
			return jsonResponse(http.StatusForbidden, `{"errors":[{"status":"403"}]}`)
		})
		_, err := client.SongLyrics(context.Background(), testUserToken, "us", "123", "en")
		assertNoSecrets(t, err)
		if !IsUserTokenRejected(err) || IsNotFound(err) {
			t.Fatalf("SongLyrics 404->403 err = %v, want token-rejected 403", err)
		}
	})

	t.Run("empty then 503 surfaces server error", func(t *testing.T) {
		client, _, _ := playbackClient(t, func(req *http.Request) *http.Response {
			if strings.HasSuffix(req.URL.Path, "/syllable-lyrics") {
				return jsonResponse(http.StatusOK, `{"data":[]}`)
			}
			return jsonResponse(http.StatusServiceUnavailable, `{}`)
		})
		client.retryDelay = func(http.Header) time.Duration { return 0 }
		_, err := client.SongLyrics(context.Background(), testUserToken, "us", "123", "en")
		assertNoSecrets(t, err)
		if err == nil || errors.Is(err, ErrNoLyrics) {
			t.Fatalf("SongLyrics empty->503 err = %v, want 503 error", err)
		}
	})

	t.Run("404 then empty preserves original 404", func(t *testing.T) {
		client, _, _ := playbackClient(t, func(req *http.Request) *http.Response {
			if strings.HasSuffix(req.URL.Path, "/syllable-lyrics") {
				return jsonResponse(http.StatusNotFound, `{"errors":[{"status":"404"}]}`)
			}
			return jsonResponse(http.StatusOK, `{"data":[]}`)
		})
		_, err := client.SongLyrics(context.Background(), testUserToken, "us", "123", "en")
		if !IsNotFound(err) {
			t.Fatalf("SongLyrics 404->empty err = %v, want original 404", err)
		}
	})

	t.Run("empty then 404 preserves original ErrNoLyrics", func(t *testing.T) {
		client, _, _ := playbackClient(t, func(req *http.Request) *http.Response {
			if strings.HasSuffix(req.URL.Path, "/syllable-lyrics") {
				return jsonResponse(http.StatusOK, `{"data":[]}`)
			}
			return jsonResponse(http.StatusNotFound, `{"errors":[{"status":"404"}]}`)
		})
		_, err := client.SongLyrics(context.Background(), testUserToken, "us", "123", "en")
		if !errors.Is(err, ErrNoLyrics) {
			t.Fatalf("SongLyrics empty->404 err = %v, want original ErrNoLyrics", err)
		}
	})
}

func TestSongLyricsSeesStorefrontCachedDirectlyBySDK(t *testing.T) {
	t.Parallel()
	client, reqs, _ := playbackClient(t, routes(map[string]string{
		"/v1/storefronts/jp":            `{"data":[{"id":"jp","attributes":{"defaultLanguageTag":"ja"}}]}`,
		"/v1/catalog/jp/songs/1/lyrics": `{"data":[{"attributes":{"text":"line"}}]}`,
	}))
	if _, err := client.api.Storefront(t.Context(), "jp"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SongLyricsWithHint(t.Context(), testUserToken, "jp", "1", "", true); err != nil {
		t.Fatal(err)
	}
	if len(*reqs) != 2 || (*reqs)[1].URL.Query().Get("l[lyrics]") != "ja" {
		t.Fatal("lyrics did not use the SDK storefront cache")
	}
}

func TestStorefrontRenewalSurvivesFirstPassCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		old, next := strings.Repeat("A", 32), strings.Repeat("B", 32)
		tokens := usertoken.New()
		defer tokens.Close()
		var forced int
		tokens.UseNative(usertoken.NativeSource{Fetch: func(_ context.Context, _ string, force bool) (wrapper.TokenReply, error) {
			if force {
				forced++
				return wrapper.TokenReply{MusicToken: next}, nil
			}
			return wrapper.TokenReply{MusicToken: old}, nil
		}})
		release := make(chan struct{})
		calls := 0
		c := newTestClient(t, libraryConfig, func(r *http.Request) *http.Response {
			calls++
			if r.Header.Get("Media-User-Token") == old {
				<-release
				return jsonResponse(http.StatusForbidden, "{}")
			}
			return jsonResponse(200, `{"data":[{"id":"jp"}]}`)
		})
		start := func() (*usertoken.Pass, context.CancelFunc, <-chan error) {
			pass := tokens.BeginPass(t.Context(), "one")
			if pass == nil {
				t.Fatal("no pass")
			}
			ctx, cancel := pass.Bind(t.Context())
			done := make(chan error, 1)
			go func() {
				sf, err := c.AccountStorefront(ctx, pass.Initial())
				if err == nil && sf != "jp" {
					err = errors.New("wrong storefront")
				}
				done <- err
			}()
			synctest.Wait()
			return pass, cancel, done
		}
		_, stop, first := start()
		follower, finish, second := start()
		defer finish()
		stop()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("first lookup: %v", err)
		}
		close(release)
		if err := <-second; err != nil || forced != 1 || calls != 2 || follower.Value() != next {
			t.Fatalf("surviving pass: err=%v, forced=%d, calls=%d, updated=%v", err, forced, calls, follower.Value() == next)
		}
	})
}
