package ui

import (
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// linkDrop is what the window takes dropped from another app: links, as
// from a browser's address bar, and text, which may hold some.
var linkDrop = transfer.DropOptions{Formats: []transfer.Format{transfer.URIList, transfer.Text}}

// linkTarget makes root take links dropped from another app: linkOver says
// a drag is over it, and a drop goes to dropLinks. Files dragged from
// Finder come as a URI list too, and are no links. ScreenSetup suppresses
// link drags and drops so first-run setup, locked upgrade guides, and
// re-opened setup never start downloads or mutate home's field underneath.
func (a *App) linkTarget(root ui.Element) {
	c := ui.Current()
	a.ensureSignals()
	onDrop := func(d transfer.Drop) {
		a.linkOver = false
		a.ensureSignals()
		a.sig.linkOver.Set(false)
		if a.Screen == ScreenSetup {
			return
		}
		a.dropLinks(c.Now(), d.Data)
		a.Sync()
	}
	root.OnDataDragOver(func(offer transfer.Offer, over bool) {
		next := over && a.Screen != ScreenSetup && !slices.Contains(offer.Formats, transfer.FileList)
		if a.linkOver != next {
			a.linkOver = next
			a.ensureSignals()
			a.sig.linkOver.Set(next)
		}
	})
	ui.Effect(func() {
		if a.sig.screen.Get() == ScreenSetup {
			root.OnDataDrop(transfer.DropOptions{}, nil)
			return
		}
		root.OnDataDrop(linkDrop, onDrop)
	})
}

// dropLinks takes what was dropped on the window. A single standalone isrc:
// opens catalog search on home so the person can pick from every matching
// edition; one Apple Music link downloads as a search hit does, after the
// same questions; several go to home's field, to start from its dock;
// anything else is ignored.
func (a *App) dropLinks(now time.Time, d transfer.Data) {
	if a.Screen == ScreenSetup {
		return
	}
	text := droppedText(d)
	if parsed, ok := store.StandaloneISRC(text); ok {
		a.clearDropState()
		a.Go(ScreenHome)
		a.Store.SetOmniText(parsed.Canonical())
		return
	}
	links := store.FindLinks(text)
	switch len(links) {
	case 0:
	case 1:
		url := links[0]
		a.dropSeq++
		seq := a.dropSeq
		a.setDropState(url, now)
		if !a.Store.LookupOne(url, func(l client.Lookup, err error) {
			if a.dropSeq != seq {
				return // another drop or store reset came since
			}
			a.clearDropState()
			if err != nil {
				a.Store.LookupError(err)
				return
			}
			if a.Screen == ScreenSetup {
				a.Sync()
				return
			}
			a.openOrDownload(lookupHit(url, l, a.Store.ResourceFor(l)))
		}) {
			a.clearDropState()
		}
	default:
		a.clearDropState()
		var urls []string
		for _, l := range a.Store.Omni.Links {
			urls = append(urls, l.URL)
		}
		a.Go(ScreenHome)
		a.Store.SetOmniText(strings.Join(append(urls, links...), "\n"))
	}
}

func (a *App) setDropState(url string, now time.Time) {
	a.dropping, a.dropSince = url, now
	if a.Store != nil {
		a.dropConnGen = a.Store.ConnGen()
	}
	a.ensureSignals()
	a.sig.dropping.Set(url)
	var dropNano int64
	if !now.IsZero() {
		dropNano = now.UnixNano()
	}
	a.sig.dropSinceNano.Set(dropNano)
}

func (a *App) clearDropState() {
	a.dropSeq++
	a.dropping = ""
	a.dropSince = time.Time{}
	a.ensureSignals()
	a.sig.dropping.Set("")
	a.sig.dropSinceNano.Set(0)
}

// droppedText is the text of a drop: its links and its plain text.
func droppedText(d transfer.Data) string {
	var parts []string
	if urls, err := d.URLs(); err == nil {
		parts = append(parts, urls...)
	}
	if b, err := d.Read(transfer.Text); err == nil {
		parts = append(parts, string(b))
	}
	return strings.Join(parts, "\n")
}

// lookupHit is a link's preview as the search hit it names, submitted by
// the link itself.
func lookupHit(url string, l client.Lookup, resource *domain.ResourceMark) client.SearchHit {
	id := l.ID
	if l.Type == "song" && l.TrackID != "" {
		id = l.TrackID
	}
	return client.SearchHit{
		ID: id, Type: l.Type, Name: l.Title, URL: url,
		ArtworkURL: l.ArtworkURL, ArtworkBgColor: l.ArtworkBgColor,
		ArtworkTextColor1: l.ArtworkTextColor1, ArtworkTextColor2: l.ArtworkTextColor2,
		ArtworkTextColor3: l.ArtworkTextColor3, ArtworkTextColor4: l.ArtworkTextColor4,
		ArtistName: l.ArtistName, AlbumName: l.AlbumName, ReleaseDate: l.ReleaseDate, Genre: l.Genre,
		TrackCount: l.TrackCount, DurationMS: l.DurationMS, ContentRating: l.ContentRating,
		AppleDigitalMaster: l.AppleDigitalMaster, AudioTraits: l.AudioTraits, Resource: resource,
	}
}

// dropZone is where links dragged over the window land, on a screen
// without home's field: a card lifted over the page.
func (a *App) dropZone() {
	veil := ui.Box().Key("drop").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
		s.Padding(24), s.Align(s.Center), s.Justify(s.Center),
		s.Background(adaptiveInk.Ground.Alpha(0.72)),
		s.Enter(s.Opacity(0)),
		s.Exit(s.Opacity(0)),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true}),
	).PassThrough(true)
	a.wallpaperScrimSurface(veil)
	veil.Children(func() {
		wrap := ui.Box().Key("drop-card-wrap").Style(
			s.Width(360), s.MaxWidth(s.Percent(100)), s.Height(176),
			s.Enter(s.Opacity(0), s.Scale(0.96), s.Y(8)),
			ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true, Pose: true}),
		)
		wrap.Children(func() {
			widgets.ShowSoftShadowStatic(widgets.SoftShadow{
				OffsetY: 24,
				Blur:    56,
				Spread:  -12,
				Radius:  radiusCard,
				Color:   s.RGBA(0, 0, 0, 0.45),
				Ground:  s.Transparent,
			})
			ui.Column().Key("drop-card").Style(
				s.Width(s.Fill), s.Height(s.Fill), s.Gap(12),
				s.Align(s.Center), s.Justify(s.Center), s.Radius(radiusCard),
				s.Background(adaptiveInk.Raise), s.BorderWidth(1.5), s.BorderColor(adaptiveInk.Accent), s.BorderStyle(s.Dashed),
			).Children(func() {
				ui.Box().Style(s.Width(44), s.Height(44), s.Radius(radiusFull), s.Background(adaptiveInk.AccentSoft), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.Icon(icLink).Style(s.FontSize(22), s.TextColor(adaptiveInk.Accent))
				})
				ui.Text(locales.HomeDropToDownload()).Style(s.FontSize(15), s.FontWeight(650))
			})
		})
	})
}

