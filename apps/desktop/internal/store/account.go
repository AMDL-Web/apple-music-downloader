package store

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// Login is a sign-in to the Apple Music account through the backend, which
// a wrapper-manager or a wrapper amdl runs answers (login_supported).
type Login struct {
	// LoginID is set while the backend waits for the two-step code.
	LoginID string
	// Busy is set while a request is on its way: a local wrapper's steps
	// each take up to a few minutes.
	Busy bool
	// Since is when the request left, for a screen that shows it only once
	// it is slow.
	Since time.Time
	// Err is why the last step failed, and Code the backend's error code.
	// They stay while the next step runs, until its answer replaces them,
	// so an answer that comes within a frame moves nothing.
	Err, Code string

	// cancel ends the request on its way; the backend then stops the login
	// and frees the account for the next one.
	cancel    context.CancelFunc
	accountID string // existing account being signed in again, including across 2FA
	username  string // Apple ID submitted in StartLogin, including across 2FA
}

// loginAnswer is the LoggedInResponse or NeedsTwoStepResponse schema.
type loginAnswer struct {
	Status  string `json:"status"`
	LoginID string `json:"login_id"`
}

// StartLogin logs user in. The password goes to the backend and nowhere
// else: it is neither kept nor logged here.
func (s *Store) StartLogin(user, pass string) {
	if s.client == nil || s.Login.Busy {
		return
	}
	s.Login.username = strings.TrimSpace(user)
	s.Login.accountID = s.loginAccountID(user)
	s.loginStep("/api/v1/wrapper/login", map[string]string{"username": user, "password": pass})
}

func (s *Store) loginAccountID(user string) string {
	user = strings.TrimSpace(user)
	for _, a := range s.Server.Accounts {
		if user != "" && (a.ID == user || strings.EqualFold(a.Name, user)) {
			return a.ID
		}
	}
	return ""
}

// SubmitCode sends the two-step code of the login that asked for it. The
// login ends with it, right or wrong.
func (s *Store) SubmitCode(code string) {
	if s.Login.LoginID == "" {
		return
	}
	s.loginStep("/api/v1/wrapper/login/"+url.PathEscape(s.Login.LoginID)+"/2fa", map[string]string{"two_step_code": code})
}

// CancelLogin ends the login: a step on its way is canceled, which the
// backend passes on to the wrapper, and a login that waits for its code is
// forgotten; the next login of the account replaces it.
func (s *Store) CancelLogin() {
	if s.Login.cancel != nil {
		s.Login.cancel()
	}
	s.Login = Login{}
	s.markDirty(DirtyLogin)
	s.clearPendingDeviceSlotsReopen()
}

