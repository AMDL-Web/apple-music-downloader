package domain

import (
	"encoding/json"
	"time"
)

// EventType names a persisted job event. The values are wire contract: the
// type field of Event, the SSE event name on a per-job stream, the EventType
// enum in internal/api/openapi.yaml, and, for job_queued and the three terminal
// job types, the hook event names in hooks.yaml.
type EventType string

// Job lifecycle events. Their payload is the public Job snapshot plus
// "message"; job_deleted has no payload.
const (
	EventJobQueued  EventType = "job_queued"
	EventJobStarted EventType = "job_started"
	// EventJobRetried is not emitted since 2.0, where a retry is a new run;
	// it stays so 1.x event rows still decode.
	EventJobRetried   EventType = "job_retried"
	EventJobRecovered EventType = "job_recovered"
	EventJobFinished  EventType = "job_finished"
	EventJobFailed    EventType = "job_failed"
	EventJobCancelled EventType = "job_cancelled"
	// EventJobMoved records a queued job's new place in the run order; its
	// payload's queue_order is the new value. A move records it for the moved
	// job, and a renumbering of the queue for every job whose value changed.
	EventJobMoved EventType = "job_moved"
	// EventJobDeleted is the tombstone Store.DeleteJob persists in the same
	// transaction that removes the job and its other events, so the overview
	// feed replays a deletion from a cursor like any other milestone.
	EventJobDeleted EventType = "job_deleted"
)

// RequeueCause is the "cause" field of a 1.x job_retried payload: what put
// the finished job back in the queue. The payload also carries "force_overwrite",
// whether the job's overrides force overwriting files on disk.
type RequeueCause string

const (
	// RequeueRetry is POST /downloads/{id}/retry of a failed or cancelled job.
	RequeueRetry RequeueCause = "retry"
	// RequeueResubmit is a new submission of a link whose canonical key
	// already has a finished job; that job runs again under the same id.
	RequeueResubmit RequeueCause = "resubmit"
)

// Input resolution events.
const (
	EventResolvedInput EventType = "resolved_input"
	// EventMotionArtworkResolved carries no payload: the animated-cover fields
	// reach clients through the next job snapshot.
	EventMotionArtworkResolved EventType = "motion_artwork_resolved"
	EventStandaloneCoverFailed EventType = "standalone_cover_failed"
)

// Item events. Their payload is the public JobItem snapshot plus event fields.
const (
	// EventItemProgress is the only high-frequency type; its phase is the item
	// status. Store.FinalizeJob deletes a job's item_progress events when the
	// job reaches a terminal status.
	EventItemProgress  EventType = "item_progress"
	EventItemCompleted EventType = "item_completed"
	EventItemFailed    EventType = "item_failed"
	EventItemSkipped   EventType = "item_skipped"
	// EventItemUnavailable ends an item whose slot the track does not offer
	// (the codec, or the account storefront); the slot is unavailable.
	EventItemUnavailable EventType = "item_unavailable"
	// EventLyricsRefreshed ends an item of a lyrics reset: the lyrics were
	// fetched again and written into the file and its sidecars.
	EventLyricsRefreshed EventType = "lyrics_refreshed"
	// EventItemOverwrite is not emitted since 2.0; it stays so 1.x event
	// rows still decode.
	EventItemOverwrite EventType = "item_overwrite"
)

// Codec and retry events. phase is the codec, or the operation when no codec
// applies; retries inside a codec attempt are operation_* with phase = codec.
const (
	EventCodecSelected EventType = "codec_selected"
	EventCodecFallback EventType = "codec_fallback"
	EventCodecFailed   EventType = "codec_failed"
	EventALACRepaired  EventType = "alac_repaired"
	// EventIntegrityOverruled is no longer emitted now that integrity
	// verification runs exclusively in pure Go; it stays so historical event
	// rows still decode.
	EventIntegrityOverruled EventType = "integrity_overruled"
	EventOperationRetry     EventType = "operation_retry"
	EventOperationExhausted EventType = "operation_exhausted"
	EventOperationRecovered EventType = "operation_recovered"
	// EventLoadBalanced records same-region and cross-region load balancing
	// milestones (activation and end-of-job summary) for a job.
	EventLoadBalanced EventType = "load_balanced"
)

// EventRecordChanged says a record changed outside its runs: it was paused,
// resumed, reset, added to, asked for again, deleted or had files found
// missing. It belongs to no job (job_id is empty); its payload is
// RecordChange. A record keeps only its latest one, so the overview feed
// sends a record's state once per change instead of replaying its history.
const EventRecordChanged EventType = "record_changed"

// RecordChange is the payload of record_changed: the record it names.
type RecordChange struct {
	ResourceKind ResourceKind `json:"resource_kind"`
	ResourceID   string       `json:"resource_id"`
}

