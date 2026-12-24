package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"

	"amdl/internal/domain"
)

// ListCloudLibraryTracks calls GET /api/v1/cloud-library/tracks.
func (c *Client) ListCloudLibraryTracks(ctx context.Context, accountID string, uploadedOnly bool) (domain.CloudTracksResponse, error) {
	var out domain.CloudTracksResponse
	err := c.do(ctx, http.MethodGet, "/api/v1/cloud-library/tracks", url.Values{"account_id": {accountID}, "uploaded_only": {strconv.FormatBool(uploadedOnly)}}, nil, &out, 200)
	return out, err
}

// EditCloudLibraryTracks calls PATCH /api/v1/cloud-library/tracks.
func (c *Client) EditCloudLibraryTracks(ctx context.Context, req domain.CloudEditTracksRequest) (domain.CloudEditTracksResponse, error) {
	var out domain.CloudEditTracksResponse
	err := c.do(ctx, http.MethodPatch, "/api/v1/cloud-library/tracks", nil, req, &out, 200)
	return out, err
}

// DeleteCloudLibraryTracks calls DELETE /api/v1/cloud-library/tracks.
func (c *Client) DeleteCloudLibraryTracks(ctx context.Context, req domain.CloudDeleteTracksRequest) (domain.CloudDeleteTracksResponse, error) {
	var out domain.CloudDeleteTracksResponse
	err := c.do(ctx, http.MethodDelete, "/api/v1/cloud-library/tracks", nil, req, &out, 200)
	return out, err
}

// CreateCloudLibraryUpload calls POST /api/v1/cloud-library/uploads.
func (c *Client) CreateCloudLibraryUpload(ctx context.Context, req domain.CloudUploadRequest) (domain.CloudJobDetail, error) {
	var out domain.CloudJobDetail
	err := c.do(ctx, http.MethodPost, "/api/v1/cloud-library/uploads", nil, req, &out, 202)
	return out, err
}

// CheckCloudLibraryUpload calls POST /api/v1/cloud-library/uploads/check.
func (c *Client) CheckCloudLibraryUpload(ctx context.Context, req domain.CloudUploadCheckRequest) (domain.CloudUploadCheckResponse, error) {
	var out domain.CloudUploadCheckResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/cloud-library/uploads/check", nil, req, &out, 200)
	return out, err
}

// PreviewCloudLibraryTransfer calls POST /api/v1/cloud-library/transfers/preview.
func (c *Client) PreviewCloudLibraryTransfer(ctx context.Context, req domain.CloudTransferRequest) (domain.CloudTransferPreview, error) {
	var out domain.CloudTransferPreview
	err := c.do(ctx, http.MethodPost, "/api/v1/cloud-library/transfers/preview", nil, req, &out, 200)
	return out, err
}

// CreateCloudLibraryTransfer calls POST /api/v1/cloud-library/transfers.
func (c *Client) CreateCloudLibraryTransfer(ctx context.Context, req domain.CloudTransferRequest) (domain.CloudJobDetail, error) {
	var out domain.CloudJobDetail
	err := c.do(ctx, http.MethodPost, "/api/v1/cloud-library/transfers", nil, req, &out, 202)
	return out, err
}

// ListCloudLibraryJobs calls GET /api/v1/cloud-library/jobs.
func (c *Client) ListCloudLibraryJobs(ctx context.Context, f domain.CloudJobListFilter) (domain.CloudJobListPage, error) {
	q := url.Values{}
	if f.AccountID != "" {
		q.Set("account_id", f.AccountID)
	}
	if f.Status != "" {
		q.Set("status", string(f.Status))
	}
	if f.Kind != "" {
		q.Set("kind", string(f.Kind))
	}
	if f.Limit != 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	if f.Offset != 0 {
		q.Set("offset", strconv.Itoa(f.Offset))
	}
	var out domain.CloudJobListPage
	err := c.do(ctx, http.MethodGet, "/api/v1/cloud-library/jobs", q, nil, &out, 200)
	return out, err
}

// GetCloudLibraryJob calls GET /api/v1/cloud-library/jobs/{job_id}.
func (c *Client) GetCloudLibraryJob(ctx context.Context, jobID string) (domain.CloudJobDetail, error) {
	var out domain.CloudJobDetail
	err := c.do(ctx, http.MethodGet, "/api/v1/cloud-library/jobs/"+url.PathEscape(jobID), nil, nil, &out, 200)
	return out, err
}

