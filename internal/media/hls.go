package media

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"amdl/internal/limits"
	amhls "github.com/SyngUp/amcore-hiro-go/hls"
)

const prefetchKey = amhls.PrefetchKey

// selectedMediaInfo is one codec's chosen variant: the encrypted media URI,
// its key URIs and the quality the master playlist advertises for it.
type selectedMediaInfo struct {
	MediaURI   string
	Keys       []string
	CodecID    string
	BitDepth   int
	SampleRate int
	Bandwidth  int
}

type variant struct {
	URI        string
	Audio      string
	Codecs     string
	Bandwidth  int
	BitDepth   int
	SampleRate int
}

type codecNotFoundError struct {
	Codec string
}

func (e codecNotFoundError) Error() string {
	return fmt.Sprintf("codec %s not found in manifest; amdl quality <url> lists the codecs a track has", e.Codec)
}

func (e codecNotFoundError) NonRetryable() bool {
	return true
}

func extractMedia(ctx context.Context, httpClient *http.Client, masterURL, codec string, maxSampleRate, maxBitDepth int, gates ...*limits.RequestGate) (selectedMediaInfo, error) {
	master, err := downloadText(ctx, httpClient, masterURL, gates...)
	if err != nil {
		return selectedMediaInfo{}, err
	}
	return extractMediaFromMaster(ctx, httpClient, masterURL, master, codec, maxSampleRate, maxBitDepth, gates...)
}

func extractMediaFromMaster(ctx context.Context, httpClient *http.Client, masterURL, masterBody, codec string, maxSampleRate, maxBitDepth int, gates ...*limits.RequestGate) (selectedMediaInfo, error) {
	return extractMediaFromVariants(ctx, httpClient, parseMaster(masterBody, masterURL), codec, maxSampleRate, maxBitDepth, gates...)
}

func extractMediaFromVariants(ctx context.Context, httpClient *http.Client, variants []variant, codec string, maxSampleRate, maxBitDepth int, gates ...*limits.RequestGate) (selectedMediaInfo, error) {
	selected, err := selectVariant(variants, codec, maxSampleRate, maxBitDepth)
	if err != nil {
		return selectedMediaInfo{}, err
	}
	return extractMediaForVariant(ctx, httpClient, selected, codec, gates...)
}

func extractMediaForVariant(ctx context.Context, httpClient *http.Client, selected variant, codec string, gates ...*limits.RequestGate) (selectedMediaInfo, error) {
	media, err := downloadText(ctx, httpClient, selected.URI, gates...)
	if err != nil {
		return selectedMediaInfo{}, err
	}
	mediaURI, keys, err := parseMedia(media, selected.URI, codec)
	if err != nil {
		return selectedMediaInfo{}, err
	}
	return selectedMediaInfo{MediaURI: mediaURI, Keys: keys, CodecID: selected.Audio, BitDepth: selected.BitDepth, SampleRate: selected.SampleRate, Bandwidth: selected.Bandwidth}, nil
}

func fetchMasterVariants(ctx context.Context, httpClient *http.Client, masterURL string, gates ...*limits.RequestGate) ([]variant, error) {
	master, err := downloadText(ctx, httpClient, masterURL, gates...)
	if err != nil {
		return nil, err
	}
	return parseMaster(master, masterURL), nil
}

func selectVariant(variants []variant, codec string, maxSampleRate, maxBitDepth int) (variant, error) {
	av := make([]amhls.AudioVariant, len(variants))
	for i, v := range variants {
		av[i] = amhls.AudioVariant{
			URI:        v.URI,
			Audio:      v.Audio,
			Codecs:     v.Codecs,
			Bandwidth:  v.Bandwidth,
			BitDepth:   v.BitDepth,
			SampleRate: v.SampleRate,
		}
	}
	selected, err := amhls.SelectAudioVariant(av, codec, amhls.SelectOptions{
		MaxSampleRate: maxSampleRate,
		MaxBitDepth:   maxBitDepth,
	})
	if err != nil {
		if errors.Is(err, amhls.ErrCodecNotFound) {
			return variant{}, codecNotFoundError{Codec: codec}
		}
		return variant{}, err
	}
	return variant{
		URI:        selected.URI,
		Audio:      selected.Audio,
		Codecs:     selected.Codecs,
		Bandwidth:  selected.Bandwidth,
		BitDepth:   selected.BitDepth,
		SampleRate: selected.SampleRate,
	}, nil
}

func parseMaster(body, base string) []variant {
	av := amhls.ParseAudioMaster(body, base)
	if len(av) == 0 {
		return nil
	}
	out := make([]variant, len(av))
	for i, v := range av {
		out[i] = variant{
			URI:        v.URI,
			Audio:      v.Audio,
			Codecs:     v.Codecs,
			Bandwidth:  v.Bandwidth,
			BitDepth:   v.BitDepth,
			SampleRate: v.SampleRate,
		}
	}
	return out
}

func parseMedia(body, base, codec string) (string, []string, error) {
	parsed, err := amhls.ParseMediaPlaylist(body, base)
	if err != nil {
		return "", nil, err
	}
	keySuffix := map[string]string{
		"alac":         "c23",
		"aac":          "c22",
		"he":           "c22",
		"xhe":          "c22",
		"aac-downmix":  "c24",
		"aac-binaural": "c24",
		"he-downmix":   "c24",
		"he-binaural":  "c24",
		"ec3":          "c24",
		"ac3":          "c24",
	}[codec]
	if keySuffix == "" {
		keySuffix = "c6"
	}
	keys := make([]string, 0, len(parsed.Keys))
	hasContentKey := false
	for _, key := range parsed.Keys {
		if key == prefetchKey || strings.HasSuffix(key, keySuffix) || strings.HasSuffix(key, "c6") {
			keys = append(keys, key)
			if key != prefetchKey {
				hasContentKey = true
			}
		}
	}
	if !hasContentKey && len(parsed.Keys) > len(keys) {
		return parsed.MediaURI, parsed.Keys, nil
	}
	return parsed.MediaURI, keys, nil
}
