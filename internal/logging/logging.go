package logging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"amdl/internal/config"
)

// System is the process logger: an slog.Logger writing text lines to stdout
// when the console output is on and capturing visible records into Store for
// the live log API, while always recording debug+ troubleshooting breadcrumbs
// into Flight (the always-on flight recorder). Sensitive attribute keys,
// groups and inline credential strings are redacted on every path.
type System struct {
	Logger *slog.Logger
	Store  *Store
	Flight *FlightRecorder
	level  slog.LevelVar
}

// Options configures optional logging outputs such as console destination and
// the rolling flight-recorder disk file.
type Options struct {
	Console        io.Writer
	DiskPath       string
	DiskMaxBytes   int64
	FlightCapacity int
	ErrorCapacity  int
}

// New builds the logging system from cfg, with the console output on stdout.
func New(cfg config.LoggingConfig) (*System, error) {
	return NewWithOptions(cfg, Options{Console: os.Stdout})
}

// NewTo is New with the console output on w, for a process that embeds the
// backend and keeps stdout for itself.
func NewTo(cfg config.LoggingConfig, w io.Writer) (*System, error) {
	return NewWithOptions(cfg, Options{Console: w})
}

// NewWithOptions builds the logging system with explicit console and
// flight-recorder persistence options.
func NewWithOptions(cfg config.LoggingConfig, opts Options) (*System, error) {
	console := opts.Console
	if console == nil {
		console = os.Stdout
	}
	level, err := parseLevel(cfg.Level)
	if err != nil {
		return nil, err
	}
	output := io.Discard
	if cfg.Console {
		output = console
	}
	flight := NewFlightRecorder(FlightOptions{
		FlightCapacity: opts.FlightCapacity,
		ErrorCapacity:  opts.ErrorCapacity,
		DiskPath:       opts.DiskPath,
		DiskMaxBytes:   opts.DiskMaxBytes,
	})
	system := &System{
		Store:  NewStore(cfg.BufferSize),
		Flight: flight,
	}
	system.level.Set(level)
	base := slog.NewTextHandler(output, &slog.HandlerOptions{
		Level: &system.level,
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if hasSensitiveGroup(groups) {
				attr.Value = slog.StringValue("[REDACTED]")
				return attr
			}
			return redactAttr(attr)
		},
	})
	system.Logger = slog.New(&captureHandler{
		next:   base,
		store:  system.Store,
		flight: system.Flight,
		level:  &system.level,
	})
	return system, nil
}

// newSystem is New with the console output as a parameter, for tests.
func newSystem(cfg config.LoggingConfig, console io.Writer) (*System, error) {
	return NewWithOptions(cfg, Options{Console: console})
}

// Close flushes and closes the flight recorder's rolling disk file, if open.
func (s *System) Close() error {
	if s == nil || s.Flight == nil {
		return nil
	}
	return s.Flight.Close()
}

// Level returns the currently active visible log level name.
func (s *System) Level() string {
	if s == nil {
		return "info"
	}
	return levelName(s.level.Level())
}

// SetLevel changes the minimum level of every output at runtime.
func (s *System) SetLevel(value string) error {
	level, err := parseLevel(value)
	if err != nil {
		return err
	}
	s.level.Set(level)
	return nil
}

// FollowLevel applies the level current returns and repeats until current
// still returns the level just applied. Two config writes can each apply their
// level after the other committed; the loop lets the newest snapshot win, so
// an older writer cannot leave its level in place.
func (s *System) FollowLevel(current func() string) error {
	for {
		level := current()
		if err := s.SetLevel(level); err != nil {
			return err
		}
		if current() == level {
			return nil
		}
	}
}

func parseLevel(value string) (slog.Level, error) {
	switch value {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("unsupported log level %q", value)
	}
}

type captureHandler struct {
	next   slog.Handler
	store  *Store
	flight *FlightRecorder
	level  *slog.LevelVar
	attrs  []boundAttr
	groups []string
}

type boundAttr struct {
	attr   slog.Attr
	groups []string
}

