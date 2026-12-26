package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"amdl/internal/domain"
	"amdl/internal/hookpreset"
)

// StoredWebhook is one persisted webhook row in amdl.db.
type StoredWebhook struct {
	Name      string
	Position  int
	EntryJSON json.RawMessage
}

// Store persists the hooks master switch and webhook entries in SQLite
// (amdl.db). Command (exec) hooks are never stored here.
type Store interface {
	LoadHooksState(ctx context.Context) (enabled bool, enabledSet bool, webhooks []StoredWebhook, err error)
	SetHooksEnabled(ctx context.Context, enabled bool) error
	UpsertWebhookHook(ctx context.Context, name string, entryJSON []byte) error
	DeleteWebhookHook(ctx context.Context, name string) (bool, error)
}

// Editor manages the hooks master switch and webhook entries in SQLite
// (amdl.db) and keeps the Dispatcher synchronized. Command (exec) entries
// loaded from a local hooks.yaml are held read-only: adding, changing,
// removing or testing one through the API is refused with ErrReadOnly.
type Editor struct {
	store       Store
	hooksPath   string
	execEntries []Entry
	d           *Dispatcher
	mu          sync.Mutex
}

// SetHooksPath sets the fixed startup hooks.yaml path used by ReloadExec.
func (ed *Editor) SetHooksPath(path string) {
	ed.mu.Lock()
	ed.hooksPath = path
	ed.mu.Unlock()
}

// NewEditor returns an Editor backed by store, preserving execEntries as
// immutable read-only command hooks, and applying every write to d.
func NewEditor(store Store, execEntries []Entry, d *Dispatcher) *Editor {
	ro := make([]Entry, 0, len(execEntries))
	for _, e := range execEntries {
		if e.Type == typeExec {
			ro = append(ro, e)
		}
	}
	return &Editor{store: store, execEntries: ro, d: d}
}

var (
	// ErrNotFound is a name no entry has.
	ErrNotFound = errors.New("no hook has this name")
	// ErrReadOnly is a write or test of a command hook.
	ErrReadOnly = errors.New("command hooks are edited in hooks.yaml itself")
	// ErrAlreadyExists is a conditional create-only write whose name already exists.
	ErrAlreadyExists = errors.New("a hook with this name already exists")
	// ErrConflict is a conditional If-Match write whose stored revision changed.
	ErrConflict = errors.New("hook has been modified concurrently")
)

// FileError is kept for API error-mapping compatibility when a hooks file on
// disk fails to load. Err is always sanitized to exclude raw YAML scalars,
// command lines, and secret values, keeping only line numbers, field paths,
// and error categories.
type FileError struct {
	Kind string
	Err  error
}

func (e *FileError) Error() string { return "hooks.yaml does not load: " + e.Err.Error() }
func (e *FileError) Unwrap() error { return e.Err }

// ExecDiagnostic describes non-secret diagnostic status for a configured
// read-only exec hook without exposing its raw command line or working directory.
type ExecDiagnostic struct {
	Name            string   `json:"name"`
	Enabled         bool     `json:"enabled"`
	Events          []string `json:"events"`
	ExecutableFound bool     `json:"executable_found"`
	ExecutableCode  string   `json:"executable_code,omitempty"`
	ExecutableError string   `json:"executable_error,omitempty"`
}

// InspectExec returns non-secret readiness diagnostics for a read-only exec
// entry by name, or false when no exec entry has that name.
func (ed *Editor) InspectExec(name string) (ExecDiagnostic, bool) {
	ed.mu.Lock()
	var (
		entry Entry
		found bool
	)
	for _, e := range ed.execEntries {
		if e.Name == name {
			entry = e
			found = true
			break
		}
	}
	ed.mu.Unlock()
	if !found {
		return ExecDiagnostic{}, false
	}
	diag := ExecDiagnostic{
		Name:            entry.Name,
		Enabled:         entry.IsEnabled(),
		Events:          slices.Clone(entry.Events),
		ExecutableFound: true,
	}
	if code, err := checkExecCommandExecutable(entry); err != nil {
		diag.ExecutableFound = false
		diag.ExecutableCode = code
		diag.ExecutableError = err.Error()
	}
	return diag, true
}

// ExecWarnings returns non-blocking readiness warnings for currently loaded
// enabled exec hooks.
func (ed *Editor) ExecWarnings() []ExecWarning {
	ed.mu.Lock()
	entries := slices.Clone(ed.execEntries)
	ed.mu.Unlock()
	return CheckExecWarnings(entries)
}

