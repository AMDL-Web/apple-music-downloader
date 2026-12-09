package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"amdl/internal/config"
)

// A restart key saved through PUT lands in the file and in pending_restart,
// GET shows the saved value while the running one stays, and a start from
// the file (a new store) has nothing pending.
func TestPutRestartKeyIsSavedForTheNextStart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeConfigFile(t, path, config.Default())
	server := newServer(t, Deps{Config: config.NewFileStore(config.Default(), path)})
	routes := server.Routes()

	recorder := requestJSON(t, routes, http.MethodPut, "/api/v1/config",
		`{"catalog":{"language":"en-US","default_storefront":"jp"}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", recorder.Code, recorder.Body.String())
	}
	var resp struct {
		Config struct {
			Catalog struct {
				Language string `json:"language"`
			} `json:"catalog"`
		} `json:"config"`
		PendingRestart []string `json:"pending_restart"`
	}
	decode := func() {
		t.Helper()
		resp.PendingRestart = nil
		if err := json.Unmarshal(recorder.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	decode()
	if resp.Config.Catalog.Language != "en-US" || !reflect.DeepEqual(resp.PendingRestart, []string{"catalog.language"}) {
		t.Fatalf("PUT response = %s", recorder.Body.String())
	}
	if got := server.cfg.Get(); got.Catalog.Language != config.Default().Catalog.Language || got.Catalog.DefaultStorefront != "jp" {
		t.Fatalf("running config = %q, %q; want the old language and the new storefront", got.Catalog.Language, got.Catalog.DefaultStorefront)
	}
	recorder = requestJSON(t, routes, http.MethodGet, "/api/v1/config", "")
	decode()
	if resp.Config.Catalog.Language != "en-US" || !reflect.DeepEqual(resp.PendingRestart, []string{"catalog.language"}) {
		t.Fatalf("GET after PUT = %s", recorder.Body.String())
	}
	recorder = requestJSON(t, routes, http.MethodGet, "/api/v1/system", "")
	if !strings.Contains(recorder.Body.String(), `"pending_restart":["catalog.language"]`) {
		t.Fatalf("GET /system = %s", recorder.Body.String())
	}

	next, err := config.Load(path)
	if err != nil || next.Catalog.Language != "en-US" {
		t.Fatalf("next start loads %q, %v", next.Catalog.Language, err)
	}
	restarted := newServer(t, Deps{Config: config.NewFileStore(next, path)})
	recorder = requestJSON(t, restarted.Routes(), http.MethodGet, "/api/v1/config", "")
	decode()
	if len(resp.PendingRestart) != 0 || !strings.Contains(recorder.Body.String(), `"pending_restart":[]`) {
		t.Fatalf("after the restart = %s", recorder.Body.String())
	}
}

// PUT names the same pending keys GET does, a hand edit of a file-only key
// included, though PUT cannot change that key itself.
func TestPutReportsHandEditedFileOnlyKeysAsPending(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	running := config.Default()
	writeConfigFile(t, path, running)
	routes := newServer(t, Deps{Config: config.NewFileStore(running, path)}).Routes()

	edited := running
	edited.Server.Listen = "127.0.0.1:19999"
	writeConfigFile(t, path, edited)

	pending := func(recorder *httptest.ResponseRecorder) []string {
		t.Helper()
		if recorder.Code != http.StatusOK {
			t.Fatalf("status %d %s", recorder.Code, recorder.Body.String())
		}
		var resp struct {
			PendingRestart []string `json:"pending_restart"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.PendingRestart
	}
	put := pending(requestJSON(t, routes, http.MethodPut, "/api/v1/config", `{"catalog":{"default_storefront":"jp"}}`))
	get := pending(requestJSON(t, routes, http.MethodGet, "/api/v1/config", ""))
	if want := []string{"server.listen"}; !reflect.DeepEqual(put, want) || !reflect.DeepEqual(get, want) {
		t.Fatalf("pending_restart: PUT %v, GET %v; want %v from both", put, get, want)
	}
}

func TestRestartSystem(t *testing.T) {
	t.Parallel()
	asked := 0
	server := newServer(t, Deps{Restart: func() { asked++ }})
	recorder := requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/system/restart", "")
	if recorder.Code != http.StatusAccepted || !strings.Contains(recorder.Body.String(), `"restarting":true`) || asked != 1 {
		t.Fatalf("POST /system/restart = %d %s, asked %d", recorder.Code, recorder.Body.String(), asked)
	}
	server = newServer(t, Deps{})
	recorder = requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/system/restart", "")
	assertErrorCode(t, recorder, http.StatusServiceUnavailable, "feature_unavailable")
}
