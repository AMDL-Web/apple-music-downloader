package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/hookpreset"
	"amdl/internal/hooks"
	"amdl/internal/logging"
)

// HooksService manages the hooks master switch, SQLite webhook entries, and
// explicit reloads of read-only exec entries from hooks.yaml. Command entries
// are never written or executed through it.
type HooksService interface {
	SetEnabled(on bool) (hooks.Listing, error)
	PutWebhook(name string, p hooks.WebhookPatch) (hooks.ListedEntry, error)
	Delete(name string) error
	Test(ctx context.Context, name string) error
	Replay(ctx context.Context, name string, payload hooks.Payload) error
	ReloadExec(ctx context.Context) (hooks.Listing, error)
}

func (s *Server) listHooks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manager.ListHooks())
}

// listHookPresets answers with the presets a webhook can be built from,
// whether or not this process can write hooks.yaml.
func (s *Server) listHookPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"presets": hookpreset.All})
}

// hooksEditor is the editor, or false after answering 503 when this process
// has none.
func (s *Server) hooksEditor(w http.ResponseWriter) (HooksService, bool) {
	if s.hooks == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "hooks.yaml cannot be edited in this process")
		return nil, false
	}
	return s.hooks, true
}

func (s *Server) setHooksEnabled(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.hooksEditor(w)
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "enabled is required")
		return
	}
	listing, err := ed.SetEnabled(*req.Enabled)
	if err != nil {
		writeHookError(w, "", err)
		return
	}
	s.invalidate(domain.StateHooks)
	writeJSON(w, http.StatusOK, listing)
}

// hookWrite is the body of PUT /hooks/{name}: an omitted field keeps the
// entry's value, as PUT /config does, so a client changes the events of a
// hook without sending its address and tokens again. Preset and Values build
// the request from internal/hookpreset in place of URL, Method, Headers and
// Body.
type hookWrite struct {
	Preset          *string            `json:"preset"`
	Values          map[string]string  `json:"values"`
	Type            *string            `json:"type"`
	Enabled         *bool              `json:"enabled"`
	Events          *[]string          `json:"events"`
	JobTypes        *[]string          `json:"job_types"`
	SkipEmpty       *bool              `json:"skip_empty"`
	DebounceSeconds *int               `json:"debounce_seconds"`
	TimeoutSeconds  *int               `json:"timeout_seconds"`
	MaxAttempts     *int               `json:"max_attempts"`
	Method          *string            `json:"method"`
	URL             *string            `json:"url"`
	Headers         *map[string]string `json:"headers"`
	Body            *string            `json:"body"`
	Secret          *string            `json:"secret"`
}

