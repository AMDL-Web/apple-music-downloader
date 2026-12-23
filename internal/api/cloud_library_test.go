package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amdl/internal/client"
	"amdl/internal/cloudupload"
	"amdl/internal/config"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
)

func TestCloudTrackHandlerRequiresExplicitAccount(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"", "?account_id=jp&uploaded_only=maybe"} {
		w := httptest.NewRecorder()
		new(Server).cloudTracks(w, httptest.NewRequest(http.MethodGet, "/api/v1/cloud-library/tracks"+q, nil))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_request") {
			t.Fatalf("status %d %s", w.Code, w.Body)
		}
	}
}

type uploadTestAccounts struct{}

func (uploadTestAccounts) List(context.Context) ([]domain.Account, error) {
	return []domain.Account{{ID: "acct", Enabled: true, State: domain.AccountActive, Region: "jp"}}, nil
}

func TestCloudFileStagingAndRetryThroughClient(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	s := &Server{cfg: config.NewStore(cfg), cloud: cloudupload.New(cloudupload.Deps{Store: dbtest.Open(t), Accounts: uploadTestAccounts{}})}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/cloud-library/uploads/file", s.cloudFile)
	mux.HandleFunc("POST /api/v1/cloud-library/jobs/{job_id}/cancel", s.cloudCancel)
	mux.HandleFunc("POST /api/v1/cloud-library/jobs/{job_id}/retry", s.cloudRetry)
	mux.HandleFunc("DELETE /api/v1/cloud-library/jobs/{job_id}", s.cloudDeleteJob)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const content = "fLaC-test-payload"
	if _, err := c.UploadCloudLibraryFile(ctx, "jp", "a.flac", strings.NewReader(content)); err == nil {
		t.Fatal("accepted alias")
	}
	j, err := c.UploadCloudLibraryFile(ctx, "acct", "a.flac", strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Items) != 1 || filepath.Dir(j.Items[0].LocalPath) != cfg.Download.TempDir {
		t.Fatalf("staging path: %+v", j)
	}
	if err = c.DeleteCloudLibraryJob(ctx, j.ID); err == nil {
		t.Fatal("deleted queued upload")
	}
	if _, err = c.CancelCloudLibraryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	retry, err := c.RetryCloudLibraryJob(ctx, j.ID)
	if err != nil || retry.Status != cloudupload.JobQueued {
		t.Fatalf("%+v %v", retry, err)
	}
	if b, err := os.ReadFile(j.Items[0].LocalPath); err != nil || string(b) != content {
		t.Fatalf("%q %v", b, err)
	}
	if _, err = c.CancelCloudLibraryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if err = c.DeleteCloudLibraryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(cfg.Download.TempDir)
	if err != nil || len(files) != 0 {
		t.Fatalf("orphan files: %v %v", files, err)
	}
}
