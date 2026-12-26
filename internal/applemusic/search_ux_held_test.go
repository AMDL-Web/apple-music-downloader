package applemusic

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestSearchUXHeldMappedTokenRejectionAndCacheIsolation(t *testing.T) {
	t.Parallel()
	var reqs []*http.Request
	client, _, _ := playbackClient(t, func(req *http.Request) *http.Response {
		reqs = append(reqs, req)
		if req.Header.Get("Media-User-Token") != "" {
			return jsonResponse(http.StatusForbidden, `{}`)
		}
		return jsonResponse(http.StatusOK, `{
			"results": {
				"songs": {"data": [{"id": "s1", "type": "songs"}]}
			},
			"resources": {
				"songs": {
					"s1": {"id": "s1", "type": "songs", "attributes": {"name": "Mapped Song", "audioTraits": ["lossless"]}}
				}
			}
		}`)
	})

	res, err := client.Search(context.Background(), "jp", "yoasobi", []SearchType{SearchSongs}, 6, 0, testUserToken)
	if err != nil {
		t.Fatalf("mapped search fallback failed: %v", err)
	}
	if !res.TokenRejected || len(res.Songs) != 1 || res.Songs[0].Name != "Mapped Song" || len(res.InLibrary) != 0 {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
	if len(reqs) < 2 {
		t.Fatalf("expected tokenized attempt + anonymous retry, got %d reqs", len(reqs))
	}
	firstExt := strings.Split(reqs[0].URL.Query().Get("extend"), ",")
	if !slices.Contains(firstExt, "inLibrary") {
		t.Errorf("first tokenized request extend=%q missing inLibrary", reqs[0].URL.Query().Get("extend"))
	}
	retryQ := reqs[len(reqs)-1].URL.Query()
	retryExt := strings.Split(retryQ.Get("extend"), ",")
	if slices.Contains(retryExt, "inLibrary") {
		t.Errorf("anonymous retry still sent inLibrary: extend=%q", retryQ.Get("extend"))
	}
	if retryQ.Get("format[resources]") != "map" {
		t.Errorf("anonymous retry dropped format[resources]=map: %s", retryQ.Encode())
	}
}