func (s *Server) updateHook(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.hooksEditor(w)
	if !ok {
		return
	}
	name, ok := hookName(w, r)
	if !ok {
		return
	}
	var req hookWrite
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	if req.Type != nil && *req.Type != "webhook" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "only webhook hooks are written through the API; command hooks are edited in hooks.yaml")
		return
	}
	patch := hooks.WebhookPatch{
		CreateOnly:       strings.TrimSpace(r.Header.Get("If-None-Match")) == "*",
		ExpectedRevision: parseIfMatchRevision(r.Header.Get("If-Match")),
		Enabled:          req.Enabled, Events: req.Events, JobTypes: req.JobTypes,
		SkipEmpty: req.SkipEmpty, DebounceSeconds: req.DebounceSeconds,
		TimeoutSeconds: req.TimeoutSeconds, MaxAttempts: req.MaxAttempts,
		Method: req.Method, URL: req.URL, Headers: req.Headers, Body: req.Body, Secret: req.Secret,
	}
	raw := req.Method != nil || req.URL != nil || req.Headers != nil || req.Body != nil
	switch {
	case req.Preset != nil && raw:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "preset and values build url, method, headers and body; send one or the other")
		return
	case req.Preset != nil:
		p, ok := hookpreset.Find(*req.Preset)
		if !ok {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "no preset is named "+*req.Preset)
			return
		}
		built, err := p.Build(req.Values)
		if err != nil {
			var valErr *hookpreset.ValidationError
			if errors.As(err, &valErr) {
				details := map[string]any{"preset": p.ID, "error_code": valErr.Code}
				if valErr.Field != "" {
					details["field_key"] = valErr.Field
				}
				if len(valErr.Choices) > 0 {
					details["choices"] = valErr.Choices
				}
				writeErrorDetails(w, http.StatusUnprocessableEntity, CodeInvalidHook, valErr.Error(), details)
				return
			}
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidHook, err.Error())
			return
		}
		patch.Method, patch.URL, patch.Headers, patch.Body = &built.Method, &built.URL, &built.Headers, &built.Body
		patch.Preset, patch.NewEvents, patch.NewSkipEmpty, patch.NewDebounceSeconds = &p.ID, p.Events, p.SkipEmpty, p.DebounceSeconds
		patch.ClearSecret = true
		if req.Secret == nil && built.Secret != "" {
			s := built.Secret
			patch.Secret = &s
		}
	case req.Values != nil:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "values need a preset")
		return
	case raw:
		// A request written by hand is no preset's any more.
		none := ""
		patch.Preset = &none
		if req.URL != nil && req.Secret == nil {
			patch.ClearSecret = true
		}
	}
	entry, err := ed.PutWebhook(name, patch)
	if err != nil {
		writeHookError(w, name, err)
		return
	}
	s.invalidate(domain.StateHooks)
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) deleteHook(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.hooksEditor(w)
	if !ok {
		return
	}
	name, ok := hookName(w, r)
	if !ok {
		return
	}
	if err := ed.Delete(name); err != nil {
		writeHookError(w, name, err)
		return
	}
	s.invalidate(domain.StateHooks)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// testHook answers 200 whether the webhook took the request or not: the
// test ran, and succeeded says how it went.
func (s *Server) testHook(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.hooksEditor(w)
	if !ok {
		return
	}
	name, ok := hookName(w, r)
	if !ok {
		return
	}
	err := ed.Test(r.Context(), name)
	var fileErr *hooks.FileError
	switch {
	case errors.Is(err, hooks.ErrReadOnly):
		s.writeExecTestRefused(w, ed, name)
	case errors.Is(err, hooks.ErrNotFound), errors.As(err, &fileErr):
		writeHookError(w, name, err)
	case err != nil:
		writeJSON(w, http.StatusOK, map[string]any{"succeeded": false, "error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"succeeded": true})
	}
}

// getJobHookPayload reconstructs the terminal hook JSON payload for a finished,
// failed, or cancelled download job.
func (s *Server) getJobHookPayload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	payload, err := s.manager.BuildHookPayload(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrJobNotTerminal) {
			writeError(w, http.StatusConflict, CodeJobActive, fmt.Sprintf("job %s has not reached a terminal state", id))
			return
		}
		writeJobLookupError(w, id, err)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

// replayHook sends a saved webhook once using the reconstructed terminal
// payload of job_id. Command (exec) hooks are refused with 409 hook_read_only.
func (s *Server) replayHook(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.hooksEditor(w)
	if !ok {
		return
	}
	name, ok := hookName(w, r)
	if !ok {
		return
	}
	var req struct {
		JobID string `json:"job_id"`
	}
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	req.JobID = strings.TrimSpace(req.JobID)
	if req.JobID == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "job_id is required")
		return
	}
	payload, err := s.manager.BuildHookPayload(r.Context(), req.JobID)
	if err != nil {
		if errors.Is(err, db.ErrJobNotTerminal) {
			writeError(w, http.StatusConflict, CodeJobActive, fmt.Sprintf("job %s has not reached a terminal state", req.JobID))
			return
		}
		writeJobLookupError(w, req.JobID, err)
		return
	}
	err = ed.Replay(r.Context(), name, payload)
	var fileErr *hooks.FileError
	switch {
	case errors.Is(err, hooks.ErrReadOnly):
		s.writeExecTestRefused(w, ed, name)
	case errors.Is(err, hooks.ErrNotFound), errors.As(err, &fileErr):
		writeHookError(w, name, err)
	case err != nil:
		writeJSON(w, http.StatusOK, map[string]any{"succeeded": false, "error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"succeeded": true})
	}
}

// reloadHooks reloads read-only exec entries from the server's configured
// hooks.yaml path without restarting. On validation or I/O error the previous
// exec hooks remain active.
func (s *Server) reloadHooks(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.hooksEditor(w)
	if !ok {
		return
	}
	listing, err := ed.ReloadExec(r.Context())
	if err != nil {
		errKind := "reload_error"
		var fileErr *hooks.FileError
		if errors.As(err, &fileErr) && fileErr.Kind != "" {
			errKind = fileErr.Kind
		}
		// Log only the sanitized error and structured category; never emit raw
		// YAML scalar values into logs or exported diagnostic bundles.
		logging.FromContext(r.Context(), s.logger).Error("hooks.yaml reload failed",
			"error_kind", errKind,
			"error", err.Error(),
		)
		writeHookError(w, "", err)
		return
	}
	if warner, ok := ed.(interface{ ExecWarnings() []hooks.ExecWarning }); ok {
		warnings := warner.ExecWarnings()
		for _, warn := range warnings {
			logging.FromContext(r.Context(), s.logger).Warn("exec hook readiness warning",
				"hook", warn.Hook,
				"warning", warn.Code,
			)
		}
		listing.Warnings = warnings
	}
	s.invalidate(domain.StateHooks)
	writeJSON(w, http.StatusOK, listing)
}

func (s *Server) writeExecTestRefused(w http.ResponseWriter, ed HooksService, name string) {
	details := map[string]any{
		"type":   "exec",
		"reason": "remote_exec_disabled",
	}
	if inspector, ok := ed.(interface {
		InspectExec(name string) (hooks.ExecDiagnostic, bool)
	}); ok {
		if diag, found := inspector.InspectExec(name); found {
			details["enabled"] = diag.Enabled
			details["events"] = diag.Events
			details["executable_found"] = diag.ExecutableFound
		}
	}
	writeErrorDetails(w, http.StatusConflict, CodeHookReadOnly,
		hooks.SanitizeHookName(name)+" is a command hook; remote execution over the HTTP API is disabled for security — edit hooks.yaml and test on the server host",
		details)
}

func parseIfMatchRevision(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "*" {
		return ""
	}
	s = strings.TrimPrefix(s, "W/")
	s = strings.TrimPrefix(s, "w/")
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

func hookName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("name")
	if strings.TrimSpace(name) != name || name == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "a hook name cannot be empty or start or end with a space")
		return "", false
	}
	return name, true
}

func writeHookError(w http.ResponseWriter, name string, err error) {
	var invalid *hooks.InvalidError
	var fileErr *hooks.FileError
	safeName := hooks.SanitizeHookName(name)
	switch {
	case errors.Is(err, hooks.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeHookNotFound, "no hook is named "+safeName)
	case errors.Is(err, hooks.ErrReadOnly):
		writeError(w, http.StatusConflict, CodeHookReadOnly, safeName+" is a command hook; command hooks are edited in hooks.yaml")
	case errors.Is(err, hooks.ErrAlreadyExists):
		writeError(w, http.StatusConflict, CodeHookExists, safeName+" already exists")
	case errors.Is(err, hooks.ErrConflict):
		writeError(w, http.StatusConflict, CodeHookConflict, safeName+" was modified concurrently")
	case errors.As(err, &invalid):
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidHook, invalid.Error())
	case errors.As(err, &fileErr):
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidHooksFile, fileErr.Error())
	default:
		writeError(w, http.StatusInternalServerError, CodeInternalError, err.Error())
	}
}