type verboseHandler interface {
	VerboseEnabled(ctx context.Context, level slog.Level) bool
}

// VerboseEnabled reports whether logger's visible output level enables level.
// For AMDL's dual-sink System, Enabled(ctx, LevelDebug) is always true so the
// flight recorder captures diagnostic debug logs, whereas VerboseEnabled only
// returns true for LevelDebug when logging.level is explicitly set to "debug".
// Heavyweight telemetry such as PerfSpan gates on VerboseEnabled so default
// info runs remain zero-cost.
func VerboseEnabled(ctx context.Context, logger *slog.Logger, level slog.Level) bool {
	if logger == nil {
		return false
	}
	if vh, ok := logger.Handler().(verboseHandler); ok {
		return vh.VerboseEnabled(ctx, level)
	}
	return logger.Enabled(ctx, level)
}

func (h *captureHandler) VerboseEnabled(ctx context.Context, level slog.Level) bool {
	if h.level != nil {
		return level >= h.level.Level()
	}
	return h.next.Enabled(ctx, level)
}

func (h *captureHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if h.flight != nil && level >= slog.LevelDebug {
		return true
	}
	return h.next.Enabled(ctx, level)
}

func (h *captureHandler) Handle(ctx context.Context, record slog.Record) error {
	attrs := map[string]any{}
	for _, bound := range h.attrs {
		addAttr(attrs, bound.groups, redactCaptured(bound.groups, bound.attr))
	}
	record.Attrs(func(attr slog.Attr) bool {
		addAttr(attrs, h.groups, redactCaptured(h.groups, attr))
		return true
	})
	msg := RedactString(record.Message)
	entry := Entry{Time: record.Time, Level: levelName(record.Level), Message: msg, Attributes: attrs}
	if h.flight != nil {
		h.flight.Append(entry)
	}
	if !h.VerboseEnabled(ctx, record.Level) {
		return nil
	}
	h.store.append(entry)
	if msg != record.Message {
		redactedRecord := slog.NewRecord(record.Time, record.Level, msg, record.PC)
		record.Attrs(func(a slog.Attr) bool {
			redactedRecord.AddAttrs(a)
			return true
		})
		return h.next.Handle(ctx, redactedRecord)
	}
	return h.next.Handle(ctx, record)
}

func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := *h
	clone.next = h.next.WithAttrs(attrs)
	clone.attrs = append([]boundAttr(nil), h.attrs...)
	for _, attr := range attrs {
		clone.attrs = append(clone.attrs, boundAttr{attr: attr, groups: append([]string(nil), h.groups...)})
	}
	return &clone
}

func (h *captureHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	clone := *h
	clone.next = h.next.WithGroup(name)
	clone.groups = append(append([]string(nil), h.groups...), name)
	return &clone
}

func levelName(level slog.Level) string {
	switch {
	case level >= slog.LevelError:
		return "error"
	case level >= slog.LevelWarn:
		return "warn"
	case level >= slog.LevelInfo:
		return "info"
	default:
		return "debug"
	}
}

// redactCaptured mirrors the output handlers' ReplaceAttr on the capture
// path: an attribute recorded inside a sensitive group (WithGroup) is
// redacted wholesale, otherwise per-key redaction applies. Without the group
// check, the in-memory log API would return raw values that the console
// output already redacts.
func redactCaptured(groups []string, attr slog.Attr) slog.Attr {
	if hasSensitiveGroup(groups) {
		attr.Value = slog.StringValue("[REDACTED]")
		return attr
	}
	return redactAttr(attr)
}

func redactAttr(attr slog.Attr) slog.Attr {
	attr.Value = attr.Value.Resolve()
	if sensitiveKey(attr.Key) {
		attr.Value = slog.StringValue("[REDACTED]")
		return attr
	}
	switch attr.Value.Kind() {
	case slog.KindString:
		s := attr.Value.String()
		if red := RedactString(s); red != s {
			attr.Value = slog.StringValue(red)
		}
	case slog.KindGroup:
		children := attr.Value.Group()
		for i := range children {
			children[i] = redactAttr(children[i])
		}
		attr.Value = slog.GroupValue(children...)
	case slog.KindAny:
		attr.Value = slog.AnyValue(sanitizeAny(attr.Value.Any()))
	}
	return attr
}

