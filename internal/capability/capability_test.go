package capability

import (
	"slices"
	"strings"
	"testing"
)

func TestEveryOperationIsExposed(t *testing.T) {
	t.Parallel()
	ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) < 20 {
		t.Fatalf("parsed only %d operations from openapi.yaml", len(ops))
	}
	used := map[string]bool{}
	for _, c := range All {
		for _, id := range c.Ops {
			if _, ok := ops[id]; !ok {
				t.Errorf("%s calls %s, which openapi.yaml does not have", c.ID(), id)
			}
			used[id] = true
		}
	}
	for id := range NotExposed {
		if _, ok := ops[id]; !ok {
			t.Errorf("NotExposed lists %s, which openapi.yaml does not have", id)
		} else if used[id] {
			t.Errorf("%s is exposed by a capability; remove it from NotExposed", id)
		}
	}
	for id := range ops {
		if _, skipped := NotExposed[id]; !used[id] && !skipped {
			t.Errorf("operation %s has no capability; add one or list it in NotExposed with a reason", id)
		}
	}
}

func TestNamesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range All {
		for _, name := range []string{c.Command, c.Tool} {
			if name == "" {
				continue
			}
			if seen[name] {
				t.Errorf("%q is used twice", name)
			}
			seen[name] = true
		}
		if c.Summary == "" {
			t.Errorf("%s has no summary", c.ID())
		}
		if c.Tool != "" && strings.ContainsAny(c.Tool, " -.") {
			t.Errorf("tool %q is not snake_case", c.Tool)
		}
	}
}

func TestPositionalArgsExist(t *testing.T) {
	// Arguments that a command assembles itself rather than passing through.
	assembled := map[string]bool{"urls": true, "keys": true, "changes": true, "path": true}
	for _, c := range All {
		if len(c.Ops) == 0 {
			continue
		}
		op := Lookup(c.Ops[0])
		for _, a := range c.Args {
			if assembled[a] {
				continue
			}
			found := false
			for _, p := range op.Params {
				found = found || p.Name == a
			}
			for _, f := range op.BodyFields() {
				found = found || f.Name == a
			}
			if !found {
				t.Errorf("%s takes %q, which %s has neither as a parameter nor a body field", c.ID(), a, op.ID)
			}
		}
	}
}

func TestBuild(t *testing.T) {
	op := Lookup("listArtistAlbums")
	req, err := op.Build(map[string]any{"artist_id": "420368335", "limit": 50})
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "GET" || req.Path != "/api/v1/artists/420368335/albums" || req.Query.Get("limit") != "50" {
		t.Errorf("request = %+v", req)
	}
	if _, err := op.Build(map[string]any{}); err == nil {
		t.Error("a missing path parameter should fail")
	}
	if _, err := op.Build(map[string]any{"artist_id": "1", "nope": "x"}); err == nil {
		t.Error("an unknown value should fail")
	}
	album, err := Lookup("getAlbum").Build(map[string]any{"album_id": "1783644603", "storefront": "cn"})
	if err != nil || album.Method != "GET" || album.Path != "/api/v1/albums/1783644603" || album.Query.Get("storefront") != "cn" {
		t.Errorf("album request = %+v, %v", album, err)
	}
	playlist, err := Lookup("getPlaylist").Build(map[string]any{"playlist_id": "pl.abc", "storefront": "cn"})
	if err != nil || playlist.Method != "GET" || playlist.Path != "/api/v1/playlists/pl.abc" || playlist.Query.Get("storefront") != "cn" {
		t.Errorf("playlist request = %+v, %v", playlist, err)
	}
	lookup := Lookup("lookupLink")
	req, err = lookup.Build(map[string]any{"url": "https://music.apple.com/us/album/x/1"})
	if err != nil || req.Body["url"] != "https://music.apple.com/us/album/x/1" || req.Method != "POST" {
		t.Errorf("lookup request = %+v, %v", req, err)
	}
	if out := Lookup("getDownload"); out.Output != "DownloadDetail" || out.OutputSchema["properties"] == nil {
		t.Errorf("getDownload output = %q", out.Output)
	}
	if !Lookup("streamLogs").Stream {
		t.Error("streamLogs should be a stream")
	}
}

func TestToolGroupsAreCanonical(t *testing.T) {
	for _, c := range All {
		if c.Tool == "" {
			if c.Group != "" {
				t.Errorf("%s has no MCP tool but sets group %q", c.ID(), c.Group)
			}
			continue
		}
		if !slices.Contains(Groups, c.Group) {
			t.Errorf("tool %s has invalid group %q; want one of %v", c.Tool, c.Group, Groups)
		}
	}
}

func TestSearchAndSuggestTools(t *testing.T) {
	var tools []Capability
	for _, c := range All {
		if c.Tool != "" {
			tools = append(tools, c)
		}
	}
	if hits := SearchTools(tools, "reset_resource"); len(hits) == 0 || hits[0].Tool != "reset_resource" {
		t.Errorf("SearchTools(reset_resource) = %v, want reset_resource first", hits)
	}
	if hits := SearchTools(tools, "search_catalog start_download"); len(hits) < 2 || hits[0].Tool != "search_catalog" || hits[1].Tool != "start_download" {
		t.Errorf("SearchTools(search_catalog start_download) = %v, want search_catalog then start_download", hits)
	}
	if hits := SearchTools(tools, "retry failed download"); len(hits) == 0 || hits[0].Tool != "retry_job" {
		t.Errorf("SearchTools(retry failed download) = %v, want retry_job first", hits)
	}
	if hits := SearchTools(tools, "history"); len(hits) == 0 || hits[0].Tool != "clear_downloads" {
		t.Errorf("SearchTools(history) = %v, want clear_downloads first", hits)
	}
	if hits := Search(All, "stop the current download"); len(hits) == 0 || hits[0].Command != "jobs cancel" {
		t.Errorf("Search(stop the current download) = %v, want jobs cancel first", hits)
	}
	if hits := SearchTools(tools, "stop the current download"); len(hits) == 0 || hits[0].Tool != "cancel_job" {
		t.Errorf("SearchTools(stop the current download) = %v, want cancel_job first", hits)
	}
	var appleTools []Capability
	for _, c := range tools {
		if c.Group == "apple" {
			appleTools = append(appleTools, c)
		}
	}
	if hits := SearchTools(appleTools, "songs"); len(hits) == 0 || hits[0].Tool != "list_apple_library" {
		t.Errorf("SearchTools(apple, songs) = %v, want list_apple_library first", hits)
	}
	if hits := SearchTools(appleTools, "start"); len(hits) != 0 {
		t.Errorf("SearchTools(apple, start) = %v, want no hits from stripped sibling start_download", hits)
	}
	if got := SuggestTools(tools, "get_stauts"); len(got) < 2 || got[0] != "get_stats" || got[1] != "get_status" {
		t.Errorf("SuggestTools(get_stauts) = %v, want get_stats then get_status", got)
	}
}
