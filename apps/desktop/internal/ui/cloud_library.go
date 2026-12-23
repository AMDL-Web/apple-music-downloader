package ui

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
	"amdl/internal/format"
)

const (
	cloudUpload = iota
	cloudTransfer
	cloudQueue
	cloudUploaded
)

type cloudSource struct {
	name   string
	record domain.ResourceRef
	data   []byte
}

type cloudForm struct {
	tab, quality, local     *ui.Signal[int]
	link, playlist, pickErr *ui.Signal[string]
	duplicate               *ui.Signal[bool]
	source                  *ui.Signal[*cloudSource]
}

func (a *App) canOpenCloud() bool {
	return !a.Demo && a.BrowserDemo == nil && len(a.Store.CloudAccounts()) > 0
}

func (a *App) cloudAvailable() bool {
	_ = a.sig.revServer.Get()
	return a.canOpenCloud()
}

func (a *App) openCloud(link string, r *store.Record) {
	if !a.canOpenCloud() {
		return
	}
	s := a.Store
	id := a.appleLibraryAccount()
	if !s.CloudAccountEligible(id) {
		id = s.CloudAccounts()[0].ID
	}
	s.OpenCloudLibrary(id)
	f := &cloudForm{
		tab:     ui.NewSignal(pick(link != "", cloudTransfer, cloudUpload)),
		quality: ui.NewSignal(0), local: ui.NewSignal(0),
		link: ui.NewSignal(link), playlist: ui.NewSignal(""), pickErr: ui.NewSignal(""),
		duplicate: ui.NewSignal(false), source: ui.NewSignal[*cloudSource](nil),
	}
	if r != nil {
		f.source.Set(&cloudSource{name: recordName(*r), record: r.Ref})
	}
	a.cloud = f
	if link != "" {
		s.PreviewCloudTransfer(f.request(id))
	}
	a.SyncStore()
	a.sig.cloudOpen.Set(true)
}

func (f *cloudForm) request(id string) domain.CloudTransferRequest {
	return domain.CloudTransferRequest{
		AccountID: id, URL: strings.TrimSpace(f.link.Peek()),
		Quality:            pick(f.quality.Peek() == 1, domain.CloudQualityLosslessALAC, domain.CloudQualityStrictAAC),
		LocalCopy:          pick(f.local.Peek() == 1, domain.CloudLocalCopyKeepLocal, domain.CloudLocalCopyTempOnly),
		CreatePlaylistName: strings.TrimSpace(f.playlist.Peek()),
	}
}

func (a *App) cloudDialog() {
	s, open := a.Store, a.sig.cloudOpen
	ui.Watch(open.Get, func(next, prev bool) {
		if prev && !next {
			s.CloseCloudLibrary()
			a.cloud = nil
			a.SyncStore()
		}
	})
	ui.Watch(func() bool {
		if !open.Get() {
			return false
		}
		_ = a.sig.revServer.Get()
		_ = a.sig.revCloud.Get()
		return s.Cloud == nil || !s.CloudAccountEligible(s.Cloud.AccountID)
	}, func(invalid, _ bool) {
		if invalid {
			open.Set(false)
		}
	})
	a.dialogBase(open, func(_, panel ui.Element) {
		f := a.cloud
		panel.Key("cloud-library").Label(locales.CloudTitle()).Style(style.Width(560), style.Padding(padCard), style.Gap(14),
			style.Radius(radiusCard), style.Background(adaptiveInk.Raise), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2))
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(locales.CloudTitle()).Style(style.FontSize(16), style.FontWeight(650))
			ui.Spacer()
			button(buttonGhost, "", icCross).Label(locales.ActionClose()).Tooltip(locales.ActionClose()).OnClick(func() { open.Set(false) })
		})
		a.cloudTarget(f)
		scrollXStrip("cloud-tabs-strip", func() {
			segmented("cloud-tabs", f.tab, []string{locales.CloudUpload(), locales.CloudTransfer(), locales.NavQueue(), locales.CloudUploaded()}, nil)
		})
		ui.Watch(f.tab.Get, func(tab, _ int) {
			if tab == cloudUploaded {
				s.LoadCloudTracks()
				a.SyncStore()
			}
		})
		type page struct {
			b   *store.CloudLibrary
			tab int
		}
		ui.DynamicOn(func() page {
			_ = a.sig.revCloud.Get()
			return page{s.Cloud, f.tab.Get()}
		}, func(p page) {
			if p.b == nil {
				return
			}
			ui.ScrollView().Key("cloud-body").Style(style.Width(style.Fill), style.Shrink(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
					switch p.tab {
					case cloudUpload:
						a.cloudUploadForm(f, p.b)
					case cloudTransfer:
						a.cloudTransferForm(f, p.b)
					case cloudQueue:
						a.cloudJobs(p.b)
					case cloudUploaded:
						a.cloudTracks(p.b)
					}
				})
			})
			ui.DynamicOn(func() string { _ = a.sig.revCloud.Get(); return p.b.ActionErr }, cloudError)
			if p.tab == cloudUpload || p.tab == cloudTransfer {
				a.cloudSubmit(f, p.b, p.tab)
			}
		})
	})
}

