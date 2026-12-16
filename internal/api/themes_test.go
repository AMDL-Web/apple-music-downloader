package api

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"amdl/internal/themes"
)

func TestThemesEndpointsRoundTrip(t *testing.T) {
	t.Parallel()
	st, err := themes.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	routes := newServer(t, Deps{Themes: st}).Routes()

	// 1. Initial GET returns default selection and empty list.
	rec := requestJSON(t, routes, http.MethodGet, "/api/v1/themes", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/themes = %d: %s", rec.Code, rec.Body.String())
	}
	var snap themes.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Active.ThemeID != "default" || len(snap.Themes) != 0 {
		t.Fatalf("initial snapshot = %+v", snap)
	}

	// 2. Upload a PNG asset and fetch it back.
	var imgBuf bytes.Buffer
	if err := png.Encode(&imgBuf, image.NewRGBA(image.Rect(0, 0, 8, 6))); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/themes/assets", bytes.NewReader(imgBuf.Bytes()))
	req.Header.Set("Content-Type", "image/png")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/themes/assets = %d: %s", rec.Code, rec.Body.String())
	}
	var meta themes.AssetMeta
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.AssetID == "" || meta.Width != 8 || meta.Height != 6 {
		t.Fatalf("unexpected meta = %+v", meta)
	}
	getRec := httptest.NewRecorder()
	routes.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, meta.URL, nil))
	if getRec.Code != http.StatusOK || getRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET asset = %d ct=%q", getRec.Code, getRec.Header().Get("Content-Type"))
	}

	// 3. PUT custom theme and activate it.
	body := `{"version":1,"id":"sunset","name":"Sunset","dark":{"ground":"#181214","surface":"#241b1e","fg":"#f7ecee","muted":"#b89fa5","accent":"#ff7a59"},"background":{"mode":"image","asset_id":"` + meta.AssetID + `","blur":12,"dim":0.5}}`
	rec = requestJSON(t, routes, http.MethodPut, "/api/v1/themes/sunset", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/themes/sunset = %d: %s", rec.Code, rec.Body.String())
	}
	rec = requestJSON(t, routes, http.MethodPut, "/api/v1/themes/active", `{"theme_id":"sunset"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/themes/active = %d: %s", rec.Code, rec.Body.String())
	}

	// 4. DELETE custom theme resets active to default.
	rec = requestJSON(t, routes, http.MethodDelete, "/api/v1/themes/sunset", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/themes/sunset = %d: %s", rec.Code, rec.Body.String())
	}
	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/themes", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Active.ThemeID != "default" || len(snap.Themes) != 0 {
		t.Fatalf("after delete snapshot = %+v", snap)
	}
}
