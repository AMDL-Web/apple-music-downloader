package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"amdl/internal/appleurl"
	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	// HLS playlists are text metadata, never media payloads. This is generous
	// for even very large variant/segment lists while bounding a bad upstream.
	maxPlaylistBytes int64 = 16 << 20
	// AAC-LC holds the encrypted track in memory before MP4 processing.
	// Bound both advertised and streamed sizes so a forged
	// Content-Length or endless response cannot exhaust the process. 512 MiB
	// still covers multi-hour AAC.
	maxInMemoryMediaBytes int64 = cdnhttp.DefaultMaxMemoryDownloadBytes

	// playlistRequestTimeout bounds one playlist or manifest request, body
	// included. Playlists are small, so a request still running after this is
	// stuck rather than slow.
	playlistRequestTimeout = 30 * time.Second
	// mediaStallTimeout ends an encrypted media transfer when no body byte has
	// arrived for this long. Media transfers have no whole-request deadline: a
	// 24-bit/192 kHz track is several hundred MB, and a slow but steady link must
	// be allowed to finish it. Waiting for the response itself is bounded by the
	// transport timeouts in newHTTPClient.
	mediaStallTimeout = cdnhttp.DefaultStallTimeout

	transportDialTimeout           = 30 * time.Second
	transportTLSHandshakeTimeout   = 15 * time.Second
	transportResponseHeaderTimeout = 30 * time.Second

	// transferBufferBytes sizes the body read chunk and checkpoint write buffer
	// so high-throughput media transfers avoid per-32 KiB syscall churn.
	transferBufferBytes = 256 << 10
	// maxDrainResponseBytes caps how much of an unread non-2xx response body is
	// drained before closing so HTTP/1.1 keep-alive connections can be reused
	// without spending unbounded time on a large error body.
	maxDrainResponseBytes int64 = 64 << 10

	// checkpointSyncBytes is how many bytes a checkpoint download appends between
	// fsyncs.
	checkpointSyncBytes int64 = cdnhttp.DefaultCheckpointSyncBytes
)

// playlistCooldownError preserves a Retry-After hint from a non-429/non-5xx
// CDN manifest response (such as a stale signed URL returning 403 with
// Retry-After) without misclassifying it as an AMP API user-token rejection or
// a non-retryable client error.
type playlistCooldownError struct {
	statusCode int
	retryAfter time.Duration
}

func (e playlistCooldownError) Error() string {
	return fmt.Sprintf("download playlist failed: %d %s", e.statusCode, http.StatusText(e.statusCode))
}

func (e playlistCooldownError) RetryDelay() time.Duration { return e.retryAfter }

// errTransferStalled is the cause of a media request cancelled because its
// body stopped arriving for longer than the stall timeout.
var errTransferStalled = cdnhttp.ErrTransferStalled

// ErrUnsafeMediaURL reports that a manifest, segment, asset, or redirect URL
// failed scheme, host, private-IP, or redirect safety validation.
var ErrUnsafeMediaURL = errors.New("media: unsafe media URL")

const (
	maxMediaRedirects = appleurl.DefaultMaxRedirects
)

func withAllowLoopbackMedia(ctx context.Context) context.Context {
	return appleurl.WithAllowLoopback(ctx)
}

func allowsLoopbackMedia(ctx context.Context) bool {
	return appleurl.AllowsLoopback(ctx)
}

func mediaURLPolicy(requireAppleHost bool) appleurl.Policy {
	return appleurl.Policy{
		AllowedSuffixes:   appleurl.MediaHostSuffixes,
		MaxRedirects:      maxMediaRedirects,
		ErrUnsafe:         ErrUnsafeMediaURL,
		RequireAppleHost:  requireAppleHost,
		AllowLoopbackFunc: appleurl.AllowsLoopback,
	}
}

var defaultGuardedMediaClient = sync.OnceValue(newHTTPClient)

func checkMediaRedirect(requireAppleHost bool) func(req *http.Request, via []*http.Request) error {
	return mediaURLPolicy(requireAppleHost).CheckRedirect
}

func isGuardedMediaClient(client *http.Client) bool {
	if appleurl.IsGuardedClient(client) {
		return true
	}
	_, ok := client.Transport.(*mediaTransport)
	return ok
}

func validateMediaURLForClientWithLoopback(rawURL string, client *http.Client, allowLoopback bool) error {
	_, err := mediaURLPolicy(isGuardedMediaClient(client)).ValidateURL(rawURL, allowLoopback)
	return err
}

