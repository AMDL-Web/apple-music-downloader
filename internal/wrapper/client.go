// Package wrapper adapts github.com/AMDL-Web/amcore-go/wrapper to amdl's
// configuration, priority contexts (internal/limits), and /api/v1/wrapper/status
// response contract.
package wrapper

import (
	"context"

	"amdl/internal/config"
	"amdl/internal/limits"

	amwrapper "github.com/AMDL-Web/amcore-go/wrapper"
)

var (
	ErrAuthenticationFailed = amwrapper.ErrAuthenticationFailed
	ErrAlreadyLoggedIn      = amwrapper.ErrAlreadyLoggedIn
	ErrLoginPending         = amwrapper.ErrLoginPending
	ErrLoginSessionNotFound = amwrapper.ErrLoginSessionNotFound
	ErrLoginSessionBusy     = amwrapper.ErrLoginSessionBusy
	ErrLoginTimeout         = amwrapper.ErrLoginTimeout
	ErrAccountNotFound      = amwrapper.ErrAccountNotFound
	ErrAccountLimit         = amwrapper.ErrAccountLimit
	ErrWrapperResponse      = amwrapper.ErrWrapperResponse
	ErrLoginUnsupported     = amwrapper.ErrLoginUnsupported
	ErrCredentialsUnusable  = amwrapper.ErrCredentialsUnusable
	ErrInvalidTwoStepCode   = amwrapper.ErrInvalidTwoStepCode
	ErrUnavailable          = amwrapper.ErrUnavailable
	ErrUnauthorized         = amwrapper.ErrUnauthorized
	ErrTokenUnsupported     = amwrapper.ErrTokenUnsupported
	ErrNoToken              = amwrapper.ErrNoToken
)

const (
	LoginStatusLoggedIn     = amwrapper.LoginStatusLoggedIn
	LoginStatusNeedsTwoStep = amwrapper.LoginStatusNeedsTwoStep
	PrefetchKeyURI          = amwrapper.PrefetchKeyURI
	PrefetchAdamID          = amwrapper.PrefetchAdamID
)

type (
	LoginResult          = amwrapper.LoginResult
	TokenReply           = amwrapper.TokenReply
	LyricsRequestOptions = amwrapper.LyricsRequestOptions
	ReplyError           = amwrapper.ReplyError
	SampleDecrypter      = amwrapper.SampleDecrypter
	TemplateParser       = amwrapper.TemplateParser
	DecryptSession       = amwrapper.DecryptSession
	Instance             = amwrapper.Instance
	ClientOption         = amwrapper.ClientOption
)

// Status is the wrapper's state as GET /api/v1/wrapper/status returns it.
// Ready means the wrapper answered and, for a wrapper-manager, has restored its
// accounts; LoggedIn means an account is logged in, which wrapper-lite shows by
// listing its storefront in Regions. LoginSupported is true when the wrapper
// has the login API (a wrapper-manager). Regions is never nil, so it encodes
// as [] when empty. The accounts themselves are GET /api/v1/accounts.
type Status struct {
	Ready          bool     `json:"ready"`
	LoggedIn       bool     `json:"logged_in"`
	Regions        []string `json:"regions"`
	LoginSupported bool     `json:"login_supported"`
	// Managed is set when amdl runs the wrapper on this machine
	// (internal/wrapperhost).
	Managed *Managed `json:"managed,omitempty"`
	// Instances are the accounts a wrapper-manager lists in its /status
	// instances, in its order; Listed says the wrapper sent that list (an
	// empty one included). A bare wrapper-lite and an older wrapper-manager
	// do not, and hold one implicit account.
	Instances []Instance `json:"-"`
	Listed    bool       `json:"-"`
	// Name is the Apple ID a bare wrapper-lite reports for its one account;
	// empty when it does not say.
	Name string `json:"-"`
}

// Managed describes a wrapper amdl runs on this machine, in a QEMU guest or
// natively (Accel is then wrapperhost.NativeAccel).
type Managed struct {
	// Mode is starting, serving, login, stopped or failed.
	Mode  string `json:"mode"`
	Accel string `json:"accel"`
	// AccelFallback means the chosen accelerator failed and the guest runs on
	// TCG, plain emulation.
	AccelFallback bool   `json:"accel_fallback"`
	QEMU          string `json:"qemu"`
	// Guest names the installed guest: the commit it was built from, or an import.
	Guest string `json:"guest"`
	// LoginResidue means the guest disk may still hold the last login's
	// arguments, password included: amdl zeroes them before the next
	// serving boot.
	LoginResidue bool   `json:"login_residue"`
	LastError    string `json:"last_error,omitempty"`
	// Download is set while mode is starting and the host downloads the
	// wrapper-lite payload the guest installs, before the guest boots.
	Download *Download `json:"download,omitempty"`
	// NativeAvailable is true when this host supports native-lite (no QEMU or
	// user namespaces required) and an older QEMU or legacy Linux native
	// wrapper is currently installed.
	NativeAvailable bool `json:"native_available,omitempty"`
}

// Download is a download's progress in bytes.
type Download struct {
	DoneBytes  int64 `json:"done_bytes"`
	TotalBytes int64 `json:"total_bytes"`
}

// WithTemplateParser replaces the default FairPlay template parser.
func WithTemplateParser(parse TemplateParser) ClientOption {
	return amwrapper.WithTemplateParser(parse)
}

