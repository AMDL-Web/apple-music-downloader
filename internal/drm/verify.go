package drm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playready"
	"github.com/SyngUp/amcore-hiro-go/widevine"
)

// DefaultProbeAdamIDs are well-known catalog 4K music videos carrying both
// 4K (SL3000/L1) and 1080p/SD renditions for read-only license probing.
var DefaultProbeAdamIDs = []string{
	"1677888865", // LINKIN PARK - Faint (4K UPGRADE)
	"1511179124", // The Weeknd - Save Your Tears (4K)
}

// LiveProvider supplies authenticated Apple Music MV manifest and license calls
// for read-only credential verification without consuming device slots or
// downloading media payloads.
type LiveProvider interface {
	HasReadyAccount() bool
	WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error)
	AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error)
	HTTPClient() *http.Client
}

// verifyOutcome captures the result of one live probe against Apple Music.
type verifyOutcome struct {
	status    Status
	maxQ      string
	latencyMS int64
	detail    string
	errMsg    string
	errCode   string
}

func probeCredentialLive(ctx context.Context, live LiveProvider, parsed *parsedCredential, adamIDs []string) verifyOutcome {
	if live == nil || !live.HasReadyAccount() {
		return verifyOutcome{
			status: StatusLocalOK,
			maxQ:   parsed.meta.MaxQuality,
			detail: localOKDetail(parsed.meta.Kind),
		}
	}
	if len(adamIDs) == 0 {
		adamIDs = DefaultProbeAdamIDs
	}

	probeCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	var (
		adamID   string
		master   *hls.MasterPlaylist
		fetchErr error
	)
	for _, cand := range adamIDs {
		vid, err := live.WebPlaybackMusicVideo(probeCtx, cand)
		if err != nil {
			fetchErr = err
			continue
		}
		mp, err := fetchMasterPlaylist(probeCtx, live.HTTPClient(), vid.HLSPlaylistURL)
		if err != nil {
			fetchErr = err
			continue
		}
		adamID = cand
		master = mp
		break
	}
	if master == nil {
		return verifyOutcome{
			status: StatusError,
			maxQ:   parsed.meta.MaxQuality,
			errMsg: shortProbeError(fetchErr),
		}
	}

	want4K := parsed.meta.MaxQuality == Quality2160p
	if want4K {
		if v4k, ok := pickProbeVariant(master.Variants, parsed.meta.Kind, true); ok {
			res := probeVariantLicense(probeCtx, live, adamID, v4k, parsed)
			if res.status == StatusVerified {
				res.maxQ = Quality2160p
				return res
			}
			if res.status == StatusError {
				res.maxQ = parsed.meta.MaxQuality
				return res
			}
			// 4K tier was rejected by Apple: test a 1080p/SD tier to distinguish
			// "capped at 1080p" from "revoked / fully rejected".
			if vHD, ok := pickProbeVariant(master.Variants, parsed.meta.Kind, false); ok {
				hdRes := probeVariantLicense(probeCtx, live, adamID, vHD, parsed)
				if hdRes.status == StatusVerified {
					hdRes.maxQ = Quality1080p
					hdRes.detail = "4K tier rejected; verified up to 1080p"
					return hdRes
				}
			}
			res.maxQ = ""
			return res
		}
	}

	vHD, ok := pickProbeVariant(master.Variants, parsed.meta.Kind, false)
	if !ok {
		return verifyOutcome{
			status: StatusError,
			maxQ:   parsed.meta.MaxQuality,
			errMsg: "no probe video rendition found",
		}
	}
	res := probeVariantLicense(probeCtx, live, adamID, vHD, parsed)
	if res.status == StatusVerified {
		res.maxQ = Quality1080p
	} else if res.status == StatusError {
		res.maxQ = parsed.meta.MaxQuality
	} else {
		res.maxQ = ""
	}
	return res
}

