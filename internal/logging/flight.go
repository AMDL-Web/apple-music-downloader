package logging

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultFlightCapacity is the number of diagnostic (debug+) entries kept
	// in memory by the always-on flight recorder.
	DefaultFlightCapacity = 8000

	// DefaultErrorCapacity is the number of warn/error entries retained in a
	// dedicated protected ring so bursts of debug records never evict earlier
	// failures.
	DefaultErrorCapacity = 500

	// DefaultDiskMaxBytes caps each rolling diagnostic log file (active + .1
	// backup = 10 MiB total on disk).
	DefaultDiskMaxBytes int64 = 5 << 20

	defaultDiskQueueCapacity = 2048
	defaultDiskBufferBytes   = 64 << 10
	defaultDiskFlushInterval = 500 * time.Millisecond
	defaultDiskRetryInitial  = 250 * time.Millisecond
	defaultDiskRetryMax      = 30 * time.Second
	maxWriterDrainBatch      = 256
)

// FlightOptions configures the always-on troubleshooting flight recorder.
type FlightOptions struct {
	FlightCapacity int
	ErrorCapacity  int
	DiskPath       string
	DiskMaxBytes   int64
}

type diskFile interface {
	io.WriteCloser
	Sync() error
	Stat() (os.FileInfo, error)
}

type diskOpenFunc func(path string) (diskFile, int64, error)

type flightInternals struct {
	openDisk      diskOpenFunc
	queueCapacity int
	bufferBytes   int
	flushInterval time.Duration
	retryInitial  time.Duration
	retryMax      time.Duration
	now           func() time.Time
}

// FlightRecorder is AMDL's always-on troubleshooting black box: it captures
// every debug+ record into an in-memory ring, preserves warn/error records in
// a dedicated protected ring, and optionally rolls compact JSONL to disk so
// crash/restart context survives for post-mortem export.
type FlightRecorder struct {
	flight   *Store
	errors   *Store
	diskPath string
	diskMax  int64

	// stateMu guards closed and diskCh sends/close. It is never held during
	// disk I/O, JSON marshaling, or file rotation.
	stateMu     sync.Mutex
	closed      bool
	diskCh      chan Entry
	flushCh     chan chan struct{}
	doneCh      chan struct{}
	debugLimit  int
	infoLimit   int
	diskDropped atomic.Uint64
	diskErr     atomic.Pointer[error]

	// Writer-owned fields: initialized synchronously in NewFlightRecorder and
	// exclusively accessed by writerLoop thereafter.
	openDisk        diskOpenFunc
	now             func() time.Time
	diskBufSize     int
	flushInterval   time.Duration
	retryInitial    time.Duration
	retryMax        time.Duration
	diskFile        diskFile
	diskBuf         *bufio.Writer
	diskSize        int64
	bufferedEntries uint64
	retryDelay      time.Duration
	nextRetryAt     time.Time
	closeErr        error // written by writerLoop before closing doneCh
}

// NewFlightRecorder constructs a FlightRecorder. When DiskPath is non-empty
// but cannot be opened (e.g. a read-only container filesystem), it degrades
// gracefully to in-memory recording and records DiskError().
func NewFlightRecorder(opts FlightOptions) *FlightRecorder {
	return newFlightRecorder(opts, flightInternals{})
}

