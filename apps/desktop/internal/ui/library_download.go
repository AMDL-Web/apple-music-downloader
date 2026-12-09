package ui

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

func appleDownloadAllLabel(kind, q string) string {
	if strings.TrimSpace(q) != "" {
		return locales.LibraryDownloadFiltered()
	}
	switch kind {
	case "songs":
		return locales.LibraryDownloadAllSongs()
	case "playlists":
		return locales.LibraryDownloadAllPlaylists()
	default:
		return locales.LibraryDownloadAllAlbums()
	}
}

func appleBulkTitle(kind string) string {
	switch kind {
	case "songs":
		return locales.LibraryBulkTitleSongs()
	case "playlists":
		return locales.LibraryBulkTitlePlaylists()
	default:
		return locales.LibraryBulkTitleAlbums()
	}
}

// appleDownloadAllButton renders the Library header action that previews and
// queues all (or currently filtered) cached Apple Music items of the active
// kind.
func (a *App) appleDownloadAllButton(k *Tokens) {
	s := a.Store
	f := &a.lib
	f.ensureSignals()
	curQ := func() string {
		if f.filterSig != nil {
			return strings.TrimSpace(f.filterSig.Get())
		}
		return strings.TrimSpace(f.filter)
	}
	ui.Show(func() bool {
		_ = a.sig.rev.Get()
		return len(s.Library.Apple.Items) > 0
	}, func() {
		ui.DynamicOn(func() string {
			_ = a.sig.rev.Get()
			return appleDownloadAllLabel(s.Library.AppleKind, curQ())
		}, func(label string) {
			button(k, buttonPlain, label, icDown).OnClick(func() {
				q := strings.TrimSpace(f.filter)
				if f.filterSig != nil {
					q = strings.TrimSpace(f.filterSig.Peek())
				}
				s.PreviewAppleBulkDownload(s.Library.AppleKind, s.Library.AppleAccount, q)
				a.Sync()
			})
		})
	})
}

type bulkDialogSnap struct {
	open               bool
	kind               string
	q                  string
	loading            bool
	submitting         bool
	err                string
	hasPreview         bool
	total              int
	eligible           int
	skippedDownloaded  int
	skippedActive      int
	skippedUnavailable int
	syncing            bool
}

