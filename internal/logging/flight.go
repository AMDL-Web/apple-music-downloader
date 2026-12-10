package logging

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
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
)

// FlightOptions configures the always-on troubleshooting flight recorder.
type FlightOptions struct {
	FlightCapacity int
	ErrorCapacity  int
	DiskPath       string
	DiskMaxBytes   int64
}

// FlightRecorder is AMDL's always-on troubleshooting black box: it captures
// every debug+ record into an in-memory ring, preserves warn/error records in
// a dedicated protected ring, and optionally rolls compact JSONL to disk so
// crash/restart context survives for post-mortem export.
type FlightRecorder struct {
	mu       sync.Mutex
	flight   *Store
	errors   *Store
	diskPath string
	diskMax  int64
	diskFile *os.File
	diskSize int64
	diskErr  error
}

// NewFlightRecorder constructs a FlightRecorder. When DiskPath is non-empty
// but cannot be opened (e.g. a read-only container filesystem), it degrades
// gracefully to in-memory recording and records DiskError().
func NewFlightRecorder(opts FlightOptions) *FlightRecorder {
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
	fr := &FlightRecorder{
		flight:   NewStore(flightCap),
		errors:   NewStore(errCap),
		diskPath: strings.TrimSpace(opts.DiskPath),
		diskMax:  diskMax,
	}
	if fr.diskPath != "" {
		if err := fr.openDiskLocked(); err != nil {
			fr.diskErr = err
		}
	}
	return fr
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
	fr.mu.Lock()
	defer fr.mu.Unlock()
	return fr.diskErr
}

// Append records entry into the flight ring, the protected error ring (for
// warn/error), and the rolling JSONL file (when active).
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
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.diskFile == nil {
		return
	}
	if fr.diskSize+int64(len(raw)) > fr.diskMax && fr.diskSize > 0 {
		if err := fr.rotateLocked(); err != nil {
			fr.diskErr = err
			return
		}
	}
	n, err := fr.diskFile.Write(raw)
	if err != nil {
		fr.diskErr = err
		return
	}
	fr.diskSize += int64(n)
}

// Close flushes and closes the rolling diagnostic log file.
func (fr *FlightRecorder) Close() error {
	if fr == nil {
		return nil
	}
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.diskFile == nil {
		return nil
	}
	err := fr.diskFile.Close()
	fr.diskFile = nil
	return err
}

func (fr *FlightRecorder) openDiskLocked() error {
	if err := os.MkdirAll(filepath.Dir(fr.diskPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(fr.diskPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	fr.diskFile = f
	fr.diskSize = info.Size()
	return nil
}

func (fr *FlightRecorder) rotateLocked() error {
	if fr.diskFile != nil {
		_ = fr.diskFile.Close()
		fr.diskFile = nil
	}
	backup := fr.diskPath + ".1"
	_ = os.Remove(backup)
	if err := os.Rename(fr.diskPath, backup); err != nil && !os.IsNotExist(err) {
		// Reopen current file if rotation fails so we don't drop writes.
		_ = fr.openDiskLocked()
		return err
	}
	return fr.openDiskLocked()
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
		// Snapshot disk files under lock only long enough to sync the active fd
		// so freshly written lines are visible; reading happens unlocked.
		fr.mu.Lock()
		if fr.diskFile != nil {
			_ = fr.diskFile.Sync()
		}
		path := fr.diskPath
		fr.mu.Unlock()
		diskEntries = append(diskEntries, readJSONLFile(path+".1")...)
		diskEntries = append(diskEntries, readJSONLFile(path)...)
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
