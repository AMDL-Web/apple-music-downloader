package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/hookpreset"

	"gopkg.in/yaml.v3"
)

// Config is the root of the standalone hooks.yaml file. It is loaded
// separately from configs/config.yaml so hook entries can be added, removed,
// or toggled without touching the main backend configuration.
type Config struct {
	Enabled bool    `yaml:"enabled"`
	Entries []Entry `yaml:"entries"`
}

// defaultHookTimeout is used when an entry omits timeout_seconds (or sets 0).
// maxWebhookTimeout and maxExecTimeout bound per-attempt timeouts; webhook and
// exec hooks run in separate concurrency pools so slow local commands never
// starve lightweight notifications or media-server refreshes.
const (
	hookTimeout        = 30 * time.Second
	maxWebhookTimeout  = 120 * time.Second
	maxExecTimeout     = 3600 * time.Second
	maxDebounceSeconds = 120
	maxAttemptsLimit   = 10
	maxConcurrent      = 2
	maxWebhookQueued   = 64
	maxExecQueued      = 32
	maxSatRecordActive = 4
)

// Hook entry types. validate and Dispatcher.runnerFor switch over the same two.
const (
	typeWebhook = "webhook"
	typeExec    = "exec"
)

// Entry is one hook definition. Enabled uses a pointer so an omitted field
// defaults to true while an explicit `false` in the file is still honored.
// Method and Body shape a webhook's request (webhookRunner): POST with the
// JSON payload unless they say otherwise. Preset names the internal/hookpreset
// service a webhook was built for, for clients to show; the request is in the
// other keys. omitempty keeps the entries Editor writes to the keys they set.
type Entry struct {
	Protocol        string            `yaml:"protocol,omitempty" json:"protocol,omitempty"`
	Name            string            `yaml:"name" json:"name"`
	Enabled         *bool             `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Type            string            `yaml:"type" json:"type"`
	Preset          string            `yaml:"preset,omitempty" json:"preset,omitempty"`
	Events          []string          `yaml:"events,flow" json:"events"`
	JobTypes        []string          `yaml:"job_types,omitempty,flow" json:"job_types,omitempty"`
	SkipEmpty       bool              `yaml:"skip_empty,omitempty" json:"skip_empty,omitempty"`
	DebounceSeconds int               `yaml:"debounce_seconds,omitempty" json:"debounce_seconds,omitempty"`
	TimeoutSeconds  int               `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`
	URL             string            `yaml:"url,omitempty" json:"url,omitempty"`
	Method          string            `yaml:"method,omitempty" json:"method,omitempty"`
	Headers         map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Body            string            `yaml:"body,omitempty" json:"body,omitempty"`
	Secret          string            `yaml:"secret,omitempty" json:"secret,omitempty"`
	MaxAttempts     int               `yaml:"max_attempts,omitempty" json:"max_attempts,omitempty"`
	Command         string            `yaml:"command,omitempty" json:"command,omitempty"`
	Workdir         string            `yaml:"workdir,omitempty" json:"workdir,omitempty"`
}

// isLibraryPreset reports whether e was built from a library-refresh preset.
func (e Entry) isLibraryPreset() bool {
	p, ok := hookpreset.Find(e.Preset)
	return ok && p.Kind == hookpreset.Library
}

// Timeout returns the per-attempt timeout for e, defaulting to 30s when unset.
func (e Entry) Timeout() time.Duration {
	if e.TimeoutSeconds > 0 {
		return time.Duration(e.TimeoutSeconds) * time.Second
	}
	return hookTimeout
}

// SplitEntries separates read-only exec hooks from webhook hooks while
// preserving each group's relative order.
func SplitEntries(cfg Config) (execEntries, webhookEntries []Entry) {
	for _, e := range cfg.Entries {
		if e.Type == typeExec {
			execEntries = append(execEntries, e)
		} else if e.Type == typeWebhook {
			webhookEntries = append(webhookEntries, e)
		}
	}
	return execEntries, webhookEntries
}

// MergeConfig combines read-only exec entries (from hooks.yaml) with persisted
// webhook entries (from amdl.db). If a webhook shares a name with an exec
// entry, the exec entry wins and the colliding webhook name is returned so
// startup can log an error without failing to boot.
func MergeConfig(enabled bool, execEntries, webhookEntries []Entry) (Config, []string) {
	execNames := make(map[string]bool, len(execEntries))
	entries := make([]Entry, 0, len(execEntries)+len(webhookEntries))
	for _, e := range execEntries {
		execNames[e.Name] = true
		entries = append(entries, e)
	}
	var collisions []string
	for _, w := range webhookEntries {
		if execNames[w.Name] {
			collisions = append(collisions, w.Name)
			continue
		}
		entries = append(entries, w)
	}
	return Config{Enabled: enabled, Entries: entries}, collisions
}

// EncodeEntry serializes a webhook Entry as JSON for SQLite storage.
func EncodeEntry(e Entry) (json.RawMessage, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeEntry deserializes a webhook Entry from SQLite JSON.
func DecodeEntry(raw json.RawMessage) (Entry, error) {
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return Entry{}, err
	}
	return e, nil
}

func (e Entry) IsEnabled() bool {
	return e.Enabled == nil || *e.Enabled
}

func (e Entry) MatchesEvent(event string) bool {
	for _, ev := range e.Events {
		if ev == event {
			return true
		}
	}
	return false
}

func (e Entry) MatchesJobType(jobType string) bool {
	if len(e.JobTypes) == 0 {
		return true
	}
	for _, t := range e.JobTypes {
		if t == jobType {
			return true
		}
	}
	return false
}

// skipsRetries reports whether the entry was built from a notification
// preset, which tells a phone about a failure only once it is given up.
func (e Entry) skipsRetries() bool {
	p, ok := hookpreset.Find(e.Preset)
	return ok && p.Kind == hookpreset.Notify
}

func Default() Config {
	return Config{}
}

// LoadConfig reads and validates the hooks config file at path. A missing
// file is not an error: it is treated the same as an empty, disabled config
// so the backend runs with hooks off until the operator opts in.
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Default(), nil
		}
		return Default(), err
	}
	return ParseConfig(raw)
}

// ReloadExecFile reads path strictly for live reloading read-only exec hooks.
// Unlike LoadConfig, a missing or unreadable file is an error so an atomic
// editor save or temporary path glitch never silently clears active exec hooks.
// Only exec entries are returned; webhooks and the top-level enabled switch
// remain authoritative in SQLite.
func ReloadExecFile(path string) ([]Entry, error) {
	if strings.TrimSpace(path) == "" {
		return nil, &FileError{Err: fmt.Errorf("no hooks.yaml path configured")}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &FileError{Err: fmt.Errorf("hooks file not found")}
		}
		return nil, &FileError{Err: fmt.Errorf("could not read hooks file")}
	}
	cfg, err := ParseConfig(raw)
	if err != nil {
		// Avoid echoing raw command lines or header secrets from YAML parse
		// errors over the HTTP API.
		return nil, &FileError{Err: sanitizeReloadError(err)}
	}
	execEntries, _ := SplitEntries(cfg)
	return execEntries, nil
}

func sanitizeReloadError(err error) error {
	msg := err.Error()
	if strings.HasPrefix(msg, "removed hooks key(s)") {
		return err
	}
	if strings.HasPrefix(msg, "hooks.entries[") {
		// Keep only the entry prefix and field name so raw URLs, templates,
		// or secret values from hooks.yaml are never echoed over HTTP.
		if idx := strings.Index(msg, "]: "); idx > 0 {
			prefix := msg[:idx+3]
			rest := msg[idx+3:]
			if colon := strings.Index(rest, ":"); colon > 0 && colon < 32 {
				return fmt.Errorf("%s%s is invalid (check server logs or hooks.yaml)", prefix, strings.TrimSpace(rest[:colon]))
			}
			return fmt.Errorf("%sinvalid entry configuration (check server logs or hooks.yaml)", prefix)
		}
	}
	return fmt.Errorf("invalid YAML syntax or unknown field in hooks.yaml")
}

// ParseConfig decodes and validates the contents of a hooks.yaml.
func ParseConfig(raw []byte) (Config, error) {
	cfg := Default()
	if removed := removedKeys(raw); len(removed) > 0 {
		return cfg, fmt.Errorf("removed hooks key(s) %s; every hook now gets the payload, concurrency is fixed at %d per pool, and timeout_seconds is configured per entry, see %s",
			strings.Join(removed, ", "), maxConcurrent, config.UpgradeGuide)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, err
	}
	if err := cfg.validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// removedKeys lists the keys an older hooks.yaml may hold that no longer exist,
// so the startup error names them and points to the upgrade guide instead of
// the decoder's bare "field not found". Entries are named by hook name, or by
// position when the name is missing. A document that does not parse yields nil
// and the typed decoder reports it.
func removedKeys(raw []byte) []string {
	var doc struct {
		Entries []map[string]any `yaml:"entries"`
	}
	var top map[string]any
	if yaml.Unmarshal(raw, &top) != nil || yaml.Unmarshal(raw, &doc) != nil {
		return nil
	}
	var removed []string
	for _, key := range []string{"timeout_seconds", "max_concurrent"} {
		if _, ok := top[key]; ok {
			removed = append(removed, key)
		}
	}
	for i, entry := range doc.Entries {
		label := fmt.Sprintf("entries[%d]", i)
		if name, ok := entry["name"].(string); ok && name != "" {
			label = fmt.Sprintf("entries[%q]", name)
		}
		if _, ok := entry["send_payload"]; ok {
			removed = append(removed, label+".send_payload")
		}
	}
	return removed
}

// allowedEvents are the hook event names: download job lifecycle events plus
// non-job operational alert events.
var allowedEvents = map[string]struct{}{
	string(domain.EventJobQueued):    {},
	string(domain.EventJobFinished):  {},
	string(domain.EventJobFailed):    {},
	string(domain.EventJobCancelled): {},
	EventAccountAuthFailed:           {},
	EventLibrarySyncFailed:           {},
	EventDiskCheckIssues:             {},
}

var allowedJobTypes = map[string]struct{}{
	"song": {}, "album": {}, "playlist": {}, "artist": {}, "station": {}, "music-video": {},
}

func (c Config) validate() error {
	seenNames := map[string]bool{}
	for i, e := range c.Entries {
		label := fmt.Sprintf("hooks.entries[%d]", i)
		if strings.TrimSpace(e.Name) == "" {
			return fmt.Errorf("%s: name cannot be empty", label)
		}
		label = fmt.Sprintf("hooks.entries[%q]", e.Name)
		if seenNames[e.Name] {
			return fmt.Errorf("%s: duplicate hook name", label)
		}
		seenNames[e.Name] = true

		if e.Protocol != "" && (e.Type != typeExec || e.Protocol != ProtocolJSONL) {
			return fmt.Errorf("%s: protocol must be jsonl_v1 on exec only", label)
		}
		if e.Type != typeWebhook && e.Type != typeExec {
			return fmt.Errorf("%s: type must be one of %s, %s", label, typeWebhook, typeExec)
		}
		if len(e.Events) == 0 {
			return fmt.Errorf("%s: events must list at least one of %s", label, strings.Join(sortedKeys(allowedEvents), ", "))
		}
		hasCreation, hasTerminal := false, false
		for _, ev := range e.Events {
			if _, ok := allowedEvents[ev]; !ok {
				return fmt.Errorf("%s: unsupported event %q, must be one of %s", label, ev, strings.Join(sortedKeys(allowedEvents), ", "))
			}
			if ev == string(domain.EventJobQueued) {
				hasCreation = true
			} else if !IsSystemEvent(ev) {
				hasTerminal = true
			}
		}
		// A single entry firing on both creation and a terminal job event would
		// run twice for the same job, but the hook lifecycle events (and the
		// GET /downloads/{id} snapshot's SummarizeHooks) are keyed by hook name
		// alone, so the second run's result would overwrite the first's. System
		// events are not tied to a job and may combine freely.
		if hasCreation && hasTerminal {
			return fmt.Errorf("%s: job_queued (creation) cannot be combined with terminal events in one hook; define a separate entry for each", label)
		}
		for _, jt := range e.JobTypes {
			if _, ok := allowedJobTypes[jt]; !ok {
				return fmt.Errorf("%s: unsupported job type %q, must be one of %s", label, jt, strings.Join(sortedKeys(allowedJobTypes), ", "))
			}
		}
		if e.TimeoutSeconds < 0 {
			return fmt.Errorf("%s: timeout_seconds must be >= 0", label)
		}
		if e.DebounceSeconds < 0 || e.DebounceSeconds > maxDebounceSeconds {
			return fmt.Errorf("%s: debounce_seconds must be between 0 and %d", label, maxDebounceSeconds)
		}
		if e.MaxAttempts > maxAttemptsLimit {
			return fmt.Errorf("%s: max_attempts must be at most %d", label, maxAttemptsLimit)
		}
		switch e.Type {
		case typeWebhook:
			if time.Duration(e.TimeoutSeconds)*time.Second > maxWebhookTimeout {
				return fmt.Errorf("%s: timeout_seconds for webhook must be at most %d", label, int(maxWebhookTimeout/time.Second))
			}
			if strings.TrimSpace(e.URL) == "" {
				return fmt.Errorf("%s: url is required for type webhook", label)
			}
			if err := validateWebhookURL(e.URL); err != nil {
				return fmt.Errorf("%s: url: %w", label, err)
			}
			switch e.Method {
			case "", http.MethodGet, http.MethodPost, http.MethodPut:
			default:
				return fmt.Errorf("%s: method must be one of GET, POST, PUT", label)
			}
			if e.Method == http.MethodGet && e.Body != "" {
				return fmt.Errorf("%s: a GET request has no body", label)
			}
			if e.Method == http.MethodGet && e.Secret != "" {
				return fmt.Errorf("%s: secret cannot be used with GET requests", label)
			}
			if _, err := bodyTemplate(e.Body); err != nil {
				return fmt.Errorf("%s: body: %w", label, err)
			}
			for hk, hv := range e.Headers {
				if e.Secret != "" && strings.EqualFold(hk, SignatureHeader) {
					return fmt.Errorf("%s: header %q is reserved for HMAC signing when secret is set", label, hk)
				}
				if hasTemplateBraces(hv) {
					if _, err := bodyTemplate(hv); err != nil {
						return fmt.Errorf("%s: header %q has an invalid template", label, hk)
					}
				}
			}
			if _, ok := hookpreset.Find(e.Preset); e.Preset != "" && !ok {
				return fmt.Errorf("%s: unknown preset %q", label, e.Preset)
			}
			if e.DebounceSeconds > 0 && !e.isLibraryPreset() {
				return fmt.Errorf("%s: debounce_seconds is supported only for library refresh presets", label)
			}
		case typeExec:
			if time.Duration(e.TimeoutSeconds)*time.Second > maxExecTimeout {
				return fmt.Errorf("%s: timeout_seconds for exec must be at most %d", label, int(maxExecTimeout/time.Second))
			}
			if e.DebounceSeconds > 0 {
				return fmt.Errorf("%s: debounce_seconds is supported only for library refresh presets", label)
			}
			if e.Secret != "" {
				return fmt.Errorf("%s: secret is for type webhook", label)
			}
			if strings.TrimSpace(e.Command) == "" {
				return fmt.Errorf("%s: command is required for type exec", label)
			}
			if e.Method != "" || e.Body != "" || e.Preset != "" {
				return fmt.Errorf("%s: method, body and preset are for type webhook", label)
			}
		}
		// Non-positive max_attempts (<= 0) behaves as a single attempt,
		// matching the documented semantics and download.max_attempts.
	}
	return nil
}

// validateWebhookURL accepts only an absolute http or https URL with a host,
// so a typo fails startup instead of every run of the hook.
func validateWebhookURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q must be an absolute http or https URL", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("%q has no host", raw)
	}
	return nil
}

func sortedKeys(m map[string]struct{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
