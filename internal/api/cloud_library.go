package api

import (
	"context"
	"errors"
	"io"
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

func (s *Server) cloudFile(w http.ResponseWriter, r *http.Request) {
	if !s.cloudEnabled(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, cloudupload.MaxUploadFileBytes+(1<<20))
	reader, err := r.MultipartReader()
	if err != nil {
		cloudError(w, cloudupload.ErrInvalidRequest)
		return
	}
	var account, path string
	defer func() {
		if path != "" {
			_ = os.Remove(path)
		}
	}()
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			cloudMultipartError(w, err)
			return
		}
		switch part.FormName() {
		case "account_id":
			if account != "" || part.FileName() != "" {
				cloudError(w, cloudupload.ErrInvalidRequest)
				return
			}
			data, err := io.ReadAll(io.LimitReader(part, 1025))
			if err != nil {
				cloudMultipartError(w, err)
				return
			}
			if len(data) > 1024 || len(data) == 0 {
				cloudError(w, cloudupload.ErrInvalidRequest)
				return
			}
			account = string(data)
		case "file":
			if path != "" || part.FileName() == "" {
				cloudError(w, cloudupload.ErrInvalidRequest)
				return
			}
			ext := strings.ToLower(filepath.Ext(part.FileName()))
			if len(ext) > 8 {
				cloudError(w, cloudupload.ErrUnsupportedFormat)
				return
			}
			f, err := os.CreateTemp(s.currentConfig().Download.TempDir, "cloud-upload-*"+ext)
			if err != nil {
				writeStoreError(w, "stage cloud upload", err)
				return
			}
			path = f.Name()
			n, err := io.Copy(f, io.LimitReader(part, cloudupload.MaxUploadFileBytes+1))
			closeErr := f.Close()
			if n > cloudupload.MaxUploadFileBytes {
				cloudError(w, cloudupload.ErrFileTooLarge)
				return
			}
			if err != nil {
				cloudMultipartError(w, err)
				return
			}
			if closeErr != nil {
				writeStoreError(w, "close cloud upload", closeErr)
				return
			}
		default:
			cloudError(w, cloudupload.ErrInvalidRequest)
			return
		}
	}
	if path == "" || account == "" {
		cloudError(w, cloudupload.ErrInvalidRequest)
		return
	}
	out, err := s.cloud.StartUpload(r.Context(), cloudupload.UploadRequest{AccountID: account, Paths: []string{path}, CleanupPathsAfterDone: true})
	if err == nil {
		path = ""
	}
	cloudResult(w, 202, out, err)
}

func cloudMultipartError(w http.ResponseWriter, err error) {
	var large *http.MaxBytesError
	var fsErr *os.PathError
	switch {
	case errors.As(err, &large):
		cloudError(w, err)
	case errors.As(err, &fsErr):
		writeStoreError(w, "stage cloud upload", err)
	default:
		writeError(w, 400, CodeInvalidRequest, "invalid multipart upload")
	}
}
