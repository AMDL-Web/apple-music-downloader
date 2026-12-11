package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

// A running card shows the same number of rows from its first track to its
// last, so nothing below it moves as tracks start and finish.
func TestCardKeepsItsHeightWhileTracksRun(t *testing.T) {
	t.Parallel()
	m := sample(t)
	delete(m.jobs, "job_b")
	st := m.jobs["job_a"]
	heights := map[int]bool{}
	for done := 0; done <= 12; done++ {
		for i := range st.detail.Items {
			it := &st.detail.Items[i]
			switch {
			case i < done:
				it.Status, it.Progress, it.UpdatedAt = domain.ItemCompleted, full, at(i)
			case i == done:
				it.Status, it.Progress = domain.ItemDownloading, domain.ItemProgress{Resolved: true, Download: 0.5}
			default:
				it.Status, it.Progress = domain.ItemQueued, domain.ItemProgress{}
			}
		}
		heights[strings.Count(m.cards(100, 30), "\n")+1] = true
	}
	if len(heights) != 1 {
		t.Errorf("the card changes height as tracks finish: %v", heights)
	}
}

// Jobs created in the same instant keep the order they were first seen in.
func TestCardsKeepTheirOrder(t *testing.T) {
	t.Parallel()
	m := sample(t)
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("job_%02d", i)
		m.jobs[id] = &jobState{job: domain.Job{ID: id, Status: domain.JobRunning, CreatedAt: at(0)}}
		m.number(id)
	}
	first := strings.Join(m.activeIDs(), ",")
	m.jobs["job_b"].job.Status = domain.JobRunning
	for i := 0; i < 10; i++ {
		if got := strings.Join(m.activeIDs(), ","); got != first {
			t.Fatalf("card order changed:\n%s\n%s", first, got)
		}
	}
}

// A track working through saving and tagging must not reset the time left:
// the estimate reads the job's weighted progress, which only moves forward.
func TestTimeLeftSurvivesTracksFinishing(t *testing.T) {
	t.Parallel()
	m := sample(t)
	now := at(0)
	m.now = func() time.Time { return now }
	job := domain.Job{ID: "j", Status: domain.JobRunning, TotalItems: 2, StartedAt: &now}
	m.jobs["j"] = &jobState{job: job}
	got := domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1}
	remuxed := got
	remuxed.Remuxed = true
	verified := remuxed
	verified.Verified = true
	tagged := verified
	tagged.Tagged = true
	m.update(detailMsg{client.DownloadDetail{Job: job, Items: []domain.JobItem{
		{ID: "a", Index: 1, Status: domain.ItemRemuxing, Progress: got},
		{ID: "b", Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true}},
	}}})
	finish := []domain.JobItem{
		{ID: "a", Index: 1, Status: domain.ItemSaving, Progress: remuxed},
		{ID: "a", Index: 1, Status: domain.ItemSaving, Progress: verified},
		{ID: "a", Index: 1, Status: domain.ItemTagging, Progress: verified},
		{ID: "a", Index: 1, Status: domain.ItemTagging, Progress: tagged},
		{ID: "a", Index: 1, Status: domain.ItemCompleted, Progress: tagged},
	}
	id := int64(1)
	send := func(it domain.JobItem) {
		id++
		payload, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		m.update(eventMsg{domain.Event{ID: id, JobID: "j", ItemID: it.ID, Type: domain.EventItemProgress, Payload: payload}})
	}
	for step := 1; step <= 12; step++ {
		now = at(0).Add(time.Duration(step) * 2 * time.Second)
		send(domain.JobItem{ID: "b", Index: 2, Status: domain.ItemDownloading,
			Progress: domain.ItemProgress{Resolved: true, Download: float64(step) / 14}})
		if step <= len(finish) {
			send(finish[step-1])
		}
		if r := m.jobs["j"].rate.Remaining(); step >= 3 && r <= 0 {
			t.Fatalf("step %d: no time left while progress rises", step)
		}
	}
}

func TestETATickAgesAndClearsStalledCard(t *testing.T) {
	t.Parallel()
	m := newModel(context.Background(), func() {}, Options{})
	now := at(0)
	m.now = func() time.Time { return now }
	job := domain.Job{ID: "j", Title: "Album", Status: domain.JobRunning, TotalItems: 10}
	items := make([]domain.JobItem, 10)
	for i := range items {
		items[i] = domain.JobItem{ID: fmt.Sprintf("t%d", i+1), Index: i + 1, Status: domain.ItemWaitingDecrypt, Progress: domain.ItemProgress{Resolved: true, Download: 1}}
	}
	m.jobs["j"] = &jobState{job: job}
	_, cmd := m.Update(detailMsg{client.DownloadDetail{Job: job, Items: items}})
	if !m.etaTicking || cmd == nil {
		t.Fatalf("etaTick should arm when a running job is present")
	}
	doneProg := domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, Remuxed: true, Verified: true, Tagged: true, Saved: true}
	for i := range 4 {
		now = at(0).Add(time.Duration(i+1) * 2 * time.Second)
		it := domain.JobItem{ID: fmt.Sprintf("t%d", i+1), Index: i + 1, Status: domain.ItemCompleted, Progress: doneProg}
		payload, _ := json.Marshal(it)
		m.Update(eventMsg{domain.Event{ID: int64(i + 2), JobID: "j", ItemID: it.ID, Type: domain.EventItemProgress, Payload: payload}})
	}
	if card := m.card(m.theme, 100, "j", 0); !strings.Contains(card, "~12 s") {
		t.Fatalf("card before stall missing ~12 s:\n%s", card)
	}
	now = now.Add(35 * time.Second)
	_, cmd = m.Update(etaTickMsg{})
	if cmd == nil {
		t.Fatalf("etaTickMsg should reschedule while job is still running")
	}
	if card := m.card(m.theme, 100, "j", 0); strings.Contains(card, "~12 s") {
		t.Fatalf("stalled card still showed stale ETA after >30s:\n%s", card)
	}
	m.jobs["j"].job.Status = domain.JobCompleted
	_, cmd = m.Update(etaTickMsg{})
	if m.etaTicking || cmd != nil {
		t.Fatalf("etaTick should stop once no running jobs remain")
	}
}

func TestAlbumFallsBackToTotalItemsWhenDetailItemsPartial(t *testing.T) {
	t.Parallel()
	m := newModel(context.Background(), func() {}, Options{})
	p := 0.05
	st := &jobState{
		job: domain.Job{ID: "j", Status: domain.JobRunning, TotalItems: 96, Progress: &p},
		detail: &client.DownloadDetail{
			Items: []domain.JobItem{
				{ID: "t1", Index: 1, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 1}},
			},
		},
	}
	al := m.album(st)
	if al.Total != 96 || al.Percent != 5 || al.Live != 0.05 {
		t.Fatalf("partial detail album = %+v, want total=96 percent=5 live=0.05", al)
	}
}