func newFlightRecorder(opts FlightOptions, internals flightInternals) *FlightRecorder {
	flightCap := opts.FlightCapacity
	if flightCap <= 0 {
		flightCap = DefaultFlightCapacity
	}
	errCap := opts.ErrorCapacity
	if errCap <= 0 {
		errCap = DefaultErrorCapacity
	}
	diskMax := opts.DiskMaxBytes
	if diskMax <= 0 {
		diskMax = DefaultDiskMaxBytes
	}
	openDisk := internals.openDisk
	if openDisk == nil {
		openDisk = defaultOpenDisk
	}
	queueCap := internals.queueCapacity
	if queueCap <= 0 {
		queueCap = defaultDiskQueueCapacity
	}
	bufBytes := internals.bufferBytes
	if bufBytes <= 0 {
		bufBytes = defaultDiskBufferBytes
	}
	flushInterval := internals.flushInterval
	if flushInterval <= 0 {
		flushInterval = defaultDiskFlushInterval
	}
	retryInitial := internals.retryInitial
	if retryInitial <= 0 {
		retryInitial = defaultDiskRetryInitial
	}
	retryMax := internals.retryMax
	if retryMax <= 0 {
		retryMax = defaultDiskRetryMax
	}
	if retryMax < retryInitial {
		retryMax = retryInitial
	}
	nowFn := internals.now
	if nowFn == nil {
		nowFn = time.Now
	}

	debugLimit, infoLimit := queueLimits(queueCap)

	fr := &FlightRecorder{
		flight:        NewStore(flightCap),
		errors:        NewStore(errCap),
		diskPath:      strings.TrimSpace(opts.DiskPath),
		diskMax:       diskMax,
		debugLimit:    debugLimit,
		infoLimit:     infoLimit,
		openDisk:      openDisk,
		now:           nowFn,
		diskBufSize:   bufBytes,
		flushInterval: flushInterval,
		retryInitial:  retryInitial,
		retryMax:      retryMax,
	}
	if fr.diskPath != "" {
		f, size, err := fr.openDisk(fr.diskPath)
		if err != nil {
			fr.setDiskErr(err)
		} else {
			fr.diskFile = f
			fr.diskSize = size
			fr.diskBuf = bufio.NewWriterSize(f, fr.diskBufSize)
			fr.diskCh = make(chan Entry, queueCap)
			fr.flushCh = make(chan chan struct{})
			fr.doneCh = make(chan struct{})
			go fr.writerLoop()
		}
	}
	return fr
}

func queueLimits(queueCap int) (debugLimit, infoLimit int) {
	if queueCap <= 1 {
		return 0, 0
	}
	debugLimit = queueCap * 3 / 4
	infoLimit = queueCap * 7 / 8
	if debugLimit < 1 {
		debugLimit = 1
	}
	if infoLimit <= debugLimit && queueCap >= 3 {
		infoLimit = debugLimit + 1
	}
	if infoLimit >= queueCap {
		infoLimit = queueCap - 1
	}
	if debugLimit >= queueCap {
		debugLimit = queueCap - 1
	}
	return debugLimit, infoLimit
}

// DiskPath returns the configured rolling JSONL path, or "".
func (fr *FlightRecorder) DiskPath() string {
	if fr == nil {
		return ""
	}
	return fr.diskPath
}

// DiskError returns the last disk initialization/write error, if any.
func (fr *FlightRecorder) DiskError() error {
	if fr == nil {
		return nil
	}
	if p := fr.diskErr.Load(); p != nil {
		return *p
	}
	return nil
}

func (fr *FlightRecorder) setDiskErr(err error) {
	if err == nil {
		return
	}
	fr.diskErr.Store(&err)
}

func (fr *FlightRecorder) clearDiskErr() {
	fr.diskErr.Store(nil)
}

// DroppedDiskEntries returns the number of entries dropped before reaching disk
// (due to queue saturation or disk write/rotation errors). Dropped entries are
// still recorded in the in-memory flight/error rings.
func (fr *FlightRecorder) DroppedDiskEntries() uint64 {
	if fr == nil {
		return 0
	}
	return fr.diskDropped.Load()
}

// Append records entry into the flight ring, the protected error ring (for
// warn/error), and enqueues it for async persistence to the rolling JSONL file
// (when active). Append never performs disk I/O on the caller goroutine.
func (fr *FlightRecorder) Append(entry Entry) {
	if fr == nil {
		return
	}
	seq := fr.flight.appendAndReturnSeq(entry)
	entry.Sequence = seq
	if entry.Level == "warn" || entry.Level == "error" {
		fr.errors.appendWithSeq(entry)
	}
	if fr.diskPath == "" {
		return
	}
	fr.enqueueDisk(entry)
}