func (s *Store) loginStep(path string, body any) {
	if s.client == nil || s.Login.Busy {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.Login.Busy, s.Login.Since, s.Login.cancel = true, s.now(), cancel
	s.markDirty(DirtyLogin)
	c := s.client.WithTimeout(client.LoginWait)
	version := s.accountsVersion
	go func() {
		var ans loginAnswer
		raw, err := c.Call(ctx, http.MethodPost, path, nil, body)
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		// Fetch the updated account list while Login.Busy is still true so the
		// newly added account appears in the exact same UI tick that closes the
		// login form — no blank/missing intermediate state.
		var refreshedAccounts []client.Account
		hasRefreshedAccounts := false
		if err == nil && ans.Status != "needs_2fa" {
			if listed, listErr := c.ListAccounts(ctx); listErr == nil {
				refreshedAccounts = listed.Accounts
				if refreshedAccounts == nil {
					refreshedAccounts = []client.Account{}
				}
				hasRefreshedAccounts = true
			}
		}
		// A canceled step's answer is dropped: CancelLogin already reset
		// the login, and the next one may be on its way.
		s.postIf(ctx, func() {
			cancel() // the request is over; this only releases ctx
			l := &s.Login
			l.Busy, l.Err, l.Code, l.cancel = false, "", "", nil
			switch {
			case err != nil:
				l.Err, l.Code = Reason(err), client.ErrorCode(err)
				// A local wrapper refuses a code that is not six digits
				// and keeps waiting for the right one; any other failure
				// ends the login.
				if l.Code != "invalid_request" {
					l.LoginID = ""
				}
			case ans.Status == "needs_2fa":
				l.LoginID = ans.LoginID
			default:
				loggedInID, loggedInUser := l.accountID, l.username
				if hasRefreshedAccounts && s.accountsCurrent(version) {
					s.Server.Accounts = refreshedAccounts
					s.accountsRead = s.now()
					s.confirmAccounts(refreshedAccounts)
					s.accountListChanged()
				}
				if loggedInID != "" {
					delete(s.AccountSubs, loggedInID)
					if a := s.account(loggedInID); a != nil && a.Enabled && a.State == client.AccountActive && !a.NeedsLogin {
						s.EnsureAccountSubscription(loggedInID, false)
					}
				}
				matchedID := loggedInID
				if matchedID == "" && loggedInUser != "" {
					matchedID = s.loginAccountID(loggedInUser)
				}
				*l = Login{}
				s.setNotice(locales.StoreSignedIn(), false)
				if s.DeviceSlots.ReopenAfterLogin {
					if s.loginMatchesDeviceSlots(matchedID, loggedInUser) {
						id, label, appleID := s.DeviceSlots.AccountID, s.DeviceSlots.Label, s.DeviceSlots.AppleID
						s.OpenDeviceSlots(id, label, appleID)
					} else {
						s.clearPendingDeviceSlotsReopen()
					}
				}
			}
			s.markDirty(DirtyLogin)
			s.refreshAccounts()
		})
	}()
}

// Logout signs user out of the wrapper.
func (s *Store) Logout(user string) {
	if s.client == nil || s.Login.Busy {
		return
	}
	id := s.loginAccountID(user)
	ctx, cancel := context.WithCancel(s.ctx)
	s.Login.Busy, s.Login.Since, s.Login.cancel = true, s.now(), cancel
	s.markDirty(DirtyLogin)
	c := s.client.WithTimeout(client.LoginWait)
	version := s.accountsVersion
	go func() {
		_, err := c.Call(ctx, http.MethodPost, "/api/v1/wrapper/logout", nil, map[string]string{"username": user})
		var refreshedAccounts []client.Account
		hasRefreshedAccounts := false
		if err == nil {
			if listed, listErr := c.ListAccounts(ctx); listErr == nil {
				refreshedAccounts = listed.Accounts
				if refreshedAccounts == nil {
					refreshedAccounts = []client.Account{}
				}
				hasRefreshedAccounts = true
			}
		}
		s.postIf(ctx, func() {
			cancel()
			s.Login.Busy, s.Login.Err, s.Login.Code, s.Login.cancel = false, "", "", nil
			s.markDirty(DirtyLogin)
			if err != nil {
				s.Login.Err, s.Login.Code = Reason(err), client.ErrorCode(err)
				return
			}
			if hasRefreshedAccounts && s.accountsCurrent(version) {
				s.Server.Accounts = refreshedAccounts
				s.accountsRead = s.now()
				s.confirmAccounts(refreshedAccounts)
				s.accountListChanged()
			}
			delete(s.AccountSubs, id)
			s.closeDevicesFor(id)
			s.setNotice(locales.StoreSignedOut(), false)
			s.refreshAccounts()
		})
	}()
}

// AccountsSettle is how long after a login, log out or removal the backend
// has found the wrapper's accounts again, when the list is read once more.
var AccountsSettle = 1500 * time.Millisecond

// refreshAccounts reads the server's state now, and again once the backend
// has had time to find the wrapper's accounts.
func (s *Store) refreshAccounts() {
	s.accountsVersion++
	s.refreshServer()
	if s.ctx == nil {
		return
	}
	ctx := s.ctx
	s.after(AccountsSettle, func() { s.postIf(ctx, s.refreshServer) })
}

func (s *Store) accountsCurrent(version uint64) bool {
	return s.accountOps == 0 && s.accountsVersion == version
}

// Recheck visible personal results even when the home search field hasn't
// changed. An optimistic PATCH still has to finish before we can read under
// the new account.
func (s *Store) accountListChanged() {
	s.markDirty(DirtyServer | DirtySearch)
	s.followSearchOwner()
	s.refreshArtistLinks()
	s.onRecognizeAccountChanged()
	s.onReplayAccountChanged()
}

// AccountChanging reports whether a change to an account waits for its
// answer.
func (s *Store) AccountChanging() bool { return s.accountOps > 0 }

// account is the listed account id, or nil.
func (s *Store) account(id string) *client.Account {
	for i := range s.Server.Accounts {
		if s.Server.Accounts[i].ID == id {
			return &s.Server.Accounts[i]
		}
	}
	return nil
}

// SetAccountLibrarySync switches the library sync of account id.
func (s *Store) SetAccountLibrarySync(id string, on bool) {
	s.switchAccount(id, client.AccountPatch{LibrarySync: &on}, func(a *client.Account, v bool) { a.LibrarySync = v }, on)
}

// SetAccountAppleLibrary switches the Apple library copy of account id.
func (s *Store) SetAccountAppleLibrary(id string, on bool) {
	s.switchAccount(id, client.AccountPatch{AppleLibrary: &on}, func(a *client.Account, v bool) { a.AppleLibrary = v }, on)
}

// SetAccountEnabled switches the per-account master switch for account id.
// Mirroring the backend's default-promotion invariant, disabling position 0
// promotes the first enabled account optimistically (and enabling while
// position 0 is disabled promotes the newly enabled account).
func (s *Store) SetAccountEnabled(id string, on bool) {
	a := s.account(id)
	if s.client == nil || a == nil {
		return
	}
	prev := append([]client.Account(nil), s.Server.Accounts...)
	if !on {
		delete(s.AccountSubs, id)
		s.closeDevicesFor(id)
	}
	a.Enabled = on
	list := s.Server.Accounts
	if len(list) > 1 && !list[0].Enabled {
		promote := -1
		for i := 1; i < len(list); i++ {
			if list[i].Enabled && list[i].State == client.AccountActive {
				promote = i
				break
			}
		}
		if promote < 0 {
			for i := 1; i < len(list); i++ {
				if list[i].Enabled {
					promote = i
					break
				}
			}
		}
		if promote > 0 {
			picked := list[promote]
			copy(list[1:promote+1], list[:promote])
			list[0] = picked
		}
	}
	for i := range list {
		list[i].Position = i
		list[i].Default = i == 0 && list[i].Enabled
	}
	s.updateAccount(id, client.AccountPatch{Enabled: &on}, func() { s.Server.Accounts = prev })
}

// switchAccount shows a switch's new state at once and sends it; a refusal
// puts the switch back.
func (s *Store) switchAccount(id string, p client.AccountPatch, set func(*client.Account, bool), on bool) {
	a := s.account(id)
	if s.client == nil || a == nil {
		return
	}
	set(a, on)
	s.updateAccount(id, p, func() {
		if a := s.account(id); a != nil {
			set(a, !on)
		}
	})
}

// SetDefaultAccount makes account id the default: the first of the list.
func (s *Store) SetDefaultAccount(id string) {
	if s.client == nil || s.account(id) == nil {
		return
	}
	prev := append([]client.Account(nil), s.Server.Accounts...)
	list := s.Server.Accounts
	for i := range list {
		if list[i].ID == id {
			a := list[i]
			copy(list[1:i+1], list[:i])
			list[0] = a
			break
		}
	}
	for i := range list {
		list[i].Position, list[i].Default = i, i == 0
	}
	zero := 0
	s.updateAccount(id, client.AccountPatch{Position: &zero}, func() { s.Server.Accounts = prev })
}

func (s *Store) updateAccount(id string, p client.AccountPatch, revert func()) {
	c, ctx := s.client, s.ctx
	s.accountOps++
	s.accountListChanged()
	go func() {
		got, err := c.UpdateAccount(ctx, id, p)
		s.postIf(ctx, func() {
			s.accountOps--
			s.accountsVersion++
			if err != nil {
				revert()
				s.setNotice(locales.StoreAccountDidNotChange(Reason(err)), true)
			} else if a := s.account(id); a != nil {
				*a = got
				if s.accountOps == 0 && s.Server.Accounts != nil {
					s.confirmAccounts(s.Server.Accounts)
				}
			}
			s.accountListChanged()
			s.refreshServer()
		})
	}()
}

// DeleteAccount logs account id out of the wrapper and forgets it; what it
// downloaded stays. label names it in the notice.
func (s *Store) DeleteAccount(id, label string) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	s.accountOps++
	s.markDirty(DirtyServer)
	go func() {
		_, err := c.DeleteAccount(ctx, id)
		s.postIf(ctx, func() {
			s.accountOps--
			if err != nil {
				s.setNotice(locales.StoreAccountNotRemoved(label, Reason(err)), true)
				s.refreshServer()
				return
			}
			s.closeDevicesFor(id)
			s.Server.Accounts = slices.DeleteFunc(s.Server.Accounts, func(a client.Account) bool { return a.ID == id })
			delete(s.AccountSubs, id)
			if s.accountOps == 0 {
				s.confirmAccounts(s.Server.Accounts)
			}
			s.accountListChanged()
			s.setNotice(locales.StoreRemovedItem(label), false)
			s.refreshAccounts()
		})
	}()
}

