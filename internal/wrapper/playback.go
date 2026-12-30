package wrapper

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	"github.com/SyngUp/amcore-hiro-go/playback"
	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"
)

// PlaybackSelection describes the single local login or active remote wrapper
// selected for an online playback request under the shared storefront routing
// policy.
type PlaybackSelection struct {
	AccountID  string
	Storefront string
	Remote     bool
	Retry      time.Time
}

// Valid reports whether a playable local login or remote wrapper was selected.
func (s PlaybackSelection) Valid() bool {
	return s.AccountID != ""
}

// Scope returns the playback cache/session scope for this selection.
func (s PlaybackSelection) Scope() playback.Scope {
	return playback.Scope{AccountID: s.AccountID, Storefront: s.Storefront}
}

// PlaybackBinding pins online playback, stream inventory, lyrics fallback, and
// optional listening-history reporting to one selected backend: either a bound
// local *amcore.PlaybackAccount or the active decrypt-only remote wrapper.
type PlaybackBinding struct {
	client    *Client
	scope     playback.Scope
	lifetime  context.Context
	local     *amcore.PlaybackAccount
	remote    *amwrapper.Client
	remoteEng *remoteFairPlayEngine
}

func remoteScopeID(rc *amwrapper.Client) string {
	return "remote:" + strings.TrimRight(rc.Address(), "/")
}

