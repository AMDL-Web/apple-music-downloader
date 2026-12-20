package ui

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

// BrowserFiles saves the standalone browser's in-memory downloads. Neither
// the picked directory's display name nor the scratch path is a config value.
type BrowserFiles struct {
	Watch                func(change func(BrowserFileStatus)) (initial BrowserFileStatus, stop func())
	Pick, Resume, Forget func(done func(error))
	RetryZip             func(id string) func()
	operation            *ui.Signal[browserFileOperation]
}

// A permission prompt can outlive the settings screen.
type browserFileOperation struct {
	busy    bool
	failure string
}

type BrowserFileStatus struct {
	Supported             bool
	State, Name           string
	Count, Pending        int
	MirrorError, ZipError string
}

func (s BrowserFileStatus) help() string {
	switch {
	case s.ZipError != "":
		return locales.BrowserFilesFailed()
	case s.MirrorError != "":
		return locales.BrowserFilesWriteFailed(s.Name)
	case !s.Supported:
		return locales.BrowserFilesZipOnly()
	case s.State == "prompt":
		return locales.BrowserFilesPrompt(s.Name)
	case s.State != "granted":
		return locales.BrowserFilesHint()
	case s.Pending > 0:
		return locales.BrowserFilesWriting(s.Name)
	default:
		return s.Name
	}
}

// Share one subscription between the status board and the settings row.
func (files *BrowserFiles) watchStatus() *ui.Signal[BrowserFileStatus] {
	c := ui.Current()
	var status *ui.Signal[BrowserFileStatus]
	mounted := true
	initial, stop := files.Watch(func(s BrowserFileStatus) {
		c.Post(func() {
			if mounted {
				status.Set(s)
			}
		})
	})
	status = ui.NewSignal(initial)
	ui.OnCleanup(func() {
		mounted = false
		stop()
	})
	return status
}

func (a *App) browserFilesRow(files *BrowserFiles) {
	if files.Watch == nil {
		settingsRow(locales.BrowserFilesTitle(), locales.BrowserFilesUnavailable, func() {})
		return
	}
	c := ui.Current()
	status := a.set.browserFiles
	if status == nil {
		status = files.watchStatus()
	}
	if files.operation == nil {
		files.operation = ui.NewSignal(browserFileOperation{})
	}
	op := files.operation
	busy := func() bool { return op.Get().busy }
	run := func(action func(func(error))) func() {
		return func() {
			if op.Peek().busy {
				return
			}
			op.Set(browserFileOperation{busy: true})
			action(func(err error) {
				c.Post(func() {
					var result browserFileOperation
					if err != nil {
						result.failure = err.Error()
					}
					op.Set(result)
				})
			})
		}
	}

	// Keep the same two lines through permission, write and export changes.
	// On narrower screens the controls move below, not over, the folder name.
	ui.Row().Key("browser-files").Style(style.Padding(10, 0), style.Gap(8), style.Align(style.Center),
		style.Columns(func() style.TrackList {
			if a.settingsWidth() < 680 {
				return style.Tracks(style.Fr(1))
			}
			if !status.Get().Supported {
				return style.Tracks(style.Fr(1))
			}
			return style.Tracks(style.Fr(1), style.Fixed(280))
		})).Children(func() {
		ui.Column().Style(style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text(locales.BrowserFilesTitle()).Style(style.FontSize(13), style.FontWeight(600))
				ui.Text(func() string {
					if count := status.Get().Count; count > 0 {
						return locales.BrowserFilesCount(count)
					}
					return ""
				}).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
			})
			help := func() string {
				if op.Get().failure != "" {
					return locales.BrowserFilesFailed()
				}
				return status.Get().help()
			}
			ui.Text(help).Tooltip(func() string {
				if msg := op.Get().failure; msg != "" {
					return msg
				}
				if msg := status.Get().ZipError; msg != "" {
					return msg
				}
				if msg := status.Get().MirrorError; msg != "" {
					return msg
				}
				return help()
			}).Style(style.FontSize(12), style.SingleLine(true), style.Ellipsis("…"), style.TextColor(func() style.Color {
				if op.Get().failure != "" || status.Get().MirrorError != "" || status.Get().ZipError != "" {
					return adaptiveInk.Bad
				}
				return adaptiveInk.Muted
			}))
		})
		if !status.Peek().Supported {
			return
		}
		ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
			selected := func() bool {
				s := status.Get()
				return s.State == "granted" || s.State == "prompt"
			}
			ui.Show(selected, func() {
				button(buttonGhost, locales.BrowserFilesForget(), nil).
					Style(style.Padding(0, 8), a.fadePresence()).
					Disabled(func() bool { return busy() || status.Get().Pending > 0 }).
					OnClick(run(files.Forget))
			})
			ui.Show(func() bool {
				s := status.Get()
				return s.Supported && s.State == "prompt"
			}, func() {
				button(buttonPlain, locales.BrowserFilesResume(), nil).Style(style.Padding(0, 8)).Disabled(busy).OnClick(run(files.Resume))
			})
			ui.DynamicOn(selected, func(change bool) {
				label := locales.BrowserFilesChoose()
				if change {
					label = locales.FieldConfirmFolderVerb()
				}
				buttonRooms(buttonPlain, label, nil, false, locales.BrowserFilesChoose(), locales.FieldConfirmFolderVerb()).
					Style(style.Padding(0, 8)).
					Disabled(busy).OnClick(run(files.Pick))
			})
		})
	})
}
