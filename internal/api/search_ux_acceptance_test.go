package api

import (
	"net/http"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestSearchUXOpenAPIContractAndSuggestionsValidation verifies the public HTTP
// and OpenAPI contracts for search suggestions and lyric match snippets.
func TestSearchUXOpenAPIContractAndSuggestionsValidation(t *testing.T) {
	t.Parallel()

	var spec struct {
		Paths      map[string]map[string]any `yaml:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `yaml:"properties"`
				AllOf      []struct {
					Properties map[string]any `yaml:"properties"`
				} `yaml:"allOf"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(OpenAPI, &spec); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}

	if _, ok := spec.Paths["/api/v1/search/suggestions"]["get"]; !ok {
		t.Error("openapi.yaml missing GET /api/v1/search/suggestions")
	}

	hasLyricSnippet := false
	for _, name := range []string{"SearchSong", "SearchHit"} {
		sc, ok := spec.Components.Schemas[name]
		if !ok {
			continue
		}
		if _, ok := sc.Properties["lyric_snippet"]; ok {
			hasLyricSnippet = true
		}
		for _, part := range sc.AllOf {
			if _, ok := part.Properties["lyric_snippet"]; ok {
				hasLyricSnippet = true
			}
		}
	}
	if !hasLyricSnippet {
		t.Error("openapi.yaml SearchSong/SearchHit schema missing lyric_snippet property")
	}

	server := newLookupServer(t, &fakeCatalog{t: t, search: sampleSearch()}, nil)
	for _, tc := range []struct {
		name string
		path string
	}{
		{"blank term", "/api/v1/search/suggestions?term=%20%20"},
		{"too long term", "/api/v1/search/suggestions?term=" + strings.Repeat("a", 201)},
		{"invalid storefront", "/api/v1/search/suggestions?term=yoas&storefront=invalid"},
		{"invalid limit", "/api/v1/search/suggestions?term=yoas&limit=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := requestJSON(t, server, http.MethodGet, tc.path, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET %s status = %d, want 400 (body=%s)", tc.path, rec.Code, rec.Body.String())
			}
		})
	}
}
