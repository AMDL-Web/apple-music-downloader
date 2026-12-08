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
			style.Width(500), style.Padding(padCard), style.Gap(14),
			style.Radius(radiusCard), style.Background(k.Raise),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.DynamicOn(snap, func(st bulkDialogSnap) {
			if !st.open {
				return
			}

			// Header.
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Icon(icDown).Style(style.FontSize(16), style.TextColor(k.Accent), style.NoShrink(true))
				ui.Text(appleBulkTitle(st.kind)).Style(style.FontSize(15), style.FontWeight(650), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				if st.q != "" {
					chip(k, locales.LibraryBulkFilterScope(st.q), k.Accent).Style(style.NoShrink(true))
				}
			})

			// Body.
			if st.loading {
				ui.Row().Style(
					style.Padding(12, 14), style.Gap(8), style.Align(style.Center), style.Radius(radiusControl),
					style.Background(k.Raise2), style.BorderWidth(1), style.BorderColor(k.Line),
				).Children(func() {
					ui.Icon(icSync).Style(style.FontSize(14), style.TextColor(k.Muted), style.NoShrink(true))
					ui.Text(locales.LibraryBulkChecking()).Style(style.FontSize(12.5), style.TextColor(k.Muted))
				})
			}
			if st.err != "" {
				ui.Column().Style(
					style.Padding(10, 12), style.Gap(8), style.Radius(radiusControl),
					style.Background(k.Bad.Alpha(0.10)), style.BorderWidth(1), style.BorderColor(k.Bad.Alpha(0.32)),
				).Children(func() {
					ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
						ui.Icon(icWarn).Style(style.FontSize(13), style.TextColor(k.Bad), style.NoShrink(true))
						ui.Text(st.err).Style(style.FontSize(12), style.TextColor(k.Fg), style.LineHeight(1.4), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					})
					if !st.hasPreview {
						ui.Row().Children(func() {
							button(k, buttonPlain, locales.ActionRetry(), icSync).OnClick(func() {
								b := &s.Library.Bulk
								s.PreviewAppleBulkDownload(b.Kind, b.Account, b.Q)
								a.Sync()
							})
						})
					}
				})
			}
			if !st.loading && st.hasPreview {
				ui.Column().Style(
					style.Padding(12, 14), style.Gap(8), style.Radius(radiusControl),
					style.Background(k.Raise2), style.BorderWidth(1), style.BorderColor(k.Line),
				).Children(func() {
					if st.eligible > 0 {
						ui.Text(locales.LibraryBulkWillQueue(appleKindCount(st.kind, st.eligible))).Style(
							style.FontSize(13), style.FontWeight(600), style.TextColor(k.Fg), style.LineHeight(1.4),
						)
					} else {
						ui.Text(locales.LibraryBulkNothingToQueue()).Style(
							style.FontSize(12.5), style.TextColor(k.Muted), style.LineHeight(1.45),
						)
					}
					if st.skippedDownloaded > 0 || st.skippedActive > 0 || st.skippedUnavailable > 0 {
						ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
							if st.skippedDownloaded > 0 {
								chip(k, locales.LibraryBulkSkippedDownloaded(st.skippedDownloaded), k.OK)
							}
							if st.skippedActive > 0 {
								chip(k, locales.LibraryBulkSkippedActive(st.skippedActive), k.Accent)
							}
							if st.skippedUnavailable > 0 {
								chip(k, locales.LibraryBulkSkippedUnavailable(st.skippedUnavailable), k.Warn)
							}
						})
					}
					if st.kind == "albums" && st.eligible > 0 {
						ui.Text(locales.LibraryBulkAlbumsNote()).Style(style.FontSize(11.5), style.TextColor(k.Muted), style.LineHeight(1.4))
					}
					if st.syncing {
						ui.Text(locales.LibraryBulkSyncingNote()).Style(style.FontSize(11.5), style.TextColor(k.Muted), style.LineHeight(1.4))
					}
				})
			}

			// Footer actions.
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(2, 0, 0, 0)).Children(func() {
				button(k, buttonPlain, locales.ActionCancel(), nil).Disabled(st.submitting).OnClick(func() {
					s.CloseAppleBulkDownload()
					a.Sync()
				})
				confirmLabel := locales.LibraryBulkConfirm(st.eligible)
				if st.submitting {
					confirmLabel = locales.LibraryBulkQueueing()
				}
				button(k, buttonPrimary, confirmLabel, icDown).Disabled(
					st.loading || st.submitting || !st.hasPreview || st.eligible == 0,
				).OnClick(func() {
					s.ConfirmAppleBulkDownload()
					a.Sync()
				})
			})
		})
	})
}
