package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Account is the Account schema: one Apple Music account the wrapper holds,
// with amdl's switches for it.
type Account struct {
	ID string `json:"id"`
	// Name is the Apple ID, "" when the wrapper does not say.
	Name string `json:"name"`
	// Region is the lower-case storefront, "" while unknown.
	Region string `json:"region"`
	// Position 0 is the default account.
	Position     int  `json:"position"`
	Default      bool `json:"default"`
	Enabled      bool `json:"enabled"`
	LibrarySync  bool `json:"library_sync"`
	AppleLibrary bool `json:"apple_library"`
	// State is AccountActive or AccountMissing.
	State   string     `json:"state"`
	AddedAt time.Time  `json:"added_at"`
	SeenAt  *time.Time `json:"seen_at,omitempty"`
	// NeedsLogin is an active account whose Apple session stopped working
	// in the wrapper: it serves nothing until it logs in again.
	NeedsLogin bool `json:"needs_login"`
	// DeviceLimitReached is an active account that recently hit Apple's
	// 10-device slot limit (3058) and needs an unused device unbound.
	DeviceLimitReached bool `json:"device_limit_reached,omitempty"`
	// Locked reports that the account's encrypted credentials cannot be
	// unlocked with the current master key.
	Locked bool `json:"locked,omitempty"`
}