func normalizeStorefront(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func mapRemotePlaybackError(err error) error {
	if err == nil {
		return nil
	}
	var replyErr *amwrapper.ReplyError
	if errors.Is(err, amwrapper.ErrUnauthorized) || (errors.As(err, &replyErr) && replyErr.HTTPStatus == http.StatusUnauthorized) {
		return fmt.Errorf("%w: %w", amcore.ErrUnauthorized, err)
	}
	return err
}

// PreparePlayback warms remote decryption backend status best-effort before
// SelectPlayback / SelectVideoPlayback (including pure-remote mode when status
// is not yet known) without breaking legacy /status 404 wrappers. Callers
// should invoke it outside their own mutexes because it may run a bounded
// GET /status probe.
func (c *Client) PreparePlayback(ctx context.Context, account, storefront string) {
	if c == nil || ctx == nil || strings.TrimSpace(account) != "" {
		return
	}
	sf := normalizeStorefront(storefront)
	if sf != "" && ampapi.ValidStorefront(sf) && c.HasReadyLocalAccount(sf) {
		return
	}
	if _, rc := c.remoteSnapshot(); rc == nil {
		return
	}
	c.ensureRemoteStatus(ctx)
}

// SelectPlayback picks the single local login or active remote wrapper for
// (account, storefront) without network I/O, using the exact same storefront
// precedence as download decryption (routeStorefrontRemote):
//  1. Explicit local account IDs never redirect to the remote wrapper.
//  2. Ready local account covering storefront beats remote.
//  3. Remote wrapper covering storefront beats unrelated local accounts.
//  4. Otherwise, prefer any ready local account, falling back to remote.
func (c *Client) SelectPlayback(account, storefront string) PlaybackSelection {
	if c == nil {
		return PlaybackSelection{}
	}
	acct := strings.TrimSpace(account)
	sf := normalizeStorefront(storefront)

	exactID, exactSF, anyID, anySF, retry := c.selectLocalPlayback(acct, sf)
	if exactID != "" {
		return PlaybackSelection{
			AccountID:  exactID,
			Storefront: exactSF,
			Retry:      retry,
		}
	}

	// Explicit local account selectors never fall over to a decrypt-only remote wrapper.
	if acct != "" {
		if anyID != "" {
			return PlaybackSelection{
				AccountID:  anyID,
				Storefront: anySF,
				Retry:      retry,
			}
		}
		return PlaybackSelection{}
	}

	if rc, ok := c.routeStorefrontRemote(sf); ok {
		return c.remotePlaybackSelection(rc, sf, retry)
	}
	if anyID != "" {
		return PlaybackSelection{
			AccountID:  anyID,
			Storefront: anySF,
			Retry:      retry,
		}
	}
	return PlaybackSelection{}
}

func remoteSupportsMV(caps amwrapper.Capabilities) bool {
	return caps.Classic || (caps.WebPlayback && (caps.MVFairPlayKey || caps.SupportsLicense("")))
}

// SelectVideoPlayback picks the single local login or active remote decryption
// backend for interactive music-video playback without network I/O:
//  1. Explicit local account stays local.
//  2. Ready local covering storefront beats remote.
//  3. Ready remote covering storefront AND supporting MV beats unrelated local.
//  4. Any ready local beats MV-incapable remote.
//  5. Any ready MV-capable remote.
//  6. Fallback to SelectPlayback.
func (c *Client) SelectVideoPlayback(account, storefront string) PlaybackSelection {
	if c == nil {
		return PlaybackSelection{}
	}
	acct := strings.TrimSpace(account)
	sf := normalizeStorefront(storefront)

	exactID, exactSF, anyID, anySF, retry := c.selectLocalPlayback(acct, sf)
	if acct != "" {
		if exactID != "" {
			return PlaybackSelection{AccountID: exactID, Storefront: exactSF, Retry: retry}
		}
		if anyID != "" {
			return PlaybackSelection{AccountID: anyID, Storefront: anySF, Retry: retry}
		}
		return PlaybackSelection{}
	}
	if exactID != "" {
		return PlaybackSelection{AccountID: exactID, Storefront: exactSF, Retry: retry}
	}

	rc, caps, _, remoteOK := c.activeRemoteCaps()
	if remoteOK && remoteSupportsMV(caps) && sf != "" && ampapi.ValidStorefront(sf) && c.remoteCovers(sf) {
		return c.remotePlaybackSelection(rc, sf, retry)
	}
	if anyID != "" {
		return PlaybackSelection{AccountID: anyID, Storefront: anySF, Retry: retry}
	}
	if remoteOK && remoteSupportsMV(caps) {
		return c.remotePlaybackSelection(rc, sf, retry)
	}
	return c.SelectPlayback(account, storefront)
}

func (c *Client) remotePlaybackSelection(rc *amwrapper.Client, storefront string, retry time.Time) PlaybackSelection {
	c.remoteMu.RLock()
	active := c.remote == rc && c.remoteCtx != nil && c.remoteCtx.Err() == nil
	firstRegion := ""
	for _, r := range c.remoteRegions {
		if norm := normalizeStorefront(r); norm != "" {
			firstRegion = norm
			break
		}
	}
	c.remoteMu.RUnlock()
	if !active {
		return PlaybackSelection{}
	}
	sf := storefront
	if sf == "" {
		sf = firstRegion
	}
	return PlaybackSelection{
		AccountID:  remoteScopeID(rc),
		Storefront: sf,
		Remote:     true,
		Retry:      retry,
	}
}

// BindSelection binds a PlaybackSelection previously chosen by SelectPlayback.
func (c *Client) BindSelection(sel PlaybackSelection) (*PlaybackBinding, error) {
	if c == nil || !sel.Valid() {
		return nil, nil
	}
	if sel.Remote {
		c.remoteMu.RLock()
		rc := c.remote
		ctx := c.remoteCtx
		regions := make([]string, 0, len(c.remoteRegions))
		for _, r := range c.remoteRegions {
			if norm := normalizeStorefront(r); norm != "" {
				regions = append(regions, norm)
			}
		}
		c.remoteMu.RUnlock()
		if rc == nil || ctx == nil || ctx.Err() != nil || remoteScopeID(rc) != sel.AccountID {
			return nil, ErrUnavailable
		}
		sf := sel.Storefront
		if sf == "" && len(regions) > 0 {
			sf = regions[0]
		}
		b := &PlaybackBinding{
			client:   c,
			scope:    playback.Scope{AccountID: sel.AccountID, Storefront: sf},
			lifetime: ctx,
			remote:   rc,
		}
		b.remoteEng = &remoteFairPlayEngine{binding: b, regions: regions}
		return b, nil
	}
	if c.mgr == nil {
		return nil, nil
	}
	bound, err := c.mgr.BindPlayback(sel.AccountID)
	if err != nil {
		return nil, err
	}
	info, err := bound.Info()
	if err != nil {
		return nil, err
	}
	return &PlaybackBinding{
		client:   c,
		scope:    playback.Scope{AccountID: sel.AccountID, Storefront: normalizeStorefront(info.Region)},
		lifetime: bound.Lifetime(),
		local:    bound,
	}, nil
}

// BindPlayback prepares, selects, and binds one playback identity for
// (account, storefront).
func (c *Client) BindPlayback(ctx context.Context, account, storefront string) (*PlaybackBinding, PlaybackSelection, error) {
	c.PreparePlayback(ctx, account, storefront)
	sel := c.SelectPlayback(account, storefront)
	if !sel.Valid() {
		return nil, sel, nil
	}
	b, err := c.BindSelection(sel)
	if err != nil {
		return nil, sel, err
	}
	return b, sel, nil
}

// Lifetime is cancelled when the bound local login is removed/replaced or the
// bound remote wrapper is reconfigured, disabled, or closed.
func (b *PlaybackBinding) Lifetime() context.Context {
	if b == nil || b.lifetime == nil {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}
	return b.lifetime
}

// Scope returns the bound account/storefront identity.
func (b *PlaybackBinding) Scope() playback.Scope {
	if b == nil {
		return playback.Scope{}
	}
	return b.scope
}

// StorefrontFor returns the storefront used for catalog hints: local bindings
// stay pinned to their account region while remote bindings honor requested
// and fall back to the wrapper's primary region rather than a prior request's
// explicit storefront.
func (b *PlaybackBinding) StorefrontFor(requested string) string {
	if b == nil {
		return normalizeStorefront(requested)
	}
	if b.remote != nil {
		if sf := normalizeStorefront(requested); sf != "" {
			return sf
		}
		if b.remoteEng != nil && len(b.remoteEng.regions) > 0 {
			return b.remoteEng.regions[0]
		}
	}
	return b.scope.Storefront
}

// IsRemote reports whether this binding routes through the remote wrapper.
func (b *PlaybackBinding) IsRemote() bool {
	return b != nil && b.remote != nil
}

// Ready reports whether this binding is still active.
func (b *PlaybackBinding) Ready() bool {
	if b == nil || b.lifetime == nil || b.lifetime.Err() != nil {
		return false
	}
	if b.local != nil {
		return b.local.Ready()
	}
	return b.remote != nil
}

// Matches reports whether this binding still represents sel and is active.
func (b *PlaybackBinding) Matches(sel PlaybackSelection) bool {
	if b == nil || !sel.Valid() || b.lifetime == nil || b.lifetime.Err() != nil {
		return false
	}
	return b.scope.AccountID == sel.AccountID && b.IsRemote() == sel.Remote
}

// SupportsActivity reports whether listening-history reporting is supported.
func (b *PlaybackBinding) SupportsActivity() bool {
	return b != nil && b.local != nil
}

// FairPlayEngine returns the amhelper.FairPlayEngine for amsdk.NewSession.
// Local bindings return the concrete *amcore.PlaybackAccount directly so amsdk
// and amhelper retain native lifetime checks and Classic AAC support.
func (b *PlaybackBinding) FairPlayEngine() amhelper.FairPlayEngine {
	if b == nil {
		return nil
	}
	if b.local != nil {
		return b.local
	}
	return b.remoteEng
}

// M3U8 returns the device master HLS playlist URL for adamID.
func (b *PlaybackBinding) M3U8(ctx context.Context, adamID string) (string, error) {
	if !b.Ready() {
		return "", ErrUnavailable
	}
	if b.local != nil {
		return b.local.M3U8(ctx, adamID)
	}
	u, err := b.remote.M3U8(ctx, adamID)
	return u, mapRemotePlaybackError(err)
}

// InvalidateM3U8 evicts cached master playlist URLs and Classic dispatches for
// adamID.
func (b *PlaybackBinding) InvalidateM3U8(ctx context.Context, adamID string) {
	if b == nil {
		return
	}
	if b.local != nil {
		b.local.InvalidateM3U8(ctx, adamID)
		return
	}
	if b.remote != nil {
		b.remote.InvalidateM3U8(adamID)
		b.remote.InvalidateClassic(adamID)
	}
}

// Key returns the FairPlay key for keyURI.
func (b *PlaybackBinding) Key(ctx context.Context, adamID, keyURI string) (*fairplay.Key, error) {
	if !b.Ready() {
		return nil, ErrUnavailable
	}
	if b.local != nil {
		return b.local.Key(ctx, adamID, keyURI)
	}
	k, err := b.remote.Key(ctx, adamID, keyURI)
	return k, mapRemotePlaybackError(err)
}

// InvalidateKey evicts keyURI from the bound key cache.
func (b *PlaybackBinding) InvalidateKey(keyURI string) {
	if b == nil {
		return
	}
	if b.local != nil {
		b.local.InvalidateKey(keyURI)
		return
	}
	if b.remote != nil {
		b.remote.InvalidateKey(keyURI)
	}
}

// StreamOptions builds playback.EnhancedSelectOptions for this binding.
func (b *PlaybackBinding) StreamOptions(songID string, httpClient *http.Client) playback.EnhancedSelectOptions {
	return playback.EnhancedSelectOptions{
		SongID:     songID,
		HTTPClient: httpClient,
		DeviceManifest: func(callCtx context.Context) (string, error) {
			return b.M3U8(callCtx, songID)
		},
		InvalidateDeviceManifest: func(callCtx context.Context) {
			b.InvalidateM3U8(callCtx, songID)
		},
	}
}

// Lyrics fetches TTML lyrics for adamID through the bound local account or
// active remote wrapper.
func (b *PlaybackBinding) Lyrics(ctx context.Context, adamID string, opts amcore.LyricsOptions) (string, error) {
	if !b.Ready() {
		return "", ErrUnavailable
	}
	if b.local != nil {
		if b.client == nil || b.client.mgr == nil {
			return "", nil
		}
		return b.client.mgr.Lyrics(amcore.WithAccount(ctx, b.scope.AccountID), adamID, opts)
	}
	doc, err := b.remote.Lyrics(ctx, adamID, amwrapper.LyricsRequestOptions{
		Language: opts.Language,
		Syllable: true,
		Script:   opts.Script,
	})
	return doc, mapRemotePlaybackError(err)
}

// Reporter returns an Apple Music listening-history reporter for local logins,
// or nil for decrypt-only remote wrappers that carry no user identity.
func (b *PlaybackBinding) Reporter(ctx context.Context, transport http.RoundTripper, onError func(error)) *activity.Reporter {
	if b == nil || b.local == nil {
		return nil
	}
	return b.local.Reporter(ctx, transport, onError)
}

func (b *PlaybackBinding) remoteCaps() (amwrapper.Capabilities, bool) {
	if !b.Ready() || b.remote == nil || b.client == nil {
		return amwrapper.Capabilities{}, false
	}
	return b.client.remoteCapabilitiesFor(b.remote)
}

func (b *PlaybackBinding) remoteRegion(ctx context.Context) string {
	if reg := normalizeStorefront(amwrapper.RegionFromContext(ctx)); reg != "" {
		return reg
	}
	if reg := normalizeStorefront(amcore.RegionFromContext(ctx)); reg != "" {
		return reg
	}
	return normalizeStorefront(b.scope.Storefront)
}

func (b *PlaybackBinding) remoteCallCtx(ctx context.Context) context.Context {
	if reg := b.remoteRegion(ctx); reg != "" && ampapi.ValidStorefront(reg) {
		return amwrapper.WithRegion(ctx, reg)
	}
	return ctx
}

// HasReadyAccount reports whether this foreground binding is backed by an
// active local login or a live remote decryption backend capable of Apple
// Music video webPlayback and FairPlay/DRM calls.
func (b *PlaybackBinding) HasReadyAccount() bool {
	if !b.Ready() {
		return false
	}
	if b.local != nil {
		return true
	}
	caps, ok := b.remoteCaps()
	return ok && caps.WebPlayback && (caps.MVFairPlayKey || caps.SupportsLicense(""))
}

// SupportsDRMLicense reports whether this pinned binding supports PlayReady or
// Widevine license acquisition for keySystem (empty matches any license type).
func (b *PlaybackBinding) SupportsDRMLicense(keySystem string) bool {
	if !b.Ready() {
		return false
	}
	if b.local != nil {
		return true
	}
	caps, ok := b.remoteCaps()
	return ok && caps.WebPlayback && caps.SupportsLicense(drmTypeForKeySystem(keySystem))
}

// SupportsFairPlayMV reports whether this pinned binding supports built-in
// FairPlay music-video key acquisition.
func (b *PlaybackBinding) SupportsFairPlayMV() bool {
	if !b.Ready() {
		return false
	}
	if b.local != nil {
		return true
	}
	caps, ok := b.remoteCaps()
	return ok && caps.WebPlayback && caps.MVFairPlayKey
}

// CanClassic reports whether this pinned binding currently supports Classic
// (.m4p / .m4v) dispatch.
func (b *PlaybackBinding) CanClassic(ctx context.Context) bool {
	if !b.Ready() {
		return false
	}
	if b.local != nil {
		return true
	}
	caps, ok := b.remoteCaps()
	return ok && caps.Classic
}

// SupportsMV reports whether this pinned binding supports at least one
// music-video path (Classic or Enhanced HLS with FairPlay/DRM license).
func (b *PlaybackBinding) SupportsMV() bool {
	if !b.Ready() {
		return false
	}
	if b.local != nil {
		return true
	}
	caps, ok := b.remoteCaps()
	return ok && remoteSupportsMV(caps)
}

// HTTPClient returns the HTTP client configured for this foreground binding.
func (b *PlaybackBinding) HTTPClient() *http.Client {
	if b != nil && b.local != nil {
		if hc := b.local.HTTPClient(); hc != nil {
			return hc
		}
	}
	if b != nil && b.client != nil {
		return b.client.HTTPClient()
	}
	return defaultDRMHTTPClient
}

// ClassicDispatch resolves Classic non-fragmented assets (.m4p/.m4v) pinned to
// this bound local login or capable remote decryption backend.
func (b *PlaybackBinding) ClassicDispatch(ctx context.Context, adamID string) (*amcore.ClassicDispatch, error) {
	if !b.Ready() {
		return nil, ErrUnavailable
	}
	if b.local != nil {
		disp, err := b.local.ClassicDispatch(ctx, adamID)
		if err != nil {
			return nil, mapError(err)
		}
		return disp, nil
	}
	if !b.CanClassic(ctx) {
		return nil, nil
	}
	reply, err := b.remote.Classic(b.remoteCallCtx(ctx), adamID, amwrapper.ClassicOptions{})
	if err != nil {
		return nil, mapError(err)
	}
	return classicReplyToDispatch(reply, b.scope.AccountID), nil
}

// UploadAsset resolves the unencrypted blobstore asset URL and Apple metadata
// for an uploaded library song (i.*) pinned to this bound local login.
func (b *PlaybackBinding) UploadAsset(ctx context.Context, libraryID string) (ampapi.UploadAssetInfo, error) {
	if !b.Ready() {
		return ampapi.UploadAssetInfo{}, ErrUnavailable
	}
	if b.local != nil {
		info, err := b.local.UploadAsset(ctx, libraryID)
		if err != nil {
			return ampapi.UploadAssetInfo{}, mapError(err)
		}
		return info, nil
	}
	return ampapi.UploadAssetInfo{}, ErrUnavailable
}

// WebPlaybackMusicVideo resolves the multi-DRM HLS master playlist metadata
// pinned to this bound local login or capable remote decryption backend.
func (b *PlaybackBinding) WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
	if !b.Ready() {
		return ampapi.WebPlaybackVideo{}, ErrUnavailable
	}
	if b.local != nil {
		vid, err := b.local.WebPlaybackMusicVideo(ctx, adamID)
		if err != nil {
			return ampapi.WebPlaybackVideo{}, mapError(err)
		}
		return vid, nil
	}
	caps, ok := b.remoteCaps()
	if !ok || !caps.WebPlayback {
		return ampapi.WebPlaybackVideo{}, ErrUnavailable
	}
	vid, err := b.remote.WebPlayback(b.remoteCallCtx(ctx), adamID)
	if err != nil {
		b.client.syncRemoteCapsFromClient(b.remote)
		return ampapi.WebPlaybackVideo{}, mapError(err)
	}
	if err := b.client.validateRemoteWebPlaybackVideo(vid); err != nil {
		return ampapi.WebPlaybackVideo{}, err
	}
	return vid, nil
}

