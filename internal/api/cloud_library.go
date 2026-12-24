package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

func cloudError(w http.ResponseWriter, err error) {
	status, code := http.StatusBadGateway, CodeUpstreamError
	var maxBytes *http.MaxBytesError
	switch {
	case errors.Is(err, cloudupload.ErrInvalidRequest), errors.Is(err, cloudlibrary.ErrInvalidRequest), errors.Is(err, cloudupload.ErrUnsupportedFormat):
		status, code = 400, CodeInvalidRequest
	case errors.Is(err, cloudupload.ErrFileTooLarge), errors.As(err, &maxBytes):
		status, code = 413, CodeRequestTooLarge
	case errors.Is(err, cloudupload.ErrAccountNotFound):
		status, code = 404, CodeAccountNotFound
	case errors.Is(err, cloudupload.ErrJobNotFound):
		status, code = 404, CodeJobNotFound
	case errors.Is(err, cloudupload.ErrJobActive):
		status, code = 409, CodeJobActive
	case errors.Is(err, cloudupload.ErrJobNotCancellable):
		status, code = 409, CodeJobNotCancellable
	case errors.Is(err, cloudupload.ErrJobNotRetryable):
		status, code = 409, CodeJobNotRetryable
	case errors.Is(err, cloudupload.ErrManualTokenForbidden):
		status, code = 409, CodeManualTokenForbidden
	case errors.Is(err, cloudupload.ErrNoSourceAccount):
		status, code = 409, CodeNoSourceAccount
	case errors.Is(err, cloudupload.ErrAccountUnavailable):
		status, code = 503, CodeAppleLibraryUnavailable
	case applemusic.IsNotFound(err):
		status, code = 404, CodeCatalogNotFound
	}
	writeError(w, status, code, err.Error())
}

func cloudResult(w http.ResponseWriter, status int, data any, err error) {
	if err != nil {
		cloudError(w, err)
		return
	}
	writeJSON(w, status, data)
}

func (s *Server) cloudEnabled(w http.ResponseWriter) bool {
	if s.cloud == nil {
		writeError(w, 503, CodeFeatureUnavailable, "Cloud library unavailable")
		return false
	}
	return true
}

func cloudJSON[Req, Out any](w http.ResponseWriter, r *http.Request, status int, run func(context.Context, Req) (Out, error)) {
	var req Req
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	out, err := run(r.Context(), req)
	cloudResult(w, status, out, err)
}

func (s *Server) cloudTracks(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		q := r.URL.Query()
		only := false
		if q.Has("uploaded_only") {
			var err error
			only, err = strconv.ParseBool(q.Get("uploaded_only"))
			if err != nil {
				cloudError(w, cloudupload.ErrInvalidRequest)
				return
			}
		}
		if strings.TrimSpace(q.Get("account_id")) == "" {
			cloudError(w, cloudupload.ErrInvalidRequest)
			return
		}
		if !s.cloudEnabled(w) {
			return
		}
		out, err := s.cloud.ListTracks(r.Context(), q.Get("account_id"), only)
		cloudResult(w, 200, out, err)
		return
	}
	if !s.cloudEnabled(w) {
		return
	}
	if r.Method == http.MethodPatch {
		cloudJSON(w, r, 200, s.cloud.EditTracks)
	} else {
		cloudJSON(w, r, 200, s.cloud.DeleteTracks)
	}
}

func (s *Server) cloudUpload(w http.ResponseWriter, r *http.Request) {
	if s.cloudEnabled(w) {
		cloudJSON(w, r, 202, s.cloud.StartUpload)
	}
}

func (s *Server) cloudCheckUpload(w http.ResponseWriter, r *http.Request) {
	if s.cloudEnabled(w) {
		cloudJSON(w, r, 200, s.cloud.CheckUpload)
	}
}

func (s *Server) cloudPreview(w http.ResponseWriter, r *http.Request) {
	if s.cloudEnabled(w) {
		cloudJSON(w, r, 200, s.cloud.PreviewTransfer)
	}
}

func (s *Server) cloudTransfer(w http.ResponseWriter, r *http.Request) {
	if s.cloudEnabled(w) {
		cloudJSON(w, r, 202, s.cloud.StartTransfer)
	}
}

