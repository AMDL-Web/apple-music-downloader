package drm

import (
	"errors"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playready"
	"github.com/SyngUp/amcore-hiro-go/widevine"
)

const (
	// MaxCredentials caps how many DRM device credentials a single AMDL
	// instance can retain in its prioritized pool.
	MaxCredentials = 10

	// MaxFileBytes bounds a single uploaded .prd or .wvd credential blob.
	MaxFileBytes = 256 << 10
)

// Kind identifies the DRM protocol of an imported device credential.
type Kind string

const (
	KindPlayReady Kind = "playready"
	KindWidevine  Kind = "widevine"
)

func (k Kind) KeyFormat() string {
	switch k {
	case KindPlayReady:
		return hls.PlayReadyKeyFormat
	case KindWidevine:
		return hls.WidevineKeyFormat
	default:
		return ""
	}
}

func (k Kind) KeySystem() string {
	switch k {
	case KindPlayReady:
		return ampapi.KeySystemPlayReady
	case KindWidevine:
		return ampapi.KeySystemWidevine
	default:
		return ""
	}
}

// Status describes the latest validation state of a credential.
type Status string

const (
	// StatusLocalOK means the credential passed offline structural, key-pair,
	// and (for PlayReady) Microsoft root BCERT chain verification, and has not
	// yet been probed online against Apple Music.
	StatusLocalOK Status = "local_ok"
	// StatusVerified means a live read-only Apple Music license exchange
	// succeeded and decrypted content keys.
	StatusVerified Status = "verified"
	// StatusRejected means Apple Music explicitly refused license issuance
	// (for example a revoked L1 device returning -42191).
	StatusRejected Status = "rejected"
	// StatusError means the last live probe failed due to a transient network
	// or account issue rather than an explicit DRM rejection.
	StatusError Status = "error"
)

const (
	Quality2160p = "2160p"
	Quality1080p = "1080p"
)

var (
	ErrNotFound     = errors.New("drm: credential not found")
	ErrUnsupported  = errors.New("drm: unsupported credential file (expected PlayReady .prd v2/v3 or Widevine .wvd v2)")
	ErrInvalid      = errors.New("drm: invalid credential")
	ErrTooLarge     = errors.New("drm: credential exceeds 256 KiB limit")
	ErrLimitReached = errors.New("drm: maximum of 10 credentials reached")
	ErrDuplicate    = errors.New("drm: credential already exists in pool")
)

// Credential holds sanitized metadata and validation status for one imported
// PlayReady (.prd) or Widevine (.wvd) device credential. Private key material
// is never stored in this struct or returned over any API.
type Credential struct {
	ID              string `json:"id"`
	Kind            Kind   `json:"kind"`
	Enabled         bool   `json:"enabled"`
	Name            string `json:"name"`
	FileName        string `json:"file_name,omitempty"`
	SecurityLevel   string `json:"security_level"`
	SystemID        uint32 `json:"system_id,omitempty"`
	Manufacturer    string `json:"manufacturer,omitempty"`
	ModelName       string `json:"model_name,omitempty"`
	ProviderID      string `json:"provider_id,omitempty"`
	CertChainDepth  int    `json:"cert_chain_depth,omitempty"`
	ChainVerified   bool   `json:"chain_verified,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	Fingerprint     string `json:"fingerprint"`
	Status          Status `json:"status"`
	MaxQuality      string `json:"max_quality,omitempty"`
	VerifiedAt      string `json:"verified_at,omitempty"`
	VerifyLatencyMS int64  `json:"verify_latency_ms,omitempty"`
	VerifyDetail    string `json:"verify_detail,omitempty"`
	VerifyError     string `json:"verify_error,omitempty"`
	VerifyErrorCode string `json:"verify_error_code,omitempty"`
	ImportedAt      string `json:"imported_at"`
	// VerifyIncomplete means the latest attempt found no suitable catalog
	// sample. Status and MaxQuality retain the last conclusive assessment.
	VerifyIncomplete bool `json:"verify_incomplete,omitempty"`
}

// EffectiveUsable reports whether this credential is enabled and not explicitly
// rejected by Apple Music.
func (c Credential) EffectiveUsable() bool {
	return c.Enabled && c.Status != StatusRejected
}

// Capabilities summarizes what high-quality MV controls are unlocked by the
// currently enabled, non-rejected credentials in the pool.
type Capabilities struct {
	HasPlayReady   bool `json:"-"`
	HasWidevine    bool `json:"-"`
	HasEnabled     bool `json:"has_enabled"`
	Can4K          bool `json:"can_4k"`
	CanPlayReady4K bool `json:"can_playready_4k"`
	CanWidevine4K  bool `json:"can_widevine_4k"`
	EnabledCount   int  `json:"enabled_count"`
	TotalCount     int  `json:"total_count"`
}

// Snapshot is the ordered credential pool returned by GET /api/v1/drm/credentials.
type Snapshot struct {
	MaxCredentials int          `json:"max_credentials"`
	Credentials    []Credential `json:"credentials"`
	Capabilities   Capabilities `json:"capabilities"`
}

// LoadedDevice pairs a credential's metadata with its parsed in-memory
// PlayReady or Widevine device for use by the download pipeline.
type LoadedDevice struct {
	Credential Credential
	PlayReady  *playready.Device
	Widevine   *widevine.Device
}

// ComputeCapabilities derives unlocked MV capabilities from credentials.
func ComputeCapabilities(creds []Credential) Capabilities {
	caps := Capabilities{TotalCount: len(creds)}
	for _, c := range creds {
		if !c.Enabled {
			continue
		}
		caps.EnabledCount++
		if c.Status == StatusRejected {
			continue
		}
		caps.HasEnabled = true
		caps.HasPlayReady = caps.HasPlayReady || c.Kind == KindPlayReady
		caps.HasWidevine = caps.HasWidevine || c.Kind == KindWidevine
		if c.MaxQuality == Quality2160p {
			caps.Can4K = true
			if c.Kind == KindPlayReady {
				caps.CanPlayReady4K = true
			} else if c.Kind == KindWidevine {
				caps.CanWidevine4K = true
			}
		}
	}
	return caps
}
