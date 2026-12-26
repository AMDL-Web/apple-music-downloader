// Package alacrepair implements a vendor-neutral v2 challenge-response HTTP
// client for bit-exact lossless ALAC escape-frame repair, enforcing SSRF
// protections on the network layer and four zero-trust local verification gates
// before any audio byte is modified.
package alacrepair

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"amdl/internal/buildinfo"
	"amdl/internal/config"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

const (
	// ProtocolVersion is the wire protocol version negotiated with remote v2
	// ALAC exact-repair endpoints.
	ProtocolVersion = "v2"

	// MaxResponseBytes caps any JSON response read from an external repair server.
	MaxResponseBytes = 64 << 10 // 64 KiB

	defaultTimeout = 30 * time.Second
	repairProduct  = "amdl-alac-repair/" + ProtocolVersion
)

func repairUserAgent() string {
	return buildinfo.UserAgent(repairProduct)
}

// Sentinel errors returned by Client operations.
var (
	ErrUnauthorized     = errors.New("alacrepair: unauthorized")
	ErrProtocolMismatch = errors.New("alacrepair: remote endpoint does not speak protocol v2")
	ErrResponseTooLarge = errors.New("alacrepair: response exceeded 64 KiB limit")
	ErrMissingISRC      = errors.New("alacrepair: track has no valid ISRC")
	ErrUnsafeRedirect   = errors.New("alacrepair: redirects are not permitted")
	ErrSSRFBlocked      = errors.New("alacrepair: blocked connection to non-public IP address")
)

// TrackMetadata carries optional standard track metadata alongside the binary
// challenge so external services can locate the matching reference master.
type TrackMetadata struct {
	ISRC        string
	UPC         string
	Title       string
	Artist      string
	Album       string
	AlbumArtist string
	TrackNumber int
	DiscNumber  int
}

// Config configures one Client instance.
type Config struct {
	Endpoint string
	Token    string
	Timeout  time.Duration
	// HTTPClient optionally overrides the underlying HTTP client (primarily for tests).
	HTTPClient *http.Client
	// SkipURLValidation bypasses public-HTTPS URL validation (for local httptest servers only).
	SkipURLValidation bool
}

// ProbeResult reports the outcome of GET <endpoint>/v2/health.
type ProbeResult struct {
	LatencyMS       int64
	ProtocolVersion string
	Status          string
}

// RepairOutcome describes the result of one remote v2 repair request.
type RepairOutcome struct {
	Status             string // "matched", "not_found", "master_mismatch", "unsupported", "clean", "missing_isrc"
	RequestID          string
	Reason             string
	EndpointHost       string
	RepairedFrames     int
	UnsupportedFrames  int
	Partial            bool
	ModifiedBytes      int
	ClearedBroken      bool
	WroteRepaired      bool
	FrameIndices1Based []int
	SamplesPerFrame    uint32
	Channels           int
	Patches            []ammp4.ALACSamplePatch
	Nonce              []byte
}

// HasUnrepairedChallengeEvidence reports whether ch carries unrepairable or
// unverified ALAC damage evidence (unsupported escape-frame geometry, a
// truncated AlacBroken tag, or a remaining embedded AlacBroken tag) that must
// never be classified as "clean".
func HasUnrepairedChallengeEvidence(ch *ammp4.ALACTrackChallenge) bool {
	_, ok := unsupportedChallengeReason(ch)
	return ok
}

func unsupportedChallengeReason(ch *ammp4.ALACTrackChallenge) (string, bool) {
	if ch == nil {
		return "", false
	}
	if len(ch.UnsupportedFrames) > 0 {
		return fmt.Sprintf("%d damaged ALAC escape frame(s) have unsupported corruption geometry", len(ch.UnsupportedFrames)), true
	}
	if ch.AlacBrokenTruncated {
		return "embedded AlacBroken tag is truncated and cannot be fully verified", true
	}
	if strings.TrimSpace(ch.AlacBrokenTag) != "" {
		return "embedded AlacBroken tag contains unverified or unsupported damage", true
	}
	return "", false
}