func (fr *FlightRecorder) enqueueDisk(entry Entry) {
	fr.stateMu.Lock()
	if fr.closed || fr.diskCh == nil {
		fr.stateMu.Unlock()
		return
	}
	qLen := len(fr.diskCh)
	switch entry.Level {
	case "warn", "error":
		// Reserved headroom up to full channel capacity.
	case "info":
		if qLen >= fr.infoLimit {
			fr.stateMu.Unlock()
			fr.diskDropped.Add(1)
			return
		}
	default:
		if qLen >= fr.debugLimit {
			fr.stateMu.Unlock()
			fr.diskDropped.Add(1)
			return
		}
	}
	select {
	case fr.diskCh <- entry:
	default:
		fr.diskDropped.Add(1)
	}
	fr.stateMu.Unlock()
}

// Close drains queued diagnostic entries, flushes and syncs the rolling
// diagnostic log file, and closes it. Close is idempotent and safe to call
// concurrently with Append and Snapshot.
func (fr *FlightRecorder) Close() error {
	if fr == nil {
		return nil
	}
	fr.stateMu.Lock()
	if fr.diskCh == nil {
		fr.closed = true
		fr.stateMu.Unlock()
		return nil
	}
	firstClose := !fr.closed
	if firstClose {
		fr.closed = true
		close(fr.diskCh)
	}
	done := fr.doneCh
	fr.stateMu.Unlock()

	if done != nil {
		<-done
	}
	if firstClose {
		return fr.closeErr
	}
	return nil
}

func defaultOpenDisk(path string) (diskFile, int64, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, 0, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, info.Size(), nil
}

func (fr *FlightRecorder) writerLoop() {
	defer close(fr.doneCh)

	ticker := time.NewTicker(fr.flushInterval)
	defer ticker.Stop()

	for {
		select {
		case entry, ok := <-fr.diskCh:
			if !ok {
				fr.closeWriterFile()
				return
			}
			fr.writeEntry(entry)
			for range maxWriterDrainBatch {
				select {
				case next, ok := <-fr.diskCh:
					if !ok {
						fr.closeWriterFile()
						return
					}
					fr.writeEntry(next)
				default:
					goto batchDone
				}
			}
		batchDone:
			fr.flushWriter()

		case ack := <-fr.flushCh:
			pending := len(fr.diskCh)
			for range pending {
				select {
				case next, ok := <-fr.diskCh:
					if !ok {
						fr.closeWriterFile()
						close(ack)
						return
					}
					fr.writeEntry(next)
				default:
					goto flushReady
				}
			}
		flushReady:
			fr.flushWriter()
			close(ack)

		case <-ticker.C:
			fr.flushWriter()
		}
	}
}

func (fr *FlightRecorder) advanceBackoff() {
	if fr.retryDelay <= 0 {
		fr.retryDelay = fr.retryInitial
	} else if fr.retryDelay >= fr.retryMax/2 {
		fr.retryDelay = fr.retryMax
	} else {
		fr.retryDelay *= 2
	}
	fr.nextRetryAt = fr.now().Add(fr.retryDelay)
}

func (fr *FlightRecorder) onDiskFlushSuccess() {
	if fr.retryDelay != 0 {
		fr.retryDelay = 0
		fr.nextRetryAt = time.Time{}
	}
	if fr.diskErr.Load() != nil {
		fr.clearDiskErr()
	}
}

func (fr *FlightRecorder) handleDiskError(err error) {
	fr.setDiskErr(err)
	if fr.bufferedEntries > 0 {
		fr.diskDropped.Add(fr.bufferedEntries)
		fr.bufferedEntries = 0
	}
	if fr.diskFile != nil {
		_ = fr.diskFile.Close()
		fr.diskFile = nil
	}
	if fr.diskBuf != nil {
		// Clear bufio.Writer's latched error and drop any reference to the closed file
		// while retaining the backing slice for reuse after reopen.
		fr.diskBuf.Reset(nil)
	}
	fr.diskSize = 0
	fr.advanceBackoff()
}

func (fr *FlightRecorder) ensureDiskReady() bool {
	if fr.diskFile != nil && fr.diskBuf != nil {
		return true
	}
	if !fr.nextRetryAt.IsZero() && fr.now().Before(fr.nextRetryAt) {
		return false
	}
	f, size, err := fr.openDisk(fr.diskPath)
	if err != nil {
		fr.handleDiskError(err)
		return false
	}
	fr.diskFile = f
	fr.diskSize = size
	if fr.diskBuf != nil {
		fr.diskBuf.Reset(f)
	} else {
		fr.diskBuf = bufio.NewWriterSize(f, fr.diskBufSize)
	}
	return true
}

