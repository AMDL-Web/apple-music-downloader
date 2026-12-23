package server

import (
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"amdl/internal/capability"
	"amdl/internal/cloudupload"
)

type zeroStreamReader struct {
	remaining int64
}

func (r *zeroStreamReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	clear(p)
	r.remaining -= int64(len(p))
	return len(p), nil
}

func startInProcCloudTestServer(t *testing.T) (http.Handler, func()) {
	t.Helper()
	dir := t.TempDir()
	handlerCh := make(chan http.Handler, 2)
	opts := Options{
		LocalMode:              true,
		InProcOnly:             true,
		DisableCredentialVault: true,
		DatabasePath:           dir + "/amdl.db",
		AccountsDir:            dir + "/accounts",
		LocalDownloadsDir:      dir + "/music",
		LocalTempDir:           dir + "/temp",
		LogOutput:              io.Discard,
		OnHandler: func(h http.Handler) {
			if h != nil {
				handlerCh <- h
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- Run(ctx, opts) }()

	var h http.Handler
	select {
	case h = <-handlerCh:
	case err := <-runDone:
		t.Fatalf("Run exited early: %v", err)
	case <-time.After(15 * time.Second):
		cancel()
		t.Fatal("timed out waiting for InProcOnly handler")
	}
	cleanup := func() {
		cancel()
		select {
		case err := <-runDone:
			if err != nil {
				t.Fatalf("Run() shutdown error: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("Run did not stop after cancel")
		}
	}
	return h, cleanup
}

func TestCloudLibraryHTTPContractAndCapabilities(t *testing.T) {
	t.Parallel()

	h, cleanup := startInProcCloudTestServer(t)
	defer cleanup()

	// 1. GET /api/v1/cloud-library/jobs answers 200 with empty list.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cloud-library/jobs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/cloud-library/jobs status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var page struct {
		Jobs  []any `json:"jobs"`
		Total int   `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode jobs page: %v (%s)", err, rec.Body.String())
	}
	if page.Jobs == nil || page.Total != 0 {
		t.Fatalf("initial cloud jobs page = %+v", page)
	}

	// 2. Missing explicit account_id on preview returns 400 invalid_request.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/cloud-library/transfers/preview",
		strings.NewReader(`{"url":"https://music.apple.com/jp/song/x/123"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("preview without account_id status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}

	// 3. Unknown account_id on transfer returns 404 account_not_found.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/cloud-library/transfers",
		strings.NewReader(`{"account_id":"missing-acct","url":"https://music.apple.com/jp/song/x/123"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("transfer unknown account status = %d, want 404 (%s)", rec.Code, rec.Body.String())
	}

	// 4. DELETE tracks rejects invalid delete mode with 400.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/cloud-library/tracks",
		strings.NewReader(`{"account_id":"missing-acct","cloud_ids":[1],"mode":"bad"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("delete tracks invalid mode status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}

	// 5. Streaming multipart upload over 200 MiB fails with 413 request_too_large without OOM.
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		defer pw.Close()
		defer mw.Close()
		_ = mw.WriteField("account_id", "missing-acct")
		part, err := mw.CreateFormFile("file", "huge.m4a")
		if err != nil {
			return
		}
		_, _ = io.Copy(part, &zeroStreamReader{remaining: cloudupload.MaxUploadFileBytes + (2 << 20)})
	}()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/cloud-library/uploads/file", pr)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	_ = pr.Close()
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized multipart status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}

	// 6. Verify capability / CLI registration for all new cloud-library operations.
	wantOps := []string{
		"listCloudLibraryTracks",
		"editCloudLibraryTracks",
		"deleteCloudLibraryTracks",
		"createCloudLibraryUpload",
		"previewCloudLibraryTransfer",
		"createCloudLibraryTransfer",
		"listCloudLibraryJobs",
		"getCloudLibraryJob",
		"cancelCloudLibraryJob",
		"retryCloudLibraryJob",
		"deleteCloudLibraryJob",
	}
	ops, err := capability.Operations()
	if err != nil {
		t.Fatalf("capability.Operations: %v", err)
	}
	for _, opID := range wantOps {
		if _, ok := ops[opID]; !ok {
			t.Errorf("openapi.yaml missing operation %s", opID)
		}
	}
	if _, ok := capability.NotExposed["uploadCloudLibraryFile"]; !ok {
		t.Errorf("uploadCloudLibraryFile must be listed in capability.NotExposed")
	}
	// Spot-check destructive safety on cloud delete.
	foundDelete := false
	for _, c := range capability.All {
		for _, op := range c.Ops {
			if op == "deleteCloudLibraryTracks" {
				foundDelete = true
				if c.Safety != capability.Destructive {
					t.Errorf("deleteCloudLibraryTracks safety = %q, want destructive", c.Safety)
				}
			}
		}
	}
	if !foundDelete {
		t.Error("deleteCloudLibraryTracks capability missing from capability.All")
	}
}