func partialRepairReason(ch *ammp4.ALACTrackChallenge) string {
	if ch == nil {
		return "partial repair: remaining damaged frames could not be verified"
	}
	if len(ch.UnsupportedFrames) > 0 {
		return fmt.Sprintf("partial repair: %d damaged ALAC escape frame(s) have unsupported corruption geometry", len(ch.UnsupportedFrames))
	}
	if ch.AlacBrokenTruncated {
		return "partial repair: embedded AlacBroken tag is truncated and cannot be fully verified"
	}
	return "partial repair: not all damaged ALAC frames were covered"
}

// Client talks to a remote v2 ALAC exact-repair service.
type Client struct {
	endpoint   string
	token      string
	timeout    time.Duration
	httpClient *http.Client
}

// NewClient constructs a validated v2 ALAC repair client.
func NewClient(cfg Config) (*Client, error) {
	ep := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if ep == "" {
		return nil, errors.New("alacrepair: endpoint URL is required")
	}
	if !cfg.SkipURLValidation {
		if err := config.ValidateALACRepairRemoteURL(ep); err != nil {
			return nil, err
		}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = newSecureHTTPClient(timeout)
	}
	return &Client{
		endpoint:   ep,
		token:      strings.TrimSpace(cfg.Token),
		timeout:    timeout,
		httpClient: hc,
	}, nil
}