// libraryBulkDownloadDialog previews dry-run counts from
// POST /api/v1/apple-library/download and confirms bulk queueing.
func (a *App) libraryBulkDownloadDialog(k *Tokens) {
	s := a.Store
	f := &a.lib
	f.ensureSignals()
	ui.Watch(func() bool {
		_ = a.sig.rev.Get()
		return s.Library.Bulk.Open
	}, func(open, _ bool) {
		f.bulkOpen.Set(open)
	})
	ui.Watch(f.bulkOpen.Get, func(open, prev bool) {
		if prev && !open && s.Library.Bulk.Open {
			s.CloseAppleBulkDownload()
			a.Sync()
		}
	})

	snap := func() bulkDialogSnap {
		_ = a.sig.rev.Get()
		b := &s.Library.Bulk
		out := bulkDialogSnap{
			open:       b.Open,
			kind:       b.Kind,
			q:          b.Q,
			loading:    b.Loading,
			submitting: b.Submitting,
			err:        b.Err,
			syncing:    s.Library.AppleSyncing(),
		}
		if b.Preview != nil {
			out.hasPreview = true
			out.total = b.Preview.Total
			out.eligible = b.Preview.Eligible
			out.skippedDownloaded = b.Preview.SkippedDownloaded
			out.skippedActive = b.Preview.SkippedActive
			out.skippedUnavailable = b.Preview.SkippedUnavailable
		}
		return out
	}

	ui.DialogBase(f.bulkOpen, func(back, panel ui.Element) {
		back.Style(style.Background(style.RGBA(0, 0, 0, 0.45)))
		panel.Key("library-bulk-download").Style(
			style.Width(440), style.Padding(padCard), style.Gap(12),
			style.Radius(radiusCard), style.Background(k.Raise),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.DynamicOn(snap, func(st bulkDialogSnap) {
			if !st.open {
				return
			}

			// Title matches confirmDialog and clearDialog: clean typography, no decorative boxes.
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(appleBulkTitle(st.kind)).Style(style.FontSize(15), style.FontWeight(650), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				if st.q != "" {
					ui.Text(locales.LibraryBulkFilterScope(st.q)).Style(style.FontSize(12), style.TextColor(k.Muted), style.NoShrink(true))
				}
			})

			// Body sits directly on the dialog surface without nested cards or pill clusters.
			if st.loading {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Spinner().Style(style.FontSize(14), style.TextColor(k.Muted))
					ui.Text(locales.LibraryBulkChecking()).Style(style.FontSize(12.5), style.TextColor(k.Muted))
				})
			}
			if st.err != "" {
				ui.Column().Style(style.Gap(8)).Children(func() {
					ui.Text(st.err).Style(style.FontSize(12.5), style.TextColor(k.Bad), style.LineHeight(1.5))
					if !st.hasPreview {
						ui.Row().Children(func() {
							button(k, buttonPlain, locales.ActionRetry(), nil).OnClick(func() {
								b := &s.Library.Bulk
								s.PreviewAppleBulkDownload(b.Kind, b.Account, b.Q)
								a.Sync()
							})
						})
					}
				})
			}
			if !st.loading && st.hasPreview {
				if st.eligible > 0 {
					ui.Text(locales.LibraryBulkWillQueue(appleKindCount(st.kind, st.eligible))).Style(
						style.FontSize(13), style.TextColor(k.Fg), style.LineHeight(1.5),
					)
				} else {
					ui.Text(locales.LibraryBulkNothingToQueue()).Style(
						style.FontSize(12.5), style.TextColor(k.Muted), style.LineHeight(1.5),
					)
				}
				var skipped []string
				if st.skippedDownloaded > 0 {
					skipped = append(skipped, locales.LibraryBulkSkippedDownloaded(st.skippedDownloaded))
				}
				if st.skippedActive > 0 {
					skipped = append(skipped, locales.LibraryBulkSkippedActive(st.skippedActive))
				}
				if st.skippedUnavailable > 0 {
					skipped = append(skipped, locales.LibraryBulkSkippedUnavailable(st.skippedUnavailable))
				}
				if len(skipped) > 0 {
					ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
						for i, part := range skipped {
							if i > 0 {
								ui.Text("·").Style(style.FontSize(12), style.TextColor(k.Faint))
							}
							ui.Text(part).Style(style.FontSize(12), style.TextColor(k.Muted), style.LineHeight(1.45))
						}
					})
				}
				if st.kind == "albums" && st.eligible > 0 {
					ui.Text(locales.LibraryBulkAlbumsNote()).Style(style.FontSize(12), style.TextColor(k.Faint), style.LineHeight(1.45))
				}
				if st.syncing {
					ui.Text(locales.LibraryBulkSyncingNote()).Style(style.FontSize(12), style.TextColor(k.Faint), style.LineHeight(1.45))
				}
			}

			// Footer actions.
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(6, 0, 0, 0)).Children(func() {
				button(k, buttonPlain, locales.ActionCancel(), nil).Disabled(st.submitting).OnClick(func() {
					s.CloseAppleBulkDownload()
					a.Sync()
				})
				confirmLabel := locales.LibraryBulkConfirm(st.eligible)
				if st.submitting {
					confirmLabel = locales.LibraryBulkQueueing()
				}
				button(k, buttonPrimary, confirmLabel, nil).Disabled(
					st.loading || st.submitting || !st.hasPreview || st.eligible == 0,
				).OnClick(func() {
					s.ConfirmAppleBulkDownload()
					a.Sync()
				})
			})
		})
	})
}
