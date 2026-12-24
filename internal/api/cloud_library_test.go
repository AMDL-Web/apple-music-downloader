package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	tracks   []cloudlibrary.TrackItem
}

func (c *cloudUploadRecorder) CloudLibrary(string, string) (cloudupload.CloudClient, error) {
	return c, nil
}
func (c *cloudUploadRecorder) ListTracks(context.Context) ([]cloudlibrary.TrackItem, uint32, error) {
	return c.tracks, 1, nil
}
func (c *cloudUploadRecorder) ListTracksDelta(context.Context, uint32) (cloudlibrary.TrackDelta, error) {
	return cloudlibrary.TrackDelta{Tracks: c.tracks, Revision: 1}, nil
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

func TestCloudCheckUploadAndFullTrackReadback(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	mp3 := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x10TIT2\x00\x00\x00\x06\x00\x00\x03Sweet"), make([]byte, 834)...)
	copy(mp3[26:], "\xff\xfb\x90\x00")
	copy(mp3[26+417:], "\xff\xfb\x90\x00")
	sum := sha256.Sum256(mp3)
	digest := hex.EncodeToString(sum[:])

	track := cloudlibrary.TrackItem{
		CloudID: 77, UniversalID: "i.77", Title: "Sweet Escape", Artist: "sumimi",
		Album: "Here, the world!", AlbumArtist: "sumimi", Genre: "Anime",
		Composer: "Deguchi Ryo", Comment: "note", Year: 2025,
		TrackNumber: 1, TrackCount: 2, DiscNumber: 1, DiscCount: 2,
		Compilation: true, Rating: 80, MatchStatus: 3, Available: 1,
	}
	provider := &cloudUploadRecorder{
		uploaded: make(chan cloudlibrary.UploadRequest, 1),
		tracks:   []cloudlibrary.TrackItem{track},
	}
	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	svc := cloudupload.New(cloudupload.Deps{Store: store, Accounts: uploadTestAccounts{}, CloudClients: provider})
	defer svc.Close()
	s := &Server{cfg: config.NewStore(cfg), cloud: svc}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/cloud-library/tracks", s.cloudTracks)
	mux.HandleFunc("POST /api/v1/cloud-library/uploads/check", s.cloudCheckUpload)
	mux.HandleFunc("POST /api/v1/cloud-library/uploads/file", s.cloudFile)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	// 1. Before upload: check returns 0 duplicates.
	res, err := c.CheckCloudLibraryUpload(ctx, domain.CloudUploadCheckRequest{AccountID: "acct", FileSHA256: []string{digest}})
	if err != nil || res.Total != 1 || len(res.Duplicates) != 0 {
		t.Fatalf("pre-upload check = %+v, err=%v", res, err)
	}
	if _, err := c.CheckCloudLibraryUpload(ctx, domain.CloudUploadCheckRequest{AccountID: "acct", FileSHA256: []string{"not-hex"}}); err == nil {
		t.Fatal("accepted malformed sha256")
	}

	// 2. Upload completes and records ledger entry.
	j, err := c.UploadCloudLibraryFile(ctx, "acct", "sweet.mp3", bytes.NewReader(mp3))
	if err != nil {
		t.Fatal(err)
	}
	svc.Start(ctx)
	done := testwait.Until(t, 5*time.Second, "upload ledger", func() cloudupload.JobDetail {
		d, err := svc.GetJob(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}, func(d cloudupload.JobDetail) bool { return d.Status == cloudupload.JobCompleted })
	if done.UploadedItems != 1 {
		t.Fatalf("done = %+v", done)
	}

	// 3. After upload: check detects duplicate (case-insensitive hex).
	res, err = c.CheckCloudLibraryUpload(ctx, domain.CloudUploadCheckRequest{AccountID: "acct", FileSHA256: []string{strings.ToUpper(digest)}})
	if err != nil || res.Total != 1 || len(res.Duplicates) != 1 || res.Duplicates[0].Key != digest || res.Duplicates[0].CloudID == 0 {
		t.Fatalf("post-upload check = %+v, err=%v", res, err)
	}

	// 4. Tracks endpoint exposes all 14 editable metadata fields.
	list, err := c.ListCloudLibraryTracks(ctx, "acct", true)
	if err != nil || len(list.Tracks) != 1 {
		t.Fatalf("tracks = %+v, err=%v", list, err)
	}
	got := list.Tracks[0]
	if got.Composer != "Deguchi Ryo" || got.Comment != "note" || got.DiscNumber != 1 || got.DiscCount != 2 || !got.Compilation || got.Rating != 80 {
		t.Fatalf("missing readback metadata fields: %+v", got)
	}
}

func TestCloudBatchUploadStreamingMetadataFallbackCoverAndCleanup(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	provider := &cloudUploadRecorder{uploaded: make(chan cloudlibrary.UploadRequest, 4)}
	svc := cloudupload.New(cloudupload.Deps{Store: dbtest.Open(t), Accounts: uploadTestAccounts{}, CloudClients: provider})
	defer svc.Close()
	s := &Server{cfg: config.NewStore(cfg), cloud: svc}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/cloud-library/uploads/batch", s.cloudBatch)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	makeMP3 := func(title string) []byte {
		frameLen := len(title) + 1
		id3Len := 10 + frameLen
		hdr := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, byte(id3Len), 'T', 'I', 'T', '2', 0, 0, 0, byte(frameLen), 0, 0, 3}
		buf := append(hdr, []byte(title)...)
		payload := make([]byte, 834)
		copy(payload[0:], "\xff\xfb\x90\x00")
		copy(payload[417:], "\xff\xfb\x90\x00")
		return append(buf, payload...)
	}
	mp3A := makeMP3("Track One")
	mp3B := makeMP3("Track Two")

	// Reject mismatched item_metadata length and clean up staged files.
	t1 := "Override One"
	if _, err := c.UploadCloudLibraryBatch(ctx, "acct", []client.CloudLibraryBatchFile{
		{Filename: "01.mp3", Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(mp3A)), nil }},
		{Filename: "02.mp3", Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(mp3B)), nil }},
	}, client.CloudLibraryBatchOptions{
		ItemMetadata: []*domain.CloudMetadataOverride{{Title: &t1}},
	}); err == nil {
		t.Fatal("accepted mismatched item_metadata length")
	}
	if files, err := os.ReadDir(cfg.Download.TempDir); err != nil || len(files) != 0 {
		t.Fatalf("staged files leaked after batch rejection: %v %v", files, err)
	}

	var coverBuf bytes.Buffer
	if err := png.Encode(&coverBuf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	sharedAlbum := "Shared Album"
	trackTwoEdited := "Track Two Edited"
	j, err := c.UploadCloudLibraryBatch(ctx, "acct", []client.CloudLibraryBatchFile{
		{Filename: "01-one.mp3", Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(mp3A)), nil }},
		{Filename: "02-two.mp3", Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(mp3B)), nil }},
	}, client.CloudLibraryBatchOptions{
		JobTitle:        "Shared Album",
		Metadata:        &domain.CloudMetadataOverride{Album: &sharedAlbum},
		ItemMetadata:    []*domain.CloudMetadataOverride{nil, {Title: &trackTwoEdited}},
		Artwork:         bytes.NewReader(coverBuf.Bytes()),
		ArtworkFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if j.Title != "Shared Album" || len(j.Items) != 2 || j.Items[0].Title != "01-one.mp3" || j.Items[1].Title != "02-two.mp3" {
		t.Fatalf("unexpected batch job: %+v", j)
	}

	svc.Start(ctx)
	done := testwait.Until(t, 5*time.Second, "batch upload", func() cloudupload.JobDetail {
		d, err := svc.GetJob(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}, func(d cloudupload.JobDetail) bool {
		return d.Status != cloudupload.JobQueued && d.Status != cloudupload.JobRunning
	})
	if done.Status != cloudupload.JobCompleted || done.UploadedItems != 2 {
		t.Fatalf("done = %+v", done)
	}
	first := <-provider.uploaded
	second := <-provider.uploaded
	if first.Metadata.Title != "Track One" || first.Metadata.Album != "Shared Album" || len(first.Artwork) == 0 {
		t.Fatalf("first upload = %+v (art=%d)", first.Metadata, len(first.Artwork))
	}
	if second.Metadata.Title != "Track Two Edited" || second.Metadata.Album != "Shared Album" || len(second.Artwork) == 0 {
		t.Fatalf("second upload = %+v (art=%d)", second.Metadata, len(second.Artwork))
	}
	if files, err := os.ReadDir(cfg.Download.TempDir); err != nil || len(files) != 0 {
		t.Fatalf("staged files leaked after completion: %v %v", files, err)
	}
}