// Probe queries GET <endpoint>/v2/health to verify reachability, token auth,
// and protocol_version == "v2".
func (c *Client) Probe(ctx context.Context) (ProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"/v2/health", nil)
	if err != nil {
		return ProbeResult{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", repairUserAgent())
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ProbeResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	latency := time.Since(start).Milliseconds()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ProbeResult{LatencyMS: latency}, fmt.Errorf("%w (HTTP %d)", ErrUnauthorized, resp.StatusCode)
	}
	body, err := readBoundedBody(resp.Body, MaxResponseBytes)
	if err != nil {
		return ProbeResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ProbeResult{LatencyMS: latency}, fmt.Errorf("alacrepair: health check returned HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		ProtocolVersion string `json:"protocol_version"`
		Status          string `json:"status"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ProbeResult{LatencyMS: latency}, fmt.Errorf("alacrepair: decode health response: %w", err)
	}
	if parsed.ProtocolVersion != ProtocolVersion {
		return ProbeResult{LatencyMS: latency, ProtocolVersion: parsed.ProtocolVersion}, fmt.Errorf("%w (got %q)", ErrProtocolMismatch, parsed.ProtocolVersion)
	}
	if parsed.Status != "" && parsed.Status != "ok" {
		return ProbeResult{LatencyMS: latency, ProtocolVersion: parsed.ProtocolVersion, Status: parsed.Status}, fmt.Errorf("alacrepair: service status %q", parsed.Status)
	}
	return ProbeResult{
		LatencyMS:       latency,
		ProtocolVersion: parsed.ProtocolVersion,
		Status:          parsed.Status,
	}, nil
}

type wireRepairRequest struct {
	ProtocolVersion string             `json:"protocol_version"`
	ChallengeNonce  string             `json:"challenge_nonce"`
	Track           wireTrackInfo      `json:"track"`
	Frames          []wireFrameRequest `json:"frames"`
}

type wireTrackInfo struct {
	ISRC         string `json:"isrc"`
	UPC          string `json:"upc,omitempty"`
	Title        string `json:"title,omitempty"`
	Artist       string `json:"artist,omitempty"`
	Album        string `json:"album,omitempty"`
	AlbumArtist  string `json:"album_artist,omitempty"`
	TrackNumber  int    `json:"track_number,omitempty"`
	DiscNumber   int    `json:"disc_number,omitempty"`
	DurationMS   int64  `json:"duration_ms"`
	BitDepth     int    `json:"bit_depth"`
	SampleRate   uint32 `json:"sample_rate"`
	Channels     int    `json:"channels"`
	TotalSamples int64  `json:"total_samples"`
	Concealed    bool   `json:"concealed,omitempty"`
}

type wireFrameRequest struct {
	Pkt0           int    `json:"pkt0"`
	TargetSample   int64  `json:"target_sample"`
	FrameSamples   int    `json:"frame_samples"`
	OrigL          int32  `json:"orig_l"`
	OrigR          int32  `json:"orig_r"`
	AnchorOffset   int    `json:"anchor_offset"`
	AnchorLen      int    `json:"anchor_len"`
	AnchorPCMB64   string `json:"anchor_pcm_b64"`
	CtxLeft        int    `json:"ctx_left"`
	CtxRight       int    `json:"ctx_right"`
	CtxExcludedRel []int  `json:"ctx_excluded_rel"`
}

type wireRepairResponse struct {
	ProtocolVersion string            `json:"protocol_version"`
	RequestID       string            `json:"request_id"`
	Status          string            `json:"status"`
	Reason          string            `json:"reason,omitempty"`
	Error           string            `json:"error,omitempty"`
	Patches         []wireSamplePatch `json:"patches,omitempty"`
}

type wireSamplePatch struct {
	Pkt0         int    `json:"pkt0"`
	TargetSample int64  `json:"target_sample"`
	L            int32  `json:"l"`
	R            int32  `json:"r"`
	ProofSHA256  string `json:"proof_sha256"`
}

// RequestPatches submits a v2 challenge for ch + meta, verifies all returned
// patches against all four zero-trust local verification gates, and returns
// the verified patches and nonce ready for in-place application.
func (c *Client) RequestPatches(ctx context.Context, ch *ammp4.ALACTrackChallenge, meta TrackMetadata) (RepairOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ch == nil {
		return RepairOutcome{Status: "clean"}, nil
	}
	if !ch.HasDamage() {
		if reason, unsupported := unsupportedChallengeReason(ch); unsupported {
			return RepairOutcome{
				Status:            "unsupported",
				Reason:            reason,
				UnsupportedFrames: len(ch.UnsupportedFrames),
			}, nil
		}
		return RepairOutcome{Status: "clean"}, nil
	}
	merged := mergeMetadata(ch.Tags, meta)
	isrc, ok := NormalizeISRC(merged.ISRC)
	if !ok {
		return RepairOutcome{Status: "missing_isrc"}, ErrMissingISRC
	}

	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return RepairOutcome{}, fmt.Errorf("alacrepair: generate challenge nonce: %w", err)
	}

	frames := make([]wireFrameRequest, 0, len(ch.Frames))
	for i := range ch.Frames {
		fc := &ch.Frames[i]
		excl := fc.CtxExcludedRel
		if len(excl) == 0 {
			excl = []int{0}
		}
		frames = append(frames, wireFrameRequest{
			Pkt0:           fc.Pkt0,
			TargetSample:   fc.TargetSample,
			FrameSamples:   fc.FrameSamples,
			OrigL:          fc.OrigL,
			OrigR:          fc.OrigR,
			AnchorOffset:   fc.AnchorOffset,
			AnchorLen:      fc.AnchorLen,
			AnchorPCMB64:   base64.StdEncoding.EncodeToString(fc.AnchorPCMLEBytes()),
			CtxLeft:        fc.CtxLeft,
			CtxRight:       fc.CtxRight,
			CtxExcludedRel: excl,
		})
	}

	reqPayload := wireRepairRequest{
		ProtocolVersion: ProtocolVersion,
		ChallengeNonce:  hex.EncodeToString(nonce),
		Track: wireTrackInfo{
			ISRC:         isrc,
			UPC:          merged.UPC,
			Title:        merged.Title,
			Artist:       merged.Artist,
			Album:        merged.Album,
			AlbumArtist:  merged.AlbumArtist,
			TrackNumber:  merged.TrackNumber,
			DiscNumber:   merged.DiscNumber,
			DurationMS:   ch.DurationMS,
			BitDepth:     int(ch.Params.SampleSize),
			SampleRate:   ch.Params.SampleRate,
			Channels:     int(ch.Params.Channels),
			TotalSamples: ch.TotalSamples,
			Concealed:    ch.Concealed,
		},
		Frames: frames,
	}

	rawReq, err := json.Marshal(reqPayload)
	if err != nil {
		return RepairOutcome{}, fmt.Errorf("alacrepair: encode request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.endpoint+"/v2/repair", bytes.NewReader(rawReq))
	if err != nil {
		return RepairOutcome{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", repairUserAgent())
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return RepairOutcome{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return RepairOutcome{}, fmt.Errorf("%w (HTTP %d)", ErrUnauthorized, resp.StatusCode)
	}
	body, err := readBoundedBody(resp.Body, MaxResponseBytes)
	if err != nil {
		return RepairOutcome{}, err
	}

	var parsed wireRepairResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return RepairOutcome{}, fmt.Errorf("alacrepair: remote returned HTTP %d", resp.StatusCode)
		}
		return RepairOutcome{}, fmt.Errorf("alacrepair: decode response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := firstNonEmpty(parsed.Error, parsed.Reason, parsed.Status)
		if msg != "" {
			return RepairOutcome{Status: parsed.Status, RequestID: parsed.RequestID, Reason: parsed.Reason},
				fmt.Errorf("alacrepair: remote HTTP %d: %s", resp.StatusCode, msg)
		}
		return RepairOutcome{Status: parsed.Status, RequestID: parsed.RequestID},
			fmt.Errorf("alacrepair: remote returned HTTP %d", resp.StatusCode)
	}
	if parsed.ProtocolVersion != ProtocolVersion {
		return RepairOutcome{RequestID: parsed.RequestID},
			fmt.Errorf("%w (got %q)", ErrProtocolMismatch, parsed.ProtocolVersion)
	}

	outcome := RepairOutcome{
		Status:       parsed.Status,
		RequestID:    parsed.RequestID,
		Reason:       firstNonEmpty(parsed.Reason, parsed.Error),
		EndpointHost: c.EndpointHost(),
	}
	if parsed.Status != "matched" {
		return outcome, nil
	}

	patches := make([]ammp4.ALACSamplePatch, 0, len(parsed.Patches))
	for _, wp := range parsed.Patches {
		patches = append(patches, ammp4.ALACSamplePatch{
			Pkt0:         wp.Pkt0,
			TargetSample: wp.TargetSample,
			L:            wp.L,
			R:            wp.R,
			ProofSHA256:  wp.ProofSHA256,
		})
	}
	if err := ch.VerifyPatches(nonce, patches); err != nil {
		return outcome, fmt.Errorf("alacrepair: local verification rejected remote patches: %w", err)
	}
	outcome.Patches = patches
	outcome.Nonce = nonce
	return outcome, nil
}

// RepairFile extracts a local-neighborhood ALAC challenge from path, requests
// verified v2 patches, and atomically applies them (optionally clearing
// AlacBroken and preserving mtime). If the file has no damaged escape frames
// or the service reports non-matched, the file is left untouched.
func (c *Client) RepairFile(
	ctx context.Context,
	path string,
	meta TrackMetadata,
	probeOpts ammp4.ALACDamageProbeOptions,
	applyOpts ammp4.ALACExactRepairOptions,
) (RepairOutcome, error) {
	ch, err := ammp4.ExtractALACTrackChallengeFile(ctx, path, probeOpts)
	if err != nil {
		return RepairOutcome{}, err
	}
	return c.RepairChallenge(ctx, path, ch, meta, applyOpts)
}

// RepairChallenge requests verified v2 patches for an already-extracted
// ALACTrackChallenge and atomically applies them to path. Unsupported or
// unverified damage (UnsupportedFrames, truncated or remaining AlacBroken
// evidence) is reported as Status="unsupported" rather than "clean", and
// partial repairs that do not cover all damaged frames (!ch.CanMarkAllRepaired)
// set Partial=true with Status="unsupported" so callers preserve persisted DB
// damage records.
func (c *Client) RepairChallenge(
	ctx context.Context,
	path string,
	ch *ammp4.ALACTrackChallenge,
	meta TrackMetadata,
	applyOpts ammp4.ALACExactRepairOptions,
) (RepairOutcome, error) {
	if ch == nil {
		return RepairOutcome{Status: "clean"}, nil
	}
	if !ch.HasDamage() {
		if reason, unsupported := unsupportedChallengeReason(ch); unsupported {
			return RepairOutcome{
				Status:            "unsupported",
				Reason:            reason,
				UnsupportedFrames: len(ch.UnsupportedFrames),
			}, nil
		}
		return RepairOutcome{Status: "clean"}, nil
	}
	outcome, err := c.RequestPatches(ctx, ch, meta)
	if err != nil || outcome.Status != "matched" {
		return outcome, err
	}
	if !ch.CanMarkAllRepaired() {
		applyOpts.SetAlacRepairedTag = ""
		applyOpts.ClearAlacBroken = false
	}
	if applyOpts.SetAlacRepairedTag == "auto" {
		applyOpts.SetAlacRepairedTag = FormatAlacRepairedTag(ch, c.EndpointHost(), time.Now().UTC())
	}
	res, err := ammp4.ApplyALACExactPatchesFile(ctx, path, ch, outcome.Nonce, outcome.Patches, applyOpts)
	if err != nil {
		return outcome, err
	}
	outcome.RepairedFrames = res.RepairedFrames
	outcome.UnsupportedFrames = len(ch.UnsupportedFrames)
	outcome.ModifiedBytes = res.ModifiedBytes
	outcome.ClearedBroken = res.ClearedAlacBroken
	outcome.WroteRepaired = res.WroteAlacRepaired
	outcome.SamplesPerFrame = ch.Params.MaxSamplesPerFrame
	outcome.Channels = int(ch.Params.Channels)
	if len(ch.Frames) > 0 {
		outcome.FrameIndices1Based = make([]int, 0, len(ch.Frames))
		for _, fr := range ch.Frames {
			outcome.FrameIndices1Based = append(outcome.FrameIndices1Based, fr.Pkt0+1)
		}
	}
	if !ch.CanMarkAllRepaired() {
		outcome.Partial = true
		outcome.Status = "unsupported"
		outcome.Reason = partialRepairReason(ch)
	}
	return outcome, nil
}

// EndpointHost returns the normalized host (lowercase hostname, preserving
// non-default ports) of the configured repair endpoint.
func (c *Client) EndpointHost() string {
	if c == nil {
		return ""
	}
	return EndpointHost(c.endpoint)
}

// EndpointHost extracts the normalized host (lowercase hostname, preserving
// non-default ports) from a remote repair endpoint URL for AlacRepaired tags.
// Returns "" when endpoint cannot be parsed or contains tag delimiter characters.
func EndpointHost(endpoint string) string {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || strings.ContainsAny(host, ";=\r\n \t") {
		return ""
	}
	port := u.Port()
	scheme := strings.ToLower(u.Scheme)
	if port != "" && !((scheme == "https" && port == "443") || (scheme == "http" && port == "80")) {
		return net.JoinHostPort(host, port)
	}
	return host
}

// FormatAlacRepairedTag formats the vendor-neutral AlacRepaired tag written
// when download.alac_repair_remote_mark == "repaired".
func FormatAlacRepairedTag(ch *ammp4.ALACTrackChallenge, via string, repairedAt time.Time) string {
	if ch == nil || len(ch.Frames) == 0 {
		return ""
	}
	spf := int64(ch.Params.MaxSamplesPerFrame)
	if spf <= 0 {
		spf = 4096
	}
	sr := int(ch.Params.SampleRate)
	limit := min(len(ch.Frames), 50)
	parts := make([]string, 0, limit)
	for _, fr := range ch.Frames[:limit] {
		if sr > 0 {
			sec := float64(int64(fr.Pkt0)*spf) / float64(sr)
			parts = append(parts, fmt.Sprintf("#%d@%.3f", fr.Pkt0, sec))
		} else {
			parts = append(parts, fmt.Sprintf("#%d", fr.Pkt0))
		}
	}
	framesStr := strings.Join(parts, ",")
	if len(ch.Frames) > limit {
		framesStr += ",…"
	}
	fields := []string{
		"result=repaired",
		fmt.Sprintf("repaired=%d", len(ch.Frames)),
		"frames=" + framesStr,
		"verified=proof_sha256",
	}
	if cleanVia := sanitizeTagToken(via); cleanVia != "" {
		fields = append(fields, "via="+cleanVia)
	}
	if !repairedAt.IsZero() {
		fields = append(fields, "at="+repairedAt.UTC().Format("2006-01-02T15:04:05Z"))
	}
	fields = append(fields, "by=amdl")
	return strings.Join(fields, "; ")
}

func sanitizeTagToken(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r := strings.NewReplacer(";", "", "=", "", "\r", "", "\n", "", " ", "", "\t", "")
	return strings.TrimSpace(r.Replace(s))
}

// NormalizeISRC validates and canonicalizes a 12-character ISRC (stripping
// dashes/spaces and uppercasing). Returns ("", false) when invalid.
func NormalizeISRC(raw string) (string, bool) {
	clean := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), "-", ""))
	if len(clean) != 12 {
		return "", false
	}
	for i := 0; i < 2; i++ {
		if clean[i] < 'A' || clean[i] > 'Z' {
			return "", false
		}
	}
	for i := 2; i < 5; i++ {
		c := clean[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return "", false
		}
	}
	for i := 5; i < 12; i++ {
		if clean[i] < '0' || clean[i] > '9' {
			return "", false
		}
	}
	return clean, true
}

func mergeMetadata(tags ammp4.TrackTags, override TrackMetadata) TrackMetadata {
	tagISRC := firstCustomTag(tags, "ISRC")
	tagUPC := firstCustomTag(tags, "UPC", "BARCODE")
	out := TrackMetadata{
		ISRC:        firstNonEmpty(override.ISRC, tagISRC),
		UPC:         firstNonEmpty(override.UPC, tagUPC),
		Title:       firstNonEmpty(override.Title, tags.Title),
		Artist:      firstNonEmpty(override.Artist, tags.Artist),
		Album:       firstNonEmpty(override.Album, tags.Album),
		AlbumArtist: firstNonEmpty(override.AlbumArtist, tags.AlbumArtist),
		TrackNumber: override.TrackNumber,
		DiscNumber:  override.DiscNumber,
	}
	if out.TrackNumber == 0 {
		out.TrackNumber = tags.TrackNumber
	}
	if out.DiscNumber == 0 {
		out.DiscNumber = tags.DiscNumber
	}
	return out
}

func firstCustomTag(tags ammp4.TrackTags, names ...string) string {
	for _, want := range names {
		for k, v := range tags.Custom {
			if strings.EqualFold(k, want) && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		for k, vals := range tags.MultiCustom {
			if strings.EqualFold(k, want) {
				for _, v := range vals {
					if strings.TrimSpace(v) != "" {
						return strings.TrimSpace(v)
					}
				}
			}
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrResponseTooLarge
	}
	return data, nil
}