// UnmarshalJSON defaults Enabled to true when an older server omits the
// "enabled" field, so upgrading a client does not make legacy accounts look
// disabled.
func (a *Account) UnmarshalJSON(data []byte) error {
	type alias Account
	aux := struct {
		*alias
		Enabled *bool `json:"enabled"`
	}{alias: (*alias)(a)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Enabled == nil {
		a.Enabled = true
	} else {
		a.Enabled = *aux.Enabled
	}
	return nil
}

// Account states.
const (
	AccountActive  = "active"
	AccountMissing = "missing"
)

// AccountList is the AccountList schema, the default account first.
type AccountList struct {
	Accounts []Account `json:"accounts"`
}

// AccountPatch is the AccountPatch schema: a nil field is left alone, and at
// least one must be set. Position 0 makes the account the default.
type AccountPatch struct {
	Enabled      *bool `json:"enabled,omitempty"`
	LibrarySync  *bool `json:"library_sync,omitempty"`
	AppleLibrary *bool `json:"apple_library,omitempty"`
	Position     *int  `json:"position,omitempty"`
}

// AccountDeleted is the AccountDeleted schema.
type AccountDeleted struct {
	Deleted   string `json:"deleted"`
	LoggedOut bool   `json:"logged_out"`
}

// AccountSubscription is the AccountSubscription schema.
type AccountSubscription struct {
	Active    *bool      `json:"active"`
	State     string     `json:"state"`
	RawStatus string     `json:"raw_status,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	Source    string     `json:"source,omitempty"`
}

// DeviceSlot is one bound remote device slot (out of 10 max).
type DeviceSlot struct {
	GUID            string `json:"guid"`
	DeviceName      string `json:"device_name,omitempty"`
	ProductName     string `json:"product_name,omitempty"`
	RegisterDate    string `json:"register_date,omitempty"`
	UnlinkDisabled  bool   `json:"unlink_disabled"`
	Removable       bool   `json:"removable"`
	DaysRemaining   string `json:"days_remaining,omitempty"`
	IsCurrentDevice bool   `json:"is_current_device,omitempty"`
}

// DeviceSlotList is the DeviceSlotList schema.
type DeviceSlotList struct {
	Endpoint       string       `json:"endpoint"`
	Pod            string       `json:"pod,omitempty"`
	Total          int          `json:"total"`
	Limit          int          `json:"limit"`
	RemovableCount int          `json:"removable_count"`
	LockedCount    int          `json:"locked_count"`
	AtLimit        bool         `json:"at_limit"`
	Slots          []DeviceSlot `json:"slots"`
}

// DeviceSlotRemoved is the DeviceSlotRemoved schema.
type DeviceSlotRemoved struct {
	Removed string `json:"removed"`
}

// ListAccounts reads GET /api/v1/accounts.
func (c *Client) ListAccounts(ctx context.Context) (AccountList, error) {
	var l AccountList
	err := c.do(ctx, http.MethodGet, "/api/v1/accounts", nil, nil, &l)
	return l, err
}

// AccountSubscription reads GET /api/v1/accounts/{account_id}/subscription.
func (c *Client) AccountSubscription(ctx context.Context, id string) (AccountSubscription, error) {
	var s AccountSubscription
	err := c.do(ctx, http.MethodGet, "/api/v1/accounts/"+url.PathEscape(id)+"/subscription", nil, nil, &s)
	return s, err
}

// AccountDevices reads GET /api/v1/accounts/{account_id}/devices.
func (c *Client) AccountDevices(ctx context.Context, id string) (DeviceSlotList, error) {
	var d DeviceSlotList
	err := c.do(ctx, http.MethodGet, "/api/v1/accounts/"+url.PathEscape(id)+"/devices", nil, nil, &d)
	return d, err
}

// RemoveAccountDevice unbinds guid via DELETE /api/v1/accounts/{account_id}/devices/{guid}.
func (c *Client) RemoveAccountDevice(ctx context.Context, id, guid string) (DeviceSlotRemoved, error) {
	var r DeviceSlotRemoved
	err := c.do(ctx, http.MethodDelete, "/api/v1/accounts/"+url.PathEscape(id)+"/devices/"+url.PathEscape(guid), nil, nil, &r)
	return r, err
}

// UpdateAccount changes an account's switches or position: PATCH
// /api/v1/accounts/{account_id}.
func (c *Client) UpdateAccount(ctx context.Context, id string, p AccountPatch) (Account, error) {
	var a Account
	err := c.do(ctx, http.MethodPatch, "/api/v1/accounts/"+url.PathEscape(id), nil, p, &a)
	return a, err
}

// DeleteAccount logs the account out of the wrapper and drops amdl's row and
// library state for it: DELETE /api/v1/accounts/{account_id}.
func (c *Client) DeleteAccount(ctx context.Context, id string) (AccountDeleted, error) {
	var d AccountDeleted
	err := c.do(ctx, http.MethodDelete, "/api/v1/accounts/"+url.PathEscape(id), nil, nil, &d)
	return d, err
}

// FindAccount picks the account a person means by ref: an account id, else
// the Apple ID, else a region (the storefront code, any case). A region
// names the single active account serving it. Nothing matching is
// account_not_found, and several accounts of one region is invalid_request
// listing their ids, both as *APIError. An empty ref is the default account,
// the first of the list.
func FindAccount(list []Account, ref string) (Account, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		if len(list) == 0 {
			return Account{}, &APIError{Status: http.StatusNotFound, Code: "account_not_found", Message: "no account is signed in"}
		}
		for _, a := range list {
			if a.Default && a.Enabled {
				return a, nil
			}
		}
		for _, a := range list {
			if a.Enabled && a.State == AccountActive {
				return a, nil
			}
		}
		return list[0], nil
	}
	for _, a := range list {
		if a.ID == ref {
			return a, nil
		}
	}
	for _, a := range list {
		if a.Name != "" && strings.EqualFold(a.Name, ref) {
			return a, nil
		}
	}
	var same []Account
	for _, a := range list {
		if a.State == AccountActive && a.Region != "" && strings.EqualFold(a.Region, ref) {
			same = append(same, a)
		}
	}
	switch len(same) {
	case 1:
		return same[0], nil
	case 0:
		return Account{}, &APIError{Status: http.StatusNotFound, Code: "account_not_found",
			Message: fmt.Sprintf("no account has the id, Apple ID or active region %q; known: %s", ref, describeAccounts(list))}
	}
	return Account{}, &APIError{Status: http.StatusBadRequest, Code: "invalid_request",
		Message: fmt.Sprintf("%d active accounts serve %q, so name one by id: %s", len(same), ref, describeAccounts(same))}
}

func describeAccounts(list []Account) string {
	if len(list) == 0 {
		return "none"
	}
	parts := make([]string, len(list))
	for i, a := range list {
		parts[i] = a.ID
		if a.Region != "" {
			parts[i] += " (" + a.Region + ")"
		}
	}
	return strings.Join(parts, ", ")
}

// accountKeys are the request fields that name an account.
var accountKeys = []string{"account", "account_id"}

// ResolveAccounts rewrites the account references in values, the arguments of
// an operation by their parameter and body field names, to account ids, so
// that a person can give an id, an Apple ID or a region (FindAccount). It
// asks the server for the list only when a reference is there.
func (c *Client) ResolveAccounts(ctx context.Context, values map[string]any) error {
	var keys []string
	for _, k := range accountKeys {
		if s, ok := values[k].(string); ok && s != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	list, err := c.ListAccounts(ctx)
	if err != nil {
		return err
	}
	sort.Strings(keys)
	for _, k := range keys {
		a, err := FindAccount(list.Accounts, values[k].(string))
		if err != nil {
			return err
		}
		values[k] = a.ID
	}
	return nil
}

// LibrarySyncReset is the LibrarySyncResetResponse schema.
type LibrarySyncReset struct {
	Account string      `json:"account"`
	Cleared int64       `json:"cleared"`
	Status  LibrarySync `json:"status"`
}

// ResetLibrarySync clears the library monitor's anchor of an account (the
// default account's when account is ""): POST /api/v1/library-sync/reset.
func (c *Client) ResetLibrarySync(ctx context.Context, account string) (LibrarySyncReset, error) {
	var body any
	if account != "" {
		body = map[string]string{"account": account}
	}
	var r LibrarySyncReset
	err := c.do(ctx, http.MethodPost, "/api/v1/library-sync/reset", nil, body, &r)
	return r, err
}