// InvalidateWebPlaybackMusicVideo evicts cached music-video webPlayback
// metadata for adamID on this pinned binding.
func (b *PlaybackBinding) InvalidateWebPlaybackMusicVideo(ctx context.Context, adamID string) {
	if b == nil {
		return
	}
	if b.local != nil {
		b.local.InvalidateWebPlaybackMusicVideo(ctx, adamID)
		return
	}
	if b.remote != nil {
		b.remote.InvalidateWebPlayback(adamID)
	}
}

// AcquireDRMLicense exchanges a PlayReady or Widevine license challenge pinned
// strictly to this bound local login or capable remote decryption backend.
func (b *PlaybackBinding) AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error) {
	if !b.Ready() {
		return nil, ErrUnavailable
	}
	if b.local != nil {
		raw, err := b.local.AcquireDRMLicense(ctx, adamID, keySystem, keyURI, challenge)
		if err != nil {
			return nil, mapError(err)
		}
		return raw, nil
	}
	caps, ok := b.remoteCaps()
	if !ok || !caps.WebPlayback || !caps.SupportsLicense(drmTypeForKeySystem(keySystem)) {
		return nil, ErrUnavailable
	}
	raw, err := b.remote.AcquireLicense(b.remoteCallCtx(ctx), adamID, keySystem, keyURI, challenge)
	if err != nil {
		b.client.syncRemoteCapsFromClient(b.remote)
		return nil, mapError(err)
	}
	return raw, nil
}

