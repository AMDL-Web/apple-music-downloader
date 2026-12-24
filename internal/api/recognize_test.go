package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/recognize"

	"amdl/internal/applemusic"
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
