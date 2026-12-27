package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/accounts"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
)

// AccountsService is the accounts table and its discovery
// (internal/accounts.Service).
type AccountsService interface {
	List(ctx context.Context) ([]domain.Account, error)
	Update(ctx context.Context, id string, p db.AccountPatch) (domain.Account, error)
	Delete(ctx context.Context, id string) (loggedOut bool, err error)
	// Nudge asks for a discovery soon: after a login or a logout.
	Nudge()
}

// accountResponse is the Account schema: the stored account, whether it is
// the default and where its media-user-token comes from.
type accountResponse struct {
	domain.Account
	Default        bool                  `json:"default"`
	MediaUserToken *accountTokenResponse `json:"media_user_token,omitempty"`
}

// accountTokenResponse is the AccountToken schema. It never carries a token.
type accountTokenResponse struct {
	// Source is wrapper, manual or none.
	Source string               `json:"source"`
	Manual *manualTokenResponse `json:"manual,omitempty"`
}

type manualTokenResponse struct {
	Account  string               `json:"account"`
	Mode     usertoken.ManualMode `json:"mode"`
	SetAt    time.Time            `json:"set_at"`
	Rejected bool                 `json:"rejected"`
}

func (s *Server) accountResponse(a domain.Account) accountResponse {
	out := accountResponse{Account: a, Default: a.Position == 0 && a.Enabled}
	if token, known := s.tokens.Snapshot(a.ID); known {
		out.MediaUserToken = s.describeToken(token)
	}
	return out
}

func (s *Server) accountWithToken(ctx context.Context, a domain.Account) accountResponse {
	return accountResponse{Account: a, Default: a.Position == 0 && a.Enabled, MediaUserToken: s.accountToken(ctx, a.ID)}
}

func (s *Server) accountToken(ctx context.Context, id string) *accountTokenResponse {
	return s.describeToken(s.tokens.AccountContext(ctx, s.currentConfig(), id))
}

func (s *Server) describeToken(token usertoken.Token) *accountTokenResponse {
	out := &accountTokenResponse{Source: string(token.Source)}
	if out.Source == "" {
		out.Source = "none"
	}
	if m, ok := s.tokens.ManualFor(token.Account); ok {
		out.Manual = &manualTokenResponse{Account: m.Account, Mode: m.Mode, SetAt: m.SetAt, Rejected: m.Rejected}
	}
	return out
}

// findAccount is the account with id; the implicit account of a wrapper that
// does not list accounts is always there, so a token can be given before the
// wrapper has one.
func (s *Server) findAccount(ctx context.Context, id string) (domain.Account, bool, error) {
	list, err := s.accounts.List(ctx)
	if err != nil {
		return domain.Account{}, false, err
	}
	for _, a := range list {
		if a.ID == id {
			return a, true, nil
		}
	}
	if id == domain.ImplicitAccountID {
		return domain.Account{ID: id, Position: 0, Enabled: true, State: domain.AccountActive}, true, nil
	}
	return domain.Account{}, false, nil
}

// setAccountToken answers PUT /accounts/{account_id}/media-user-token: it
// stores a media-user-token the user gave, used ahead of the wrapper's
// (override) or only while the wrapper has none (fallback, the default).
func (s *Server) setAccountToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string               `json:"token"`
		Mode  usertoken.ManualMode `json:"mode"`
	}
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	id := r.PathValue("account_id")
	a, ok, err := s.findAccount(r.Context(), id)
	if err != nil {
		writeStoreError(w, "list accounts", err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, "no account has id "+id)
		return
	}
	if _, err := s.tokens.SetManual(id, req.Token, req.Mode); err != nil {
		if errors.Is(err, usertoken.ErrInvalid) || errors.Is(err, usertoken.ErrBadMode) {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, CodeStoreError, "save the media-user-token: "+err.Error())
		return
	}
	s.purgeReplayAccount(id)
	s.accounts.Nudge()
	s.invalidate(domain.StateAccounts)
	writeJSON(w, http.StatusOK, s.accountWithToken(r.Context(), a))
}

