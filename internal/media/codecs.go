package media

import (
	"amdl/internal/config"
	"amdl/internal/format"
)

func configuredCodecs(cfg config.DownloadConfig) ([]string, error) {
	return format.ConfiguredCodecs(cfg.QualityPriority, cfg.CodecAlternative)
}

func fallbackCodec(codecs []string, selectedIndex int) string {
	if selectedIndex > 0 && len(codecs) > 0 {
		return codecs[0]
	}
	return ""
}

func codecFailureReason(err error) string {
	if err == nil {
		return "previous codec failed"
	}
	return err.Error()
}