func (s *Store) closeDevicesFor(id string) {
	if id != "" && s.DeviceSlots.AccountID == id {
		s.CloseDeviceSlots()
	}
}

// AccountSubState holds the last fetched Apple Music subscription status for one account.
type AccountSubState struct {
	seq       uint64
	Loading   bool
	CheckedAt time.Time
	Sub       *client.AccountSubscription
	Err       string
}

// DeviceSlotsState holds the state of the "Manage Devices" modal dialog.
type DeviceSlotsState struct {
	seq              uint64
	Open             bool
	AccountID        string
	Label            string
	AppleID          string
	Loading          bool
	RemovingGUID     string
	ReauthRequired   bool
	ReopenAfterLogin bool
	Err              string
	List             *client.DeviceSlotList
}

const (
	subCacheTTL     = 10 * time.Minute
	subFailRetryTTL = 15 * time.Second
)

// EnsureAccountSubscription fetches an account's subscription status at most
// once per subCacheTTL once a definitive active/inactive answer is cached, or
// retries after subFailRetryTTL when an earlier probe failed or returned
// unavailable (Active == nil).
func (s *Store) EnsureAccountSubscription(id string, force bool) {
	c, ctx := s.client, s.ctx
	if c == nil || id == "" {
		return
	}
	if s.AccountSubs == nil {
		s.AccountSubs = map[string]AccountSubState{}
	}
	cur := s.AccountSubs[id]
	if cur.Loading {
		return
	}
	ttl := subCacheTTL
	if cur.Err != "" || cur.Sub == nil || cur.Sub.Active == nil {
		ttl = subFailRetryTTL
	}
	if !force && !cur.CheckedAt.IsZero() && s.now().Sub(cur.CheckedAt) < ttl {
		return
	}
	s.requestSeq++
	seq := s.requestSeq
	cur.seq, cur.Loading = seq, true
	s.AccountSubs[id] = cur
	s.markDirty(DirtyServer)
	go func() {
		sub, err := c.AccountSubscription(ctx, id)
		s.postIf(ctx, func() {
			if s.AccountSubs[id].seq != seq {
				return
			}
			st := AccountSubState{CheckedAt: s.now()}
			if err != nil {
				st.Err = Reason(err)
				if client.ErrorCode(err) == "session_expired" {
					s.refreshAccounts()
				}
			} else {
				cp := sub
				st.Sub = &cp
			}
			s.AccountSubs[id] = st
			s.markDirty(DirtyServer)
		})
	}()
}

