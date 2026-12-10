package media

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"amdl/internal/limits"
)

const (
	// HLS playlists are text metadata, never media payloads. This is generous
	// for even very large variant/segment lists while bounding a bad upstream.
	maxPlaylistBytes int64 = 16 << 20
	// AAC-LC holds the encrypted track in memory before MP4 processing.
	// Bound both advertised and streamed sizes so a forged
	// Content-Length or endless response cannot exhaust the process. 512 MiB
	// still covers multi-hour AAC.
	maxInMemoryMediaBytes int64 = 512 << 20

	// playlistRequestTimeout bounds one playlist or manifest request, body
	// included. Playlists are small, so a request still running after this is
	// stuck rather than slow.
	playlistRequestTimeout = 30 * time.Second
	// mediaStallTimeout ends an encrypted media transfer when no body byte has
	// arrived for this long. Media transfers have no whole-request deadline: a
	// 24-bit/192 kHz track is several hundred MB, and a slow but steady link must
	// be allowed to finish it. Waiting for the response itself is bounded by the
	// transport timeouts in newHTTPClient.
	mediaStallTimeout = 60 * time.Second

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
)

// errTransferStalled is the cause of a media request cancelled because its
// body stopped arriving for longer than the stall timeout.
var errTransferStalled = errors.New("transfer stalled")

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
	return &http.Client{Transport: newMediaTransport(maxParallel, cdnIP)}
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
	bounded := *client
	if bounded.Timeout <= 0 || bounded.Timeout > playlistRequestTimeout {
		bounded.Timeout = playlistRequestTimeout
	}
	for attempt := range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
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
			return "", fmt.Errorf("download %s failed: %s", uri, resp.Status)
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
//
// onProgress, if non-nil, is called periodically with the bytes held so far
// and the announced total, which is 0 when the size is unknown.
func downloadBytes(ctx context.Context, client *http.Client, uri string, onProgress transferProgress) ([]byte, error) {
	return downloadToMemory(ctx, client, uri, mediaStallTimeout, onProgress)
}

func downloadToMemory(ctx context.Context, client *http.Client, uri string, stall time.Duration, onProgress transferProgress) ([]byte, error) {
	sink := &memorySink{uri: uri}
	transfer := &rangeTransfer{
		client: client, uri: uri, stall: stall, sink: sink,
		maxTotal: maxInMemoryMediaBytes, onProgress: onProgress,
		beforeBody: func(meta resumeMetadata) error {
			sink.reserve(meta.Total)
			return nil
		},
	}
	err := transfer.attempt(ctx)
	var body *bodyError
	if errors.As(err, &body) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, body.err
	}
	if err != nil {
		return nil, err
	}
	return sink.buf.Bytes(), nil
}

// downloadToFile streams uri into a stable checkpoint under dir. resumeKey is
// the final output path, which is already protected by the downloader's output
// lock, so retries and a recovered job resolve to the same checkpoint without
// allowing two tracks to append concurrently. A failed transfer deliberately
// leaves both the partial media and its small metadata sidecar in place.
//
// When a checkpoint exists, the request uses Range and, when the server supplied
// one, If-Range. A server that ignores the range or reports a changed validator
// causes a safe full restart instead of mixing bytes from different objects.
// The caller must call cleanupResumableDownload after the encrypted media is no
// longer needed.
func downloadToFile(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, onProgress transferProgress) (string, error) {
	return downloadToCheckpointWithSegments(ctx, client, uri, dir, owner, resumeKey, mediaStallTimeout, defaultSegmentConfig(nil), onProgress)
}

func downloadToCheckpoint(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, onProgress transferProgress) (string, error) {
	return downloadToCheckpointWithSegments(ctx, client, uri, dir, owner, resumeKey, stall, defaultSegmentConfig(nil), onProgress)
}