// DeleteCloudLibraryJob calls DELETE /api/v1/cloud-library/jobs/{job_id}.
func (c *Client) DeleteCloudLibraryJob(ctx context.Context, jobID string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/cloud-library/jobs/"+url.PathEscape(jobID), nil, nil, nil, 204)
}

// CancelCloudLibraryJob calls POST /api/v1/cloud-library/jobs/{job_id}/cancel.
func (c *Client) CancelCloudLibraryJob(ctx context.Context, jobID string) (domain.CloudJobDetail, error) {
	var out domain.CloudJobDetail
	err := c.do(ctx, http.MethodPost, "/api/v1/cloud-library/jobs/"+url.PathEscape(jobID)+"/cancel", nil, nil, &out, 200)
	return out, err
}

// RetryCloudLibraryJob calls POST /api/v1/cloud-library/jobs/{job_id}/retry.
func (c *Client) RetryCloudLibraryJob(ctx context.Context, jobID string) (domain.CloudJobDetail, error) {
	var out domain.CloudJobDetail
	err := c.do(ctx, http.MethodPost, "/api/v1/cloud-library/jobs/"+url.PathEscape(jobID)+"/retry", nil, nil, &out, 202)
	return out, err
}

// CloudLibraryFileOptions supplies the optional fields of a multipart upload.
type CloudLibraryFileOptions struct {
	StrictMP4Padding *bool
	AllowDuplicate   bool
	Metadata         *domain.CloudMetadataOverride
	Artwork          io.Reader
}

// UploadCloudLibraryFile streams a single audio file with the server defaults.
func (c *Client) UploadCloudLibraryFile(ctx context.Context, accountID, filename string, audio io.Reader) (domain.CloudJobDetail, error) {
	return c.UploadCloudLibraryFileWith(ctx, accountID, filename, audio, CloudLibraryFileOptions{})
}

// UploadCloudLibraryFileWith streams the audio and optional artwork. The caller
// retains ownership of both readers.
func (c *Client) UploadCloudLibraryFileWith(ctx context.Context, accountID, filename string, audio io.Reader, opts CloudLibraryFileOptions) (domain.CloudJobDetail, error) {
	var out domain.CloudJobDetail
	if audio == nil {
		return out, errors.New("missing audio reader")
	}
	var framing bytes.Buffer
	mw := multipart.NewWriter(&framing)
	if err := mw.WriteField("account_id", accountID); err != nil {
		return out, err
	}
	if opts.StrictMP4Padding != nil {
		if err := mw.WriteField("strict_mp4_padding", strconv.FormatBool(*opts.StrictMP4Padding)); err != nil {
			return out, err
		}
	}
	if opts.AllowDuplicate {
		if err := mw.WriteField("allow_duplicate", "true"); err != nil {
			return out, err
		}
	}
	if opts.Metadata != nil {
		raw, err := json.Marshal(opts.Metadata)
		if err != nil {
			return out, err
		}
		if err = mw.WriteField("metadata", string(raw)); err != nil {
			return out, err
		}
	}
	// Buffer only form fields and boundaries. Insert each file reader
	// immediately after its MIME headers, without a writer goroutine.
	var parts []io.Reader
	offset := 0
	addFile := func(field, name string, src io.Reader) error {
		if _, err := mw.CreateFormFile(field, name); err != nil {
			return err
		}
		parts = append(parts, bytes.NewReader(framing.Bytes()[offset:]), src)
		offset = framing.Len()
		return nil
	}
	if opts.Artwork != nil {
		if err := addFile("artwork", "cover", opts.Artwork); err != nil {
			return out, err
		}
	}
	if err := addFile("file", filepath.Base(filename), audio); err != nil {
		return out, err
	}
	if err := mw.Close(); err != nil {
		return out, err
	}
	body := io.MultiReader(append(parts, bytes.NewReader(framing.Bytes()[offset:]))...)
	err := c.doRaw(ctx, http.MethodPost, "/api/v1/cloud-library/uploads/file", nil, mw.FormDataContentType(), body, &out, http.StatusAccepted)
	return out, err
}