func (s *Server) cloudJobs(w http.ResponseWriter, r *http.Request) {
	if !s.cloudEnabled(w) {
		return
	}
	q := r.URL.Query()
	limit, offset, err := parseBrowsePage(q, 50, 200)
	if err != nil {
		writeError(w, 400, CodeInvalidRequest, err.Error())
		return
	}
	out, err := s.cloud.ListJobs(r.Context(), cloudupload.JobListFilter{AccountID: q.Get("account_id"), Status: cloudupload.JobStatus(q.Get("status")), Kind: cloudupload.JobKind(q.Get("kind")), Limit: limit, Offset: offset})
	cloudResult(w, 200, out, err)
}

func (s *Server) cloudJob(w http.ResponseWriter, r *http.Request) {
	if !s.cloudEnabled(w) {
		return
	}
	out, err := s.cloud.GetJob(r.Context(), r.PathValue("job_id"))
	cloudResult(w, 200, out, err)
}

func (s *Server) cloudCancel(w http.ResponseWriter, r *http.Request) {
	if !s.cloudEnabled(w) {
		return
	}
	out, err := s.cloud.CancelJob(r.Context(), r.PathValue("job_id"))
	cloudResult(w, 200, out, err)
}

func (s *Server) cloudRetry(w http.ResponseWriter, r *http.Request) {
	if !s.cloudEnabled(w) {
		return
	}
	out, err := s.cloud.RetryJob(r.Context(), r.PathValue("job_id"))
	cloudResult(w, 202, out, err)
}

