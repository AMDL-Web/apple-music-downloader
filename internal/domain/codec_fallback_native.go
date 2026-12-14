//go:build !js

package domain

import "github.com/SyngUp/amcore-hiro-go/playback"

func isCodecDowngrade(requested, actual string) bool {
	return playback.IsCodecDowngrade(requested, actual)
}

func codecDisplayName(codec string) string {
	return playback.CodecDisplayName(codec)
}
