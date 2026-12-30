package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/logging"
	"amdl/internal/wrapper"
)

type remoteWrapperConfigurer interface {
	ConfigureRemote(cfg config.WrapperConfig) error
	TokenSet() bool
}

// NativeAccountManager is an optional capability implemented by the in-process
// native engine (*wrapper.Client) to inspect Apple Music subscription status
// and manage Apple's 10-device remote slots.
type NativeAccountManager interface {
	SubscriptionStatus(ctx context.Context, selector string) (amcore.SubscriptionStatus, error)
	ListDeviceSlots(ctx context.Context, selector string) (*amcore.DeviceSlotList, error)
	RemoveDeviceSlot(ctx context.Context, selector, guid string) error
}

// WrapperService is the wrapper client: account status, login with an optional
// two-step code, and logout. The last three need a wrapper-manager; a bare
// wrapper-lite answers them with wrapper.ErrLoginUnsupported.
type WrapperService interface {
	Status(context.Context) (wrapper.Status, error)
	StartLogin(context.Context, string, string) (wrapper.LoginResult, error)
	SubmitTwoStepCode(context.Context, string, string) (wrapper.LoginResult, error)
	Logout(context.Context, string) error
	// LogoutAccount logs out a wrapper-manager instance by its id.
	LogoutAccount(context.Context, string) error
}

// wrapperStatusResponse is the WrapperStatus schema: the wrapper's own status
// plus whether wrapper.token is set.
type wrapperStatusResponse struct {
	wrapper.Status
	TokenSet bool `json:"token_set"`
}

// wrapperStatus answers GET /wrapper/status. A wrapper whose gateway refuses
// wrapper.token is 503 wrapper_unauthorized; any other failure is 503
// wrapper_unavailable.
func (s *Server) wrapperStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.wrapper.Status(r.Context())
	switch {
	case errors.Is(err, wrapper.ErrUnauthorized):
		writeError(w, http.StatusServiceUnavailable, CodeWrapperUnauthorized, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, CodeWrapperUnavailable, err.Error())
		return
	}
	s.maybeInitUnlimitedWrapperRate(&status)
	tokenSet := strings.TrimSpace(s.currentConfig().Wrapper.Token) != ""
	if cfgAware, ok := s.wrapper.(remoteWrapperConfigurer); ok && cfgAware.TokenSet() {
		tokenSet = true
	}
	writeJSON(w, http.StatusOK, wrapperStatusResponse{Status: status, TokenSet: tokenSet})
}

// maybeInitUnlimitedWrapperRate initializes wrapper.max_requests_per_second to
// 0 (unlimited) once when a newly added remote backend explicitly advertises
// tier="unlimited" with no server RPS cap, while keeping the legacy default (5)
// intact for older wrapper-lite backends that omit limits.
func (s *Server) maybeInitUnlimitedWrapperRate(status *wrapper.Status) {
	if status == nil || status.Remote == nil || !status.Remote.Active || !status.Remote.Ready {
		return
	}
	cur := s.currentConfig().Wrapper
	if !cur.Enabled || strings.TrimSpace(cur.Address) == "" {
		return
	}
	if !s.consumePendingUnlimitedRateInit(cur.Address, cur.Token) {
		return
	}
	lim := status.Remote.Limits
	if lim == nil || !strings.EqualFold(strings.TrimSpace(lim.Tier), "unlimited") || lim.MaxRequestsPerSecond > 0 {
		return
	}
	defaultRPS := config.Default().Wrapper.MaxRequestsPerSecond
	changed := false
	updated, err := s.cfg.UpdateAndSaveWithLocks(func(current config.Config, lockedMap map[string]string) (config.Config, error) {
		if lockedMap["wrapper.max_requests_per_second"] != "" {
			return current, nil
		}
		if !current.Wrapper.Enabled || current.Wrapper.Address != cur.Address || current.Wrapper.Token != cur.Token {
			return current, nil
		}
		if current.Wrapper.MaxRequestsPerSecond != defaultRPS {
			return current, nil
		}
		merged := current.Clone()
		merged.Wrapper.MaxRequestsPerSecond = 0
		changed = true
		return merged, nil
	})
	if err != nil || !changed {
		return
	}
	if cfgAware, ok := s.wrapper.(remoteWrapperConfigurer); ok {
		if err := cfgAware.ConfigureRemote(updated.Wrapper); err != nil {
			s.logger.Warn("apply unlimited remote wrapper rate limit failed", "error", err)
		}
	}
	lim.EffectiveRPS = 0
	s.invalidateConfigDomains([]string{"wrapper.max_requests_per_second"}, false)
}