func pickProbeVariant(variants []hls.VideoVariant, kind Kind, want4K bool) (hls.VideoVariant, bool) {
	var best hls.VideoVariant
	found := false
	for _, v := range variants {
		if !v.IsVideo() || strings.TrimSpace(v.URI) == "" {
			continue
		}
		is4K := v.EffectiveHeight() >= 2160
		if want4K != is4K {
			continue
		}
		if want4K {
			if kind == KindPlayReady && !v.AllowsPlayReadySL3000() && v.AllowsWidevineHardware() {
				continue
			}
			if kind == KindWidevine && !v.AllowsWidevineHardware() && v.AllowsPlayReadySL3000() {
				continue
			}
		} else if v.RequiresHardwareDRM() {
			continue
		}
		if !found || v.EffectiveHeight() > best.EffectiveHeight() || (v.EffectiveHeight() == best.EffectiveHeight() && v.Bandwidth > best.Bandwidth) {
			best, found = v, true
		}
	}
	return best, found
}

func probeVariantLicense(ctx context.Context, live LiveProvider, adamID string, variant hls.VideoVariant, parsed *parsedCredential) verifyOutcome {
	pl, err := fetchMediaPlaylist(ctx, live.HTTPClient(), variant.URI)
	if err != nil {
		return verifyOutcome{status: StatusError, errMsg: shortProbeError(err)}
	}
	t0 := time.Now()
	switch parsed.meta.Kind {
	case KindPlayReady:
		key, ok := pl.KeyFor(hls.PlayReadyKeyFormat)
		if !ok || len(key.InitData) == 0 {
			return verifyOutcome{status: StatusError, errMsg: "stream has no PlayReady key"}
		}
		sess, err := parsed.playReady.NewSessionFromInitData(key.InitData)
		if err != nil {
			return verifyOutcome{status: StatusError, errMsg: err.Error()}
		}
		licRaw, err := live.AcquireDRMLicense(ctx, adamID, ampapi.KeySystemPlayReady, key.URI, sess.Challenge)
		latency := time.Since(t0).Milliseconds()
		if err != nil {
			return classifyLicenseError(err, latency)
		}
		keys, err := sess.Keys(licRaw)
		if err != nil || len(keys) == 0 {
			msg := "license unwrap failed"
			if err != nil {
				msg = err.Error()
			}
			return verifyOutcome{status: StatusRejected, latencyMS: latency, errMsg: msg}
		}
		return verifyOutcome{
			status:    StatusVerified,
			latencyMS: latency,
			detail:    "Microsoft root chain verified",
		}
	case KindWidevine:
		key, ok := pl.KeyFor(hls.WidevineKeyFormat)
		if !ok || len(key.InitData) == 0 {
			return verifyOutcome{status: StatusError, errMsg: "stream has no Widevine key"}
		}
		sess, err := parsed.widevine.NewSessionFromPSSH(key.InitData)
		if err != nil {
			return verifyOutcome{status: StatusError, errMsg: err.Error()}
		}
		licRaw, err := live.AcquireDRMLicense(ctx, adamID, ampapi.KeySystemWidevine, key.URI, sess.Challenge)
		latency := time.Since(t0).Milliseconds()
		if err != nil {
			return classifyLicenseError(err, latency)
		}
		keys, err := sess.ContentKeys(licRaw)
		if err != nil || len(keys) == 0 {
			msg := "license unwrap failed"
			if err != nil {
				msg = err.Error()
			}
			return verifyOutcome{status: StatusRejected, latencyMS: latency, errMsg: msg}
		}
		return verifyOutcome{
			status:    StatusVerified,
			latencyMS: latency,
			detail:    "Apple license verified",
		}
	default:
		return verifyOutcome{status: StatusError, errMsg: "unsupported credential kind"}
	}
}

func classifyLicenseError(err error, latency int64) verifyOutcome {
	var licErr ampapi.LicenseError
	if errors.As(err, &licErr) {
		code := licErr.ErrorCode
		if code == "" && licErr.Status != 0 {
			code = fmt.Sprintf("%d", licErr.Status)
		}
		msg := "Apple license server rejected credential"
		if code != "" {
			msg = fmt.Sprintf("Apple rejected license (%s)", code)
		}
		return verifyOutcome{
			status:    StatusRejected,
			latencyMS: latency,
			errCode:   code,
			errMsg:    msg,
		}
	}
	return verifyOutcome{
		status:    StatusError,
		latencyMS: latency,
		errMsg:    shortProbeError(err),
	}
}