// WithToken configures a dynamic Bearer key reader called on every request.
// An empty return value sends no Authorization header.
func WithToken(token func() string) ClientOption {
	return amwrapper.WithToken(token)
}

// GenerateKey returns a strong random key for wrapper.token: 32 random bytes,
// base64url without padding.
func GenerateKey() (string, error) {
	return amwrapper.GenerateKey()
}

// NormalizeAddress completes a wrapper address typed by a person: a scheme
// defaults to http, and a trailing slash is dropped.
func NormalizeAddress(s string) string {
	return amwrapper.NormalizeAddress(s)
}

// Client talks to one wrapper-lite or wrapper-manager instance. It embeds
// *amwrapper.Client and translates amdl's internal/limits priorities and
// /api/v1/wrapper/status shape.
type Client struct {
	*amwrapper.Client
}

// NewClient builds a client for cfg.Address, an http:// or https:// URL. It
// does not contact the wrapper.
func NewClient(cfg config.WrapperConfig, options ...ClientOption) (*Client, error) {
	c, err := amwrapper.NewClient(amwrapper.Config{
		Address:             cfg.Address,
		Token:               cfg.Token,
		Timeout:             cfg.Timeout(),
		LoginTimeout:        cfg.LoginTimeout(),
		MaxParallelDecrypts: config.MaxParallelDecrypts,
		DataLimit:           config.MaxParallelWrapperRequests,
	}, options...)
	if err != nil {
		return nil, err
	}
	return &Client{Client: c}, nil
}

// Status asks /status whether the wrapper is up and logged in, translating the
// reply into amdl's /api/v1/wrapper/status view.
func (c *Client) Status(ctx context.Context) (Status, error) {
	st, err := c.Client.Status(ctx)
	if err != nil {
		return Status{}, err
	}
	return Status{
		Ready:          st.Ready,
		LoggedIn:       st.LoggedIn,
		Regions:        st.Regions,
		LoginSupported: st.LoginSupported,
		Instances:      st.Instances,
		Listed:         st.Listed,
		Name:           st.Name,
	}, nil
}

// M3U8 returns the device master playlist for adamID.
func (c *Client) M3U8(ctx context.Context, adamID string) (string, error) {
	return c.Client.M3U8(forwardPriority(ctx), adamID)
}

// PrepareKeys fetches any uncached keys for adamID at full priority.
func (c *Client) PrepareKeys(ctx context.Context, adamID string, keys []string) error {
	return c.Client.PrepareKeys(forwardPriority(ctx), adamID, keys)
}

// PrefetchKeys speculatively fetches keys for adamID in the manifest lane.
func (c *Client) PrefetchKeys(ctx context.Context, adamID string, keys []string) error {
	return c.Client.PrefetchKeys(forwardPriority(ctx), adamID, keys)
}

// Key returns keyURI's SampleDecrypter from cache or via GET /key.
func (c *Client) Key(ctx context.Context, adamID, keyURI string) (SampleDecrypter, error) {
	return c.Client.Key(forwardPriority(ctx), adamID, keyURI)
}

// NewDecryptSession returns a DecryptSession for adamID's samples.
func (c *Client) NewDecryptSession(ctx context.Context, adamID string) (DecryptSession, error) {
	return c.Client.NewDecryptSession(forwardPriority(ctx), adamID)
}

// DecryptSample sends one encrypted media sample to POST /decrypt-sample.
func (c *Client) DecryptSample(ctx context.Context, adamID, keyURI string, sample []byte) ([]byte, error) {
	return c.Client.DecryptSample(forwardPriority(ctx), adamID, keyURI, sample)
}

// Lyrics returns adamID's lyrics as wrapper-lite renders them for opts.
func (c *Client) Lyrics(ctx context.Context, adamID string, opts LyricsRequestOptions) (string, error) {
	return c.Client.Lyrics(forwardPriority(ctx), adamID, opts)
}

// WebPlayback returns the web-player playlist URL for adamID.
func (c *Client) WebPlayback(ctx context.Context, adamID string) (string, error) {
	return c.Client.WebPlayback(forwardPriority(ctx), adamID)
}

// License exchanges a base64 Widevine challenge for a base64 license.
func (c *Client) License(ctx context.Context, adamID, challenge, uri string) (string, error) {
	return c.Client.License(forwardPriority(ctx), adamID, challenge, uri)
}

// LicenseWithDRM exchanges a base64 DRM challenge for a base64 license.
func (c *Client) LicenseWithDRM(ctx context.Context, adamID, challenge, uri, drmType string) (string, error) {
	return c.Client.LicenseWithDRM(forwardPriority(ctx), adamID, challenge, uri, drmType)
}

// forwardPriority copies amdl's internal/limits priority and subpriority tags
// onto ctx using amcore-go/wrapper's context keys so amwrapper's internal
// semaphores honor the same job/track ranking.
func forwardPriority(ctx context.Context) context.Context {
	if p, ok := limits.PriorityFromContext(ctx); ok {
		ctx = amwrapper.WithPriority(ctx, p)
	}
	if sub, ok := limits.SubpriorityFromContext(ctx); ok {
		ctx = amwrapper.WithSubpriority(ctx, sub)
	}
	return ctx
}