// CloudLibraryBatchFile supplies one lazily opened audio stream for a batch upload.
type CloudLibraryBatchFile struct {
	Filename string
	Open     func() (io.ReadCloser, error)
}

// CloudLibraryBatchOptions supplies the optional fields of a multi-file upload.
type CloudLibraryBatchOptions struct {
	StrictMP4Padding *bool
	AllowDuplicate   bool
	JobTitle         string
	Metadata         *domain.CloudMetadataOverride
	ItemMetadata     []*domain.CloudMetadataOverride
	Artwork          io.Reader
	ArtworkFallback  bool
}

type lazyStreamReader struct {
	open   func() (io.ReadCloser, error)
	rc     io.ReadCloser
	closed bool
}

func (l *lazyStreamReader) Read(p []byte) (int, error) {
	if l.closed {
		return 0, io.EOF
	}
	if l.rc == nil {
		if l.open == nil {
			l.closed = true
			return 0, errors.New("missing audio opener")
		}
		rc, err := l.open()
		if err != nil {
			l.closed = true
			return 0, err
		}
		l.rc = rc
	}
	n, err := l.rc.Read(p)
	if err != nil {
		_ = l.Close()
	}
	return n, err
}

func (l *lazyStreamReader) Close() error {
	l.closed = true
	if l.rc == nil {
		return nil
	}
	err := l.rc.Close()
	l.rc = nil
	return err
}

// UploadCloudLibraryBatch streams multiple audio files as a single cloud upload
// job, opening one audio reader at a time to keep memory and descriptors flat.
func (c *Client) UploadCloudLibraryBatch(ctx context.Context, accountID string, files []CloudLibraryBatchFile, opts CloudLibraryBatchOptions) (domain.CloudJobDetail, error) {
	var out domain.CloudJobDetail
	if len(files) == 0 {
		return out, errors.New("missing audio files")
	}
	var framing bytes.Buffer
	mw := multipart.NewWriter(&framing)
	if err := mw.WriteField("account_id", accountID); err != nil {
		return out, err
	}
	if opts.JobTitle != "" {
		if err := mw.WriteField("job_title", opts.JobTitle); err != nil {
			return out, err
		}
	}
	if opts.StrictMP4Padding != nil {
		if err := mw.WriteField("strict_mp4_padding", strconv.FormatBool(*opts.StrictMP4Padding)); err != nil {
			return out, err
		}
	}
	if opts.AllowDuplicate {
		if err := mw.WriteField("allow_duplicate", "true"); err != nil {
			return out, err
		}
	}
	if opts.Metadata != nil {
		raw, err := json.Marshal(opts.Metadata)
		if err != nil {
			return out, err
		}
		if err = mw.WriteField("metadata", string(raw)); err != nil {
			return out, err
		}
	}
	if len(opts.ItemMetadata) > 0 {
		raw, err := json.Marshal(opts.ItemMetadata)
		if err != nil {
			return out, err
		}
		if err = mw.WriteField("item_metadata", string(raw)); err != nil {
			return out, err
		}
	}
	if opts.Artwork != nil && opts.ArtworkFallback {
		if err := mw.WriteField("artwork_mode", "fallback"); err != nil {
			return out, err
		}
	}
	var parts []io.Reader
	var closers []*lazyStreamReader
	defer func() {
		for _, cl := range closers {
			_ = cl.Close()
		}
	}()
	offset := 0
	addFile := func(field, name string, src io.Reader) error {
		if _, err := mw.CreateFormFile(field, name); err != nil {
			return err
		}
		parts = append(parts, bytes.NewReader(framing.Bytes()[offset:]), src)
		offset = framing.Len()
		return nil
	}
	if opts.Artwork != nil {
		if err := addFile("artwork", "cover", opts.Artwork); err != nil {
			return out, err
		}
	}
	for _, f := range files {
		lr := &lazyStreamReader{open: f.Open}
		closers = append(closers, lr)
		if err := addFile("file", filepath.Base(f.Filename), lr); err != nil {
			return out, err
		}
	}
	if err := mw.Close(); err != nil {
		return out, err
	}
	body := io.MultiReader(append(parts, bytes.NewReader(framing.Bytes()[offset:]))...)
	err := c.doRaw(ctx, http.MethodPost, "/api/v1/cloud-library/uploads/batch", nil, mw.FormDataContentType(), body, &out, http.StatusAccepted)
	return out, err
}