func (a *App) cloudTarget(f *cloudForm) {
	s := a.Store
	ui.DynamicOn(a.sig.revServer.Get, func(_ uint64) {
		accounts := s.CloudAccounts()
		if len(accounts) == 0 || s.Cloud == nil {
			return
		}
		choices := make([]settingsChoice, len(accounts))
		var labels []string
		selected := 0
		for i, acc := range accounts {
			name := strings.TrimSpace(acc.Name)
			if region := strings.ToUpper(acc.Region); region != "" {
				if name != "" {
					name += " · "
				}
				name += region
			}
			if name == "" {
				name = acc.ID
			}
			choices[i] = settingsChoice{acc.ID, name}
			labels = append(labels, name)
			if acc.ID == s.Cloud.AccountID {
				selected = i
			}
		}
		change := func(id string) {
			if s.Cloud == nil || s.Cloud.AccountID == id || !s.CloudAccountEligible(id) {
				return
			}
			s.OpenCloudLibrary(id)
			if f.tab.Peek() == cloudUploaded {
				s.LoadCloudTracks()
			}
			if f.tab.Peek() == cloudTransfer && strings.TrimSpace(f.link.Peek()) != "" {
				s.PreviewCloudTransfer(f.request(id))
			}
			a.SyncStore()
		}
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			label(locales.CloudTarget())
			ui.Spacer()
			switch {
			case len(accounts) == 1:
				cloudTitle(labels[0])
			case len(accounts) == 2 && len(labels[0])+len(labels[1]) <= 42 && !a.isPhoneNow():
				sel := ui.NewSignal(selected)
				ui.Watch(func() string {
					_ = a.sig.revCloud.Get()
					if s.Cloud != nil {
						return s.Cloud.AccountID
					}
					return ""
				}, func(id, _ string) {
					for i, acc := range accounts {
						if acc.ID == id && sel.Peek() != i {
							sel.Set(i)
							return
						}
					}
				})
				ui.Watch(sel.Get, func(i, _ int) { change(accounts[i].ID) })
				segmented("cloud-account", sel, labels, nil)
			default:
				sel := ui.NewSignal(accounts[selected].ID)
				ui.Watch(func() string {
					_ = a.sig.revCloud.Get()
					if s.Cloud != nil {
						return s.Cloud.AccountID
					}
					return ""
				}, func(id, _ string) {
					if id != "" && sel.Peek() != id {
						sel.Set(id)
					}
				})
				ui.Watch(sel.Get, func(id, _ string) { change(id) })
				settingsSelect("cloud-account", locales.CloudTarget(), 300, sel, choices)
			}
		})
	})
}

func cloudTitle(text string) {
	ui.Text(text).Tooltip(text).Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
}

func cloudNote(text string) ui.Element {
	return ui.Text(text).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.4), style.MinWidth(0), style.Shrink(1))
}

func cloudError(msg string) {
	if msg != "" {
		cloudNote(msg).Style(style.TextColor(adaptiveInk.Bad))
	}
}