// checkpointStreamHook is called by downloadToCheckpointWithOverlap once the
// response headers have been validated and the checkpoint file is open, before
// the first body byte is written. Returning a non-nil stream and live session
// attaches live overlapped decryption to the checkpoint as bytes flush to disk.
type checkpointStreamHook func(path string, initialPublished, total int64) (*checkpointStream, *liveDecryptSession)

func downloadToCheckpointWithSegments(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress) (string, error) {
	path, _, err := downloadToCheckpointWithOverlap(ctx, client, uri, dir, owner, resumeKey, stall, segments, onProgress, nil)
	return path, err
}

func downloadToCheckpointWithOverlap(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress, onStreamReady checkpointStreamHook) (string, *liveDecryptSession, error) {
	path, live, _, err := downloadToCheckpointWithStats(ctx, client, uri, dir, owner, resumeKey, stall, segments, onProgress, onStreamReady)
	return path, live, err
}

func downloadToCheckpointWithStats(ctx context.Context, client *http.Client, uri, dir, owner, resumeKey string, stall time.Duration, segments *segmentConfig, onProgress transferProgress, onStreamReady checkpointStreamHook) (string, *liveDecryptSession, int64, error) {
	path, metadataPath := resumableDownloadPaths(dir, owner, resumeKey)
	offset, metadata := loadResumeCheckpoint(path, metadataPath, uri)
	sink := &fileSink{path: path, n: offset, syncEvery: checkpointSyncBytes}
	defer sink.close()
	checkpoint := func(meta resumeMetadata, synced int64, complete bool) resumeMetadata {
		return resumeMetadata{
			Version: resumeMetadataVersion, SourceHash: sourceFingerprint(uri),
			ETag: meta.ETag, LastModified: meta.LastModified, Total: meta.Total, Complete: complete,
			Synced: synced,
		}
	}
	transfer := &rangeTransfer{
		client: client, uri: uri, stall: stall, sink: sink, meta: metadata,
		requireComplete: true, onProgress: onProgress, segments: segments,
		// Total is written before the body so progress survives interruption;
		// the complete marker only after the media has been synced and closed.
		// The bytes held at this point are the synced ones loadResumeCheckpoint
		// kept, or none.
		beforeBody: func(meta resumeMetadata) error {
			if err := sink.open(); err != nil {
				return err
			}
			if err := writeResumeMetadata(metadataPath, checkpoint(meta, sink.Len(), false)); err != nil {
				return err
			}
			if onStreamReady != nil && (meta.Total <= 0 || meta.Total >= minLiveDecryptBytes) {
				stream, live := onStreamReady(path, sink.Len(), meta.Total)
				sink.attachStream(stream, live)
			}
			return nil
		},
	}
	sink.onSynced = func(synced int64) {
		// A lost update only makes a later resume trust fewer bytes.
		_ = writeResumeMetadata(metadataPath, checkpoint(transfer.meta, synced, false))
	}
	// One restart is enough: it happens only when a stale or invalid Range
	// response says to discard the checkpoint and issue a clean GET.
	for restart := 0; restart < 2; restart++ {
		err := transfer.attempt(ctx)
		var rejected *resumeRejectedError
		if errors.As(err, &rejected) {
			sink.discard()
			transfer.meta = resumeMetadata{}
			continue
		}
		var segRejected *segmentRejectedError
		if errors.As(err, &segRejected) {
			sink.discard()
			transfer.meta = resumeMetadata{}
			if segRejected.disableSegmentation {
				transfer.segments = nil
			}
			continue
		}
		var live *liveDecryptSession
		if err == nil {
			// Clean completion writes the Complete:true metadata right after
			// close(), so skip the redundant Complete:false metadata write from
			// close()'s final sync callback. Flush buffered tail bytes and
			// signal EOF to any live decryptor BEFORE fsync + metadata write so
			// final fragment decryption and tail moov writing overlap with fsync.
			sink.onSynced = nil
			if flushErr := sink.flush(); flushErr != nil {
				sink.abortStream(flushErr)
				_ = sink.close()
				return "", nil, sink.written, flushErr
			}
			live = sink.finishStream()
		} else {
			sink.abortStream(unwrapBodyError(err))
		}
		closeErr := sink.close()
		if err != nil {
			return "", nil, sink.written, unwrapBodyError(err)
		}
		if closeErr != nil {
			live.abort()
			return "", nil, sink.written, closeErr
		}
		done := checkpoint(transfer.meta, sink.Len(), true)
		if done.Total <= 0 {
			done.Total = sink.Len()
		}
		if err := writeResumeMetadata(metadataPath, done); err != nil {
			live.abort()
			return "", nil, sink.written, err
		}
		return path, live, sink.written, nil
	}
	sink.abortStream(errStreamReset)
	return "", nil, sink.written, fmt.Errorf("download %s returned an invalid range response", uri)
}