func fetchMasterPlaylist(ctx context.Context, hc *http.Client, rawURL string) (*hls.MasterPlaylist, error) {
	body, err := fetchPlaylistText(ctx, hc, rawURL)
	if err != nil {
		return nil, err
	}
	return hls.ParseMasterPlaylist(body, rawURL)
}

func fetchMediaPlaylist(ctx context.Context, hc *http.Client, rawURL string) (hls.EncryptedMediaPlaylist, error) {
	body, err := fetchPlaylistText(ctx, hc, rawURL)
	if err != nil {
		return hls.EncryptedMediaPlaylist{}, err
	}
	return hls.ParseEncryptedMediaPlaylist(body, rawURL)
}

func fetchPlaylistText(ctx context.Context, hc *http.Client, rawURL string) (string, error) {
	if hc == nil {
		hc = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	// Omit browser User-Agent so Apple retains 4K SL3000/L1 variants in the master playlist.
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("playlist HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func localOKDetail(kind Kind) string {
	if kind == KindPlayReady {
		return "Microsoft root chain verified"
	}
	return "WVD v2 key pair verified"
}

func shortProbeError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 140 {
		msg = msg[:140] + "…"
	}
	return msg
}

// AcquireContentKey exchanges a license for a single HLS DRM key using device.
func AcquireContentKey(ctx context.Context, live LiveProvider, adamID string, pl hls.EncryptedMediaPlaylist, dev LoadedDevice) ([]byte, error) {
	if live == nil {
		return nil, errors.New("drm: live license provider unavailable")
	}
	switch dev.Credential.Kind {
	case KindPlayReady:
		if dev.PlayReady == nil {
			return nil, errors.New("drm: PlayReady device not loaded")
		}
		key, ok := pl.KeyFor(hls.PlayReadyKeyFormat)
		if !ok || len(key.InitData) == 0 {
			return nil, errors.New("drm: stream has no PlayReady key")
		}
		sess, err := dev.PlayReady.NewSessionFromInitData(key.InitData)
		if err != nil {
			return nil, err
		}
		licRaw, err := live.AcquireDRMLicense(ctx, adamID, ampapi.KeySystemPlayReady, key.URI, sess.Challenge)
		if err != nil {
			return nil, err
		}
		keys, err := sess.Keys(licRaw)
		if err != nil {
			return nil, err
		}
		if len(keys) == 0 || len(keys[0].Key) == 0 {
			return nil, errors.New("drm: PlayReady license contained no content key")
		}
		return keys[0].Key, nil
	case KindWidevine:
		if dev.Widevine == nil {
			return nil, errors.New("drm: Widevine device not loaded")
		}
		key, ok := pl.KeyFor(hls.WidevineKeyFormat)
		if !ok || len(key.InitData) == 0 {
			return nil, errors.New("drm: stream has no Widevine key")
		}
		sess, err := dev.Widevine.NewSessionFromPSSH(key.InitData)
		if err != nil {
			return nil, err
		}
		licRaw, err := live.AcquireDRMLicense(ctx, adamID, ampapi.KeySystemWidevine, key.URI, sess.Challenge)
		if err != nil {
			return nil, err
		}
		keys, err := sess.ContentKeys(licRaw)
		if err != nil {
			return nil, err
		}
		return keys[0].Key, nil
	default:
		return nil, fmt.Errorf("drm: unsupported credential kind %q", dev.Credential.Kind)
	}
}

// ParseLoadedDevice parses raw .prd or .wvd bytes into a live device.
func ParseLoadedDevice(meta Credential, raw []byte) (LoadedDevice, error) {
	switch meta.Kind {
	case KindPlayReady:
		dev, err := playready.ParsePRD(raw)
		if err != nil {
			return LoadedDevice{}, err
		}
		return LoadedDevice{Credential: meta, PlayReady: dev}, nil
	case KindWidevine:
		dev, err := widevine.ParseWVD(raw)
		if err != nil {
			return LoadedDevice{}, err
		}
		return LoadedDevice{Credential: meta, Widevine: dev}, nil
	default:
		return LoadedDevice{}, ErrUnsupported
	}
}