func guardMediaClient(client *http.Client) (*http.Client, bool) {
	if client == nil || client == http.DefaultClient {
		return defaultGuardedMediaClient(), true
	}
	requireAppleHost := isGuardedMediaClient(client)
	check := checkMediaRedirect(requireAppleHost)
	orig := client.CheckRedirect
	cp := *client
	if orig == nil {
		cp.CheckRedirect = check
	} else {
		cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if err := check(req, via); err != nil {
				return err
			}
			return orig(req, via)
		}
	}
	return &cp, requireAppleHost
}

func precheckMediaRequestURL(ctx context.Context, uri string, requireAppleHost bool) (string, error) {
	parsed, err := mediaURLPolicy(requireAppleHost).ValidateURL(uri, allowsLoopbackMedia(ctx))
	if err != nil {
		return "", err
	}
	return parsed.String(), nil
}

func newGuardedMediaTransport(maxParallel int, cdnIP func() string) *mediaTransport {
	return newMediaTransport(maxParallel, cdnIP)
}

// newHTTPClient returns the client for Apple's media CDN with default pool sizing.
func newHTTPClient() *http.Client {
	return newHTTPClientFor(16, nil)
}

// newHTTPClientFor returns the HTTP/1.1 keep-alive client for Apple's media
// CDN, sizing the idle connection pool for maxParallel concurrent downloads and
// deprioritizing edge IPs that drop or stall transfers (or pinning Apple's
// media CDN hostnames to cdnIP when configured). It has no
// Client.Timeout, which would also bound reading the body: connecting, the TLS
// handshake and waiting for response headers are bounded by the transport, a
// stalled body by mediaStallTimeout, and playlist requests by
// playlistRequestTimeout (see downloadText).
func newHTTPClientFor(maxParallel int, cdnIP func() string) *http.Client {
	return &http.Client{
		Transport:     newGuardedMediaTransport(maxParallel, cdnIP),
		CheckRedirect: checkMediaRedirect(true),
	}
}

func drainResponseBody(body io.Reader) {
	if body == nil {
		return
	}
	_, _ = io.CopyN(io.Discard, body, maxDrainResponseBytes)
}

// downloadText fetches a playlist or manifest. The whole request, body
// included, is bounded by playlistRequestTimeout on a copy of client, so the
// clock starts only once the request gate has admitted the request.
// Idempotent GETs that fail with a transient edge EOF (e.g. a peer closing a
// reused keep-alive connection) are retried once so mediaTransport can dial a
// fresh connection or rotate to another healthy edge IP.
func downloadText(ctx context.Context, client *http.Client, uri string, gates ...*limits.RequestGate) (string, error) {
	safeClient, requireAppleHost := guardMediaClient(client)
	cleanURI, err := precheckMediaRequestURL(ctx, uri, requireAppleHost)
	if err != nil {
		return "", err
	}
	bounded := *safeClient
	if bounded.Timeout <= 0 || bounded.Timeout > playlistRequestTimeout {
		bounded.Timeout = playlistRequestTimeout
	}
	for attempt := range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleanURI, nil)
		if err != nil {
			return "", err
		}
		var resp *http.Response
		if len(gates) > 0 && gates[0] != nil {
			resp, err = gates[0].DoWith429Retry(ctx, &bounded, req, false, limits.DefaultRetryDelay)
		} else {
			resp, err = bounded.Do(req)
		}
		if err != nil {
			if attempt == 0 && ctx.Err() == nil && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
				continue
			}
			return "", err
		}
		if resp.StatusCode >= 300 {
			drainResponseBody(resp.Body)
			_ = resp.Body.Close()
			// Preserve the gate's cooldown across source selection and host
			// retries. Only 429 and 5xx carry AMP/CDN cooldown semantics on
			// ampapi.RequestError; a 401/403 CDN response (e.g. stale signed
			// URL) must never surface as UserTokenRejected or NonRetryable.
			if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.Header.Get("Retry-After") != "") {
				return "", ampapi.RequestError{StatusCode: resp.StatusCode, RetryAfter: limits.DefaultRetryDelay(resp.Header)}
			}
			if resp.Header.Get("Retry-After") != "" {
				return "", playlistCooldownError{statusCode: resp.StatusCode, retryAfter: limits.DefaultRetryDelay(resp.Header)}
			}
			return "", fmt.Errorf("download playlist failed: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		}
		raw, readErr := readAllLimited(resp.Body, maxPlaylistBytes)
		_ = resp.Body.Close()
		if readErr != nil {
			if attempt == 0 && ctx.Err() == nil && (errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF)) {
				continue
			}
			return "", readErr
		}
		return string(raw), nil
	}
	return "", io.ErrUnexpectedEOF
}

func readAllLimited(r io.Reader, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("response exceeded limit of %d bytes", limit)
	}
	return raw, nil
}

// transferProgress is told how many bytes of a download are held and how many
// the response announced; total is 0 while the size is unknown.
type transferProgress func(done, total int64)