// InvalidError is a write whose result fails hook validation.
type InvalidError struct{ Err error }

func (e *InvalidError) Error() string { return e.Err.Error() }
func (e *InvalidError) Unwrap() error { return e.Err }

// WebhookPatch is a write to one webhook entry. A nil field keeps the
// entry's value; a new entry starts from none, and from NewEvents when Events
// is nil.
type WebhookPatch struct {
	CreateOnly         bool
	ExpectedRevision   string
	Enabled            *bool
	Events             *[]string
	NewEvents          []string
	Preset             *string
	JobTypes           *[]string
	SkipEmpty          *bool
	NewSkipEmpty       bool
	DebounceSeconds    *int
	NewDebounceSeconds int
	TimeoutSeconds     *int
	MaxAttempts        *int
	Method             *string
	URL                *string
	Headers            *map[string]string
	Body               *string
	Secret             *string
	ClearSecret        bool
}

func (p WebhookPatch) apply(e *Entry) {
	if p.Enabled != nil {
		on := *p.Enabled
		e.Enabled = &on
	}
	if p.Events != nil {
		e.Events = append([]string{}, (*p.Events)...)
	}
	if p.JobTypes != nil {
		e.JobTypes = append([]string{}, (*p.JobTypes)...)
	}
	if p.SkipEmpty != nil {
		e.SkipEmpty = *p.SkipEmpty
	}
	if p.DebounceSeconds != nil {
		e.DebounceSeconds = *p.DebounceSeconds
	}
	if p.TimeoutSeconds != nil {
		e.TimeoutSeconds = *p.TimeoutSeconds
	}
	if p.MaxAttempts != nil {
		e.MaxAttempts = *p.MaxAttempts
	}
	if p.Method != nil {
		e.Method = *p.Method
	}
	if p.URL != nil {
		e.URL = *p.URL
	}
	if p.Headers != nil {
		e.Headers = map[string]string{}
		for k, v := range *p.Headers {
			e.Headers[k] = v
		}
	}
	if p.Body != nil {
		e.Body = *p.Body
	}
	if p.ClearSecret {
		e.Secret = ""
	}
	if p.Secret != nil {
		e.Secret = *p.Secret
	}
	if p.Preset != nil {
		e.Preset = *p.Preset
	}
}

func (ed *Editor) isExec(name string) bool {
	return slices.ContainsFunc(ed.execEntries, func(e Entry) bool { return e.Name == name })
}

func (ed *Editor) loadLocked(ctx context.Context) (bool, []Entry, error) {
	enabled, _, rows, err := ed.store.LoadHooksState(ctx)
	if err != nil {
		return false, nil, err
	}
	webhooks := make([]Entry, 0, len(rows))
	for _, r := range rows {
		e, err := DecodeEntry(r.EntryJSON)
		if err != nil {
			return false, nil, fmt.Errorf("decode webhook %q: %w", SanitizeHookName(r.Name), err)
		}
		if e.Name == "" {
			e.Name = r.Name
		}
		e.Type = typeWebhook
		webhooks = append(webhooks, e)
	}
	return enabled, webhooks, nil
}

// SetEnabled sets the hooks master switch in SQLite and updates the dispatcher.
func (ed *Editor) SetEnabled(on bool) (Listing, error) {
	ed.mu.Lock()
	defer ed.mu.Unlock()
	ctx := context.Background()
	_, webhooks, err := ed.loadLocked(ctx)
	if err != nil {
		return Listing{}, err
	}
	if err := ed.store.SetHooksEnabled(ctx, on); err != nil {
		return Listing{}, err
	}
	cfg, _ := MergeConfig(on, ed.execEntries, webhooks)
	ed.d.SetConfig(cfg)
	return listingOf(cfg), nil
}