func sanitizeAny(value any) any {
	if err, ok := value.(error); ok {
		raw := err.Error()
		if red := RedactString(raw); red != raw {
			return errors.New(red)
		}
		return value
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return value
	}
	return sanitizeValue(normalized)
}

func sanitizeValue(value any) any {
	switch typed := value.(type) {
	case string:
		return RedactString(typed)
	case map[string]any:
		for key, child := range typed {
			if sensitiveKey(key) {
				typed[key] = "[REDACTED]"
			} else {
				typed[key] = sanitizeValue(child)
			}
		}
	case []any:
		for i := range typed {
			typed[i] = sanitizeValue(typed[i])
		}
	}
	return value
}

func sensitiveKey(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	for _, part := range []string{"password", "passwd", "authorization", "cookie", "secret", "private_key", "token", "api_key", "bearer", "two_step_code"} {
		if normalized == part || strings.HasSuffix(normalized, "_"+part) {
			return true
		}
	}
	return false
}

func hasSensitiveGroup(groups []string) bool {
	for _, group := range groups {
		if sensitiveKey(group) {
			return true
		}
	}
	return false
}

func addAttr(root map[string]any, groups []string, attr slog.Attr) {
	if attr.Equal(slog.Attr{}) {
		return
	}
	target := root
	for _, group := range groups {
		next, _ := target[group].(map[string]any)
		if next == nil {
			next = map[string]any{}
			target[group] = next
		}
		target = next
	}
	if attr.Value.Kind() == slog.KindGroup {
		group := map[string]any{}
		for _, child := range attr.Value.Group() {
			addAttr(group, nil, child)
		}
		if attr.Key == "" {
			for key, value := range group {
				target[key] = value
			}
		} else {
			target[attr.Key] = group
		}
		return
	}
	target[attr.Key] = valueAny(attr.Value)
}

func valueAny(value slog.Value) any {
	switch value.Kind() {
	case slog.KindAny:
		if err, ok := value.Any().(error); ok {
			return err.Error()
		}
		raw, err := json.Marshal(value.Any())
		if err != nil {
			return fmt.Sprint(value.Any())
		}
		var normalized any
		if json.Unmarshal(raw, &normalized) == nil {
			return normalized
		}
		return fmt.Sprint(value.Any())
	case slog.KindBool:
		return value.Bool()
	case slog.KindDuration:
		return value.Duration().String()
	case slog.KindFloat64:
		return value.Float64()
	case slog.KindInt64:
		return value.Int64()
	case slog.KindString:
		return value.String()
	case slog.KindTime:
		return value.Time().Format(time.RFC3339Nano)
	case slog.KindUint64:
		return value.Uint64()
	default:
		return value.String()
	}
}

type contextKey struct{}

// UpstreamBody returns the raw response body excerpt an upstream-service error
// exposes through an "UpstreamBody() string" method (internal/applemusic's
// catalog error does), found through error wrapping. Such errors keep the
// body out of Error() because that text is persisted in job rows and returned
// in API responses; the log line is where the excerpt belongs.
func UpstreamBody(err error) string {
	var carrier interface{ UpstreamBody() string }
	if errors.As(err, &carrier) {
		return carrier.UpstreamBody()
	}
	return ""
}

// NewContext returns ctx carrying logger for FromContext.
func NewContext(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, contextKey{}, logger)
}

// FromContext returns the logger stored by NewContext, else fallback, else
// slog.Default().
func FromContext(ctx context.Context, fallback *slog.Logger) *slog.Logger {
	if ctx != nil {
		if logger, ok := ctx.Value(contextKey{}).(*slog.Logger); ok && logger != nil {
			return logger
		}
	}
	if fallback != nil {
		return fallback
	}
	return slog.Default()
}
