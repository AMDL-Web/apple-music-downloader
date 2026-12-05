package ui

import (
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

type clearKind int

const (
	clearKindQueue clearKind = iota + 1
	clearKindCompleted
	clearKindFailed
	clearKindAll
)

type queueClearAsk struct {
	kind           clearKind
	count          int
	running        int
	includeRunning bool
}

// clearMenuButton renders the Queue toolbar's Clear popover menu button when
// there is at least one queued, running, or historical entry to clear.
func (a *App) clearMenuButton(c *ui.Context, k *Tokens, compact bool) {
	counts := a.Store.QueueClearCounts()
	queuedTotal := counts.Queued + counts.Pending
	hasQueue := queuedTotal > 0 || counts.Running > 0
	hasHistory := counts.Done > 0 || counts.Failed > 0 || counts.History > 0
	if !hasQueue && !hasHistory {
		return
	}
	menu := func(m *ui.Menu) {
		if counts.Done > 0 {
			if m.Item(locales.QueueClearCompletedItem(counts.Done)).Chosen() {
				a.askClear(queueClearAsk{kind: clearKindCompleted, count: counts.Done})
			}
		}
		if counts.Failed > 0 {
			if m.Item(locales.QueueClearFailedItem(counts.Failed)).Chosen() {
				a.askClear(queueClearAsk{kind: clearKindFailed, count: counts.Failed})
			}
		}
		if queuedTotal > 0 {
			if m.Item(locales.QueueClearQueueItem(queuedTotal)).Chosen() {
				a.askClear(queueClearAsk{kind: clearKindQueue, count: queuedTotal, running: counts.Running})
			}
		} else if counts.Running > 0 {
			if m.Item(locales.QueueStopRunningItem(counts.Running)).Chosen() {
				a.askClear(queueClearAsk{kind: clearKindQueue, count: counts.Running, running: counts.Running, includeRunning: true})
			}
		}
		if counts.History > 0 {
			if counts.Done > 0 || counts.Failed > 0 || hasQueue {
				m.Separator()
			}
			if m.Item(locales.QueueClearAllHistoryItem(counts.History)).Chosen() {
				a.askClear(queueClearAsk{kind: clearKindAll, count: counts.History})
			}
		}
	}
	b := ui.ButtonBase(c.Key("queue-clear")).Height(30).PaddingX(10).Gap(5).Radius(radiusControl).
		AlignItems(ui.Center).Justify(ui.Center).Background(k.Raise).Border(1, k.Line2).
		Label(locales.ActionClear())
	if b.Hovered() {
		b.Opacity(0.92)
	}
	b.PopoverMenuButton(menu)
	b.Cursor(ui.CursorPointer).Children(func() {
		ui.Icon(c, icTrash).FontSize(13).TextColor(k.Muted)
		if !compact {
			ui.Text(c, locales.ActionClear()).FontSize(12.5).FontWeight(500).TextColor(k.Fg).SingleLine()
		}
		ui.Icon(c, icChevron).FontSize(11).TextColor(k.Muted)
	})
}

func (a *App) askClear(ask queueClearAsk) {
	a.clearAsk = &ask
	a.clearOpen = true
}

// clearDialog confirms a bulk queue or history clear action; files on disk
// are never deleted.
func (a *App) clearDialog(c *ui.Context, k *Tokens) {
	ask := a.clearAsk
	if ask == nil {
		return
	}
	ui.DialogBase(c.Key("clear-queue-history"), &a.clearOpen, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.45))
		panel.Width(440).Padding(padCard).Gap(12).Radius(radiusCard).Background(k.Raise).Border(1, k.Line2).Shadow(0, 18, 48, 0, ui.RGBA(0, 0, 0, 0.4))

		var title, body, confirmLabel string
		switch ask.kind {
		case clearKindQueue:
			if ask.count == ask.running && ask.includeRunning && a.Store.QueueClearCounts().Queued+a.Store.QueueClearCounts().Pending == 0 {
				title = locales.QueueStopRunningTitle(ask.running)
				confirmLabel = locales.QueueClearConfirmStop()
			} else {
				title = locales.QueueClearQueueTitle(ask.count)
				confirmLabel = locales.QueueClearConfirmQueue()
			}
			body = locales.QueueClearQueueBody()
		case clearKindCompleted:
			title = locales.QueueClearCompletedTitle(ask.count)
			body = locales.QueueClearHistoryBody()
			confirmLabel = locales.QueueClearConfirmCount(ask.count)
		case clearKindFailed:
			title = locales.QueueClearFailedTitle(ask.count)
			body = locales.QueueClearHistoryBody()
			confirmLabel = locales.QueueClearConfirmCount(ask.count)
		case clearKindAll:
			title = locales.QueueClearAllHistoryTitle(ask.count)
			body = locales.QueueClearHistoryBody()
			confirmLabel = locales.QueueClearConfirmCount(ask.count)
		}

		ui.Text(c, title).FontSize(15).FontWeight(650).MaxLines(2).Ellipsis("…")
		ui.Text(c, body).FontSize(12.5).TextColor(k.Muted).LineHeight(1.5)

		if ask.kind == clearKindQueue && ask.running > 0 && a.Store.QueueClearCounts().Queued+a.Store.QueueClearCounts().Pending > 0 {
			ui.Row(c).Padding(8, 10).Gap(10).Radius(radiusControl).Background(k.Wash).AlignItems(ui.Center).Children(func() {
				ui.Text(c, locales.QueueClearIncludeRunning(ask.running)).FontSize(12.5).TextColor(k.Fg).Grow(1)
				toggle(c, k, "clear-include-running", &ask.includeRunning, locales.QueueClearIncludeRunning(ask.running))
			})
		}

		ui.Row(c).Gap(8).Justify(ui.End).Padding(6, 0, 0, 0).Children(func() {
			if button(c, k, buttonPlain, locales.ActionCancel(), nil).Clicked() {
				a.clearOpen = false
			}
			ok := button(c, k, buttonPrimary, confirmLabel, nil)
			ok.Background(k.Bad)
			if ok.Clicked() {
				switch ask.kind {
				case clearKindQueue:
					a.Store.ClearQueue(ask.includeRunning)
				case clearKindCompleted:
					a.Store.ClearHistory("completed")
				case clearKindFailed:
					a.Store.ClearHistory("failed")
				case clearKindAll:
					a.Store.ClearHistory("all")
				}
				a.clearOpen = false
			}
		})
	})
	if !a.clearOpen {
		a.clearAsk = nil
	}
}
