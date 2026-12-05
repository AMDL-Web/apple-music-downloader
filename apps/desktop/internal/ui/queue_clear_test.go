package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

func TestQueueClearButtonAndConfirmDialog(t *testing.T) {
	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded && a.Store.QueueCount(1) > 0 })
	a.Go(ScreenQueue)
	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	for range 10 {
		run(func() bool { return true })
		tt.Frame()
	}
	if _, ok := tt.Find(locales.ActionClear()); !ok {
		t.Fatalf("expected Clear button on Queue bar; texts=%q", tt.Texts())
	}

	doneBefore := a.Store.QueueCount(2)
	if doneBefore == 0 {
		t.Fatalf("demo should seed completed records")
	}

	// Open the Clear popover menu and pick "Clear completed (N)".
	if err := tt.Click(locales.ActionClear()); err != nil {
		t.Fatalf("click Clear: %v", err)
	}
	tt.Frame()
	if err := tt.Click(locales.QueueClearCompletedItem(doneBefore)); err != nil {
		t.Fatalf("click Clear completed menu item: %v (texts=%q)", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText(locales.QueueClearCompletedTitle(doneBefore)) {
		t.Fatalf("expected completed clear dialog title; texts=%q", tt.Texts())
	}
	if !tt.HasText(locales.QueueClearHistoryBody()) {
		t.Fatalf("expected disk-files-stay warning copy in dialog")
	}

	// Cancel closes without clearing.
	if err := tt.Click(locales.ActionCancel()); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	tt.Frame()
	if a.clearOpen {
		t.Fatalf("Cancel should close clear dialog")
	}

	// Re-open via menu and confirm; demo backend removes completed records.
	if err := tt.Click(locales.ActionClear()); err != nil {
		t.Fatalf("re-open Clear: %v", err)
	}
	tt.Frame()
	if err := tt.Click(locales.QueueClearCompletedItem(doneBefore)); err != nil {
		t.Fatalf("re-pick Clear completed: %v", err)
	}
	tt.Frame()
	if err := tt.Click(locales.QueueClearConfirmCount(doneBefore)); err != nil {
		t.Fatalf("click Confirm: %v", err)
	}
	tt.Frame()
	run(func() bool { return a.Store.QueueCount(2) == 0 })
}