func (fr *FlightRecorder) flushWriter() bool {
	if fr.diskFile == nil || fr.diskBuf == nil || fr.diskBuf.Buffered() == 0 {
		return true
	}
	if err := fr.diskBuf.Flush(); err != nil {
		fr.handleDiskError(err)
		return false
	}
	fr.bufferedEntries = 0
	fr.onDiskFlushSuccess()
	return true
}

func (fr *FlightRecorder) writeEntry(entry Entry) {
	if !fr.ensureDiskReady() {
		fr.diskDropped.Add(1)
		return
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		fr.diskDropped.Add(1)
		return
	}
	raw = append(raw, '\n')
	if fr.diskSize+int64(len(raw)) > fr.diskMax && fr.diskSize > 0 {
		if err := fr.rotateWriter(); err != nil {
			fr.handleDiskError(err)
			fr.diskDropped.Add(1)
			return
		}
	}
	// Flush buffered entries before a write that would overflow the buffer so
	// buffered entry accounting stays exact and records are not split across flushes.
	if fr.diskBuf.Buffered() > 0 && len(raw) > fr.diskBuf.Available() {
		if !fr.flushWriter() {
			fr.diskDropped.Add(1)
			return
		}
	}
	n, err := fr.diskBuf.Write(raw)
	if err != nil {
		fr.handleDiskError(err)
		fr.diskDropped.Add(1)
		return
	}
	fr.diskSize += int64(n)
	if fr.diskBuf.Buffered() == 0 {
		// Entry exceeded buffer size and was written directly to diskFile.
		fr.onDiskFlushSuccess()
		return
	}
	fr.bufferedEntries++
	if entry.Level == "warn" || entry.Level == "error" || fr.retryDelay > 0 {
		fr.flushWriter()
	}
}

func (fr *FlightRecorder) rotateWriter() error {
	if fr.diskBuf != nil && fr.diskBuf.Buffered() > 0 {
		if err := fr.diskBuf.Flush(); err != nil {
			return err
		}
		fr.bufferedEntries = 0
	}
	if fr.diskFile != nil {
		_ = fr.diskFile.Close()
		fr.diskFile = nil
	}
	if fr.diskBuf != nil {
		fr.diskBuf.Reset(nil)
	}
	fr.diskSize = 0

	backup := fr.diskPath + ".1"
	_ = os.Remove(backup)
	if err := os.Rename(fr.diskPath, backup); err != nil && !os.IsNotExist(err) {
		return err
	}
	f, size, err := fr.openDisk(fr.diskPath)
	if err != nil {
		return err
	}
	fr.diskFile = f
	fr.diskSize = size
	if fr.diskBuf != nil {
		fr.diskBuf.Reset(f)
	} else {
		fr.diskBuf = bufio.NewWriterSize(f, fr.diskBufSize)
	}
	return nil
}

func (fr *FlightRecorder) closeWriterFile() {
	if fr.diskFile == nil {
		return
	}
	var firstErr error
	if fr.diskBuf != nil && fr.diskBuf.Buffered() > 0 {
		if err := fr.diskBuf.Flush(); err != nil {
			fr.setDiskErr(err)
			if fr.bufferedEntries > 0 {
				fr.diskDropped.Add(fr.bufferedEntries)
				fr.bufferedEntries = 0
			}
			firstErr = err
		} else {
			fr.bufferedEntries = 0
			fr.onDiskFlushSuccess()
		}
	}
	if err := fr.diskFile.Sync(); err != nil && firstErr == nil {
		fr.setDiskErr(err)
		firstErr = err
	}
	if err := fr.diskFile.Close(); err != nil && firstErr == nil {
		fr.setDiskErr(err)
		firstErr = err
	}
	fr.diskFile = nil
	fr.diskBuf = nil
	fr.closeErr = firstErr
}

func (fr *FlightRecorder) flushDisk() {
	if fr.flushCh == nil || fr.doneCh == nil {
		return
	}
	ack := make(chan struct{})
	select {
	case fr.flushCh <- ack:
		select {
		case <-ack:
		case <-fr.doneCh:
		}
	case <-fr.doneCh:
	}
}