// PutWebhook creates or updates the webhook entry name in SQLite and updates
// the dispatcher.
func (ed *Editor) PutWebhook(name string, p WebhookPatch) (ListedEntry, error) {
	ed.mu.Lock()
	defer ed.mu.Unlock()
	if ed.isExec(name) {
		return ListedEntry{}, ErrReadOnly
	}
	ctx := context.Background()
	enabled, webhooks, err := ed.loadLocked(ctx)
	if err != nil {
		return ListedEntry{}, err
	}

	idx := slices.IndexFunc(webhooks, func(e Entry) bool { return e.Name == name })
	if p.CreateOnly && idx >= 0 {
		return ListedEntry{}, ErrAlreadyExists
	}
	if p.ExpectedRevision != "" {
		if idx < 0 {
			return ListedEntry{}, ErrNotFound
		}
		if EntryRevision(webhooks[idx]) != p.ExpectedRevision {
			return ListedEntry{}, ErrConflict
		}
	}
	entry := Entry{Name: name, Type: typeWebhook}
	if idx >= 0 {
		entry = webhooks[idx]
	} else {
		if p.Events == nil {
			entry.Events = append([]string{}, p.NewEvents...)
		}
		if p.SkipEmpty == nil {
			entry.SkipEmpty = p.NewSkipEmpty
		}
		if p.DebounceSeconds == nil {
			entry.DebounceSeconds = p.NewDebounceSeconds
		}
	}
	p.apply(&entry)
	// When replacing a library preset with a non-library target without an
	// explicit debounce_seconds, drop the stale debounce setting cleanly.
	if p.DebounceSeconds == nil && !entry.isLibraryPreset() && entry.DebounceSeconds > 0 {
		entry.DebounceSeconds = 0
	}
	entry.Name = name
	entry.Type = typeWebhook
	entry.Command = ""
	entry.Workdir = ""

	if err := upgradeLegacyNotifyTemplate(&entry); err != nil {
		return ListedEntry{}, &InvalidError{Err: err}
	}

	nextWebhooks := slices.Clone(webhooks)
	if idx >= 0 {
		nextWebhooks[idx] = entry
	} else {
		nextWebhooks = append(nextWebhooks, entry)
	}
	cfg, _ := MergeConfig(enabled, ed.execEntries, nextWebhooks)
	if err := cfg.validate(); err != nil {
		return ListedEntry{}, &InvalidError{Err: err}
	}

	raw, err := EncodeEntry(entry)
	if err != nil {
		return ListedEntry{}, err
	}
	if err := ed.store.UpsertWebhookHook(ctx, name, raw); err != nil {
		return ListedEntry{}, err
	}
	ed.d.SetConfig(cfg)
	return listedEntry(entry), nil
}

// Delete removes the webhook entry name from SQLite and updates the dispatcher.
func (ed *Editor) Delete(name string) error {
	ed.mu.Lock()
	defer ed.mu.Unlock()
	if ed.isExec(name) {
		return ErrReadOnly
	}
	ctx := context.Background()
	deleted, err := ed.store.DeleteWebhookHook(ctx, name)
	if err != nil {
		return err
	}
	if !deleted {
		return ErrNotFound
	}
	enabled, webhooks, err := ed.loadLocked(ctx)
	if err != nil {
		return err
	}
	cfg, _ := MergeConfig(enabled, ed.execEntries, webhooks)
	ed.d.SetConfig(cfg)
	return nil
}

// Test sends the webhook entry name once with a sample payload of its first
// event, returning any delivery error. Command entries are refused.
func (ed *Editor) Test(ctx context.Context, name string) error {
	return ed.sendOnce(ctx, name, nil)
}

// Replay sends the webhook entry name once with payload (typically
// reconstructed from a terminal job's current database records). Command
// entries are refused with ErrReadOnly, matching Test.
func (ed *Editor) Replay(ctx context.Context, name string, payload Payload) error {
	return ed.sendOnce(ctx, name, &payload)
}

func (ed *Editor) sendOnce(ctx context.Context, name string, custom *Payload) error {
	ed.mu.Lock()
	if ed.isExec(name) {
		ed.mu.Unlock()
		return ErrReadOnly
	}
	_, webhooks, err := ed.loadLocked(ctx)
	ed.mu.Unlock()
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(webhooks, func(e Entry) bool { return e.Name == name })
	if idx < 0 {
		return ErrNotFound
	}
	entry := webhooks[idx]
	payload := samplePayload(entry)
	if custom != nil {
		payload = *custom
	}
	ctx, cancel := context.WithTimeout(ctx, entry.Timeout())
	defer cancel()
	return ed.d.runnerFor(entry).Run(ctx, entry, payload)
}

