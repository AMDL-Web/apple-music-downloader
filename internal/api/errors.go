package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"amdl/internal/db"
)

// ErrorCode is the stable, machine-readable code of an error response. Each
// constant below is a value of the ErrorCode enum in openapi.yaml, and the two
// sets are kept equal by TestErrorCodesMatchSpec. Clients switch on the code;
// the message is for humans and may change.
type ErrorCode string

// Error codes, grouped by the HTTP status they are sent with.
const (
	// 400
	CodeInvalidRequest ErrorCode = "invalid_request"
	CodeInvalidJSON    ErrorCode = "invalid_json"
	// CodeInvalidScope: a reset or check names no valid scope.
	CodeInvalidScope ErrorCode = "invalid_scope"
	// 401
	CodeAuthenticationFailed ErrorCode = "authentication_failed"
	CodeSessionExpired       ErrorCode = "session_expired"
	CodeReauthRequired       ErrorCode = "reauth_required"
	// 404
	CodeRouteNotFound   ErrorCode = "route_not_found"
	CodeJobNotFound     ErrorCode = "job_not_found"
	CodeLoginNotFound   ErrorCode = "login_not_found"
	CodeAccountNotFound ErrorCode = "account_not_found"
	CodeCatalogNotFound ErrorCode = "catalog_not_found"
	CodeHookNotFound    ErrorCode = "hook_not_found"
	CodeRuleNotFound    ErrorCode = "rule_not_found"
	// CodeResourceNotFound: no album or playlist record, or pending add,
	// has the id.
	CodeResourceNotFound ErrorCode = "resource_not_found"
	// 405
	CodeMethodNotAllowed ErrorCode = "method_not_allowed"
	// 409
	CodeRuleAlreadyExists    ErrorCode = "rule_already_exists"
	CodeJobActive            ErrorCode = "job_active"
	CodeJobNotRetryable      ErrorCode = "job_not_retryable"
	CodeJobNotCancellable    ErrorCode = "job_not_cancellable"
	CodeManualTokenForbidden ErrorCode = "manual_token_forbidden"
	CodeNoSourceAccount      ErrorCode = "no_source_account"
	CodeJobNotQueued         ErrorCode = "job_not_queued"
	CodeDuplicateActive      ErrorCode = "duplicate_active"
	CodeAlreadyLoggedIn      ErrorCode = "already_logged_in"
	CodeLoginPending         ErrorCode = "login_pending"
	// CodeAccountLimit: the wrapper holds its most accounts (10).
	CodeAccountLimit ErrorCode = "account_limit_reached"
	// CodeDeviceLimitReached: Apple's 10-device slot limit (3058) was hit.
	CodeDeviceLimitReached ErrorCode = "device_limit_reached"
	// CodeAppleLibrarySyncRunning: POST /apple-library/sync while a pass runs.
	CodeAppleLibrarySyncRunning ErrorCode = "apple_library_sync_running"
	CodeHookReadOnly            ErrorCode = "hook_read_only"
	CodeHookExists              ErrorCode = "hook_exists"
	CodeHookConflict            ErrorCode = "hook_conflict"
	// CodeRunActive: the record has a queued or running run; pause it first.
	CodeRunActive ErrorCode = "run_active"
	// CodeMainNotDone: another quality needs the track's main slot done.
	CodeMainNotDone ErrorCode = "main_not_done"
	// CodeQualityPresent: the main slot already holds that codec.
	CodeQualityPresent ErrorCode = "quality_present"
	// CodeOverwriteChanged: the record's existing files expanded beyond the
	// caller's confirmed replace_slots before the reset ran.
	CodeOverwriteChanged ErrorCode = "overwrite_changed"
	// CodeCheckRunning: POST /library/check while a check runs.
	CodeCheckRunning ErrorCode = "check_running"
	// CodeDRMDuplicate: imported DRM credential already exists in the pool.
	CodeDRMDuplicate ErrorCode = "drm_credential_duplicate"
	// CodeDRMLimitReached: the DRM credential pool already holds 10 entries.
	CodeDRMLimitReached ErrorCode = "drm_credential_limit_reached"
	// 413
	CodeRequestTooLarge ErrorCode = "request_too_large"
	// 422
	CodeInvalidOverrides    ErrorCode = "invalid_overrides"
	CodeConfigKeyNotMutable ErrorCode = "config_key_not_mutable"
	CodeInvalidConfig       ErrorCode = "invalid_config"
	CodeInvalidHook         ErrorCode = "invalid_hook"
	CodeInvalidHooksFile    ErrorCode = "invalid_hooks_file"
	CodeInvalidRule         ErrorCode = "invalid_rule"
	CodeNoURLsAccepted      ErrorCode = "no_urls_accepted"
	// 429
	CodeUpstreamRateLimited ErrorCode = "upstream_rate_limited"
	// 500
	CodeInternalError ErrorCode = "internal_error"
	CodeStoreError    ErrorCode = "store_error"
	// 501
	CodeLoginUnsupported ErrorCode = "login_unsupported"
	// 502
	CodeUpstreamError ErrorCode = "upstream_error"
	// 503
	CodeQueueFull          ErrorCode = "queue_full"
	CodeWrapperUnavailable ErrorCode = "wrapper_unavailable"
	// CodeWrapperUnauthorized: the wrapper's gateway or proxy answered 401
	// to wrapper.token, or wants one that is not set.
	CodeWrapperUnauthorized ErrorCode = "wrapper_unauthorized"
	CodeFeatureUnavailable  ErrorCode = "feature_unavailable"
	// CodeAppleLibraryUnavailable: the Apple library cannot be read (no
	// usable media-user-token) and nothing is cached.
	CodeAppleLibraryUnavailable ErrorCode = "apple_library_unavailable"
	// CodeDownloadsDirUnavailable: download.downloads_dir is missing or not
	// a directory, so a disk check would see every file gone.
	CodeDownloadsDirUnavailable ErrorCode = "downloads_dir_unavailable"
	// 504
	CodeUpstreamTimeout ErrorCode = "upstream_timeout"
)