// AcquireFairPlayMusicVideoKey acquires and unwraps a FairPlay content key
// pinned strictly to this bound local login or capable remote decryption
// backend.
func (b *PlaybackBinding) AcquireFairPlayMusicVideoKey(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
	if !b.Ready() {
		return nil, ErrUnavailable
	}
	if b.local != nil {
		km, err := b.local.AcquireFairPlayMusicVideoKey(ctx, adamID, keyURI, opts)
		if err != nil {
			return nil, mapError(err)
		}
		return km, nil
	}
	caps, ok := b.remoteCaps()
	if !ok || !caps.WebPlayback || !caps.MVFairPlayKey {
		return nil, ErrUnavailable
	}
	k, err := b.remote.MVFairPlayKey(b.remoteCallCtx(ctx), adamID, keyURI, amwrapper.MVKeyOptions{
		KeyServerURL: opts.KeyServerURL,
		KeyCertURL:   opts.KeyCertURL,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &amcore.KeyMaterial{
		Key:       k,
		KeyURI:    strings.TrimSpace(keyURI),
		ContentIV: k.IVBytes(),
	}, nil
}

// InvalidateMusicVideoKey evicts keyURI from this pinned binding's in-memory
// music-video FairPlay key cache.
func (b *PlaybackBinding) InvalidateMusicVideoKey(keyURI string) {
	if b == nil {
		return
	}
	if b.local != nil {
		b.local.InvalidateMusicVideoKey(keyURI)
		return
	}
	if b.remote != nil {
		b.remote.InvalidateMVKey(keyURI)
	}
}

// remoteFairPlayEngine adapts a remote-backed PlaybackBinding to
// amhelper.FairPlayEngine + InvalidateM3U8 without exposing Classic dispatch
// interfaces that decrypt-only remote wrappers do not support.
type remoteFairPlayEngine struct {
	binding *PlaybackBinding
	regions []string
}

var _ amhelper.FairPlayEngine = (*remoteFairPlayEngine)(nil)

func (r *remoteFairPlayEngine) Ready() bool {
	return r != nil && r.binding.Ready()
}

func (r *remoteFairPlayEngine) Regions() []string {
	if r == nil || len(r.regions) == 0 {
		return nil
	}
	return append([]string(nil), r.regions...)
}

func (r *remoteFairPlayEngine) Accounts() []amcore.AccountInfo { return nil }

func (r *remoteFairPlayEngine) MediaUserToken(context.Context, string, bool) (amcore.Token, error) {
	return amcore.Token{}, ErrTokenUnsupported
}

func (r *remoteFairPlayEngine) M3U8(ctx context.Context, adamID string) (string, error) {
	if r == nil {
		return "", ErrUnavailable
	}
	return r.binding.M3U8(ctx, adamID)
}

func (r *remoteFairPlayEngine) InvalidateM3U8(ctx context.Context, adamID string) {
	if r != nil {
		r.binding.InvalidateM3U8(ctx, adamID)
	}
}

func (r *remoteFairPlayEngine) Key(ctx context.Context, adamID, keyURI string) (*fairplay.Key, error) {
	if r == nil {
		return nil, ErrUnavailable
	}
	return r.binding.Key(ctx, adamID, keyURI)
}

func (r *remoteFairPlayEngine) InvalidateKey(keyURI string) {
	if r != nil {
		r.binding.InvalidateKey(keyURI)
	}
}

// ClassicDispatch checks live Classic capability on every call and returns
// amcore.ErrNoClassicAssets (never nil, nil) when unavailable so live
// classic: true -> false -> true transitions on an existing session never
// panic and recover cleanly.
func (r *remoteFairPlayEngine) ClassicDispatch(ctx context.Context, adamID string) (*amcore.ClassicDispatch, error) {
	if r == nil || r.binding == nil || !r.binding.CanClassic(ctx) {
		return nil, amcore.ErrNoClassicAssets
	}
	disp, err := r.binding.ClassicDispatch(ctx, adamID)
	if err != nil {
		return nil, err
	}
	if disp == nil || len(disp.Assets) == 0 {
		return nil, amcore.ErrNoClassicAssets
	}
	return disp, nil
}