func (a *App) cloudUploadForm(f *cloudForm, b *store.CloudLibrary) {
	ui.DynamicOn(f.source.Get, func(src *cloudSource) {
		if src == nil {
			insetWell("cloud-file", style.Align(style.Center), style.Padding(16)).Children(func() {
				buttonOff(buttonPlain, locales.CloudChoose(), icUpload, a.PickAudioFile == nil).OnClick(func() {
					a.PickAudioFile(func(name string, data []byte, err string) {
						if a.cloud != f || a.Store.Cloud != b {
							return
						}
						if err == "" && (name == "" || len(data) == 0 || int64(len(data)) > domain.MaxCloudUploadFileBytes) {
							err = locales.CloudInvalidFile()
						}
						f.pickErr.Set(err)
						if err == "" {
							f.source.Set(&cloudSource{name: name, data: data})
						}
					})
				})
				cloudNote(locales.CloudFormats())
			})
			return
		}
		insetRow("cloud-source").Children(func() {
			cloudTitle(src.name)
			ui.Spacer()
			if src.record.ID == "" {
				mono(format.Bytes(int64(len(src.data))), 12).Style(style.TextColor(adaptiveInk.Muted))
			}
			button(buttonGhost, "", icCross).Label(locales.ActionClear()).Tooltip(locales.ActionClear()).OnClick(func() { f.source.Set(nil) })
		})
	})
	ui.DynamicOn(f.pickErr.Get, cloudError)
	ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
		name := locales.CloudDuplicate()
		ui.Text(name).Style(style.FontSize(13), style.Cursor(style.CursorPointer)).OnClick(func() { f.duplicate.Set(!f.duplicate.Peek()) })
		ui.Spacer()
		toggle("cloud-duplicate", f.duplicate, name)
	})
}

func (a *App) cloudSubmit(f *cloudForm, b *store.CloudLibrary, tab int) {
	type state struct{ busy, off bool }
	ui.Row().Style(style.Justify(style.End)).Children(func() {
		ui.DynamicOn(func() state {
			_ = a.sig.revCloud.Get()
			ready := f.source.Get() != nil
			if tab == cloudTransfer {
				ready = b.CanTransfer(strings.TrimSpace(f.link.Get()))
			}
			return state{b.Pending["submit"], !ready}
		}, func(st state) {
			idle, busy := locales.CloudStartUpload(), locales.CloudUploading()
			if tab == cloudTransfer {
				idle, busy = locales.CloudStartTransfer(), locales.CloudStarting()
			}
			buttonRooms(buttonPrimary, pick(st.busy, busy, idle), nil, st.off || st.busy, idle, busy).OnClick(func() {
				s := a.Store
				if s.Cloud != b {
					return
				}
				done := func() { f.tab.Set(cloudQueue) }
				if tab == cloudTransfer {
					s.StartCloudTransfer(f.request(b.AccountID), done)
				} else if src := f.source.Peek(); src != nil {
					uploaded := func() { f.source.Set(nil); done() }
					if src.record.ID != "" {
						s.UploadCloudRecord(src.record, f.duplicate.Peek(), uploaded)
					} else {
						s.UploadCloudFile(src.name, src.data, f.duplicate.Peek(), uploaded)
					}
				}
				a.SyncStore()
			})
		})
	})
}

func (a *App) cloudTransferForm(f *cloudForm, b *store.CloudLibrary) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		box, _ := fieldBox("cloud-link", f.link, locales.CloudLink(), false)
		box.Style(style.MinWidth(0), style.Shrink(1))
		type state struct{ checking, empty bool }
		ui.DynamicOn(func() state {
			_ = a.sig.revCloud.Get()
			url := strings.TrimSpace(f.link.Get())
			return state{b.Checking && b.PreviewURL == url, url == ""}
		}, func(st state) {
			idle, busy := locales.CloudPreview(), locales.CloudChecking()
			buttonRooms(buttonPlain, pick(st.checking, busy, idle), nil, st.empty || st.checking, idle, busy).OnClick(func() {
				a.Store.PreviewCloudTransfer(f.request(b.AccountID))
				a.SyncStore()
			})
		})
	})
	option := func(key, name string, sel *ui.Signal[int], labels []string) {
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			label(name)
			ui.Spacer()
			segmented(key, sel, labels, nil)
		})
	}
	option("cloud-quality", locales.CloudQuality(), f.quality, []string{"AAC 256", "ALAC"})
	ui.Show(func() bool { return f.quality.Get() == 1 }, func() {
		inlineBanner("cloud-alac", bannerWarn, a.revealMotion()).Children(func() {
			cloudNote(locales.CloudAlacWarning()).Style(style.TextColor(adaptiveInk.Warn))
		})
	})
	option("cloud-local", locales.CloudLocal(), f.local, []string{locales.CloudTemp(), locales.CloudKeep()})
	ui.Row().Children(func() { fieldBox("cloud-playlist", f.playlist, locales.CloudPlaylist(), false) })
	type result struct {
		preview *domain.CloudTransferPreview
		err     string
	}
	ui.DynamicOn(func() result {
		_ = a.sig.revCloud.Get()
		if b.PreviewURL != strings.TrimSpace(f.link.Get()) {
			return result{}
		}
		return result{b.Preview, b.PreviewErr}
	}, func(r result) {
		cloudError(r.err)
		if p := r.preview; p != nil {
			cloudSummary(p)
		}
	})
}