// Hook events, recorded by the hook dispatcher; phase is the hook name.
const (
	EventHookFileUpdated EventType = "hook_file_updated"
	EventHookNotice      EventType = "hook_notice"
	EventHookStarted     EventType = "hook_started"
	EventHookSucceeded   EventType = "hook_succeeded"
	EventHookFailed      EventType = "hook_failed"
)

// EventTypes is every event type the backend emits. The EventType enum in
// internal/api/openapi.yaml and the Events section of docs/api.md list the
// same set; a test in internal/api compares them.
var EventTypes = []EventType{
	EventJobQueued, EventJobStarted, EventJobRetried, EventJobRecovered,
	EventJobFinished, EventJobFailed, EventJobCancelled, EventJobMoved, EventJobDeleted,
	EventResolvedInput, EventMotionArtworkResolved, EventStandaloneCoverFailed,
	EventItemProgress, EventItemCompleted, EventItemFailed, EventItemSkipped, EventItemUnavailable, EventLyricsRefreshed, EventItemOverwrite,
	EventCodecSelected, EventCodecFallback, EventCodecFailed, EventALACRepaired, EventIntegrityOverruled,
	EventOperationRetry, EventOperationExhausted, EventOperationRecovered, EventLoadBalanced,
	EventHookStarted, EventHookSucceeded, EventHookFailed, EventHookNotice, EventHookFileUpdated,
	EventRecordChanged,
}

// HookEventTypes are the events the hook dispatcher records for one hook
// execution. Store.ListHookEvents filters on exactly this set and
// SummarizeHooks folds it.
var HookEventTypes = []EventType{EventHookStarted, EventHookSucceeded, EventHookFailed}

