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