func (s *Server) wrapperLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	// The password goes to Apple as typed: leading or trailing spaces can be
	// part of it. Only a password that is nothing but whitespace is refused.
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || strings.TrimSpace(req.Password) == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "username and password are required")
		return
	}
	started := time.Now()
	maskedAccount := logging.MaskAccount(req.Username)
	result, err := s.wrapper.StartLogin(r.Context(), req.Username, req.Password)
	if err != nil {
		status, code := classifyWrapperError(err)
		logging.FromContext(r.Context(), s.logger).Warn("wrapper login failed",
			"account", maskedAccount,
			"status", status,
			"code", string(code),
			"duration_ms", time.Since(started).Milliseconds(),
			"error", logging.RedactString(err.Error()),
		)
		writeError(w, status, code, err.Error())
		return
	}
	logging.FromContext(r.Context(), s.logger).Debug("wrapper login step completed",
		"account", maskedAccount,
		"status", result.Status,
		"duration_ms", time.Since(started).Milliseconds(),
	)
	status := http.StatusOK
	if result.Status == wrapper.LoginStatusNeedsTwoStep {
		status = http.StatusAccepted
	} else {
		// A completed native login returns the account ID in LoginID.
		// Only a pending two-step challenge exposes it on the wire.
		acctID := cmp.Or(result.LoginID, amcore.AccountID(req.Username))
		s.tokens.RefreshAccount(acctID)
		s.purgeReplayAccount(acctID)
		result.LoginID = ""
		s.syncAccountsNow(r.Context())
		s.invalidate(domain.StateWrapper, domain.StateAccounts, domain.StateSystem)
	}
	writeJSON(w, status, result)
}