func cloudSummary(p *domain.CloudTransferPreview) {
	ui.Column().Style(style.BorderWidth(1, 0, 1, 0), style.BorderColor(adaptiveInk.Line), style.Padding(10, 0), style.Gap(5)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			cloudTitle(p.Title)
			ui.Spacer()
			mono(strings.ToUpper(p.SourceStorefront+" → "+p.TargetStorefront), 13).Style(style.TextColor(adaptiveInk.Accent))
		})
		s := p.Summary
		for _, row := range []struct {
			label      string
			n          int
			actionable bool
		}{
			{locales.CloudCatalog(), s.CatalogAdd, true},
			{locales.CloudMissing(), s.Upload, true},
			{locales.CloudReuse(), s.ReuseExisting, false},
			{locales.CloudUnavailable(), s.Unavailable, false},
		} {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				lbl := cloudNote(row.label)
				ui.Spacer()
				val := mono(strconv.Itoa(row.n), 12.5)
				if row.actionable && row.n > 0 {
					lbl.Style(style.FontWeight(600), style.TextColor(adaptiveInk.Fg))
					val.Style(style.FontWeight(600), style.TextColor(adaptiveInk.Accent))
				} else {
					val.Style(style.TextColor(adaptiveInk.Muted))
				}
			})
		}
	})
	for _, warning := range p.Warnings {
		cloudNote(warning).Tooltip(warning).Style(style.TextColor(adaptiveInk.Warn), style.SingleLine(true), style.Ellipsis("…"))
	}
}

func cloudListState(loading bool, err, empty string) {
	switch {
	case err != "":
		cloudError(err)
	case loading:
		for range 3 {
			ui.Column().Style(style.Gap(6), style.Padding(6, 0)).Children(func() { skeleton(160, 13); skeleton(220, 11) })
		}
	default:
		cloudNote(empty)
	}
}

func cloudListRow(key any, fn func()) {
	ui.Row().Key(key).Style(style.Align(style.Center), style.Padding(10, 0), style.Gap(8),
		style.BorderWidth(0, 0, 1, 0), style.BorderColor(adaptiveInk.Line)).Children(fn)
}

func cloudDetail(title, detail, err string) {
	ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
		cloudTitle(title)
		if detail != "" {
			cloudNote(detail).Tooltip(detail).Style(style.SingleLine(true), style.Ellipsis("…"))
		}
		if err != "" {
			cloudNote(err).Tooltip(err).Style(style.SingleLine(true), style.Ellipsis("…"), style.TextColor(adaptiveInk.Bad))
		}
	})
}