// ReloadExec reloads read-only exec entries from the startup hooks.yaml path
// atomically under the editor lock. Missing/invalid files or new name
// collisions with existing SQLite webhooks are refused while keeping the
// previous configuration active.
func (ed *Editor) ReloadExec(ctx context.Context) (Listing, error) {
	ed.mu.Lock()
	defer ed.mu.Unlock()
	execEntries, err := ReloadExecFile(ed.hooksPath)
	if err != nil {
		return Listing{}, err
	}
	enabled, webhooks, err := ed.loadLocked(ctx)
	if err != nil {
		return Listing{}, err
	}
	cfg, collisions := MergeConfig(enabled, execEntries, webhooks)
	if len(collisions) > 0 {
		safe := make([]string, len(collisions))
		for i, name := range collisions {
			safe[i] = SanitizeHookName(name)
		}
		return Listing{}, &InvalidError{Err: fmt.Errorf("reload refused: exec hook name(s) collide with existing webhook(s): %s", strings.Join(safe, ", "))}
	}
	if err := cfg.validate(); err != nil {
		return Listing{}, &InvalidError{Err: err}
	}
	ed.execEntries = execEntries
	ed.d.SetConfig(cfg)
	return listingOf(cfg), nil
}

// upgradeLegacyNotifyTemplate ensures an existing notification preset entry
// persisted before system events existed can render system alerts cleanly when
// the user adds a system event subscription without replacing the service.
func upgradeLegacyNotifyTemplate(entry *Entry) error {
	if !slices.ContainsFunc(entry.Events, IsSystemEvent) {
		return nil
	}
	if entry.Preset == "" || entry.Preset == "custom" {
		return nil
	}
	p, ok := hookpreset.Find(entry.Preset)
	if !ok || p.Kind != hookpreset.Notify {
		return nil
	}
	if strings.Contains(entry.Body, hookpreset.Message) {
		return nil
	}
	if strings.Contains(entry.Body, hookpreset.LegacyMessage) {
		entry.Body = strings.Replace(entry.Body, hookpreset.LegacyMessage, hookpreset.Message, 1)
		return nil
	}
	return fmt.Errorf("hooks.entries[%q]: replace this notification hook to subscribe to system events", SanitizeHookName(entry.Name))
}

// samplePayload is what a test of entry sends: a finished one-track album
// named as a test, or a sample system alert when entry's first event is a
// system event.
func samplePayload(entry Entry) Payload {
	now := time.Now().UTC()
	event := string(domain.EventJobFinished)
	if len(entry.Events) > 0 {
		event = entry.Events[0]
	}
	switch event {
	case EventAccountAuthFailed:
		return Payload{
			Event:     event,
			Timestamp: now.Format(time.RFC3339),
			System: &SystemPayload{Account: &AccountAlertPayload{
				AccountID: "test-account", AccountName: "amdl", Region: "us",
				Reason: "session_expired", NeedsLogin: true,
			}},
		}
	case EventLibrarySyncFailed:
		return Payload{
			Event:     event,
			Timestamp: now.Format(time.RFC3339),
			System: &SystemPayload{LibrarySync: &LibrarySyncAlertPayload{
				AccountID: "test-account", AccountName: "amdl", Region: "us",
				Error: "test library sync error",
			}},
		}
	case EventDiskCheckIssues:
		return Payload{
			Event:     event,
			Timestamp: now.Format(time.RFC3339),
			System: &SystemPayload{DiskCheck: &DiskCheckAlertPayload{
				CheckID: "check_test", Trigger: "manual", Scope: "all",
				Checked: 10, Missing: 1,
			}},
		}
	}
	payload := Payload{Event: event, Timestamp: now.Format(time.RFC3339), Job: JobPayload{
		ID: "job_test", Input: "https://music.apple.com/", Type: "album",
		Title: "Test from amdl", ArtistName: "amdl", Status: "completed",
		TotalItems: 1, CompletedItems: 1, StartedAt: &now, FinishedAt: &now,
	}}
	if event == string(domain.EventJobQueued) {
		payload.Job.Title, payload.Job.ArtistName, payload.Job.Status = "", "", "queued"
		payload.Job.TotalItems, payload.Job.CompletedItems, payload.Job.StartedAt, payload.Job.FinishedAt = 0, 0, nil, nil
		return payload
	}
	payload.Items = []ItemPayload{{ID: "item_test", Title: "Test track", Artist: "amdl", Album: "Test from amdl", Status: "completed", Codec: "alac"}}
	return payload
}
