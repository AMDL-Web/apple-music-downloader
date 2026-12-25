package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/recognize"

	"amdl/internal/applemusic"
	"amdl/internal/usertoken"
)

func TestRecognizeSignaturesEnrichesCatalogByISRC(t *testing.T) {
	t.Parallel()
	cat := &fakeCatalog{
		t: t,
		isrcSongs: []applemusic.Song{
			{
				ID:               "1707581765",
				Name:             "アイドル",
				ArtistName:       "YOASOBI",
				AlbumName:        "THE BOOK 3",
				AlbumID:          "1707581658",
				DurationInMillis: 213000,
				ISRC:             "JPP302300157",
				AudioTraits:      []string{"lossless", "hi-res-lossless"},
				ArtworkURL:       "https://example.com/idol.jpg",
			},
		},
	}
	srv := newServer(t, Deps{Catalog: cat})
	srv.accountStorefront = func(context.Context) (string, error) { return "jp", nil }
	srv.recognizeFn = func(_ context.Context, sigs []recognize.EncodedSignature) (recognize.Match, error) {
		if len(sigs) != 1 {
			t.Fatalf("got %d signatures, want 1", len(sigs))
		}
		return recognize.Match{
			Matched:      true,
			ShazamKey:    "660972515",
			Title:        "Idol",
			Artist:       "YOASOBI",
			ISRC:         "JPP302300157",
			AppleMusicID: "1707581765",
			OffsetSec:    61.5,
		}, nil
	}

	sig := recognize.Signature{
		SampleRateHz:  recognize.TargetSampleRate,
		NumberSamples: recognize.TargetSampleRate * 4,
		Bands:         [4][]recognize.FrequencyPeak{{{FFTPass: 1, PeakMagnitude: 9000, CorrectedFreqBin: 2000}}},
	}
	uri, err := sig.EncodeURI()
	if err != nil {
		t.Fatalf("EncodeURI: %v", err)
	}
	body, _ := json.Marshal(recognizeSignaturesRequest{
		Storefront: "jp",
		Signatures: []recognize.EncodedSignature{{URI: uri, SampleMS: 4000}},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/recognize", bytes.NewReader(body))
	srv.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got recognizeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !got.Matched || got.Storefront != "jp" || got.Song == nil {
		t.Fatalf("unexpected response: %+v", got)
	}
	if got.Song.Name != "アイドル" || got.Song.ID != "1707581765" || got.Song.AlbumID != "1707581658" {
		t.Fatalf("unexpected catalog song: %+v", got.Song)
	}
}

func TestRankRecognizedHitsFiltersDirtyISRCAndPrefersQualityAndLibrary(t *testing.T) {
	t.Parallel()
	inLib := true
	hits := []*searchHit{
		{ID: "1", Name: "Cruel Summer", ArtistName: "Taylor Swift", AudioTraits: []string{"lossless"}},
		{ID: "2", Name: "Fancy (Slowed)", ArtistName: "Random Bootleg", AudioTraits: []string{"lossless"}},
		{ID: "3", Name: "Cruel Summer", ArtistName: "Taylor Swift", AudioTraits: []string{"lossless", "atmos", "hi-res-lossless"}, InAppleLibrary: &inLib},
	}
	got := rankRecognizedHits(hits, recognize.Match{
		Title:        "Cruel Summer",
		Artist:       "Taylor Swift",
		AppleMusicID: "1",
	})
	if len(got) != 2 {
		t.Fatalf("expected dirty ISRC collision filtered out, got %d items: %+v", len(got), got)
	}
	if got[0].ID != "3" || got[1].ID != "1" {
		t.Fatalf("unexpected ranking order: got [%s, %s], want [3, 1]", got[0].ID, got[1].ID)
	}
}

func TestRankRecognizedHitsDeprioritizesEditionsShorterThanOffset(t *testing.T) {
	t.Parallel()
	hits := []*searchHit{
		{ID: "tv", Name: "Song -TV ver.-", ArtistName: "Aimer", DurationMS: 91000, AudioTraits: []string{"hi-res-lossless", "lossless"}},
		{ID: "full", Name: "Song", ArtistName: "Aimer", DurationMS: 185000, AudioTraits: []string{"lossless"}},
	}
	got := rankRecognizedHits(hits, recognize.Match{
		Title:        "Song",
		Artist:       "Aimer",
		AppleMusicID: "tv",
		OffsetSec:    95.0,
	})
	if len(got) != 2 || got[0].ID != "full" {
		t.Fatalf("expected full edition covering 95s offset first, got %+v", got)
	}
}

func TestRecognizeSignaturesMergesCanonicalAppleMusicIDWhenISRCOmitsIt(t *testing.T) {
	t.Parallel()
	cat := &fakeCatalog{
		t: t,
		isrcSongs: []applemusic.Song{
			{
				ID:               "1579584752",
				Name:             "Come Away with Me",
				ArtistName:       "Norah Jones",
				AlbumName:        "2000s Country Hits",
				DurationInMillis: 197453,
				AudioTraits:      []string{"lossless", "atmos"},
			},
		},
		song: &applemusic.Song{
			ID:               "1624174098",
			Name:             "Come Away with Me",
			ArtistName:       "Norah Jones",
			AlbumName:        "Come Away with Me (Remastered)",
			DurationInMillis: 198227,
			AudioTraits:      []string{"lossless", "hi-res-lossless", "atmos"},
		},
	}
	srv := newServer(t, Deps{Catalog: cat})
	srv.accountStorefront = func(context.Context) (string, error) { return "jp", nil }
	srv.recognizeFn = func(_ context.Context, _ []recognize.EncodedSignature) (recognize.Match, error) {
		return recognize.Match{
			Matched:      true,
			ShazamKey:    "111",
			Title:        "Come Away with Me",
			Artist:       "Norah Jones",
			ISRC:         "USBN20100756",
			AppleMusicID: "1624174098",
			OffsetSec:    50.1,
		}, nil
	}

	sig := recognize.Signature{
		SampleRateHz:  recognize.TargetSampleRate,
		NumberSamples: recognize.TargetSampleRate * 4,
		Bands:         [4][]recognize.FrequencyPeak{{{FFTPass: 1, PeakMagnitude: 9000, CorrectedFreqBin: 2000}}},
	}
	uri, err := sig.EncodeURI()
	if err != nil {
		t.Fatalf("EncodeURI: %v", err)
	}
	body, _ := json.Marshal(recognizeSignaturesRequest{
		Storefront: "jp",
		Signatures: []recognize.EncodedSignature{{URI: uri, SampleMS: 4000}},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/recognize", bytes.NewReader(body))
	srv.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got recognizeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Song == nil || got.Song.ID != "1624174098" {
		t.Fatalf("expected canonical Hi-Res Remastered ID 1624174098, got %+v", got.Song)
	}
	if len(got.Editions) != 1 || got.Editions[0].ID != "1579584752" {
		t.Fatalf("expected ISRC edition retained in Editions, got %+v", got.Editions)
	}
}

type storefrontRecognizeCatalog struct {
	*fakeCatalog
	byISRC func(ctx context.Context, storefront, isrc string) ([]applemusic.Song, error)
	byID   func(ctx context.Context, storefront, id string) (applemusic.Song, error)
}

func (c *storefrontRecognizeCatalog) SongsByISRC(ctx context.Context, storefront, isrc string) ([]applemusic.Song, error) {
	if c.byISRC != nil {
		return c.byISRC(ctx, storefront, isrc)
	}
	return nil, nil
}

func (c *storefrontRecognizeCatalog) SongMetadata(ctx context.Context, storefront, id string) (applemusic.Song, error) {
	if c.byID != nil {
		return c.byID(ctx, storefront, id)
	}
	return applemusic.Song{}, errors.New("not found")
}

func testRecognizeBody(t *testing.T, storefront string) []byte {
	t.Helper()
	sig := recognize.Signature{
		SampleRateHz:  recognize.TargetSampleRate,
		NumberSamples: recognize.TargetSampleRate * 4,
		Bands:         [4][]recognize.FrequencyPeak{{{FFTPass: 1, PeakMagnitude: 9000, CorrectedFreqBin: 2000}}},
	}
	uri, err := sig.EncodeURI()
	if err != nil {
		t.Fatalf("EncodeURI: %v", err)
	}
	body, err := json.Marshal(recognizeSignaturesRequest{
		Storefront: storefront,
		Signatures: []recognize.EncodedSignature{{URI: uri, SampleMS: 4000}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return body
}

func TestRecognizeFallbackPrefersServedAccountsAndCancelsLowerPriority(t *testing.T) {
	t.Parallel()

	jpStarted := make(chan struct{})
	gbStarted := make(chan struct{})
	gbCanceled := make(chan struct{})
	usFinished := make(chan struct{})
	releaseJP := make(chan struct{})

	var (
		mu      sync.Mutex
		queried []string
	)
	recordSF := func(sf string) {
		mu.Lock()
		queried = append(queried, sf)
		mu.Unlock()
	}

	cat := &storefrontRecognizeCatalog{
		fakeCatalog: &fakeCatalog{t: t},
		byISRC: func(ctx context.Context, sf, _ string) ([]applemusic.Song, error) {
			recordSF(sf)
			switch sf {
			case "cn":
				return nil, nil
			case "jp":
				close(jpStarted)
				<-releaseJP
				return []applemusic.Song{{
					ID:         "1707581765",
					Name:       "アイドル",
					ArtistName: "YOASOBI",
					AlbumName:  "THE BOOK 3",
					AlbumID:    "1707581658",
					ISRC:       "JPP302300157",
				}}, nil
			case "gb":
				close(gbStarted)
				<-ctx.Done()
				close(gbCanceled)
				return nil, ctx.Err()
			case "tw":
				return nil, nil
			case "us":
				defer close(usFinished)
				return []applemusic.Song{{
					ID:         "9999999999",
					Name:       "Idol (US)",
					ArtistName: "YOASOBI",
					AlbumName:  "THE BOOK 3",
					AlbumID:    "9999999990",
					ISRC:       "JPP302300157",
				}}, nil
			default:
				return nil, nil
			}
		},
	}

	tokens := usertoken.New()
	tokens.SetAccounts([]usertoken.Account{
		{ID: "acct-cn", Region: "cn", Position: 0, Active: true},
		{ID: "acct-jp", Region: "jp", Position: 1, Active: true},
		{ID: "acct-kr", Region: "kr", Position: 2, Active: false},
	})
	tokens.SetExtraRegions([]string{"tw", "gb"})

	srv := newServer(t, Deps{Catalog: cat, Tokens: tokens})
	srv.recognizeFn = func(_ context.Context, _ []recognize.EncodedSignature) (recognize.Match, error) {
		return recognize.Match{
			Matched:      true,
			ShazamKey:    "660972515",
			Title:        "Idol",
			Artist:       "YOASOBI",
			ISRC:         "JPP302300157",
			AppleMusicID: "1707581765",
		}, nil
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/recognize", bytes.NewReader(testRecognizeBody(t, "")))
		srv.Routes().ServeHTTP(rec, req)
		done <- rec
	}()

	// Verify jp, gb, and us run concurrently and us finishing early does not
	// preempt higher-priority jp.
	for _, ch := range []chan struct{}{jpStarted, gbStarted, usFinished} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for parallel fallback probes")
		}
	}
	close(releaseJP)

	select {
	case <-gbCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected lower-priority gb probe to be canceled once jp matched")
	}

	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for recognize response")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got recognizeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !got.Matched || got.Storefront != "jp" || got.Song == nil || got.Song.ID != "1707581765" {
		t.Fatalf("got storefront=%q song=%+v, want jp / 1707581765", got.Storefront, got.Song)
	}

	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(queried, "kr") {
		t.Fatalf("inactive account storefront kr must not be queried, queried=%v", queried)
	}
}

func TestRecognizePrimaryHitSkipsFallbackAndPrimaryUSChecksSecondaryAccounts(t *testing.T) {
	t.Parallel()

	tokens := usertoken.New()
	tokens.SetAccounts([]usertoken.Account{
		{ID: "acct-us", Region: "us", Position: 0, Active: true},
		{ID: "acct-jp", Region: "jp", Position: 1, Active: true},
	})

	var (
		mu      sync.Mutex
		queried []string
		usHit   bool
	)
	cat := &storefrontRecognizeCatalog{
		fakeCatalog: &fakeCatalog{t: t},
		byISRC: func(_ context.Context, sf, _ string) ([]applemusic.Song, error) {
			mu.Lock()
			queried = append(queried, sf)
			hitUS := usHit
			mu.Unlock()
			if sf == "us" && hitUS {
				return []applemusic.Song{{ID: "111", Name: "US Track", ArtistName: "Artist"}}, nil
			}
			if sf == "jp" {
				return []applemusic.Song{{ID: "222", Name: "JP Track", ArtistName: "Artist"}}, nil
			}
			return nil, nil
		},
	}

	srv := newServer(t, Deps{Catalog: cat, Tokens: tokens})
	srv.recognizeFn = func(_ context.Context, _ []recognize.EncodedSignature) (recognize.Match, error) {
		return recognize.Match{Matched: true, Title: "Track", Artist: "Artist", ISRC: "JPTEST000001"}, nil
	}

	// 1. Primary "us" misses -> falls back to secondary active account "jp".
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/recognize", bytes.NewReader(testRecognizeBody(t, "us")))
	srv.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got recognizeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Storefront != "jp" || got.Song == nil || got.Song.ID != "222" {
		t.Fatalf("got storefront=%q song=%+v, want jp / 222", got.Storefront, got.Song)
	}

	// 2. Primary "us" hits -> zero fallback storefronts queried.
	mu.Lock()
	queried = nil
	usHit = true
	mu.Unlock()

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/recognize", bytes.NewReader(testRecognizeBody(t, "us")))
	srv.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotQueried := append([]string(nil), queried...)
	mu.Unlock()
	if !slices.Equal(gotQueried, []string{"us"}) {
		t.Fatalf("primary hit queried %v, want only [us]", gotQueried)
	}
}

func TestRecognizeFallbackCapsParallelismAndFallsBackToUS(t *testing.T) {
	t.Parallel()

	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
	)
	gate := make(chan struct{})
	firstWaveReady := make(chan struct{})

	cat := &storefrontRecognizeCatalog{
		fakeCatalog: &fakeCatalog{t: t},
		byISRC: func(_ context.Context, sf, _ string) ([]applemusic.Song, error) {
			if sf == "cn" {
				return nil, nil
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur == recognizeFallbackParallelism {
				select {
				case <-firstWaveReady:
				default:
					close(firstWaveReady)
				}
			}
			defer inFlight.Add(-1)
			<-gate
			if sf == "us" {
				return []applemusic.Song{{ID: "333", Name: "Fallback US", ArtistName: "Artist"}}, nil
			}
			return nil, nil
		},
	}

	tokens := usertoken.New()
	tokens.SetAccounts([]usertoken.Account{{ID: "acct-cn", Region: "cn", Position: 0, Active: true}})
	tokens.SetExtraRegions([]string{"au", "de", "fr", "gb", "hk", "tw"})

	srv := newServer(t, Deps{Catalog: cat, Tokens: tokens})
	srv.recognizeFn = func(_ context.Context, _ []recognize.EncodedSignature) (recognize.Match, error) {
		return recognize.Match{Matched: true, Title: "Fallback US", Artist: "Artist", ISRC: "USTEST000001"}, nil
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/recognize", bytes.NewReader(testRecognizeBody(t, "cn")))
		srv.Routes().ServeHTTP(rec, req)
		done <- rec
	}()

	select {
	case <-firstWaveReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for bounded fallback wave to saturate")
	}
	close(gate)

	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fallback response")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got recognizeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Storefront != "us" || got.Song == nil || got.Song.ID != "333" {
		t.Fatalf("got storefront=%q song=%+v, want us / 333", got.Storefront, got.Song)
	}
	if peak := maxInFlight.Load(); peak != recognizeFallbackParallelism {
		t.Fatalf("max parallel fallback probes = %d, want %d", peak, recognizeFallbackParallelism)
	}
}