// OpenDeviceSlots opens the Manage Devices modal for account id and loads its slots.
func (s *Store) OpenDeviceSlots(id, label, appleID string) {
	s.DeviceSlots = DeviceSlotsState{
		seq:       s.DeviceSlots.seq + 1,
		Open:      true,
		AccountID: id,
		Label:     label,
		AppleID:   appleID,
	}
	s.markDirty(DirtyServer)
	s.RefreshDeviceSlots()
}

// ArmReopenDeviceSlots closes the Manage Devices modal so the user can complete
// a fresh Apple ID sign-in, and automatically re-opens it once sign-in succeeds.
func (s *Store) ArmReopenDeviceSlots() {
	s.DeviceSlots.Open = false
	s.DeviceSlots.Loading = false
	s.DeviceSlots.RemovingGUID = ""
	s.DeviceSlots.ReopenAfterLogin = s.DeviceSlots.AccountID != ""
	s.markDirty(DirtyServer)
}

// CloseDeviceSlots closes the Manage Devices modal.
func (s *Store) CloseDeviceSlots() {
	if !s.DeviceSlots.Open {
		s.DeviceSlots = DeviceSlotsState{seq: s.DeviceSlots.seq}
		s.markDirty(DirtyServer)
		return
	}
	s.DeviceSlots.Open = false
	s.DeviceSlots.Loading = false
	s.DeviceSlots.RemovingGUID = ""
	s.DeviceSlots.ReopenAfterLogin = false
	s.markDirty(DirtyServer)
}