// fileTarget accepts audio files or album folders dropped onto the main window
// when no cloud dialog is open and at least one native account is eligible.
func (a *App) fileTarget(root ui.Element) {
	a.ensureSignals()
	onDrop := func(paths []string) {
		a.fileOver = false
		a.sig.fileOver.Set(false)
		if a.Screen == ScreenSetup || !a.canOpenCloud() || a.sig.cloudOpen.Peek() || len(paths) == 0 {
			return
		}
		a.openCloudUploadDroppedPaths(paths)
	}
	root.OnFileDragOver(func(over bool) {
		next := over && a.Screen != ScreenSetup && a.canOpenCloud() && !a.sig.cloudOpen.Peek()
		if a.fileOver != next {
			a.fileOver = next
			a.sig.fileOver.Set(next)
		}
	})
	ui.Effect(func() {
		if a.sig.screen.Get() == ScreenSetup {
			root.OnFileDrop(nil)
			return
		}
		root.OnFileDrop(onDrop)
	})
}

// fileDropZone is the window overlay shown while dragging audio files or an
// album folder onto the app before the upload dialog opens.
func (a *App) fileDropZone() {
	veil := ui.Box().Key("file-drop").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
		s.Padding(24), s.Align(s.Center), s.Justify(s.Center),
		s.Background(adaptiveInk.Ground.Alpha(0.72)),
		s.Enter(s.Opacity(0)),
		s.Exit(s.Opacity(0)),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true}),
	).PassThrough(true)
	a.wallpaperScrimSurface(veil)
	veil.Children(func() {
		wrap := ui.Box().Key("file-drop-card-wrap").Style(
			s.Width(360), s.MaxWidth(s.Percent(100)), s.Height(176),
			s.Enter(s.Opacity(0), s.Scale(0.96), s.Y(8)),
			ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true, Pose: true}),
		)
		wrap.Children(func() {
			widgets.ShowSoftShadowStatic(widgets.SoftShadow{
				OffsetY: 24,
				Blur:    56,
				Spread:  -12,
				Radius:  radiusCard,
				Color:   s.RGBA(0, 0, 0, 0.45),
				Ground:  s.Transparent,
			})
			ui.Column().Key("file-drop-card").Style(
				s.Width(s.Fill), s.Height(s.Fill), s.Gap(12),
				s.Align(s.Center), s.Justify(s.Center), s.Radius(radiusCard),
				s.Background(adaptiveInk.Raise), s.BorderWidth(1.5), s.BorderColor(adaptiveInk.Accent), s.BorderStyle(s.Dashed),
			).Children(func() {
				ui.Box().Style(s.Width(44), s.Height(44), s.Radius(radiusFull), s.Background(adaptiveInk.AccentSoft), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.Icon(icUpload).Style(s.FontSize(22), s.TextColor(adaptiveInk.Accent))
				})
				ui.Text(locales.CloudDropToUpload()).Style(s.FontSize(15), s.FontWeight(650))
			})
		})
	})
}
