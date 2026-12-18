package ui

import (
	"cmp"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
	"amdl/internal/format"
)

func videoItem(j *store.Job) *domain.JobItem {
	if !j.IsMusicVideo() || len(j.Items) == 0 {
		return nil
	}
	return &j.Items[0]
}

func (a *App) videoDuration(r *store.Record, j *store.Job) string {
	if it := videoItem(j); it != nil && it.DurationMS > 0 {
		return a.songLength(it.DurationMS)
	}
	if r != nil {
		return a.songLength(r.DurationMS)
	}
	return ""
}

// The selected tier can change during fallback. Advertise only the saved
// slot's label, never the preference, an event message or the file name.
func videoFile(r *store.Record, j *store.Job) domain.VideoFileSpec {
	if j != nil && j.Status != domain.JobCompleted {
		return domain.VideoFileSpec{}
	}
	if r != nil {
		if r.TracksMissing > 0 {
			return domain.VideoFileSpec{}
		}
		if f := r.VideoFile; f != nil && (j == nil || f.LastJobID == j.ID) {
			return *f
		}
	}
	if j != nil && j.VideoFile != nil && j.VideoFile.LastJobID == j.ID {
		return *j.VideoFile
	}
	if it := videoItem(j); it != nil && it.Finished() {
		return domain.VideoFileSpec{Codec: it.Codec, FileSize: it.FileSize}
	}
	return domain.VideoFileSpec{}
}

func videoFacts(parts ...string) string {
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " · ")
}

func (a *App) videoFileText(r *store.Record, j *store.Job) string {
	file := videoFile(r, j)
	var size string
	if file.FileSize > 0 {
		size = format.Bytes(file.FileSize)
	}
	return videoFacts(file.QualityLabel, a.qualityText(file.Codec, 0, 0, 0), size)
}

// A video in a collection keeps its position and track controls. Leave the
// parent's square art alone when the catalog supplied no independent poster.
func (a *App) embeddedVideoArt(url, parent string) {
	if url == "" || url == parent {
		metaText("MV", 11).Style(s.TextColor(adaptiveInk.Muted))
		return
	}
	widgets.Cover{
		ArtTemplate: url, ArtPx: 112, HoldArt: a.holdArt, ArtKey: artKey,
		Size: 56, Wide: true, Color: 1, Radius: radiusInner, Placeholder: adaptiveInk.Wash,
	}.Show().Style(s.NoShrink(true))
}

func videoStage(j *store.Job) string {
	if j.Status == domain.JobQueued {
		return locales.QueueStatusQueued()
	}
	if it := videoItem(j); it != nil {
		switch it.Status {
		case domain.ItemDownloading:
			return locales.QueueStatusDownloading()
		case domain.ItemDecrypting:
			return locales.QueueStatusDecrypting()
		default:
			return trackStateDisplay(it).text
		}
	}
	return locales.QueueStatusResolving()
}

func (a *App) videoRecord(j *store.Job) *store.Record {
	if !j.IsMusicVideo() || j.ResourceID == "" {
		return nil
	}
	ref := domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: j.ResourceID}
	_ = a.recordRev(ref)
	_ = a.sig.revQueue.Get()
	if r := a.Store.Queue.Find(ref); r != nil {
		return r
	}
	_ = a.sig.revLibrary.Get()
	return a.Store.Library.Videos.Find(j.ResourceID)
}