// rangeSink holds the bytes of one transfer. Its length is the offset the next
// request resumes from.
type rangeSink interface {
	io.Writer
	Len() int64
	// Truncate discards everything held, so the next write is byte 0 again.
	Truncate() error
}

// rangeTransfer is the Range/If-Range resume state machine shared by the
// in-memory and checkpoint downloads. One attempt issues one request from the
// sink's current length and validates the answer against the object the held
// bytes came from, so bytes of two representations are never mixed. The
// callers decide what a rejected resume or an interrupted body means.
type rangeTransfer struct {
	client *http.Client
	uri    string
	// stall ends the request once no body byte has arrived for this long; zero
	// disables it.
	stall time.Duration
	sink  rangeSink
	// meta describes the object the sink's bytes belong to: its validators and
	// total size, plus the checkpoint's complete marker.
	meta resumeMetadata
	// maxTotal rejects a response that announces more bytes; zero is unbounded.
	maxTotal int64
	// requireComplete accepts a 416 for the held length only when meta says a
	// previous transfer completed (the on-disk checkpoint).
	requireComplete bool
	onProgress      transferProgress
	// segments enables adaptive single-track concurrent Range downloading when
	// non-nil and eligible (large remaining body, Accept-Ranges: bytes, strong
	// validator).
	segments *segmentConfig
	// beforeBody runs once the response headers are accepted, before the first
	// body byte is written.
	beforeBody func(resumeMetadata) error
}

// resumeRejectedError reports a resumed request whose answer cannot extend the
// held bytes. The checkpoint download discards its bytes and restarts; the
// in-memory download never resumes, so never sees one.
type resumeRejectedError struct{ message string }

func (e *resumeRejectedError) Error() string { return e.message }

// bodyError reports a response body that ended badly after the headers were
// accepted. resumable is false when the sink refused bytes, so asking for the
// rest cannot help.
type bodyError struct {
	err       error
	resumable bool
}

func (e *bodyError) Error() string { return e.err.Error() }
func (e *bodyError) Unwrap() error { return e.err }

func unwrapBodyError(err error) error {
	var body *bodyError
	if errors.As(err, &body) {
		return body.err
	}
	return err
}

func (t *rangeTransfer) progress(done, total int64) {
	if t.onProgress == nil {
		return
	}
	t.onProgress(done, max(total, 0))
}

