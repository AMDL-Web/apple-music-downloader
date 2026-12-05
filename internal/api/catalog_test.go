package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The catalog routes (album, playlist, search, an artist's albums) refuse a
// malformed id or query with 400 invalid_request before reading Apple.
func TestCatalogRoutesRefuseBadParameters(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t}
	routes := newLookupServer(t, catalog, nil)
	for _, path := range []string{
		"/api/v1/albums/abc",
		"/api/v1/albums/1%2F2",
		"/api/v1/albums/1?storefront=x",
		"/api/v1/playlists/123",
		"/api/v1/artists/1/albums?limit=101",
		"/api/v1/search",
		"/api/v1/search?term=%20%20",
		"/api/v1/search?term=" + strings.Repeat("a", searchMaxTermRunes+1),
		"/api/v1/search?term=a&types=tracks",
		"/api/v1/search?term=a&limit=51",
		"/api/v1/search?term=a&offset=-1",
	} {
		t.Run(path, func(t *testing.T) {
			assertErrorCode(t, requestJSON(t, routes, http.MethodGet, path, ""), http.StatusBadRequest, CodeInvalidRequest)
			if len(catalog.calls) != 0 {
				t.Fatalf("read the catalog: %v", catalog.calls)
			}
		})
	}
}

// A failed catalog read maps to the same code on every catalog route: Apple's
// 404 is catalog_not_found, a deadline upstream_timeout, anything else
// upstream_error. (POST /lookup maps them too, with the parsed link in the
// details: lookup_test.go.)
func TestCatalogRoutesMapUpstreamFailures(t *testing.T) {
	t.Parallel()
	notFoundErr := fmt.Errorf("read: %w", notFoundError{})
	upstreamErr := errors.New("catalog request failed: 500 Internal Server Error")
	timeoutErr := fmt.Errorf("read: %w", context.DeadlineExceeded)
	cases := []struct {
		name   string
		path   string
		err    error
		status int
		code   ErrorCode
	}{
		{"album not found", "/api/v1/albums/1", notFoundErr, http.StatusNotFound, CodeCatalogNotFound},
		{"album upstream", "/api/v1/albums/1", upstreamErr, http.StatusBadGateway, CodeUpstreamError},
		{"album timeout", "/api/v1/albums/1", timeoutErr, http.StatusGatewayTimeout, CodeUpstreamTimeout},
		{"playlist not found", "/api/v1/playlists/pl.abc", notFoundErr, http.StatusNotFound, CodeCatalogNotFound},
		{"artist albums upstream", "/api/v1/artists/1/albums", upstreamErr, http.StatusBadGateway, CodeUpstreamError},
		{"search timeout", "/api/v1/search?term=a", timeoutErr, http.StatusGatewayTimeout, CodeUpstreamTimeout},
	}
	catalog := &fakeCatalog{t: t}
	routes := newLookupServer(t, catalog, nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			catalog.err = tc.err
			assertErrorCode(t, requestJSON(t, routes, http.MethodGet, tc.path, ""), tc.status, tc.code)
		})
	}
}
