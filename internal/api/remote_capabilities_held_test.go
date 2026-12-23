package api

import (
	"os"
	"strings"
	"testing"
)

func TestHeldOpenAPIRemoteCapabilitiesSchema(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	text := string(raw)
	for _, field := range []string{"web_playback:", "license_drm_types:", "mv_fairplay_key:", "key_formats:", "classic:"} {
		if !strings.Contains(text, field) {
			t.Fatalf("openapi.yaml missing RemoteCapabilities schema field %q", field)
		}
	}
}
