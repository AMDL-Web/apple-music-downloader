package mcpserver

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestMCPConfigRedactsALACRepairRemoteToken(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"config":{"download":{"alac_repair_remote_url":"https://repair.example.com","alac_repair_remote_token":"repair-secret-tok"}},"persisted":true}`)
	}))

	// 1. Full get_config must mask download.alac_repair_remote_token even when wrapper is absent.
	all, isErr := s.call(t, "get_config", map[string]any{})
	if isErr {
		t.Fatalf("get_config all failed: %v", all)
	}
	cfg, _ := all["config"].(map[string]any)
	dl, _ := cfg["download"].(map[string]any)
	if dl["alac_repair_remote_token"] != "..." {
		t.Fatalf("get_config all download.alac_repair_remote_token = %v, want \"...\"", dl["alac_repair_remote_token"])
	}

	// 2. Keyed get_config must mask download.alac_repair_remote_token.
	one, isErr := s.call(t, "get_config", map[string]any{"keys": []string{"download.alac_repair_remote_token"}})
	if isErr || one["download.alac_repair_remote_token"] != "..." {
		t.Fatalf("get_config keyed download.alac_repair_remote_token = %v (isErr=%v), want \"...\"", one, isErr)
	}

	// 3. set_config echo must also mask download.alac_repair_remote_token.
	setOut, isErr := s.call(t, "set_config", map[string]any{"changes": map[string]any{"download.alac_repair_remote_token": "repair-secret-tok"}})
	if isErr {
		t.Fatalf("set_config failed: %v", setOut)
	}
	setCfg, _ := setOut["config"].(map[string]any)
	if setCfg["download.alac_repair_remote_token"] != "..." {
		t.Fatalf("set_config echo download.alac_repair_remote_token = %v, want \"...\"", setCfg["download.alac_repair_remote_token"])
	}
}

func TestStartDownloadInvalidIncludeReturnsInvalidRequest(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	out, isErr := s.call(t, "start_download", map[string]any{
		"urls":    []string{"https://music.apple.com/us/artist/x/1"},
		"include": "bogus",
	})
	e := errorOf(t, out)
	if !isErr || e["code"] != "invalid_request" {
		t.Fatalf("start_download invalid include = %v (isErr=%v), want invalid_request", out, isErr)
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid include sent %d HTTP requests, want 0", hits.Load())
	}
}

func TestListJobsAndGetJobValidateSchemaBoundsAndEnum(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))

	for _, args := range []map[string]any{
		{"limit": 0},
		{"limit": -5},
		{"limit": 201},
		{"offset": -1},
	} {
		out, isErr := s.call(t, "list_jobs", args)
		e := errorOf(t, out)
		if !isErr || e["code"] != "invalid_request" {
			t.Errorf("list_jobs(%v) = %v (isErr=%v), want invalid_request", args, out, isErr)
		}
	}

	out, isErr := s.call(t, "get_job", map[string]any{"job_id": "job_a", "detail": "verbose"})
	e := errorOf(t, out)
	if !isErr || e["code"] != "invalid_request" {
		t.Errorf("get_job(detail=verbose) = %v (isErr=%v), want invalid_request", out, isErr)
	}

	if hits.Load() != 0 {
		t.Fatalf("invalid list_jobs/get_job calls hit backend %d times, want 0", hits.Load())
	}
}