// errorResponse is the body of every non-2xx JSON response (the ErrorResponse
// schema), except GET /api/v1/health, whose 503 keeps the HealthResponse body.
type errorResponse struct {
	Error errorObject `json:"error"`
}

type errorObject struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Details any       `json:"details,omitempty"`
}

func writeError(w http.ResponseWriter, status int, code ErrorCode, message string) {
	writeErrorDetails(w, status, code, message, nil)
}

// writeErrorDetails is writeError with a code-specific details object.
func writeErrorDetails(w http.ResponseWriter, status int, code ErrorCode, message string, details any) {
	writeJSON(w, status, errorResponse{Error: errorObject{Code: code, Message: message, Details: details}})
}

// writeStoreError answers a failed store read or write: 500 store_error, which
// tells the client the request may succeed if retried.
func writeStoreError(w http.ResponseWriter, op string, err error) {
	writeError(w, http.StatusInternalServerError, CodeStoreError, fmt.Sprintf("%s: %v", op, err))
}

// writeJobLookupError answers a failed job lookup. Only a missing row is a
// 404: a transient store error must not tell a client to drop a job that
// still exists.
func writeJobLookupError(w http.ResponseWriter, jobID string, err error) {
	if isJobNotFound(err) {
		writeError(w, http.StatusNotFound, CodeJobNotFound, fmt.Sprintf("job %s not found", jobID))
		return
	}
	writeStoreError(w, "read job "+jobID, err)
}

// forDisplay drops db.ErrCorruptOverrides from a run read only to be shown or
// deleted: the run is shown without its overrides, while a retry or a move
// still refuses it.
func forDisplay(err error) error {
	if errors.Is(err, db.ErrCorruptOverrides) {
		return nil
	}
	return err
}

// isJobNotFound reports a missing job: the store answers sql.ErrNoRows, the
// job manager db.ErrJobNotFound.
func isJobNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || errors.Is(err, db.ErrJobNotFound)
}