type dedupKey struct {
	timeNS  int64
	seq     uint64
	level   string
	message string
}

// Snapshot merges rolling disk logs (including prior sessions), the protected
// error ring, and the in-memory flight ring in chronological order, deduplicates
// identical records, and applies filter.
func (fr *FlightRecorder) Snapshot(filter Filter) []Entry {
	if fr == nil {
		return []Entry{}
	}

	var diskEntries []Entry
	if fr.diskPath != "" {
		// Flush buffered entries to the OS page cache via the background writer
		// without calling fsync or blocking concurrent Append calls.
		fr.flushDisk()
		diskEntries = append(diskEntries, readJSONLFile(fr.diskPath+".1")...)
		diskEntries = append(diskEntries, readJSONLFile(fr.diskPath)...)
	}

	errEntries := fr.errors.List(Filter{}).Entries
	flightEntries := fr.flight.List(Filter{}).Entries

	seen := make(map[dedupKey]struct{}, len(diskEntries)+len(errEntries)+len(flightEntries))
	merged := make([]Entry, 0, len(diskEntries)+len(flightEntries))
	add := func(list []Entry) {
		for _, e := range list {
			k := dedupKey{
				timeNS:  e.Time.UnixNano(),
				seq:     e.Sequence,
				level:   e.Level,
				message: e.Message,
			}
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			merged = append(merged, e)
		}
	}
	add(diskEntries)
	add(errEntries)
	add(flightEntries)

	sort.SliceStable(merged, func(i, j int) bool {
		ti, tj := merged[i].Time, merged[j].Time
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return merged[i].Sequence < merged[j].Sequence
	})

	q := newQuery(filter)
	out := make([]Entry, 0, len(merged))
	for _, e := range merged {
		if matches(e, q) {
			out = append(out, e)
		}
	}
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[len(out)-filter.Limit:]
	}
	return out
}

// RecentErrors returns up to limit most recent warn/error entries from the
// protected error ring in chronological order.
func (fr *FlightRecorder) RecentErrors(limit int) []Entry {
	if fr == nil {
		return nil
	}
	return fr.errors.List(Filter{Limit: limit}).Entries
}

// DiagnosticLogPath computes the rolling diagnostic JSONL path next to a
// SQLite database path: for ".../db/amdl.db" it uses ".../logs/diagnostics.jsonl"
// (matching local mode's server/logs/), otherwise "<dir>/logs/diagnostics.jsonl".
func DiagnosticLogPath(dbPath string) string {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" || dbPath == ":memory:" {
		return ""
	}
	dir := filepath.Dir(dbPath)
	if strings.EqualFold(filepath.Base(dir), "db") {
		dir = filepath.Dir(dir)
	}
	return filepath.Join(dir, "logs", "diagnostics.jsonl")
}

// FormatTextLine renders one structured Entry as a single human-readable line.
func FormatTextLine(e Entry) string {
	var b strings.Builder
	b.WriteString(e.Time.UTC().Format("2006-01-02T15:04:05.000Z"))
	b.WriteString(" ")
	b.WriteString(strings.ToUpper(e.Level))
	b.WriteString(" ")
	b.WriteString(e.Message)
	if len(e.Attributes) > 0 {
		keys := make([]string, 0, len(e.Attributes))
		for k := range e.Attributes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(" ")
			b.WriteString(k)
			b.WriteString("=")
			v := e.Attributes[k]
			switch tv := v.(type) {
			case string:
				if strings.ContainsAny(tv, " \t\n\r\"") {
					fmt.Fprintf(&b, "%q", tv)
				} else {
					b.WriteString(tv)
				}
			default:
				if raw, err := json.Marshal(v); err == nil {
					b.Write(raw)
				} else {
					fmt.Fprint(&b, v)
				}
			}
		}
	}
	return b.String()
}

func readJSONLFile(path string) []Entry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	// Allow up to 1 MiB per single log line (e.g. panic stacks or long error excerpts).
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var entry Entry
		if json.Unmarshal([]byte(line), &entry) == nil && !entry.Time.IsZero() {
			out = append(out, entry)
		}
	}
	return out
}