func (s *Server) wrapperTwoStep(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"two_step_code"`
	}
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	req.Code = strings.TrimSpace(req.Code)
	if req.Code == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "two_step_code is required")
		return
	}
	started := time.Now()
	loginID := r.PathValue("login_id")
	safeLoginID := logging.RedactString(strings.TrimSpace(loginID))
	result, err := s.wrapper.SubmitTwoStepCode(r.Context(), loginID, req.Code)
	if err != nil {
		status, code := classifyWrapperError(err)
		logging.FromContext(r.Context(), s.logger).Warn("wrapper 2fa failed",
			"login_id", safeLoginID,
			"status", status,
			"code", string(code),
			"duration_ms", time.Since(started).Milliseconds(),
			"error", logging.RedactString(err.Error()),
		)
		writeError(w, status, code, err.Error())
		return
	}
	logging.FromContext(r.Context(), s.logger).Debug("wrapper 2fa completed",
		"login_id", safeLoginID,
		"status", result.Status,
		"duration_ms", time.Since(started).Milliseconds(),
	)
	acctID := cmp.Or(result.LoginID, loginID)
	s.tokens.RefreshAccount(acctID)
	s.purgeReplayAccount(acctID)
	result.LoginID = ""
	s.syncAccountsNow(r.Context())
	s.invalidate(domain.StateWrapper, domain.StateAccounts, domain.StateSystem)
	writeJSON(w, http.StatusOK, result)
}

// wrapperLogout logs an account out by its Apple ID (username) or its
// account id (account_id, a wrapper-manager instance id); exactly one is
// given. The account's row and library state stay (DELETE /accounts/{id}
// removes them too).
func (s *Server) wrapperLogout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username  string `json:"username"`
		AccountID string `json:"account_id"`
	}
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.AccountID = strings.TrimSpace(req.AccountID)
	if (req.Username == "") == (req.AccountID == "") {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "give username or account_id, not both")
		return
	}
	var err error
	if req.AccountID != "" {
		err = s.wrapper.LogoutAccount(r.Context(), req.AccountID)
	} else {
		err = s.wrapper.Logout(r.Context(), req.Username)
	}
	if err != nil {
		status, code := classifyWrapperError(err)
		attrs := []any{
			"status", status,
			"code", string(code),
			"error", logging.RedactString(err.Error()),
		}
		if req.AccountID != "" {
			attrs = append(attrs, "account_id", logging.RedactString(req.AccountID))
		}
		if req.Username != "" {
			attrs = append(attrs, "account", logging.MaskAccount(req.Username))
		}
		logging.FromContext(r.Context(), s.logger).Warn("wrapper logout failed", attrs...)
		writeError(w, status, code, err.Error())
		return
	}
	logging.FromContext(r.Context(), s.logger).Debug("wrapper logout completed", "account_id", logging.RedactString(req.AccountID))
	acctID := cmp.Or(req.AccountID, amcore.AccountID(req.Username))
	s.tokens.RefreshAccount(acctID)
	s.purgeReplayAccount(acctID)
	s.syncAccountsNow(r.Context())
	s.invalidate(domain.StateWrapper, domain.StateAccounts, domain.StateSystem)
	out := map[string]string{"status": "logged_out"}
	if req.AccountID != "" {
		out["account_id"] = req.AccountID
	} else {
		out["username"] = req.Username
	}
	writeJSON(w, http.StatusOK, out)
}

// classifyWrapperError maps a wrapper login, two-step or logout error to its
// HTTP status and API error code. Anything the wrapper package does not
// classify is an upstream failure.
func classifyWrapperError(err error) (int, ErrorCode) {
	switch {
	case errors.Is(err, wrapper.ErrUnauthorized):
		return http.StatusServiceUnavailable, CodeWrapperUnauthorized
	case errors.Is(err, wrapper.ErrCredentialsUnusable), errors.Is(err, wrapper.ErrInvalidTwoStepCode):
		return http.StatusBadRequest, CodeInvalidRequest
	case errors.Is(err, wrapper.ErrSessionExpired):
		return http.StatusUnauthorized, CodeSessionExpired
	case errors.Is(err, wrapper.ErrReauthRequired):
		return http.StatusUnauthorized, CodeReauthRequired
	case errors.Is(err, wrapper.ErrDeviceLimitReached):
		return http.StatusConflict, CodeDeviceLimitReached
	case errors.Is(err, wrapper.ErrAuthenticationFailed):
		return http.StatusUnauthorized, CodeAuthenticationFailed
	case errors.Is(err, wrapper.ErrAlreadyLoggedIn):
		return http.StatusConflict, CodeAlreadyLoggedIn
	case errors.Is(err, wrapper.ErrAccountLimit):
		return http.StatusConflict, CodeAccountLimit
	case errors.Is(err, wrapper.ErrLoginPending), errors.Is(err, wrapper.ErrLoginSessionBusy):
		return http.StatusConflict, CodeLoginPending
	case errors.Is(err, wrapper.ErrLoginSessionNotFound):
		return http.StatusNotFound, CodeLoginNotFound
	case errors.Is(err, wrapper.ErrAccountNotFound):
		return http.StatusNotFound, CodeAccountNotFound
	case errors.Is(err, wrapper.ErrLoginUnsupported):
		return http.StatusNotImplemented, CodeLoginUnsupported
	case errors.Is(err, wrapper.ErrUnavailable):
		return http.StatusServiceUnavailable, CodeWrapperUnavailable
	case errors.Is(err, wrapper.ErrLoginTimeout):
		return http.StatusGatewayTimeout, CodeUpstreamTimeout
	default:
		return http.StatusBadGateway, CodeUpstreamError
	}
}

// writeWrapperError maps a wrapper login, two-step or logout error. Anything
// the wrapper package does not classify is an upstream failure.
func writeWrapperError(w http.ResponseWriter, err error) {
	status, code := classifyWrapperError(err)
	writeError(w, status, code, err.Error())
}

// syncAccountsNow runs an immediate synchronous discovery when the accounts
// service supports it (sub-millisecond for the in-process native engine) so
// accounts added or removed via login/2FA/logout appear in GET /api/v1/accounts
// immediately instead of racing the background discovery loop.
func (s *Server) syncAccountsNow(ctx context.Context) {
	if s.accounts == nil {
		return
	}
	if syncer, ok := s.accounts.(interface{ Discover(context.Context) error }); ok {
		if err := syncer.Discover(ctx); err == nil {
			return
		}
	}
	s.accounts.Nudge()
}