func (t *rangeTransfer) attempt(ctx context.Context) error {
	offset := t.sink.Len()
	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, t.uri, nil)
	if err != nil {
		return err
	}
	var primaryPeerIP atomic.Pointer[string]
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				if ip := remoteAddrIP(info.Conn.RemoteAddr().String()); ip != "" {
					primaryPeerIP.Store(&ip)
				}
			}
		},
	}))
	req.Header.Set("Accept-Encoding", "identity")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if validator := resumeValidator(t.meta); validator != "" {
			req.Header.Set("If-Range", validator)
		}
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var total int64
	rangeStart, rangeEnd := int64(0), int64(-1)
	switch {
	case offset > 0 && resp.StatusCode == http.StatusPartialContent:
		start, end, parsedTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset || (resp.ContentLength >= 0 && resp.ContentLength != end-start+1) ||
			(t.meta.Total > 0 && t.meta.Total != parsedTotal) || resumeObjectChanged(t.meta, resp.Header) {
			return &resumeRejectedError{fmt.Sprintf("download %s returned invalid resume range %q", t.uri, resp.Header.Get("Content-Range"))}
		}
		total = parsedTotal
		rangeStart, rangeEnd = start, end
	case offset > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		drainResponseBody(resp.Body)
		// The held bytes may already be the whole object: accept that only when
		// the server's total matches and the object did not change.
		parsedTotal, ok := parseUnsatisfiedContentRange(resp.Header.Get("Content-Range"))
		if ok && parsedTotal == offset && (t.meta.Total <= 0 || t.meta.Total == parsedTotal) &&
			(!t.requireComplete || t.meta.Complete) && !resumeObjectChanged(t.meta, resp.Header) {
			t.meta.Total = parsedTotal
			if t.onProgress != nil {
				t.onProgress(parsedTotal, parsedTotal)
			}
			return nil
		}
		return &resumeRejectedError{fmt.Sprintf("download %s could not resume at byte %d", t.uri, offset)}
	case offset > 0 && resp.StatusCode == http.StatusOK:
		// Range was ignored or If-Range did not match. Reuse the full response,
		// but discard the old prefix so representations can never be mixed.
		if err := t.sink.Truncate(); err != nil {
			return err
		}
		offset = 0
		t.meta = resumeMetadata{}
		total = responseContentLength(resp.Header)
	case offset > 0:
		drainResponseBody(resp.Body)
		return fmt.Errorf("download %s range request failed: %s", t.uri, resp.Status)
	case resp.StatusCode == http.StatusPartialContent:
		start, end, parsedTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != 0 || (resp.ContentLength >= 0 && resp.ContentLength != end-start+1) {
			return fmt.Errorf("download %s returned invalid Content-Range %q", t.uri, resp.Header.Get("Content-Range"))
		}
		total = parsedTotal
		rangeStart, rangeEnd = start, end
	case resp.StatusCode >= 300:
		drainResponseBody(resp.Body)
		return fmt.Errorf("download %s failed: %s", t.uri, resp.Status)
	default:
		total = responseContentLength(resp.Header)
	}

	if t.maxTotal > 0 && total > t.maxTotal {
		return fmt.Errorf("download %s is too large for in-memory processing: %d bytes (max %d)", t.uri, total, t.maxTotal)
	}
	t.meta = resumeMetadata{
		ETag:         firstNonEmpty(resp.Header.Get("ETag"), t.meta.ETag),
		LastModified: firstNonEmpty(resp.Header.Get("Last-Modified"), t.meta.LastModified),
		Total:        total,
	}
	if t.beforeBody != nil {
		if err := t.beforeBody(t.meta); err != nil {
			return err
		}
	}
	t.progress(offset, total)

	var (
		resumable   bool
		transferErr error
	)
	if t.shouldSegment(resp, offset, total, rangeEnd) {
		resumable, transferErr = t.readSegmented(ctx, reqCtx, cancel, resp.Body, offset, total, loadAtomicString(&primaryPeerIP))
		var segRejected *segmentRejectedError
		if errors.As(transferErr, &segRejected) {
			return transferErr
		}
	} else {
		resumable, transferErr = t.readBody(reqCtx, cancel, resp.Body, total)
	}
	if transferErr == nil && rangeEnd >= 0 && t.sink.Len()-offset != rangeEnd-rangeStart+1 {
		transferErr = fmt.Errorf("download %s returned %d range bytes, want %d", t.uri, t.sink.Len()-offset, rangeEnd-rangeStart+1)
	}
	if transferErr == nil && total > 0 && t.sink.Len() != total {
		transferErr = fmt.Errorf("download %s ended at %d of %d bytes", t.uri, t.sink.Len(), total)
	}
	if transferErr != nil {
		return &bodyError{err: transferErr, resumable: resumable}
	}
	return nil
}

