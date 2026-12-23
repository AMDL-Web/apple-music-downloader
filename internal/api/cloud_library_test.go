package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/cloudupload"
	"amdl/internal/config"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/testwait"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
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
	const cover = "staged artwork"
	padding := false
	title := "Track"
	j, err := c.UploadCloudLibraryFileWith(ctx, "acct", "a.flac", strings.NewReader(content), client.CloudLibraryFileOptions{
		StrictMP4Padding: &padding, AllowDuplicate: true,
		Metadata: &domain.CloudMetadataOverride{Title: &title}, Artwork: strings.NewReader(cover),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Items) != 1 || filepath.Dir(j.Items[0].LocalPath) != cfg.Download.TempDir {
		t.Fatalf("staging path: %+v", j)
	}
	if j.Title != "a.flac" || j.Items[0].Title != "a.flac" {
		t.Fatalf("multipart upload title leaked temp filename: job=%q item=%q, want a.flac", j.Title, j.Items[0].Title)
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
	if !retry.Options.AllowDuplicate || retry.Options.StrictMP4Padding == nil || *retry.Options.StrictMP4Padding {
		t.Fatalf("lost upload options: %+v", retry.Options)
	}
	files, err := os.ReadDir(cfg.Download.TempDir)
	if err != nil || len(files) != 2 {
		t.Fatalf("files after retry: %v %v", files, err)
	}
	for _, file := range files {
		path := filepath.Join(cfg.Download.TempDir, file.Name())
		want := cover
		if path == j.Items[0].LocalPath {
			want = content
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Fatalf("staged %q: %q %v", path, b, err)
		}
	}
	if _, err = c.CancelCloudLibraryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if err = c.DeleteCloudLibraryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	files, err = os.ReadDir(cfg.Download.TempDir)
	if err != nil || len(files) != 0 {
		t.Fatalf("orphan files: %v %v", files, err)
	}
}

// Supply the audio before the remaining fields so rejection also exercises
// cleanup after a file has already been staged.
func postCloudFile(t *testing.T, s *Server, artwork io.Reader, fields ...[2]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	f, err := w.CreateFormFile("file", "track.mp3")
	if err != nil {
		t.Fatal(err)
	}
	// One untagged MPEG-1 Layer III frame. The title must come from metadata.
	frame := make([]byte, 417)
	copy(frame, "\xff\xfb\x90\x00")
	if _, err = f.Write(frame); err != nil {
		t.Fatal(err)
	}
	if err = w.WriteField("account_id", "acct"); err != nil {
		t.Fatal(err)
	}
	for _, field := range fields {
		if err = w.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	if artwork != nil {
		if _, err = w.CreateFormFile("artwork", "cover.png"); err != nil {
			t.Fatal(err)
		}
	} else {
		artwork = http.NoBody
	}
	split := buf.Len()
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	body := io.MultiReader(bytes.NewReader(buf.Bytes()[:split]), artwork, bytes.NewReader(buf.Bytes()[split:]))
	r := httptest.NewRequest(http.MethodPost, "/api/v1/cloud-library/uploads/file", body)
	r.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	s.cloudFile(rec, r)
	return rec
}

type cloudUploadRecorder struct {
	cloudupload.CloudClient
	uploaded chan cloudlibrary.UploadRequest
}

func (c *cloudUploadRecorder) CloudLibrary(string, string) (cloudupload.CloudClient, error) {
	return c, nil
}
func (c *cloudUploadRecorder) ListTracksDelta(context.Context, uint32) (cloudlibrary.TrackDelta, error) {
	return cloudlibrary.TrackDelta{}, nil
}
func (c *cloudUploadRecorder) Upload(_ context.Context, r cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
	c.uploaded <- r
	return &cloudlibrary.UploadResult{CloudID: 42, UniversalID: "i.42", UploadedBytes: len(r.Audio)}, nil
}

func TestCloudFileOptionalFieldsReachUploadAndCleanup(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	provider := &cloudUploadRecorder{uploaded: make(chan cloudlibrary.UploadRequest, 1)}
	svc := cloudupload.New(cloudupload.Deps{Store: dbtest.Open(t), Accounts: uploadTestAccounts{}, CloudClients: provider})
	defer svc.Close()
	s := &Server{cfg: config.NewStore(cfg), cloud: svc}
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	metadata := `{"title":"From form","track_number":7,"compilation":true}`
	metadata += strings.Repeat(" ", (64<<10)-len(metadata))
	rec := postCloudFile(t, s, &imageData, [2]string{"metadata", metadata}, [2]string{"allow_duplicate", "true"}, [2]string{"strict_mp4_padding", "false"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var j cloudupload.JobDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	if !j.Options.AllowDuplicate || j.Options.StrictMP4Padding == nil || *j.Options.StrictMP4Padding {
		t.Fatalf("options: %+v", j.Options)
	}
	files, err := os.ReadDir(cfg.Download.TempDir)
	if err != nil || len(files) != 2 {
		t.Fatalf("staged files: %v, %v", files, err)
	}
	svc.Start(t.Context())
	done := testwait.Until(t, 5*time.Second, "multipart upload", func() cloudupload.JobDetail {
		d, err := svc.GetJob(t.Context(), j.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}, func(d cloudupload.JobDetail) bool {
		return d.Status != cloudupload.JobQueued && d.Status != cloudupload.JobRunning
	})
	if done.Status != cloudupload.JobCompleted {
		t.Fatalf("job %+v", done)
	}
	select {
	case req := <-provider.uploaded:
		if req.Metadata.Title != "From form" || req.Metadata.TrackNumber != 7 || !req.Metadata.Compilation {
			t.Fatalf("metadata: %+v", req.Metadata)
		}
		pic, err := png.DecodeConfig(bytes.NewReader(req.Artwork))
		if err != nil || pic.Width != 3 || pic.Height != 2 {
			t.Fatalf("artwork: %+v, %v", pic, err)
		}
	default:
		t.Fatal("missing upstream upload")
	}
	if files, err = os.ReadDir(cfg.Download.TempDir); err != nil || len(files) != 0 {
		t.Fatalf("files after success: %v, %v", files, err)
	}
}

func TestCloudFileRejectsMalformedAndOversizedParts(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	s := &Server{cfg: config.NewStore(cfg), cloud: cloudupload.New(cloudupload.Deps{Store: dbtest.Open(t), Accounts: uploadTestAccounts{}})}
	for _, tc := range []struct {
		name    string
		fields  [][2]string
		artwork io.Reader
		status  int
	}{
		{"invalid padding", [][2]string{{"strict_mp4_padding", "1"}}, nil, 400},
		{"padding on mp3", [][2]string{{"strict_mp4_padding", "true"}}, nil, 400},
		{"invalid duplicate", [][2]string{{"allow_duplicate", "TRUE"}}, nil, 400},
		{"repeated option", [][2]string{{"allow_duplicate", "false"}, {"allow_duplicate", "true"}}, nil, 400},
		{"malformed", [][2]string{{"metadata", "{"}}, nil, 400},
		{"trailing", [][2]string{{"metadata", "{} {}"}}, nil, 400},
		{"null", [][2]string{{"metadata", "null"}}, nil, 400},
		{"unknown metadata", [][2]string{{"metadata", `{"artwork_path":"/local"}`}}, nil, 400},
		{"metadata too large", [][2]string{{"metadata", "{}" + strings.Repeat(" ", (64<<10)-1)}}, nil, 413},
		{"artwork too large", nil, io.LimitReader(rand.NewChaCha8([32]byte{}), (32<<20)+1), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := postCloudFile(t, s, tc.artwork, tc.fields...)
			if rec.Code != tc.status || tc.status == 413 && !strings.Contains(rec.Body.String(), "request_too_large") {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if files, err := os.ReadDir(cfg.Download.TempDir); err != nil || len(files) != 0 {
				t.Fatalf("leaked: %v, %v", files, err)
			}
		})
	}
}