func (s *Store) clearPendingDeviceSlotsReopen() {
	if !s.DeviceSlots.ReopenAfterLogin {
		return
	}
	if s.DeviceSlots.Open {
		s.DeviceSlots.ReopenAfterLogin = false
	} else {
		s.DeviceSlots = DeviceSlotsState{seq: s.DeviceSlots.seq}
	}
	s.markDirty(DirtyServer)
}

func (s *Store) loginMatchesDeviceSlots(accountID, username string) bool {
	ds := s.DeviceSlots
	if ds.AccountID == "" {
		return false
	}
	if accountID != "" {
		return accountID == ds.AccountID
	}
	username = strings.TrimSpace(username)
	if username == "" {
		return false
	}
	return username == ds.AccountID || (ds.AppleID != "" && strings.EqualFold(username, strings.TrimSpace(ds.AppleID)))
}

// RefreshDeviceSlots reloads remote device slots for the open dialog's account.
func (s *Store) RefreshDeviceSlots() {
	c, ctx := s.client, s.ctx
	id := s.DeviceSlots.AccountID
	if c == nil || id == "" || !s.DeviceSlots.Open || s.DeviceSlots.Loading || s.DeviceSlots.RemovingGUID != "" {
		return
	}
	seq := s.DeviceSlots.seq
	s.DeviceSlots.Loading = true
	s.DeviceSlots.ReauthRequired = false
	s.DeviceSlots.Err = ""
	s.markDirty(DirtyServer)
	go func() {
		list, err := c.AccountDevices(ctx, id)
		s.postIf(ctx, func() {
			if !s.DeviceSlots.Open || s.DeviceSlots.seq != seq {
				return
			}
			s.DeviceSlots.Loading = false
			s.markDirty(DirtyServer)
			if err != nil {
				switch client.ErrorCode(err) {
				case "reauth_required":
					s.DeviceSlots.ReauthRequired = true
					s.DeviceSlots.Err = locales.AccountDevicesReauthRequired()
				case "session_expired":
					s.DeviceSlots.ReauthRequired = true
					s.DeviceSlots.Err = locales.LoginErrSessionExpired()
					s.refreshAccounts()
				default:
					s.DeviceSlots.Err = Reason(err)
				}
				return
			}
			cp := list
			s.DeviceSlots.List = &cp
		})
	}()
}

// RemoveDeviceSlot unbinds a single device slot by GUID and refreshes the list.
func (s *Store) RemoveDeviceSlot(guid, name string) {
	c, ctx := s.client, s.ctx
	id := s.DeviceSlots.AccountID
	if c == nil || id == "" || guid == "" || !s.DeviceSlots.Open || s.DeviceSlots.RemovingGUID != "" {
		return
	}
	// The post-removal refresh must never join a pre-removal list read.
	s.DeviceSlots.seq++
	seq := s.DeviceSlots.seq
	s.DeviceSlots.Loading = false
	s.DeviceSlots.RemovingGUID = guid
	s.DeviceSlots.ReauthRequired = false
	s.DeviceSlots.Err = ""
	s.markDirty(DirtyServer)
	go func() {
		_, err := c.RemoveAccountDevice(ctx, id, guid)
		s.postIf(ctx, func() {
			if !s.DeviceSlots.Open || s.DeviceSlots.seq != seq {
				return
			}
			s.DeviceSlots.RemovingGUID = ""
			s.markDirty(DirtyServer)
			if err != nil {
				switch client.ErrorCode(err) {
				case "reauth_required":
					s.DeviceSlots.ReauthRequired = true
					s.DeviceSlots.Err = locales.AccountDevicesReauthRequired()
				case "session_expired":
					s.DeviceSlots.ReauthRequired = true
					s.DeviceSlots.Err = locales.LoginErrSessionExpired()
					s.refreshAccounts()
				default:
					reason := Reason(err)
					s.DeviceSlots.Err = locales.AccountDeviceRemoveFailed(reason)
				}
				s.setNotice(s.DeviceSlots.Err, true)
				return
			}
			if name == "" {
				name = guid
			}
			s.setNotice(locales.AccountDeviceRemovedNotice(name), false)
			s.RefreshDeviceSlots()
		})
	}()
}

// RefreshAccounts triggers an immediate re-read of accounts and wrapper status.
func (s *Store) RefreshAccounts() {
	s.refreshServerDomains(DomainAccounts | DomainWrapper | DomainSystem)
}

// AccountNotice shares local credential export, import, or reset feedback with
// the main window.
func (s *Store) AccountNotice(text string, failed bool) {
	s.setNotice(text, failed)
}