// readBody copies the body into the sink. Every byte that arrives pushes the
// stall deadline out again; when it passes, the request context is cancelled
// with errTransferStalled, which the read then reports.
func (t *rangeTransfer) readBody(reqCtx context.Context, cancel context.CancelCauseFunc, body io.Reader, total int64) (resumable bool, err error) {
	var stallTimer *time.Timer
	var resetInterval time.Duration
	var lastReset time.Time
	if t.stall > 0 {
		stallTimer = time.AfterFunc(t.stall, func() { cancel(errTransferStalled) })
		defer stallTimer.Stop()
		resetInterval = min(t.stall/4, time.Second)
		lastReset = time.Now()
	}
	chunk := make([]byte, transferBufferBytes)
	for {
		n, readErr := body.Read(chunk)
		if n > 0 {
			if stallTimer != nil {
				if now := time.Now(); resetInterval <= 0 || now.Sub(lastReset) >= resetInterval {
					stallTimer.Reset(t.stall)
					lastReset = now
				}
			}
			if _, err := t.sink.Write(chunk[:n]); err != nil {
				return false, err
			}
			if t.onProgress != nil && total > 0 {
				t.onProgress(t.sink.Len(), total)
			}
		}
		if readErr == io.EOF {
			return true, nil
		}
		if readErr != nil {
			if errors.Is(context.Cause(reqCtx), errTransferStalled) {
				return true, fmt.Errorf("download %s stalled: no data for %s: %w", t.uri, t.stall, errTransferStalled)
			}
			return true, readErr
		}
	}
}

// memorySink holds a transfer in memory, refusing to grow past
// maxInMemoryMediaBytes.
type memorySink struct {
	uri string
	buf bytes.Buffer
}

func (s *memorySink) Write(p []byte) (int, error) {
	if int64(s.buf.Len())+int64(len(p)) > maxInMemoryMediaBytes {
		return 0, fmt.Errorf("download %s exceeded in-memory limit of %d bytes", s.uri, maxInMemoryMediaBytes)
	}
	return s.buf.Write(p)
}

func (s *memorySink) Len() int64 { return int64(s.buf.Len()) }

func (s *memorySink) Truncate() error {
	s.buf.Reset()
	return nil
}

// reserve grows the buffer once to the announced total, so a large track is
// not copied through every doubling on the way.
func (s *memorySink) reserve(total int64) {
	if total > int64(s.buf.Cap()) {
		s.buf.Grow(int(total) - s.buf.Len())
	}
}

// checkpointSyncBytes is how many bytes a checkpoint download appends between
// fsyncs. Only synced bytes survive a crash as resumable, so this bounds what
// a crash or kill makes the next attempt fetch again.
const checkpointSyncBytes = 16 << 20

// fileSink is the on-disk checkpoint. It opens lazily, appending to the bytes
// already there or truncating when there are none.
type fileSink struct {
	path string
	f    *os.File
	bw   *bufio.Writer
	n    int64
	// syncEvery fsyncs the file once this many bytes were appended since the
	// last sync; zero syncs only on close.
	syncEvery int64
	unsynced  int64
	written   int64
	// syncFailed stops reporting syncs once one failed: Linux reports a
	// writeback error to one fsync only, so a later fsync can succeed while
	// the pages it covered were lost.
	syncFailed bool
	// onSynced reports the file's length after each successful fsync.
	onSynced func(int64)
	// stream and live optionally overlap decryption with the active write.
	stream *checkpointStream
	live   *liveDecryptSession
}

type fileSinkWriter struct {
	f *os.File
	s *fileSink
}

func (w fileSinkWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if n > 0 && w.s.stream != nil {
		w.s.stream.publish(int64(n))
	}
	return n, err
}