func (s *Server) cloudDeleteJob(w http.ResponseWriter, r *http.Request) {
	if !s.cloudEnabled(w) {
		return
	}
	if err := s.cloud.DeleteJob(r.Context(), r.PathValue("job_id")); err != nil {
		cloudError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const (
	maxCloudMetadataBytes      = 64 << 10
	maxCloudBatchMetadataBytes = 1 << 20
	maxCloudBatchBodyBytes     = int64(4) << 30
)

func (s *Server) cloudFile(w http.ResponseWriter, r *http.Request) {
	s.cloudMultipart(w, r, false)
}

func (s *Server) cloudBatch(w http.ResponseWriter, r *http.Request) {
	s.cloudMultipart(w, r, true)
}

func (s *Server) cloudMultipart(w http.ResponseWriter, r *http.Request, batch bool) {
	if !s.cloudEnabled(w) {
		return
	}
	// Leave room for form fields and multipart framing even when files are at
	// their individual limits.
	bodyLimit := cloudupload.MaxUploadFileBytes + cloudupload.MaxUploadArtworkBytes + (1 << 20)
	if batch {
		bodyLimit = maxCloudBatchBodyBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
	reader, err := r.MultipartReader()
	if err != nil {
		cloudError(w, cloudupload.ErrInvalidRequest)
		return
	}
	dir := s.currentConfig().Download.TempDir
	req := cloudupload.UploadRequest{CleanupPathsAfterDone: true}
	var staged []string
	defer func() {
		for _, path := range staged {
			_ = os.Remove(path)
		}
	}()
	seen := make(map[string]bool)
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			cloudMultipartError(w, err)
			return
		}
		name := part.FormName()
		if (!batch || name != "file") && seen[name] {
			cloudError(w, cloudupload.ErrInvalidRequest)
			return
		}
		seen[name] = true
		switch name {
		case "file", "artwork":
			if name == "file" && batch && len(req.Paths) >= cloudupload.MaxUploadBatchFiles {
				cloudError(w, cloudupload.ErrInvalidRequest)
				return
			}
			limit := cloudupload.MaxUploadFileBytes
			if name == "artwork" {
				limit = cloudupload.MaxUploadArtworkBytes
			}
			path, err := stageCloudFile(dir, part, limit)
			if err != nil {
				cloudMultipartError(w, err)
				return
			}
			staged = append(staged, path)
			if name == "file" {
				req.Paths = append(req.Paths, path)
				base := filepath.Base(part.FileName())
				req.DisplayNames = append(req.DisplayNames, base)
				if len(req.Paths) == 1 {
					req.DisplayName = base
				}
			} else {
				req.ArtworkPath = path
			}
		default:
			if err := readCloudField(part, &req, batch); err != nil {
				cloudMultipartError(w, err)
				return
			}
		}
	}
	if len(req.Paths) == 0 || req.AccountID == "" {
		cloudError(w, cloudupload.ErrInvalidRequest)
		return
	}
	if len(req.ItemMetadata) > 0 && len(req.ItemMetadata) != len(req.Paths) {
		cloudError(w, cloudupload.ErrInvalidRequest)
		return
	}
	out, err := s.cloud.StartUpload(r.Context(), req)
	if err == nil {
		staged = nil // The durable job now owns all staged files, including across retries.
	}
	cloudResult(w, http.StatusAccepted, out, err)
}

func stageCloudFile(dir string, part *multipart.Part, limit int64) (string, error) {
	if part.FileName() == "" {
		return "", cloudupload.ErrInvalidRequest
	}
	ext := strings.ToLower(filepath.Ext(part.FileName()))
	if len(ext) > 8 {
		return "", cloudupload.ErrUnsupportedFormat
	}
	f, err := os.CreateTemp(dir, "cloud-upload-*"+ext)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(part, limit+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if n > limit {
		err = &http.MaxBytesError{Limit: limit}
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func readCloudField(part *multipart.Part, req *cloudupload.UploadRequest, batch bool) error {
	if part.FileName() != "" {
		return cloudupload.ErrInvalidRequest
	}
	name := part.FormName()
	var limit int64
	switch name {
	case "account_id":
		limit = 1024
	case "strict_mp4_padding", "allow_duplicate":
		limit = int64(len("false"))
	case "metadata":
		limit = maxCloudMetadataBytes
	case "job_title":
		if !batch {
			return cloudupload.ErrInvalidRequest
		}
		limit = 512
	case "artwork_mode":
		if !batch {
			return cloudupload.ErrInvalidRequest
		}
		limit = int64(len("fallback"))
	case "item_metadata":
		if !batch {
			return cloudupload.ErrInvalidRequest
		}
		limit = maxCloudBatchMetadataBytes
	default:
		return cloudupload.ErrInvalidRequest
	}
	data, err := io.ReadAll(io.LimitReader(part, limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > limit {
		if name == "metadata" || name == "item_metadata" {
			return &http.MaxBytesError{Limit: limit}
		}
		return cloudupload.ErrInvalidRequest
	}
	switch name {
	case "account_id":
		req.AccountID = string(data)
	case "job_title":
		req.JobTitle = strings.TrimSpace(string(data))
	case "artwork_mode":
		switch string(data) {
		case "replace":
			req.ArtworkFallback = false
		case "fallback":
			req.ArtworkFallback = true
		default:
			return cloudupload.ErrInvalidRequest
		}
	case "strict_mp4_padding", "allow_duplicate":
		if string(data) != "true" && string(data) != "false" {
			return cloudupload.ErrInvalidRequest
		}
		v := string(data) == "true"
		if name == "strict_mp4_padding" {
			req.StrictMP4Padding = &v
		} else {
			req.AllowDuplicate = v
		}
	case "metadata":
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req.Metadata); err != nil || req.Metadata == nil {
			return cloudupload.ErrInvalidRequest
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			return cloudupload.ErrInvalidRequest
		}
	case "item_metadata":
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		var items []*cloudupload.MetadataOverride
		if err := decoder.Decode(&items); err != nil || items == nil {
			return cloudupload.ErrInvalidRequest
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			return cloudupload.ErrInvalidRequest
		}
		req.ItemMetadata = items
	}
	return nil
}

func cloudMultipartError(w http.ResponseWriter, err error) {
	var large *http.MaxBytesError
	var fsErr *os.PathError
	switch {
	case errors.As(err, &large), errors.Is(err, cloudupload.ErrInvalidRequest), errors.Is(err, cloudupload.ErrUnsupportedFormat):
		cloudError(w, err)
	case errors.As(err, &fsErr):
		writeStoreError(w, "stage cloud upload", err)
	default:
		writeError(w, 400, CodeInvalidRequest, "invalid multipart upload")
	}
}
