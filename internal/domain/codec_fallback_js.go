//go:build js

package domain

import "strings"

// isCodecDowngrade mirrors amcore-hiro-go/playback.IsCodecDowngrade without
// importing the full playback/fairplay/mp4ff tree into js/wasm browser bundles.
func isCodecDowngrade(requested, actual string) bool {
	req := strings.ToLower(strings.TrimSpace(requested))
	act := strings.ToLower(strings.TrimSpace(actual))
	if req == "" || act == "" || req == act {
		return false
	}
	if act == "aac-lc" {
		return true
	}
	switch req {
	case "alac":
		return act != "flac"
	case "flac":
		return act != "alac"
	case "ec3", "ac3":
		return act == "aac" || act == "aac-classic" || act == "he" || act == "xhe" || act == "aac-binaural" || act == "aac-downmix" || act == "he-binaural" || act == "he-downmix"
	case "aac", "aac-classic":
		return act == "he" || act == "xhe" || act == "he-binaural" || act == "he-downmix"
	default:
		return false
	}
}

// codecDisplayName mirrors amcore-hiro-go/playback.CodecDisplayName without
// importing the full playback/fairplay/mp4ff tree into js/wasm browser bundles.
func codecDisplayName(codec string) string {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "alac":
		return "ALAC"
	case "flac":
		return "FLAC"
	case "ec3":
		return "Dolby Atmos"
	case "ac3":
		return "Dolby Digital"
	case "aac":
		return "AAC"
	case "aac-classic":
		return "AAC Classic"
	case "he":
		return "HE-AAC"
	case "xhe":
		return "xHE-AAC"
	case "aac-binaural":
		return "AAC Binaural"
	case "aac-downmix":
		return "AAC Downmix"
	case "he-binaural":
		return "HE-AAC Binaural"
	case "he-downmix":
		return "HE-AAC Downmix"
	case "aac-lc":
		return "AAC-LC"
	default:
		return strings.ToUpper(strings.TrimSpace(codec))
	}
}