// getAccountToken answers GET /accounts/{account_id}/media-user-token: where
// the account's token comes from, without it. It serves the implicit account
// before the wrapper lists any, which GET /accounts does not.
func (s *Server) getAccountToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("account_id")
	if _, ok, err := s.findAccount(r.Context(), id); err != nil {
		writeStoreError(w, "list accounts", err)
		return
	} else if !ok {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, "no account has id "+id)
		return
	}
	writeJSON(w, http.StatusOK, s.accountToken(r.Context(), id))
}

// clearAccountToken answers DELETE /accounts/{account_id}/media-user-token:
// the account goes back to the wrapper's token alone.
func (s *Server) clearAccountToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("account_id")
	a, ok, err := s.findAccount(r.Context(), id)
	if err != nil {
		writeStoreError(w, "list accounts", err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, "no account has id "+id)
		return
	}
	if err := s.tokens.ClearManual(id); err != nil {
		writeError(w, http.StatusInternalServerError, CodeStoreError, "drop the media-user-token: "+err.Error())
		return
	}
	s.purgeReplayAccount(id)
	s.accounts.Nudge()
	s.invalidate(domain.StateAccounts)
	writeJSON(w, http.StatusOK, s.accountWithToken(r.Context(), a))
}

// listAccounts answers GET /accounts: every account, the default first.
func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.accounts.List(r.Context())
	if err != nil {
		writeStoreError(w, "list accounts", err)
		return
	}
	out := make([]accountResponse, 0, len(list))
	for _, a := range list {
		out = append(out, s.accountResponse(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": out})
}

// updateAccount answers PATCH /accounts/{account_id}: the account's master
// enabled switch, library sync and Apple library switches, and its position
// (0 makes it the default).
func (s *Server) updateAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled      *bool `json:"enabled"`
		LibrarySync  *bool `json:"library_sync"`
		AppleLibrary *bool `json:"apple_library"`
		Position     *int  `json:"position"`
	}
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	if req.Enabled == nil && req.LibrarySync == nil && req.AppleLibrary == nil && req.Position == nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "give enabled, library_sync, apple_library or position")
		return
	}
	if req.Position != nil && *req.Position < 0 {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "position must be 0 or more")
		return
	}
	a, err := s.accounts.Update(r.Context(), r.PathValue("account_id"),
		db.AccountPatch{Enabled: req.Enabled, LibrarySync: req.LibrarySync, AppleLibrary: req.AppleLibrary, Position: req.Position})
	if errors.Is(err, db.ErrAccountNotFound) {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, "no account has id "+r.PathValue("account_id"))
		return
	}
	if err != nil {
		writeStoreError(w, "update account", err)
		return
	}
	if req.Enabled != nil && !*req.Enabled {
		s.purgeReplayAccount(a.ID)
	}
	s.invalidate(domain.StateAccounts, domain.StateLibrarySync, domain.StateSystem)
	if s.tokens != nil && req.Enabled != nil && *req.Enabled && a.Enabled && a.State == domain.AccountActive && !a.Locked {
		waitDur := s.accountEnableWait
		if waitDur <= 0 {
			waitDur = accountEnableTokenWait
		}
		warmCtx, cancel := context.WithTimeout(r.Context(), waitDur)
		token := s.tokens.AccountContext(warmCtx, s.currentConfig(), a.ID)
		warmErr := warmCtx.Err()
		cancel()
		if warmErr == nil && token.Source != usertoken.SourceNone {
			s.invalidate(domain.StateAccounts, domain.StateLibrarySync, domain.StateSystem)
			writeJSON(w, http.StatusOK, accountResponse{
				Account:        a,
				Default:        a.Position == 0 && a.Enabled,
				MediaUserToken: s.describeToken(token),
			})
			return
		}
		// Slow cold warm: attach a completion notification so subscribers still
		// learn when the detached native lookup succeeds (unless disabled first).
		s.tokens.WarmAccountNotify(a.ID, func() {
			s.invalidate(domain.StateAccounts, domain.StateLibrarySync, domain.StateSystem)
		})
	}
	writeJSON(w, http.StatusOK, s.accountResponse(a))
}