func (a *App) cloudJobs(b *store.CloudLibrary) {
	s := a.Store
	ui.DynamicOn(a.sig.revCloud.Get, func(_ uint64) {
		if len(b.Jobs) == 0 {
			cloudListState(b.LoadingJobs, b.JobsErr, locales.CloudNoJobs())
			return
		}
		cloudError(b.JobsErr)
		status := map[domain.CloudJobStatus]string{
			domain.CloudJobQueued:    locales.QueueStatusQueued(),
			domain.CloudJobRunning:   locales.CloudRunning(),
			domain.CloudJobFailed:    locales.QueueStatusFailed(),
			domain.CloudJobCancelled: locales.QueueStatusCancelled(),
			domain.CloudJobCompleted: locales.CloudCompleted(),
		}
		ui.Column().Children(func() {
			for _, j := range b.Jobs {
				if j.AccountID != b.AccountID {
					continue
				}
				cloudListRow(j.ID, func() {
					kind := pick(j.Kind == domain.CloudJobKindTransfer, locales.CloudTransfer(), locales.CloudUpload())
					cloudDetail(j.Title, kind+" · "+status[j.Status], j.Error)
					mono(strconv.Itoa(j.CompletedItems)+"/"+strconv.Itoa(j.TotalItems), 12)
					act := func(text string, icon *ui.SVG, fn func(string)) ui.Element {
						return buttonOff(buttonGhost, text, icon, b.Pending["job:"+j.ID]).OnClick(func() {
							if b == s.Cloud {
								fn(j.ID)
								a.SyncStore()
							}
						})
					}
					switch j.Status {
					case domain.CloudJobRunning, domain.CloudJobQueued:
						act(locales.ActionCancel(), nil, s.CancelCloudJob)
					case domain.CloudJobCancelled, domain.CloudJobFailed:
						act(locales.ActionRetry(), nil, s.RetryCloudJob)
						act("", icTrash, s.DeleteCloudJob).Label(locales.ActionDelete() + " · " + j.Title).Tooltip(locales.ActionDelete())
					case domain.CloudJobCompleted:
						act(locales.ActionDelete(), nil, s.DeleteCloudJob)
					}
				})
			}
		})
	})
}

func (a *App) cloudTracks(b *store.CloudLibrary) {
	type edit struct {
		id       uint32
		deleting bool
	}
	editing := ui.NewSignal(edit{})
	title := ui.NewSignal("")
	cancel := func() { editing.Set(edit{}) }
	type list struct {
		tracks        *domain.CloudTracksResponse
		loading, busy bool
		err           string
		edit          edit
	}
	ui.DynamicOn(func() list {
		_ = a.sig.revCloud.Get()
		return list{tracks: b.Tracks, loading: b.LoadingTracks, busy: b.Pending["track"], err: b.TracksErr, edit: editing.Get()}
	}, func(st list) {
		if st.tracks == nil || len(st.tracks.Tracks) == 0 {
			cloudListState(st.loading, st.err, locales.CloudNoTracks())
			return
		}
		cloudError(st.err)
		ui.Column().Children(func() {
			for _, t := range st.tracks.Tracks {
				cloudListRow(t.CloudID, func() {
					if st.edit.id == t.CloudID {
						if st.edit.deleting {
							cloudDetail(t.Title, locales.CloudDeleteWarning(), "")
							buttonOff(buttonPlain, locales.CloudConfirmDelete(), nil, st.busy).OnClick(func() {
								if a.Store.Cloud == b {
									a.Store.DeleteCloudTracks([]uint32{t.CloudID}, cancel)
									a.SyncStore()
								}
							})
						} else {
							box, _ := fieldBox("cloud-title", title, locales.CloudTrackTitle(), false)
							box.Style(style.Shrink(1), style.MinWidth(0))
							ui.DynamicOn(func() bool { return strings.TrimSpace(title.Get()) == "" }, func(empty bool) {
								buttonOff(buttonPrimary, locales.ActionSave(), nil, empty || st.busy).OnClick(func() {
									if a.Store.Cloud == b {
										a.Store.RenameCloudTrack(t.CloudID, strings.TrimSpace(title.Peek()), cancel)
										a.SyncStore()
									}
								})
							})
						}
						buttonOff(buttonGhost, locales.ActionCancel(), nil, st.busy).OnClick(cancel)
						return
					}
					var detail []string
					for _, part := range []string{t.Artist, t.Album, strings.ToUpper(t.Format), a.songLength(int(t.DurationMS))} {
						if part != "" {
							detail = append(detail, part)
						}
					}
					cloudDetail(t.Title, joinParts(detail), "")
					buttonOff(buttonGhost, locales.CloudRename(), nil, st.busy).OnClick(func() { title.Set(t.Title); editing.Set(edit{id: t.CloudID}) })
					buttonOff(buttonGhost, locales.ActionDelete(), nil, st.busy).OnClick(func() { editing.Set(edit{id: t.CloudID, deleting: true}) })
				})
			}
		})
	})
}