func (s *fileSink) attachStream(stream *checkpointStream, live *liveDecryptSession) {
	s.stream = stream
	s.live = live
}

func (s *fileSink) flush() error {
	if s.bw == nil {
		return nil
	}
	return s.bw.Flush()
}

func (s *fileSink) finishStream() *liveDecryptSession {
	stream, live := s.stream, s.live
	s.stream, s.live = nil, nil
	if stream != nil {
		stream.markEOF()
	}
	if live != nil {
		live.notifyDownloadDone()
	}
	return live
}

func (s *fileSink) abortStream(err error) {
	stream, live := s.stream, s.live
	s.stream, s.live = nil, nil
	if stream != nil {
		stream.abort(err)
	}
	if live != nil {
		live.abort()
	}
}

func (s *fileSink) open() error {
	if s.f != nil {
		return nil
	}
	flags := os.O_CREATE | os.O_WRONLY
	if s.n > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, flags, 0o600)
	if err != nil {
		return err
	}
	s.f = f
	s.bw = bufio.NewWriterSize(fileSinkWriter{f: f, s: s}, transferBufferBytes)
	return nil
}

func (s *fileSink) Write(p []byte) (int, error) {
	if err := s.open(); err != nil {
		return 0, err
	}
	n, err := s.bw.Write(p)
	s.n += int64(n)
	s.written += int64(n)
	s.unsynced += int64(n)
	if err == nil && s.syncEvery > 0 && s.unsynced >= s.syncEvery {
		if err = s.bw.Flush(); err == nil {
			if err = s.f.Sync(); err == nil {
				s.synced()
			} else {
				s.syncFailed = true
			}
		}
	}
	return n, err
}

func (s *fileSink) synced() {
	s.unsynced = 0
	if s.onSynced != nil && !s.syncFailed {
		s.onSynced(s.n)
	}
}

func (s *fileSink) Len() int64 { return s.n }

func (s *fileSink) Truncate() error {
	s.abortStream(errStreamReset)
	s.n, s.unsynced = 0, 0
	if s.f == nil {
		return nil
	}
	if s.bw != nil {
		s.bw.Reset(fileSinkWriter{f: s.f, s: s})
	}
	return s.f.Truncate(0)
}

// discard drops the checkpoint and its metadata entirely.
func (s *fileSink) discard() {
	s.abortStream(errStreamReset)
	if s.f != nil {
		_ = s.f.Close()
		s.f = nil
		s.bw = nil
	}
	s.n, s.unsynced = 0, 0
	cleanupResumableDownload(s.path)
}

// close syncs and closes the checkpoint; it is a no-op when nothing was
// opened, and safe to call twice.
func (s *fileSink) close() error {
	s.abortStream(context.Canceled)
	if s.f == nil {
		return nil
	}
	f := s.f
	bw := s.bw
	s.f = nil
	s.bw = nil
	var flushErr error
	if bw != nil {
		flushErr = bw.Flush()
	}
	var syncErr error
	if flushErr == nil {
		syncErr = f.Sync()
	}
	closeErr := f.Close()
	if flushErr != nil {
		return flushErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr == nil {
		s.synced()
	}
	return closeErr
}

func responseContentLength(header http.Header) int64 {
	total, _ := strconv.ParseInt(header.Get("Content-Length"), 10, 64)
	if total <= 0 {
		total, _ = strconv.ParseInt(header.Get("X-Apple-MS-Content-Length"), 10, 64)
	}
	return total
}

func parseContentRange(value string) (start, end, total int64, ok bool) {
	if _, err := fmt.Sscanf(value, "bytes %d-%d/%d", &start, &end, &total); err != nil || start < 0 || end < start || total <= end {
		return 0, 0, 0, false
	}
	return start, end, total, true
}

func parseUnsatisfiedContentRange(value string) (int64, bool) {
	var total int64
	if _, err := fmt.Sscanf(value, "bytes */%d", &total); err != nil || total < 0 {
		return 0, false
	}
	return total, true
}