// Event is one persisted job event. ID is the stream resume cursor and only
// ever increases.
type Event struct {
	ID     int64     `json:"id"`
	JobID  string    `json:"job_id"`
	ItemID string    `json:"item_id,omitempty"`
	Type   EventType `json:"type"`
	Phase  string    `json:"phase,omitempty"`
	// Message is a human-readable summary and may change between releases.
	Message string `json:"message,omitempty"`
	// Payload is a JSON object (stored as TEXT); nil when the event has none.
	Payload   json.RawMessage `json:"payload,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// MarshalEventPayload serializes a public API snapshot (Job or JobItem) and
// overlays event-specific fields on the resulting JSON object, so an event's
// payload carries the same fields as the REST representation of that
// snapshot. It returns nil when
// the snapshot or a field cannot be encoded as a JSON object.
func MarshalEventPayload(snapshot any, fields map[string]any) json.RawMessage {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return nil
	}
	payload := make(map[string]json.RawMessage)
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	for key, value := range fields {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil
		}
		payload[key] = encoded
	}
	raw, err = json.Marshal(payload)
	if err != nil {
		return nil
	}
	return raw
}

// HookState is the snapshot-shaped view of one post-download hook's latest
// known status, derived from the hook events the dispatcher records, so
// GET /downloads/{id} conveys what the event stream pushes incrementally.
type HookState struct {
	Name   string `json:"name"`
	Status string `json:"status"` // running | succeeded | failed | interrupted
	Error  string `json:"error,omitempty"`
}

// SummarizeHooks folds a job's hook events (ordered by id) into one HookState
// per hook name, keeping each hook's latest event as its status. stillRunning
// is the dispatcher's live in-flight signal for the job: a hook whose last
// recorded event is hook_started but with no execution in flight anymore
// (e.g. the process restarted mid-hook, so its terminal event will never
// arrive) is reported as "interrupted" rather than left "running" forever.
func SummarizeHooks(events []Event, stillRunning bool) []HookState {
	var order []string
	latest := map[string]Event{}
	for _, ev := range events {
		switch ev.Type {
		case EventHookStarted, EventHookSucceeded, EventHookFailed:
		default:
			continue
		}
		if _, seen := latest[ev.Phase]; !seen {
			order = append(order, ev.Phase)
		}
		latest[ev.Phase] = ev
	}
	out := make([]HookState, 0, len(order))
	for _, name := range order {
		ev := latest[name]
		state := HookState{Name: name}
		switch ev.Type {
		case EventHookSucceeded:
			state.Status = "succeeded"
		case EventHookFailed:
			state.Status = "failed"
			state.Error = ev.Message
		default: // hook_started
			if stillRunning {
				state.Status = "running"
			} else {
				state.Status = "interrupted"
			}
		}
		out = append(out, state)
	}
	return out
}

// OverviewMilestones are the event types that change how a job appears in the
// GET /downloads list: its existence, status, place in the run order,
// resolved title and total_items, item counters, or the artwork it is drawn
// with. The overview feed wakes on
// and replays only these, never the per-item detail events (item_progress,
// codec_selected, retries, ...). Store.ListMilestoneEventsAfterLimit builds its
// SQL filter from this slice and IsOverviewMilestone tests the same set.
//
// motion_artwork_resolved is here because the animated cover routinely lands
// after the job is terminal and its per-job stream has closed; the overview
// feed is then the only channel that can announce it.
var OverviewMilestones = []EventType{
	EventJobQueued,
	EventJobRecovered,
	EventJobRetried,
	EventJobStarted,
	EventJobMoved,
	EventResolvedInput,
	EventMotionArtworkResolved,
	EventItemCompleted,
	EventItemSkipped,
	EventItemUnavailable,
	EventLyricsRefreshed,
	EventItemFailed,
	EventJobFinished,
	EventJobFailed,
	EventJobCancelled,
	EventJobDeleted,
	EventRecordChanged,
}

var overviewMilestones = func() map[EventType]struct{} {
	m := make(map[EventType]struct{}, len(OverviewMilestones))
	for _, t := range OverviewMilestones {
		m[t] = struct{}{}
	}
	return m
}()

// IsOverviewMilestone reports whether an event of this type is one of
// OverviewMilestones, i.e. whether it should wake the GET /downloads overview
// feed.
func IsOverviewMilestone(eventType EventType) bool {
	_, ok := overviewMilestones[eventType]
	return ok
}

// StateDomain names a control-plane state domain whose REST snapshot clients
// refresh on demand when the backend broadcasts a state_invalidated beacon
// over GET /api/v1/downloads/events.
type StateDomain string

const (
	StateDownloads    StateDomain = "downloads"
	StateLibrary      StateDomain = "library"
	StateAccounts     StateDomain = "accounts"
	StateConfig       StateDomain = "config"
	StateWrapper      StateDomain = "wrapper"
	StateLibrarySync  StateDomain = "library_sync"
	StateHooks        StateDomain = "hooks"
	StateRules        StateDomain = "rules"
	StateStats        StateDomain = "stats"
	StateLogs         StateDomain = "logs"
	StateSystem       StateDomain = "system"
	StateUpgrades     StateDomain = "upgrades"
	StateThemes       StateDomain = "themes"
	StateDRM          StateDomain = "drm"
	StateCloudLibrary StateDomain = "cloud_library"
)

// StateDomains is every control-plane invalidation domain the backend emits.
// The StateDomain enum in internal/api/openapi.yaml lists the same set.
var StateDomains = []StateDomain{
	StateDownloads, StateLibrary,
	StateAccounts,
	StateConfig,
	StateWrapper,
	StateLibrarySync,
	StateHooks,
	StateRules,
	StateStats,
	StateLogs,
	StateSystem,
	StateUpgrades,
	StateThemes,
	StateDRM,
	StateCloudLibrary,
}

// StateInvalidation is the payload of a state_invalidated feed message: the
// control-plane domain that changed and its process-monotonic revision.
type StateInvalidation struct {
	Domain StateDomain `json:"domain"`
	Rev    uint64      `json:"rev"`
}

// DownloadFeedMessage is one push on the overview (GET /downloads) feed. Type
// is download_upserted (Job carries the affected job's latest snapshot),
// download_deleted (only JobID is set), resource_updated (Resource is the
// record), resource_deleted (the record named by ResourceKind and
// ResourceID is gone), check_updated, or state_invalidated (Invalidation names
// a control-plane domain whose REST snapshot changed). StatusCounts is the
// current global summary after the change. EventID is the persisted-event
// cursor a client hands back to resume.
type DownloadFeedMessage struct {
	Type  string `json:"type"`
	Job   *Job   `json:"job,omitempty"`
	JobID string `json:"job_id,omitempty"`
	// ResourceKind, ResourceID and Resource are set on resource_updated:
	// the record (an AlbumResource or PlaylistResource) a run downloads
	// for, or one that changed outside its runs. resource_deleted sets only
	// ResourceKind and ResourceID.
	ResourceKind ResourceKind `json:"resource_kind,omitempty"`
	ResourceID   string       `json:"resource_id,omitempty"`
	Resource     any          `json:"resource,omitempty"`
	// Check is set on check_updated.
	Check *CheckRun `json:"check,omitempty"`
	// Invalidation is set on state_invalidated.
	Invalidation *StateInvalidation `json:"invalidation,omitempty"`
	EventID      int64              `json:"event_id,omitempty"`
	StatusCounts JobStatusCounts    `json:"status_counts"`
}

// ActiveRun is a transient command execution, never an events row.
type ActiveRun struct {
	Hook      string    `json:"hook"`
	JobID     string    `json:"job_id"`
	StartedAt time.Time `json:"started_at"`
	Current   int       `json:"current"`
	Total     int       `json:"total"`
	Message   string    `json:"message"`
	UpdatedAt time.Time `json:"updated_at"`
}
