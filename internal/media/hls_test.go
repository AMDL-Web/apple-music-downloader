package media

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// parseAttrs/absURL/parseMaster/SelectAudioVariant/FilterKeysForCodec are tested
// in amcore-hiro-go/hls. These tests cover amdl's parseMedia wiring and
// ErrCodecNotFound -> non-retryable codecNotFoundError translation in selectVariant.

func TestParseMedia(t *testing.T) {
	t.Parallel()
	const base = "https://cdn.example/hls/alac/media.m3u8"
	const skd = "skd://itunes.apple.com/P000000000/s1/e1/"
	tests := []struct {
		name     string
		codec    string
		body     string
		wantURI  string
		wantKeys []string
		wantErr  string
	}{
		{
			name:  "alac selects c23 after the prefetch key",
			codec: "alac",
			body: `#EXTM3U
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="` + skd + `c23",KEYFORMAT="com.apple.streamingkeydelivery"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="` + skd + `c22"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="` + skd + `c6"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="data:text/plain;base64,AAAA",KEYFORMAT="urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
#EXT-X-MAP:URI="P1/enc.mp4"
`,
			wantURI:  "https://cdn.example/hls/alac/P1/enc.mp4",
			wantKeys: []string{prefetchKey, skd + "c23"},
		},
		{
			name:     "alac falls back to c6 when c23 is absent",
			codec:    "alac",
			body:     "#EXT-X-KEY:URI=\"" + skd + "c22\"\n#EXT-X-KEY:URI=\"" + skd + "c6\"\n#EXT-X-MAP:URI=\"P1/enc.mp4\"\n",
			wantURI:  "https://cdn.example/hls/alac/P1/enc.mp4",
			wantKeys: []string{prefetchKey, skd + "c6"},
		},
		{
			name:     "aac takes c22",
			codec:    "aac",
			body:     "#EXT-X-KEY:URI=\"" + skd + "c22\"\n#EXT-X-KEY:URI=\"" + skd + "c23\"\n#EXT-X-MAP:URI=\"a.mp4\"\n",
			wantURI:  "https://cdn.example/hls/alac/a.mp4",
			wantKeys: []string{prefetchKey, skd + "c22"},
		},
		{
			name:     "ec3 takes c24",
			codec:    "ec3",
			body:     "#EXT-X-KEY:URI=\"" + skd + "c24\"\n#EXT-X-MAP:URI=\"https://other.example/e.mp4\"\n",
			wantURI:  "https://other.example/e.mp4",
			wantKeys: []string{prefetchKey, skd + "c24"},
		},
		{
			name:     "a byte-range map keeps its URI",
			codec:    "alac",
			body:     "#EXT-X-MAP:URI=\"enc.mp4\",BYTERANGE=\"1024@0\"\n",
			wantURI:  "https://cdn.example/hls/alac/enc.mp4",
			wantKeys: []string{prefetchKey},
		},
		{name: "no map", codec: "alac", body: "#EXT-X-KEY:URI=\"" + skd + "c23\"\n", wantErr: "EXT-X-MAP"},
		{name: "map without a URI", codec: "alac", body: "#EXT-X-MAP:BYTERANGE=\"1@0\"\n", wantErr: "EXT-X-MAP"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			uri, keys, err := parseMedia(tt.body, base, tt.codec)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseMedia error = %v, want one mentioning %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if uri != tt.wantURI || !reflect.DeepEqual(keys, tt.wantKeys) {
				t.Fatalf("parseMedia = %q %q, want %q %q", uri, keys, tt.wantURI, tt.wantKeys)
			}
		})
	}
}

func TestSelectVariantTranslatesCodecNotFoundError(t *testing.T) {
	t.Parallel()
	variants := []variant{{Audio: "audio-stereo-256", Bandwidth: 256_000}}
	_, err := selectVariant(variants, "alac", 0, 0)
	var notFound codecNotFoundError
	if !errors.As(err, &notFound) || !notFound.NonRetryable() {
		t.Fatalf("selectVariant missing codec error = %v, want non-retryable codecNotFoundError", err)
	}
}