// The single-file layout replaces only the track table; activity and the
// title actions stay mounted as the run moves between stages.
func (a *App) videoPanel(accent func() s.Color) {
	read := func() *store.Job {
		_ = a.sig.revJobStatus.Get()
		j := a.Store.Detail()
		if !j.IsMusicVideo() {
			return nil
		}
		_ = a.jobRev(j.ID)
		return j
	}
	type panel struct {
		id, reason, path, codec, sf string
		status                      domain.JobStatus
		saved                       bool
	}
	ui.Column().Key("video-panel").Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Padding(16, heroPad), s.Gap(14)).Children(func() {
		ui.DynamicOn(func() panel {
			j := read()
			if j == nil {
				return panel{}
			}
			v := panel{id: j.ID, status: j.Status, sf: j.Storefront, reason: j.Error}
			if !j.Status.IsTerminal() {
				return v
			}
			r := a.videoRecord(j)
			if r != nil {
				v.sf = cmp.Or(v.sf, r.Storefront)
			}
			if it := videoItem(j); it != nil {
				v.reason = cmp.Or(it.Error, v.reason)
				if it.Finished() && (r == nil || r.TracksMissing == 0) {
					v.saved, v.path = true, it.OutputPath
				}
			}
			if j.Status == domain.JobCompleted {
				v.codec = videoFile(r, j).Codec
				if r != nil && r.TracksMissing > 0 {
					v.reason = locales.RecordStatusMissing()
				}
			}
			return v
		}, func(v panel) {
			if v.id == "" {
				return
			}
			switch v.status {
			case domain.JobQueued, domain.JobRunning:
				albumProgressFn(read, "video", 8, func() s.Color { return adaptiveInk.Fg },
					func() s.Color { return adaptiveInk.Wash }, accent, func() s.Color { return adaptiveInk.Muted }, 13, true)
			case domain.JobFailed, domain.JobCancelled:
				ui.Row().Style(s.Align(s.Center), s.Gap(12), a.revealMotion()).Children(func() {
					msg, col := locales.QueueStatusCancelled(), adaptiveInk.Muted
					if v.status == domain.JobFailed {
						msg, col = locales.QueueStatusFailed(), adaptiveInk.Bad
						if v.reason != "" {
							msg = store.FriendlyDownloadError(v.reason)
						}
					}
					ui.Text(msg).Tooltip(v.reason).Style(s.TextColor(col), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0), s.Grow(1), s.Shrink(1))
					button(buttonPlain, retryWord(a.Store.Detail()), nil).OnClick(func() {
						if cur := a.Store.Detail(); cur != nil && cur.ID == v.id && cur.Status == v.status {
							a.Store.Retry(v.id)
							a.Sync()
						}
					})
				})
			case domain.JobCompleted:
				ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
					label(locales.VideoFileInfo())
					if v.saved {
						metaText(locales.TrackStateSaved(), 12).Style(s.TextColor(adaptiveInk.OK))
					} else if v.reason != "" {
						metaText(v.reason, 12).Style(s.TextColor(adaptiveInk.Warn), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1))
					}
				})
				field := func(name, value string, copyPath bool) {
					if value == "" {
						return
					}
					ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
						metaText(name, 13).Style(s.Width(120), s.TextColor(adaptiveInk.Muted), s.SingleLine(true))
						metaText(value, 13).Tooltip(value).Style(s.Grow(1), s.MinWidth(0), s.Shrink(1), s.SingleLine(true), s.Ellipsis("…"))
						if copyPath {
							button(buttonPlain, locales.ActionCopyPath(), nil).OnClick(func() { a.Act.CopyText(value) })
						}
					})
				}
				field(locales.VideoCodec(), a.qualityText(v.codec, 0, 0, 0), false)
				if v.sf != "" {
					field(locales.AlbumFigureRegion(), region.Name(v.sf), false)
				}
				field(locales.DetailSavedTo(), v.path, true)
			}
		})
	})
}

// Keep the progress column at the same width in history and in the live
// queue. A single saved file needs neither a full green bar nor a 1/1 count.
func (a *App) videoRecordFacts(record func() *store.Record, compact func() bool) {
	ui.Row().Style(s.Width(220), s.Align(s.Center)).Children(func() {
		metaTextFn(func() string {
			_ = a.sig.revQueue.Get()
			_ = a.sig.revRecords.Get()
			_ = a.sig.revJobStatus.Get()
			r := record()
			_ = a.recordRev(r.Ref)
			if r.TracksMissing > 0 {
				return locales.RecordStatusMissing()
			}
			last := a.Store.LastRun(r.Ref)
			if r.Failed() {
				if last != nil && last.Error != "" {
					return store.FriendlyDownloadError(last.Error)
				}
				return locales.QueueStatusFailed()
			}
			if r.State == domain.RecordComplete {
				if r.VideoFile != nil {
					return a.videoFileText(r, nil)
				}
				return a.videoFileText(r, last)
			}
			if compact() && r.Paused {
				return locales.TilePaused()
			}
			return ""
		}, 12).Style(s.TextColor(adaptiveInk.Muted), s.MinWidth(0), s.Shrink(1), s.SingleLine(true), s.Ellipsis("…"))
	})
}
