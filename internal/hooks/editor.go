package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"amdl/internal/domain"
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
	execEntries []Entry
	d           *Dispatcher
	mu          sync.Mutex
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
)

// FileError is kept for API error-mapping compatibility when a hooks file on
// disk fails to load.
type FileError struct{ Err error }

func (e *FileError) Error() string { return "hooks.yaml does not load: " + e.Err.Error() }
func (e *FileError) Unwrap() error { return e.Err }

// InvalidError is a write whose result fails hook validation.
type InvalidError struct{ Err error }

func (e *InvalidError) Error() string { return e.Err.Error() }
func (e *InvalidError) Unwrap() error { return e.Err }

// WebhookPatch is a write to one webhook entry. A nil field keeps the
// entry's value; a new entry starts from none, and from NewEvents when Events
// is nil.
type WebhookPatch struct {
	Enabled        *bool
	Events         *[]string
	NewEvents      []string
	Preset         *string
	JobTypes       *[]string
	SkipEmpty      *bool
	NewSkipEmpty   bool
	TimeoutSeconds *int
	MaxAttempts    *int
	Method         *string
	URL            *string
	Headers        *map[string]string
	Body           *string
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
			return false, nil, fmt.Errorf("decode webhook %q: %w", r.Name, err)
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
	}
	p.apply(&entry)
	entry.Name = name
	entry.Type = typeWebhook
	entry.Command = ""
	entry.Workdir = ""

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
	ctx, cancel := context.WithTimeout(ctx, entry.Timeout())
	defer cancel()
	return ed.d.runnerFor(entry).Run(ctx, entry, samplePayload(entry))
}

// samplePayload is what a test of entry sends: a finished one-track album
// named as a test, under entry's first event.
func samplePayload(entry Entry) Payload {
	now := time.Now().UTC()
	event := string(domain.EventJobFinished)
	if len(entry.Events) > 0 {
		event = entry.Events[0]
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