const accountEnableTokenWait = 3 * time.Second

// deleteAccount answers DELETE /accounts/{account_id}: it logs the account
// out of the wrapper and drops its library-sync anchor, Apple library cache
// and stored token. Downloaded files and records stay.
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("account_id")
	loggedOut, err := s.accounts.Delete(r.Context(), id)
	switch {
	case errors.Is(err, db.ErrAccountNotFound):
		writeError(w, http.StatusNotFound, CodeAccountNotFound, "no account has id "+id)
		return
	case errors.Is(err, accounts.ErrLogoutUnsupported):
		writeError(w, http.StatusNotImplemented, CodeLoginUnsupported, err.Error())
		return
	case err != nil:
		writeWrapperError(w, err)
		return
	}
	s.librarySync.Forget(id)
	s.purgeReplayAccount(id)
	if s.cloud != nil {
		s.cloud.ForgetAccount(r.Context(), id)
	}
	s.invalidate(domain.StateAccounts, domain.StateWrapper, domain.StateLibrarySync, domain.StateSystem, domain.StateCloudLibrary)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id, "logged_out": loggedOut})
}

func (s *Server) nativeAccountManager(w http.ResponseWriter) (NativeAccountManager, bool) {
	mgr, ok := s.wrapper.(NativeAccountManager)
	if !ok || mgr == nil {
		writeError(w, http.StatusNotImplemented, CodeLoginUnsupported, "native account management is unavailable")
		return nil, false
	}
	return mgr, true
}

// getAccountSubscription answers GET /accounts/{account_id}/subscription.
func (s *Server) getAccountSubscription(w http.ResponseWriter, r *http.Request) {
	mgr, ok := s.nativeAccountManager(w)
	if !ok {
		return
	}
	id := r.PathValue("account_id")
	if _, found, err := s.findAccount(r.Context(), id); err != nil {
		writeStoreError(w, "list accounts", err)
		return
	} else if !found {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, "no account has id "+id)
		return
	}
	sub, err := mgr.SubscriptionStatus(r.Context(), id)
	if err != nil {
		writeWrapperError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sub)
}

// listAccountDevices answers GET /accounts/{account_id}/devices.
func (s *Server) listAccountDevices(w http.ResponseWriter, r *http.Request) {
	mgr, ok := s.nativeAccountManager(w)
	if !ok {
		return
	}
	id := r.PathValue("account_id")
	if _, found, err := s.findAccount(r.Context(), id); err != nil {
		writeStoreError(w, "list accounts", err)
		return
	} else if !found {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, "no account has id "+id)
		return
	}
	slots, err := mgr.ListDeviceSlots(r.Context(), id)
	if err != nil {
		writeWrapperError(w, err)
		return
	}
	if slots.Slots == nil {
		slots.Slots = []amcore.DeviceSlot{}
	}
	writeJSON(w, http.StatusOK, slots)
}

// removeAccountDevice answers DELETE /accounts/{account_id}/devices/{guid}.
func (s *Server) removeAccountDevice(w http.ResponseWriter, r *http.Request) {
	mgr, ok := s.nativeAccountManager(w)
	if !ok {
		return
	}
	id := r.PathValue("account_id")
	guid := strings.TrimSpace(r.PathValue("guid"))
	if guid == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "device guid is required")
		return
	}
	if _, found, err := s.findAccount(r.Context(), id); err != nil {
		writeStoreError(w, "list accounts", err)
		return
	} else if !found {
		writeError(w, http.StatusNotFound, CodeAccountNotFound, "no account has id "+id)
		return
	}
	if err := mgr.RemoveDeviceSlot(r.Context(), id, guid); err != nil {
		writeWrapperError(w, err)
		return
	}
	s.invalidate(domain.StateAccounts, domain.StateWrapper)
	writeJSON(w, http.StatusOK, map[string]any{"removed": guid})
}
