package ui

import (
	"strconv"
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
func (a *App) appleDownloadAllButton(k *Ink) {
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
		_ = a.sig.revLibrary.Get()
		_ = a.sig.revLocal.Get()
		return len(s.Library.Apple.Items) > 0
	}, func() {
		ui.DynamicOn(func() string {
			_ = a.sig.revLibrary.Get()
		_ = a.sig.revLocal.Get()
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
func (a *App) libraryBulkDownloadDialog(k *Ink) {
	s := a.Store
	f := &a.lib
	f.ensureSignals()
	ui.Watch(func() bool {
		_ = a.sig.revLibrary.Get()
		_ = a.sig.revLocal.Get()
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
		_ = a.sig.revLibrary.Get()
		_ = a.sig.revLocal.Get()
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
			style.Width(460), style.Padding(padCard), style.Gap(16),
			style.Radius(radiusCard), style.Background(k.Raise),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.DynamicOn(snap, func(st bulkDialogSnap) {
			if !st.open {
				return
			}

			// Tier 1: Title + subtitle grouped tightly (4px gap) so the header reads as one unit.
			ui.Column().Style(style.Gap(5)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(appleBulkTitle(st.kind)).Style(style.FontSize(15.5), style.FontWeight(650), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					if st.q != "" {
						ui.Text(locales.LibraryBulkFilterScope(st.q)).Style(style.FontSize(12), style.TextColor(k.Muted), style.NoShrink(true))
					}
				})
				switch {
				case !st.loading && st.hasPreview && st.eligible == 0:
					ui.Text(locales.LibraryBulkNothingToQueue()).Style(style.FontSize(12.5), style.TextColor(k.Muted), style.LineHeight(1.45))
				case !st.loading && st.hasPreview && st.kind == "albums" && st.eligible > 0:
					ui.Text(locales.LibraryBulkAlbumsNote()).Style(style.FontSize(12.5), style.TextColor(k.Muted), style.LineHeight(1.45))
				}
			})

			// Loading state.
			if st.loading {
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Padding(4, 0)).Children(func() {
					ui.Spinner().Style(style.FontSize(14), style.TextColor(k.Muted))
					ui.Text(locales.LibraryBulkChecking()).Style(style.FontSize(12.5), style.TextColor(k.Muted))
				})
			}

			// Error state.
			if st.err != "" {
				ui.Column().Style(style.Gap(10)).Children(func() {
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

			// Tier 2: Hairline-delimited summary table (no nested box, no pill clusters).
			// Primary action count leads in accent/semibold; skipped breakdown aligns cleanly below.
			if !st.loading && st.hasPreview {
				type statRow struct {
					label string
					count int
					color style.Color
				}
				var skipped []statRow
				if st.skippedDownloaded > 0 {
					skipped = append(skipped, statRow{locales.LibraryBulkLabelDownloaded(), st.skippedDownloaded, k.OK})
				}
				if st.skippedActive > 0 {
					skipped = append(skipped, statRow{locales.LibraryBulkLabelActive(), st.skippedActive, k.Accent})
				}
				if st.skippedUnavailable > 0 {
					skipped = append(skipped, statRow{locales.LibraryBulkLabelUnavailable(), st.skippedUnavailable, k.Warn})
				}
				if st.eligible > 0 || len(skipped) > 0 {
					ui.Column().Style(
						style.BorderWidth(1, 0, 1, 0), style.BorderColor(k.Line),
						style.Padding(12, 0), style.Gap(8),
					).Children(func() {
						if st.eligible > 0 {
							ui.Row().Style(style.Align(style.Center)).Children(func() {
								ui.Text(locales.LibraryBulkQueueLabel()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(k.Fg))
								ui.Spacer()
								ui.Text(appleKindCount(st.kind, st.eligible)).Style(style.FontSize(14), style.FontWeight(650), style.TextColor(k.Accent))
							})
						}
						if len(skipped) > 0 {
							padTop := float32(0)
							if st.eligible > 0 {
								padTop = 4
							}
							ui.Column().Style(style.Padding(padTop, 0, 0, 0), style.Gap(5)).Children(func() {
								for _, row := range skipped {
									ui.Row().Style(style.Align(style.Center)).Children(func() {
										ui.Text(row.label).Style(style.FontSize(12.5), style.TextColor(k.Muted))
										ui.Spacer()
										mono(strconv.Itoa(row.count), 12.5).Style(style.FontWeight(500), style.TextColor(row.color))
									})
								}
							})
						}
					})
				}
				if st.syncing {
					ui.Text(locales.LibraryBulkSyncingNote()).Style(style.FontSize(11.5), style.TextColor(k.Faint), style.LineHeight(1.45))
				}
			}

			// Tier 3: Footer actions.
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(2, 0, 0, 0)).Children(func() {
				button(k, buttonPlain, locales.ActionCancel(), nil).Disabled(st.submitting).OnClick(func() {
					s.CloseAppleBulkDownload()
					a.Sync()
				})
				confirmLabel := locales.LibraryBulkConfirm()
				roomLabel := locales.LibraryBulkQueueing()
				if st.submitting {
					confirmLabel, roomLabel = roomLabel, confirmLabel
				}
				buttonRoom(k, buttonPrimary, confirmLabel, roomLabel, nil, st.loading || st.submitting || !st.hasPreview || st.eligible == 0).OnClick(func() {
					s.ConfirmAppleBulkDownload()
					a.Sync()
				})
			})
		})
	})
}
