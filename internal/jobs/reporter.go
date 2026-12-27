package jobs

import (
	"context"
	"encoding/json"
	"time"

	"amdl/internal/domain"
	"amdl/internal/ids"
)

// HasCompletionHook reports whether any enabled post-download hook is
// subscribed to job_finished for job. ProcessJob's in-memory job snapshot does
// not carry SQLite-derived CompletedItems, so CompletedItems is treated as at
// least 1 when evaluating SkipEmpty hooks right after audio completion.
func (m *Manager) HasCompletionHook(job domain.Job) bool {
	if m == nil {
		return false
	}
	if job.CompletedItems <= 0 {
		job.CompletedItems = 1
	}
	return m.hooks.WouldDispatch(hookEventForStatus(domain.JobCompleted), job)
}

func (m *Manager) SetJob(ctx context.Context, job *domain.Job) error {
	job.UpdatedAt = time.Now().UTC()
	return m.store.UpdateJob(ctx, *job)
}

func (m *Manager) SetJobMotionArtwork(ctx context.Context, jobID string, art domain.MotionArtwork) (bool, error) {
	return m.store.SetJobMotionArtwork(ctx, jobID, art)
}

func (m *Manager) AddItem(ctx context.Context, item *domain.JobItem) error {
	now := time.Now().UTC()
	item.CreatedAt = now
	item.UpdatedAt = now
	if item.ID == "" {
		item.ID = ids.NewID("item")
	}
	return m.store.CreateItem(ctx, *item)
}

// AddItems inserts items in one transaction, populating timestamps and missing IDs.
func (m *Manager) AddItems(ctx context.Context, items []domain.JobItem) error {
	if len(items) == 0 {
		return nil
	}
	now := time.Now().UTC()
	for i := range items {
		items[i].CreatedAt = now
		items[i].UpdatedAt = now
		if items[i].ID == "" {
			items[i].ID = ids.NewID("item")
		}
	}
	return m.store.CreateItems(ctx, items)
}

func (m *Manager) UpdateItem(ctx context.Context, item *domain.JobItem) error {
	item.UpdatedAt = time.Now().UTC()
	m.recordLiveNotice(*item)
	return m.store.UpdateItem(ctx, *item)
}

func (m *Manager) RemoveItem(ctx context.Context, itemID string) error {
	return m.store.DeleteItem(ctx, itemID)
}

// RemoveItems removes all items in itemIDs in batched statements.
func (m *Manager) RemoveItems(ctx context.Context, itemIDs []string) error {
	return m.store.DeleteItems(ctx, itemIDs)
}

func (m *Manager) ListItems(ctx context.Context, jobID string) ([]domain.JobItem, error) {
	items, err := m.store.ListItems(ctx, jobID)
	if err != nil {
		return nil, err
	}
	m.AttachLiveNotices(items)
	return items, nil
}

func (m *Manager) Event(ctx context.Context, ev domain.Event) error {
	if len(ev.Payload) == 0 && ev.Message != "" {
		ev.Payload, _ = json.Marshal(map[string]string{"message": ev.Message})
	}
	stored, err := m.store.AddEvent(ctx, ev)
	if err != nil {
		return err
	}
	m.hub.Publish(stored)
	return nil
}

// PublishItemProgress updates item (stamping UpdatedAt first so buildEvent
// marshals the exact persisted timestamp) and records its event in one SQLite
// transaction, then publishes the stored event to the hub.
func (m *Manager) PublishItemProgress(ctx context.Context, item *domain.JobItem, buildEvent func() domain.Event) error {
	item.UpdatedAt = time.Now().UTC()
	m.recordLiveNotice(*item)
	ev := buildEvent()
	if len(ev.Payload) == 0 && ev.Message != "" {
		ev.Payload, _ = json.Marshal(map[string]string{"message": ev.Message})
	}
	stored, err := m.store.UpdateItemAndAddEvent(ctx, *item, ev)
	if err != nil {
		return err
	}
	m.hub.Publish(stored)
	return nil
}

// CancelUnfinishedItemsWithEvents cancels all unfinished items of jobID in one
// bulk UPDATE and persists all accompanying events in the same transaction,
// publishing each stored event to the hub.
func (m *Manager) CancelUnfinishedItemsWithEvents(ctx context.Context, jobID, message string, updatedAt time.Time, events []domain.Event) error {
	m.clearJobLiveNotices(jobID)
	stored, err := m.store.CancelUnfinishedItemsWithEvents(ctx, jobID, message, updatedAt, events)
	if err != nil {
		return err
	}
	for _, ev := range stored {
		m.hub.Publish(ev)
	}
	return nil
}
