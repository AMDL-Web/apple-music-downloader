package recognize

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSignatureBinaryRoundTrip(t *testing.T) {
	t.Parallel()
	orig := Signature{
		SampleRateHz:  TargetSampleRate,
		NumberSamples: TargetSampleRate * 6,
		Bands: [4][]FrequencyPeak{
			{{FFTPass: 1, PeakMagnitude: 9000, CorrectedFreqBin: 1600}, {FFTPass: 310, PeakMagnitude: 10200, CorrectedFreqBin: 1900}},
			{{FFTPass: 4, PeakMagnitude: 8500, CorrectedFreqBin: 5000}},
			nil,
			{{FFTPass: 12, PeakMagnitude: 9200, CorrectedFreqBin: 36000}},
		},
	}

	uri, err := orig.EncodeURI()
	if err != nil {
		t.Fatalf("EncodeURI: %v", err)
	}
	got, err := DecodeURI(uri)
	if err != nil {
		t.Fatalf("DecodeURI: %v", err)
	}
	if got.SampleRateHz != orig.SampleRateHz || got.NumberSamples != orig.NumberSamples {
		t.Fatalf("header mismatch: got (%d, %d), want (%d, %d)", got.SampleRateHz, got.NumberSamples, orig.SampleRateHz, orig.NumberSamples)
	}
	for b := range 4 {
		if len(got.Bands[b]) != len(orig.Bands[b]) {
			t.Fatalf("band %d len=%d, want %d", b, len(got.Bands[b]), len(orig.Bands[b]))
		}
		for i := range orig.Bands[b] {
			if got.Bands[b][i] != orig.Bands[b][i] {
				t.Fatalf("band %d peak %d: got %+v, want %+v", b, i, got.Bands[b][i], orig.Bands[b][i])
			}
		}
	}
}

func TestGenerateExtractsPeaksAndSelectsLoudestWindow(t *testing.T) {
	t.Parallel()
	pcm := make([]int16, 24*TargetSampleRate)
	for i := 8 * TargetSampleRate; i < 20*TargetSampleRate; i++ {
		ts := float64(i) / float64(TargetSampleRate)
		v := 0.35*math.Sin(2*math.Pi*440*ts) +
			0.30*math.Sin(2*math.Pi*1100*ts) +
			0.25*math.Sin(2*math.Pi*2400*ts) +
			0.10*math.Sin(2*math.Pi*4100*ts)
		pcm[i] = int16(v * 24000)
	}

	wins, err := SelectWindows(pcm, 3)
	if err != nil {
		t.Fatalf("SelectWindows: %v", err)
	}
	if len(wins) == 0 {
		t.Fatal("expected at least 1 window")
	}
	if wins[0].StartSec < 4 || wins[0].StartSec > 10 {
		t.Fatalf("expected primary window around loud middle [4..10s], got %.1fs", wins[0].StartSec)
	}

	sig := Generate(wins[0].Samples)
	if sig.PeakCount() == 0 {
		t.Fatal("expected non-zero constellation peaks from multi-tone signal")
	}
	uri, err := sig.EncodeURI()
	if err != nil {
		t.Fatalf("EncodeURI: %v", err)
	}
	if _, err := DecodeURI(uri); err != nil {
		t.Fatalf("DecodeURI: %v", err)
	}
}

func TestResample48kTo16k(t *testing.T) {
	t.Parallel()
	const sr = 48000
	const dur = 4
	stereo := make([]float32, sr*dur*2)
	for i := range sr * dur {
		s := float32(0.55 * math.Sin(2*math.Pi*1000*float64(i)/sr))
		stereo[i*2] = s
		stereo[i*2+1] = s
	}
	pcm := DownmixAndResampleTo16k(stereo, 2, sr)
	wantLen := dur * TargetSampleRate
	if diff := len(pcm) - wantLen; diff < -16 || diff > 16 {
		t.Fatalf("got %d samples, want ~%d", len(pcm), wantLen)
	}
}

func TestShazamClientParsesMatchAndAppleMusicID(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"matches": [{"id": "555", "offset": 42.5}],
			"track": {
				"key": "555",
				"title": "Haruhikage",
				"subtitle": "MyGO!!!!!",
				"isrc": "jpp302300157",
				"images": {"coverarthq": "https://example.com/cover.jpg"},
				"hub": {
					"actions": [
						{"name": "apple", "type": "applemusicplay", "id": "1711819384"}
					]
				},
				"sections": [
					{"type": "SONG", "metadata": [{"title": "Album", "text": "Meisekiha"}]}
				]
			}
		}`))
	}))
	defer srv.Close()

	client := NewShazamClient(srv.Client())
	client.BaseURL = srv.URL

	sig := Signature{
		SampleRateHz:  TargetSampleRate,
		NumberSamples: TargetSampleRate * 4,
		Bands:         [4][]FrequencyPeak{{{FFTPass: 1, PeakMagnitude: 8000, CorrectedFreqBin: 2000}}},
	}
	m, err := client.RecognizeSignature(context.Background(), sig)
	if err != nil {
		t.Fatalf("RecognizeSignature: %v", err)
	}
	if !m.Matched || m.Title != "Haruhikage" || m.Artist != "MyGO!!!!!" || m.ISRC != "JPP302300157" || m.AppleMusicID != "1711819384" || m.Album != "Meisekiha" || m.OffsetSec != 42.5 {
		t.Fatalf("unexpected match: %+v", m)
	}
}