// downloadBytes fetches uri into memory in one request, without an internal
// reconnect. AAC-LC uses this path and leaves retry/backoff to its caller.
func downloadBytes(ctx context.Context, client *http.Client, uri string, onProgress transferProgress) ([]byte, error) {
	return downloadToMemory(ctx, client, uri, mediaStallTimeout, onProgress)
}

func downloadToMemory(ctx context.Context, client *http.Client, uri string, stall time.Duration, onProgress transferProgress) ([]byte, error) {
	safeClient, requireAppleHost := guardMediaClient(client)
	cleanURI, err := precheckMediaRequestURL(ctx, uri, requireAppleHost)
	if err != nil {
		return nil, err
	}
	stallOpt := stall
	if stallOpt <= 0 {
		stallOpt = -1
	}
	dl := cdnhttp.NewSegmentedDownloader(cdnhttp.SegmentedOptions{
		Client:       safeClient,
		PerTrack:     1,
		StallTimeout: stallOpt,
	})
	return dl.DownloadToMemory(ctx, cleanURI, maxInMemoryMediaBytes, cdnhttp.ProgressFunc(onProgress))
}

// downloadToFile streams uri into a stable checkpoint under dir, delegating
// resumable Range/If-Range transfer and adaptive segmentation to
// amcore-hiro-go/cdnhttp.SegmentedDownloader.
func downloadToFile(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, onProgress transferProgress) (string, error) {
	return downloadToCheckpointWithSegments(ctx, client, uri, dir, owner, resumeKey, mediaStallTimeout, defaultSegmentConfig(nil), onProgress)
}

func downloadToCheckpoint(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, onProgress transferProgress) (string, error) {
	return downloadToCheckpointWithSegments(ctx, client, uri, dir, owner, resumeKey, stall, defaultSegmentConfig(nil), onProgress)
}

// checkpointStreamHook is called by downloadToCheckpointWithOverlap once the
// response headers have been validated and the checkpoint file is open, before
// the first body byte is written. Returning a non-nil live session attaches
// live overlapped decryption to the checkpoint as bytes flush to disk.
type checkpointStreamHook func(stream *checkpointStream) *liveDecryptSession

func downloadToCheckpointWithSegments(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress) (string, error) {
	path, _, err := downloadToCheckpointWithOverlap(ctx, client, uri, dir, owner, resumeKey, stall, segments, onProgress, nil)
	return path, err
}

func downloadToCheckpointWithOverlap(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress, onStreamReady checkpointStreamHook) (string, *liveDecryptSession, error) {
	path, live, _, err := downloadToCheckpointWithStats(ctx, client, uri, dir, owner, resumeKey, stall, segments, onProgress, onStreamReady)
	return path, live, err
}

func downloadToCheckpointWithStats(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress, onStreamReady checkpointStreamHook) (string, *liveDecryptSession, cdnhttp.DownloadResult, error) {
	safeClient, requireAppleHost := guardMediaClient(client)
	cleanURI, err := precheckMediaRequestURL(ctx, uri, requireAppleHost)
	if err != nil {
		return "", nil, cdnhttp.DownloadResult{}, err
	}
	path, metadataPath := resumableDownloadPaths(dir, owner, resumeKey)
	dl := cdnhttp.NewSegmentedDownloader(segments.toSegmentedOptions(safeClient, stall))

	var res cdnhttp.DownloadResult
	if segments != nil {
		if gate := segments.pool.controller(); gate != nil {
			gate.begin()
			defer func() {
				retries := res.ChunkRetries
				stalled := errors.Is(err, errTransferStalled)
				if ctx.Err() != nil {
					retries = 0
					stalled = false
				}
				gate.end(retries, stalled)
			}()
			onProgress = gate.progress(onProgress)
		}
	}

	var currentLive *liveDecryptSession
	dlOpts := cdnhttp.DownloadOptions{
		MetaPath:   metadataPath,
		OnProgress: cdnhttp.ProgressFunc(onProgress),
	}
	if onStreamReady != nil {
		dlOpts.OnStreamReady = func(stream *cdnhttp.CheckpointStream) {
			if currentLive != nil {
				currentLive.abort()
				currentLive = nil
			}
			if total := stream.TotalBytes(); total > 0 && total < minLiveDecryptBytes {
				return
			}
			currentLive = onStreamReady(stream)
		}
	}

	res, err = dl.DownloadToFile(ctx, cleanURI, path, dlOpts)
	if err != nil {
		if currentLive != nil {
			currentLive.abort()
		}
		return "", nil, res, err
	}
	if currentLive != nil {
		currentLive.notifyDownloadDone()
	}
	return path, currentLive, res, nil
}
