package ui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/cloudprobe"
	"amdl/internal/domain"
	"amdl/internal/format"
)

type cloudTransferSource struct {
	URL             string
	Title           string
	Artist          string
	ArtworkURL      string
	Storefront      string
	SourceAccountID string
	IsPlaylist      bool
	TrackCount      int
}

type cloudMetaFields struct {
	title, artist, album, albumArtist *ui.Signal[string]
	genre, composer, comment, year    *ui.Signal[string]
	trackNum, trackCnt                *ui.Signal[string]
	discNum, discCnt                  *ui.Signal[string]
	compilation                       *ui.Signal[int] // 0=No, 1=Yes
	rating                            *ui.Signal[int] // 0..5 stars (0..100 step 20)
}

func newCloudMetaFromUpload(m cloudlibrary.UploadMetadata) *cloudMetaFields {
	num := func(n int) string {
		if n <= 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	return &cloudMetaFields{
		title: ui.NewSignal(m.Title), artist: ui.NewSignal(m.Artist),
		album: ui.NewSignal(m.Album), albumArtist: ui.NewSignal(m.AlbumArtist),
		genre: ui.NewSignal(m.Genre), composer: ui.NewSignal(m.Composer),
		comment: ui.NewSignal(m.Comment), year: ui.NewSignal(num(m.Year)),
		trackNum: ui.NewSignal(num(m.TrackNumber)), trackCnt: ui.NewSignal(num(m.TrackCount)),
		discNum: ui.NewSignal(num(m.DiscNumber)), discCnt: ui.NewSignal(num(m.DiscCount)),
		compilation: ui.NewSignal(pick(m.Compilation, 1, 0)),
		rating:      ui.NewSignal(0),
	}
}

func newCloudMetaFromTrack(t domain.CloudTrack) *cloudMetaFields {
	num := func(n uint16) string {
		if n == 0 {
			return ""
		}
		return strconv.Itoa(int(n))
	}
	stars := int(t.Rating) / 20
	if stars > 5 {
		stars = 5
	}
	return &cloudMetaFields{
		title: ui.NewSignal(t.Title), artist: ui.NewSignal(t.Artist),
		album: ui.NewSignal(t.Album), albumArtist: ui.NewSignal(t.AlbumArtist),
		genre: ui.NewSignal(t.Genre), composer: ui.NewSignal(t.Composer),
		comment: ui.NewSignal(t.Comment), year: ui.NewSignal(num(t.Year)),
		trackNum: ui.NewSignal(num(t.TrackNumber)), trackCnt: ui.NewSignal(num(t.TrackCount)),
		discNum: ui.NewSignal(num(t.DiscNumber)), discCnt: ui.NewSignal(num(t.DiscCount)),
		compilation: ui.NewSignal(pick(t.Compilation, 1, 0)),
		rating:      ui.NewSignal(stars),
	}
}

func parseOptInt(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func parseOptUint16(s string) (uint16, bool) {
	n, ok := parseOptInt(s)
	if !ok || n > 65535 {
		return 0, false
	}
	return uint16(n), true
}

func (m *cloudMetaFields) uploadOverride(orig cloudlibrary.UploadMetadata) *domain.CloudMetadataOverride {
	var o domain.CloudMetadataOverride
	changed := false
	setStr := func(dst **string, sig *ui.Signal[string], base string) {
		v := strings.TrimSpace(sig.Peek())
		if v != strings.TrimSpace(base) {
			*dst = &v
			changed = true
		}
	}
	setInt := func(dst **int, sig *ui.Signal[string], base int) {
		if v, ok := parseOptInt(sig.Peek()); ok && v != base {
			*dst = &v
			changed = true
		}
	}
	setStr(&o.Title, m.title, orig.Title)
	setStr(&o.Artist, m.artist, orig.Artist)
	setStr(&o.Album, m.album, orig.Album)
	setStr(&o.AlbumArtist, m.albumArtist, orig.AlbumArtist)
	setStr(&o.Genre, m.genre, orig.Genre)
	setStr(&o.Composer, m.composer, orig.Composer)
	setStr(&o.Comment, m.comment, orig.Comment)
	setInt(&o.Year, m.year, orig.Year)
	setInt(&o.TrackNumber, m.trackNum, orig.TrackNumber)
	setInt(&o.TrackCount, m.trackCnt, orig.TrackCount)
	setInt(&o.DiscNumber, m.discNum, orig.DiscNumber)
	setInt(&o.DiscCount, m.discCnt, orig.DiscCount)
	comp := m.compilation.Peek() == 1
	if comp != orig.Compilation {
		o.Compilation = &comp
		changed = true
	}
	if !changed {
		return nil
	}
	return &o
}

func (m *cloudMetaFields) trackEdit(orig domain.CloudTrack) (domain.CloudTrackEdit, bool) {
	e := domain.CloudTrackEdit{CloudID: orig.CloudID}
	changed := false
	setStr := func(dst **string, sig *ui.Signal[string], base string) {
		v := strings.TrimSpace(sig.Get())
		if v != strings.TrimSpace(base) {
			*dst = &v
			changed = true
		}
	}
	setU16 := func(dst **uint16, sig *ui.Signal[string], base uint16) {
		if v, ok := parseOptUint16(sig.Get()); ok && v != base {
			*dst = &v
			changed = true
		}
	}
	setStr(&e.Title, m.title, orig.Title)
	setStr(&e.Artist, m.artist, orig.Artist)
	setStr(&e.Album, m.album, orig.Album)
	setStr(&e.AlbumArtist, m.albumArtist, orig.AlbumArtist)
	setStr(&e.Genre, m.genre, orig.Genre)
	setStr(&e.Composer, m.composer, orig.Composer)
	setStr(&e.Comment, m.comment, orig.Comment)
	setU16(&e.Year, m.year, orig.Year)
	setU16(&e.TrackNumber, m.trackNum, orig.TrackNumber)
	setU16(&e.TrackCount, m.trackCnt, orig.TrackCount)
	setU16(&e.DiscNumber, m.discNum, orig.DiscNumber)
	setU16(&e.DiscCount, m.discCnt, orig.DiscCount)
	comp := m.compilation.Get() == 1
	if comp != orig.Compilation {
		e.Compilation = &comp
		changed = true
	}
	rating := uint8(m.rating.Get() * 20)
	if rating != orig.Rating {
		e.Rating = &rating
		changed = true
	}
	return e, changed
}

type cloudUploadDraft struct {
	// File upload mode (non-empty data) or local library record mode (record.Valid()).
	name           string
	data           []byte
	sha256Hex      string
	probed         cloudlibrary.UploadMetadata
	artworkData    []byte // non-nil only when user replaced cover
	artworkPreview *ui.Bitmap
	record         *store.Record
	meta           *cloudMetaFields
	metaExpanded   *ui.Signal[bool]
	coverErr       *ui.Signal[string]
}

type cloudTransferDraft struct {
	source   cloudTransferSource
	quality  *ui.Signal[int]
	local    *ui.Signal[int]
	playlist *ui.Signal[string]
}

type cloudTracksDraft struct {
	editing  *ui.Signal[*domain.CloudTrack]
	deleting *ui.Signal[uint32]
	meta     *cloudMetaFields
}

type cloudForm struct {
	mode     store.CloudDialogMode
	upload   *cloudUploadDraft
	transfer *cloudTransferDraft
	tracks   *cloudTracksDraft
}

func decodeCloudBitmap(raw []byte) *ui.Bitmap {
	if len(raw) == 0 {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	return ui.NewBitmap(img)
}

func cloudAccountLabel(acc client.Account) string {
	name := strings.TrimSpace(acc.Name)
	if region := strings.ToUpper(strings.TrimSpace(acc.Region)); region != "" {
		if name != "" {
			name += " · "
		}
		name += region
	}
	if name == "" {
		return acc.ID
	}
	return name
}

func (a *App) canOpenCloud() bool {
	return !a.Demo && a.BrowserDemo == nil && len(a.Store.CloudAccounts()) > 0
}

func (a *App) cloudAvailable() bool {
	_ = a.sig.revServer.Get()
	return a.canOpenCloud()
}

func (a *App) cloudAccountRegion(id string) string {
	for _, acc := range a.Store.CloudAccounts() {
		if acc.ID == id {
			return strings.ToUpper(strings.TrimSpace(acc.Region))
		}
	}
	return ""
}

func (a *App) cloudTransferTargets(src cloudTransferSource) []client.Account {
	targets := a.Store.CloudTargetAccounts(src.SourceAccountID)
	if src.SourceAccountID == "" && src.Storefront != "" {
		var other []client.Account
		for _, acc := range targets {
			if !strings.EqualFold(acc.Region, src.Storefront) {
				other = append(other, acc)
			}
		}
		targets = other
	}
	return targets
}

func (a *App) cloudTransferSourceFor(p *store.AlbumPage, j *store.Job) (cloudTransferSource, bool) {
	link := a.pageURL(p, j)
	if link == "" {
		return cloudTransferSource{}, false
	}
	parsed, err := applemusic.ParseURL(link, applemusic.AlbumTrackModeSong)
	if err != nil || (parsed.Type != applemusic.TypeAlbum && parsed.Type != applemusic.TypePlaylist && parsed.Type != applemusic.TypeSong) {
		return cloudTransferSource{}, false
	}
	src := cloudTransferSource{
		URL:        link,
		Storefront: parsed.Storefront,
		IsPlaylist: parsed.Type == applemusic.TypePlaylist,
	}
	if p != nil {
		src.SourceAccountID = strings.TrimSpace(p.From.Account)
		src.Title = p.Hit.Name
		src.Artist = p.Hit.ArtistName
		src.ArtworkURL = p.Hit.ArtworkURL
		src.TrackCount = p.Hit.TrackCount
		if p.Status == store.SearchReady {
			if p.Album.Title != "" {
				src.Title = p.Album.Title
			}
			if p.Album.ArtistName != "" {
				src.Artist = p.Album.ArtistName
			}
			if p.Album.ArtworkURL != "" {
				src.ArtworkURL = p.Album.ArtworkURL
			}
			if p.Album.TrackCount > 0 {
				src.TrackCount = p.Album.TrackCount
			}
		}
	}
	if j != nil {
		if src.Title == "" {
			src.Title = j.Name()
		}
		if src.Artist == "" {
			src.Artist = j.ArtistName
		}
		if src.ArtworkURL == "" {
			src.ArtworkURL = j.ArtworkURL
		}
		if src.TrackCount == 0 {
			src.TrackCount = j.TotalItems
		}
	}
	return src, true
}

func (a *App) cloudTransferAvailable(p *store.AlbumPage, j *store.Job) bool {
	_ = a.sig.revServer.Get()
	if !a.canOpenCloud() {
		return false
	}
	src, ok := a.cloudTransferSourceFor(p, j)
	if !ok {
		return false
	}
	return len(a.cloudTransferTargets(src)) > 0
}

func (a *App) defaultCloudAccount() string {
	s := a.Store
	id := a.appleLibraryAccount()
	if s.CloudAccountEligible(id) {
		return id
	}
	accounts := s.CloudAccounts()
	if len(accounts) == 0 {
		return ""
	}
	return accounts[0].ID
}

// pickAndOpenCloudUpload opens the system file chooser first, probes tags and
// artwork in memory, then opens the confirmation modal with editable metadata.
func (a *App) pickAndOpenCloudUpload() {
	if !a.canOpenCloud() || a.PickAudioFile == nil {
		return
	}
	a.PickAudioFile(func(name string, data []byte, err string) {
		if err != "" {
			a.Store.CloudNotice(err, true)
			a.SyncStore()
			return
		}
		if name == "" && len(data) == 0 {
			return
		}
		a.openCloudUploadFile(name, data)
	})
}

func (a *App) openCloudUploadFile(name string, data []byte) {
	if !a.canOpenCloud() {
		return
	}
	if name == "" || len(data) == 0 || int64(len(data)) > domain.MaxCloudUploadFileBytes {
		a.Store.CloudNotice(locales.CloudInvalidFile(), true)
		a.SyncStore()
		return
	}
	req, err := cloudprobe.Audio(name, data, nil)
	if err != nil {
		a.Store.CloudNotice(locales.CloudInvalidFile(), true)
		a.SyncStore()
		return
	}
	if strings.TrimSpace(req.Metadata.Title) == "" {
		base := name
		if dot := strings.LastIndexByte(base, '.'); dot > 0 {
			base = base[:dot]
		}
		req.Metadata.Title = base
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	id := a.defaultCloudAccount()
	if id == "" {
		return
	}
	a.Store.OpenCloudDialog(store.CloudModeUpload, id, "")
	draft := &cloudUploadDraft{
		name:           name,
		data:           data,
		sha256Hex:      digest,
		probed:         req.Metadata,
		artworkPreview: decodeCloudBitmap(req.Artwork),
		meta:           newCloudMetaFromUpload(req.Metadata),
		metaExpanded:   ui.NewSignal(false),
		coverErr:       ui.NewSignal(""),
	}
	a.cloud = &cloudForm{mode: store.CloudModeUpload, upload: draft}
	a.Store.CheckCloudUpload(domain.CloudUploadCheckRequest{AccountID: id, FileSHA256: []string{digest}})
	a.SyncStore()
	a.sig.cloudOpen.Set(true)
}

func (a *App) openCloudUploadRecord(r store.Record) {
	if !a.canOpenCloud() || !r.Ref.Valid() || r.Ref.Kind == domain.ResourceMusicVideo {
		return
	}
	id := a.defaultCloudAccount()
	if id == "" {
		return
	}
	copyRec := r
	a.Store.OpenCloudDialog(store.CloudModeUpload, id, "")
	a.cloud = &cloudForm{
		mode:   store.CloudModeUpload,
		upload: &cloudUploadDraft{record: &copyRec, metaExpanded: ui.NewSignal(false), coverErr: ui.NewSignal("")},
	}
	a.Store.CheckCloudUpload(domain.CloudUploadCheckRequest{
		AccountID: id,
		Library:   &domain.CloudLibraryUploadSource{Kind: r.Ref.Kind.Plural(), ID: r.Ref.ID},
	})
	a.SyncStore()
	a.sig.cloudOpen.Set(true)
}

func (a *App) openCloudTransfer(src cloudTransferSource) {
	if !a.canOpenCloud() {
		return
	}
	targets := a.cloudTransferTargets(src)
	if len(targets) == 0 {
		return
	}
	targetID := targets[0].ID
	a.Store.OpenCloudDialog(store.CloudModeTransfer, targetID, src.SourceAccountID)
	d := &cloudTransferDraft{
		source:   src,
		quality:  ui.NewSignal(0),
		local:    ui.NewSignal(0),
		playlist: ui.NewSignal(""),
	}
	a.cloud = &cloudForm{mode: store.CloudModeTransfer, transfer: d}
	a.Store.PreviewCloudTransfer(d.request(targetID))
	a.SyncStore()
	a.sig.cloudOpen.Set(true)
}

func (a *App) openCloudTracks() {
	if !a.canOpenCloud() {
		return
	}
	id := a.defaultCloudAccount()
	if id == "" {
		return
	}
	a.Store.OpenCloudDialog(store.CloudModeTracks, id, "")
	a.cloud = &cloudForm{
		mode: store.CloudModeTracks,
		tracks: &cloudTracksDraft{
			editing:  ui.NewSignal[*domain.CloudTrack](nil),
			deleting: ui.NewSignal[uint32](0),
		},
	}
	a.SyncStore()
	a.sig.cloudOpen.Set(true)
}

func (d *cloudTransferDraft) request(targetID string) domain.CloudTransferRequest {
	req := domain.CloudTransferRequest{
		AccountID: targetID,
		URL:       strings.TrimSpace(d.source.URL),
		Quality:   pick(d.quality.Peek() == 1, domain.CloudQualityLosslessALAC, domain.CloudQualityStrictAAC),
		LocalCopy: pick(d.local.Peek() == 1, domain.CloudLocalCopyKeepLocal, domain.CloudLocalCopyTempOnly),
	}
	if d.source.IsPlaylist {
		req.CreatePlaylistName = strings.TrimSpace(d.playlist.Peek())
	}
	return req
}

func (a *App) cloudDialog() {
	s, open := a.Store, a.sig.cloudOpen
	// Watch completion events from background cloud jobs to show a single crisp Toast.
	var lastCompleted uint64
	ui.Watch(func() uint64 {
		_ = a.sig.revCloud.Get()
		return s.CloudActivity.CompletedSeq
	}, func(seq, _ uint64) {
		if seq == 0 || seq == lastCompleted {
			return
		}
		lastCompleted = seq
		if j := s.CloudActivity.CompletedEvent; j != nil {
			title := strings.TrimSpace(j.Title)
			if title == "" {
				title = locales.CloudUploadTitle()
			}
			if j.Kind == domain.CloudJobKindTransfer {
				region := strings.ToUpper(strings.TrimSpace(j.TargetStorefront))
				s.CloudNotice(locales.CloudToastTransferred(title, region), false)
			} else {
				s.CloudNotice(locales.CloudToastUploaded(title), false)
			}
			a.SyncStore()
		}
	})
	// Prime background activity once cloud accounts become available.
	var activityPrimed bool
	ui.Watch(func() bool {
		_ = a.sig.revServer.Get()
		return a.canOpenCloud()
	}, func(ok, _ bool) {
		if !ok {
			activityPrimed = false
			return
		}
		if !activityPrimed {
			activityPrimed = true
			s.LoadCloudActivity()
		}
	})
	ui.Watch(open.Get, func(next, prev bool) {
		if prev && !next {
			s.CloseCloudDialog()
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
		if f == nil || s.Cloud == nil {
			return
		}
		width := float32(472)
		dialogTitle := locales.CloudUploadTitle()
		switch f.mode {
		case store.CloudModeTransfer:
			width = 460
			dialogTitle = locales.CloudTransferTitle()
		case store.CloudModeTracks:
			width = 580
			dialogTitle = locales.CloudUploadedTitle()
		}
		panel.Key("cloud-library").Label(dialogTitle).Style(
			style.Width(width), style.Padding(padCard), style.Gap(14),
			style.Radius(radiusCard), style.Background(adaptiveInk.Raise),
			style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
		)
		switch f.mode {
		case store.CloudModeTransfer:
			a.cloudTransferDialog(f.transfer, open)
		case store.CloudModeUpload:
			a.cloudUploadDialog(f.upload, open)
		case store.CloudModeTracks:
			a.cloudTracksDialog(f.tracks, open)
		}
	})
}

func (a *App) cloudTargetRow(accounts []client.Account, onSwitch func(id string)) {
	s := a.Store
	if len(accounts) == 0 || s.Cloud == nil {
		return
	}
	choices := make([]settingsChoice, len(accounts))
	selected := 0
	for i, acc := range accounts {
		choices[i] = settingsChoice{acc.ID, cloudAccountLabel(acc)}
		if acc.ID == s.Cloud.AccountID {
			selected = i
		}
	}
	ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
		label(locales.CloudTarget())
		ui.Spacer()
		if len(accounts) == 1 {
			cloudTitle(choices[0].label)
			return
		}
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
		ui.Watch(sel.Get, func(id, _ string) {
			if s.Cloud == nil || s.Cloud.AccountID == id || !s.CloudAccountEligible(id) {
				return
			}
			s.SwitchCloudAccount(id)
			if onSwitch != nil {
				onSwitch(id)
			}
			a.SyncStore()
		})
		settingsSelect("cloud-account", locales.CloudTarget(), 272, sel, choices)
	})
}

// ---------------------------------------------------------------------------
// 1. Cross-region transfer modal (progressive disclosure by check result)
// ---------------------------------------------------------------------------

func (a *App) cloudTransferDialog(d *cloudTransferDraft, open *ui.Signal[bool]) {
	if d == nil {
		return
	}
	s := a.Store
	ui.Row().Style(style.Align(style.Center)).Children(func() {
		ui.Text(locales.CloudTransferTitle()).Style(style.FontSize(16), style.FontWeight(650))
		ui.Spacer()
		button(buttonGhost, "", icCross).Label(locales.ActionClose()).Tooltip(locales.ActionClose()).OnClick(func() { open.Set(false) })
	})

	// Context strip: album/playlist cover + title + artist + source region.
	insetRow("cloud-transfer-source", style.Padding(9, 11)).Children(func() {
		if d.source.ArtworkURL != "" {
			widgets.ShowCover(func() widgets.Cover {
				return widgets.Cover{
					ArtTemplate: d.source.ArtworkURL, ArtPx: 80, HoldArt: a.holdArt, ArtKey: artKey,
					Placeholder: adaptiveInk.Track, Size: 40, Radius: radiusInner, Color: 1,
				}
			})
		} else {
			iconWell(40, adaptiveInk.Track).Children(func() {
				ui.Icon(icNote).Style(style.FontSize(16), style.TextColor(adaptiveInk.Muted))
			})
		}
		var subParts []string
		if d.source.Artist != "" {
			subParts = append(subParts, d.source.Artist)
		}
		if d.source.TrackCount > 0 {
			subParts = append(subParts, locales.CountSongs(d.source.TrackCount))
		}
		cloudDetail(d.source.Title, joinParts(subParts), "")
		if sf := strings.ToUpper(d.source.Storefront); sf != "" {
			pill(pillWait, nil, locales.CloudSourceRegion(sf))
		}
	})

	ui.DynamicOn(a.sig.revServer.Get, func(_ uint64) {
		targets := a.cloudTransferTargets(d.source)
		a.cloudTargetRow(targets, func(nextID string) {
			s.PreviewCloudTransfer(d.request(nextID))
		})
	})

	type snap struct {
		b          *store.CloudLibrary
		checking   bool
		preview    *domain.CloudTransferPreview
		previewErr string
		actionErr  string
		submitting bool
		accountID  string
	}
	dialogScroll("cloud-body", style.Shrink(1), style.MinHeight(0)).Children(func() {
		ui.DynamicOn(func() snap {
			_ = a.sig.revCloud.Get()
			b := s.Cloud
			if b == nil {
				return snap{}
			}
			return snap{
				b: b, checking: b.Checking, preview: b.Preview,
				previewErr: b.PreviewErr, actionErr: b.ActionErr,
				submitting: b.Pending["submit"], accountID: b.AccountID,
			}
		}, func(st snap) {
			if st.b == nil {
				return
			}
			ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
				if st.checking {
					region := a.cloudAccountRegion(st.accountID)
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Padding(10, 0),
						style.BorderWidth(1, 0, 0, 0), style.BorderColor(adaptiveInk.Line)).Children(func() {
						ui.Spinner().Style(style.FontSize(14), style.TextColor(adaptiveInk.Muted))
						cloudNote(locales.CloudCheckingRegion(region))
					})
					return
				}
				if st.previewErr != "" {
					ui.Column().Style(style.Gap(10), style.Padding(10, 0),
						style.BorderWidth(1, 0, 0, 0), style.BorderColor(adaptiveInk.Line)).Children(func() {
						cloudError(st.previewErr)
						ui.Row().Children(func() {
							button(buttonPlain, locales.ActionRetry(), nil).OnClick(func() {
								s.PreviewCloudTransfer(d.request(st.accountID))
								a.SyncStore()
							})
						})
					})
					return
				}
				p := st.preview
				if p == nil {
					return
				}
				sum := p.Summary
				srcSF := strings.ToUpper(p.SourceStorefront)
				dstSF := strings.ToUpper(p.TargetStorefront)
				needsUpload := sum.Upload > 0 && p.SourceAccountID != ""
				missingSource := sum.Upload > 0 && p.SourceAccountID == ""

				// Hairline-delimited verdict + ONLY non-zero breakdown when mixed.
				ui.Column().Style(style.BorderWidth(1, 0, 1, 0), style.BorderColor(adaptiveInk.Line), style.Padding(11, 0), style.Gap(6)).Children(func() {
					var verdict string
					switch {
					case missingSource:
						verdict = locales.CloudNoSourceAccount(srcSF)
					case sum.CatalogAdd > 0 && sum.Upload == 0:
						verdict = locales.CloudVerdictAllCatalog(strconv.Itoa(sum.CatalogAdd), dstSF)
					case sum.Upload > 0 && sum.CatalogAdd == 0:
						verdict = locales.CloudVerdictAllUpload(dstSF, strconv.Itoa(sum.Upload), srcSF)
					case sum.CatalogAdd > 0 && sum.Upload > 0:
						verdict = locales.CloudVerdictMixed(strconv.Itoa(sum.CatalogAdd), dstSF, strconv.Itoa(sum.Upload))
					case sum.ReuseExisting > 0:
						verdict = locales.CloudVerdictAlreadyUploaded(dstSF)
					default:
						verdict = locales.CloudVerdictNoneAvailable(dstSF)
					}
					vTxt := ui.Text(verdict).Style(style.FontSize(13), style.FontWeight(550), style.LineHeight(1.4))
					if missingSource {
						vTxt.Style(style.TextColor(adaptiveInk.Warn))
					}

					// Only render breakdown rows when there are multiple distinct non-zero buckets.
					type statRow struct {
						name       string
						count      int
						color      style.Color
						actionable bool
					}
					var rows []statRow
					if sum.CatalogAdd > 0 {
						rows = append(rows, statRow{locales.CloudCatalog(), sum.CatalogAdd, adaptiveInk.OK, true})
					}
					if sum.Upload > 0 {
						rows = append(rows, statRow{locales.CloudMissing(), sum.Upload, adaptiveInk.Accent, true})
					}
					if sum.ReuseExisting > 0 {
						rows = append(rows, statRow{locales.CloudReuse(), sum.ReuseExisting, adaptiveInk.Muted, false})
					}
					if sum.Unavailable > 0 {
						rows = append(rows, statRow{locales.CloudUnavailable(), sum.Unavailable, adaptiveInk.Warn, false})
					}
					if len(rows) > 1 {
						for _, row := range rows {
							ui.Row().Style(style.Align(style.Center)).Children(func() {
								lbl := cloudNote(row.name)
								if row.actionable {
									lbl.Style(style.FontWeight(550), style.TextColor(adaptiveInk.Fg))
								}
								ui.Spacer()
								mono(strconv.Itoa(row.count), 12.5).Style(style.FontWeight(600), style.TextColor(row.color))
							})
						}
					}
				})

				// Quality + local copy controls appear ONLY when tracks need download & upload.
				if needsUpload {
					ui.Column().Style(style.Gap(10), a.revealMotion()).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.AlignContent(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
							label(locales.CloudQuality())
							ui.Spacer()
							segmented("cloud-quality", d.quality, []string{"AAC 256", "ALAC"}, nil)
						})
						ui.Show(func() bool { return d.quality.Get() == 1 }, func() {
							inlineBanner("cloud-alac", bannerWarn, a.revealMotion()).Children(func() {
								cloudNote(locales.CloudAlacWarning()).Style(style.TextColor(adaptiveInk.Warn))
							})
						})
						ui.Row().Style(style.Align(style.Center), style.AlignContent(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
							label(locales.CloudLocal())
							ui.Spacer()
							segmented("cloud-local", d.local, []string{locales.CloudTemp(), locales.CloudKeep()}, nil)
						})
					})
				}

				// Optional playlist name appears ONLY when transferring a playlist with actionable tracks.
				if d.source.IsPlaylist && st.b.CanTransfer(strings.TrimSpace(d.source.URL)) {
					ui.Row().Children(func() {
						fieldBox("cloud-playlist", d.playlist, locales.CloudPlaylist(), false)
					})
				}

				cloudError(st.actionErr)
			})
		})
	})

	// Footer
	type footState struct {
		busy, ready bool
		idle        string
		accountID   string
		b           *store.CloudLibrary
	}
	ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
		button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() { open.Set(false) })
		ui.DynamicOn(func() footState {
			_ = a.sig.revCloud.Get()
			b := s.Cloud
			if b == nil {
				return footState{idle: locales.CloudStartTransfer()}
			}
			idle := locales.CloudStartTransfer()
			if p := b.Preview; p != nil {
				dstSF := strings.ToUpper(p.TargetStorefront)
				switch {
				case p.Summary.CatalogAdd > 0 && p.Summary.Upload == 0:
					idle = locales.CloudAddToLibrary(dstSF)
				case p.Summary.Upload > 0 && p.Summary.CatalogAdd == 0:
					idle = locales.CloudDownloadAndUpload()
				}
			}
			return footState{
				busy:      b.Pending["submit"],
				ready:     b.CanTransfer(strings.TrimSpace(d.source.URL)),
				idle:      idle,
				accountID: b.AccountID,
				b:         b,
			}
		}, func(st footState) {
			busyLbl := locales.CloudStarting()
			buttonRooms(buttonPrimary, pick(st.busy, busyLbl, st.idle), nil, !st.ready || st.busy, st.idle, busyLbl).OnClick(func() {
				if s.Cloud != st.b {
					return
				}
				s.StartCloudTransfer(d.request(st.accountID), func() {
					open.Set(false)
				})
				a.SyncStore()
			})
		})
	})
}

// ---------------------------------------------------------------------------
// 2. Local upload confirmation modal (probed metadata + cover + duplicate check)
// ---------------------------------------------------------------------------

func (a *App) cloudUploadDialog(d *cloudUploadDraft, open *ui.Signal[bool]) {
	if d == nil {
		return
	}
	s := a.Store
	ui.Row().Style(style.Align(style.Center)).Children(func() {
		ui.Text(locales.CloudUploadTitle()).Style(style.FontSize(16), style.FontWeight(650))
		ui.Spacer()
		button(buttonGhost, "", icCross).Label(locales.ActionClose()).Tooltip(locales.ActionClose()).OnClick(func() { open.Set(false) })
	})

	recheck := func(id string) {
		if d.record != nil {
			s.CheckCloudUpload(domain.CloudUploadCheckRequest{
				AccountID: id,
				Library:   &domain.CloudLibraryUploadSource{Kind: d.record.Ref.Kind.Plural(), ID: d.record.Ref.ID},
			})
		} else if d.sha256Hex != "" {
			s.CheckCloudUpload(domain.CloudUploadCheckRequest{AccountID: id, FileSHA256: []string{d.sha256Hex}})
		}
	}

	ui.DynamicOn(a.sig.revServer.Get, func(_ uint64) {
		a.cloudTargetRow(s.CloudAccounts(), recheck)
	})

	coverRev := ui.NewSignal(uint64(0))
	dialogScroll("cloud-body", style.Shrink(1), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
			if d.record != nil {
				insetRow("cloud-source", style.Padding(9, 11)).Children(func() {
					iconWell(40, adaptiveInk.Track).Children(func() {
						ui.Icon(icShelf).Style(style.FontSize(16), style.TextColor(adaptiveInk.Muted))
					})
					cloudDetail(recordName(*d.record), locales.CountSongs(d.record.TracksDone), "")
				})
			} else {
				insetRow("cloud-source", style.Padding(9, 11)).Children(func() {
					ui.DynamicOn(coverRev.Get, func(_ uint64) {
						if d.artworkPreview != nil {
							ui.Image(d.artworkPreview).Fit(ui.Cover).Style(
								style.Width(44), style.Height(44), style.Radius(radiusInner), style.NoShrink(true),
							)
						} else {
							iconWell(44, adaptiveInk.Track).Children(func() {
								ui.Icon(icNote).Style(style.FontSize(17), style.TextColor(adaptiveInk.Muted))
							})
						}
					})
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
						ui.DynamicOn(d.meta.title.Get, func(t string) {
							if strings.TrimSpace(t) == "" {
								t = d.name
							}
							cloudTitle(t)
						})
						var parts []string
						if artist := strings.TrimSpace(d.probed.Artist); artist != "" {
							parts = append(parts, artist)
						}
						if f := strings.ToUpper(string(d.probed.Format)); f != "" {
							parts = append(parts, f)
						}
						if d.probed.DurationMS > 0 {
							parts = append(parts, a.songLength(d.probed.DurationMS))
						}
						parts = append(parts, format.Bytes(int64(len(d.data))))
						cloudNote(joinParts(parts)).Style(style.SingleLine(true), style.Ellipsis("…"))
					})
					if a.PickAudioFile != nil {
						button(buttonGhost, locales.CloudChangeFile(), nil).OnClick(func() {
							a.pickAndOpenCloudUpload()
						})
					}
				})

				// Lightweight secondary controls: replace cover + collapsible pre-upload metadata editor.
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					if a.PickImageFile != nil {
						button(buttonPlain, locales.CloudChangeCover(), icImage).OnClick(func() {
							a.PickImageFile(func(name, _ string, raw []byte, err string) {
								if err != "" {
									d.coverErr.Set(err)
									return
								}
								if len(raw) == 0 {
									return
								}
								if int64(len(raw)) > 32<<20 {
									d.coverErr.Set(locales.CloudInvalidCover())
									return
								}
								norm, perr := cloudprobe.NormalizeArtwork(raw)
								if perr != nil {
									d.coverErr.Set(locales.CloudInvalidCover())
									return
								}
								d.coverErr.Set("")
								d.artworkData = norm
								d.artworkPreview = decodeCloudBitmap(norm)
								coverRev.Set(coverRev.Peek() + 1)
								a.SyncStore()
							})
						})
					}
					ui.DynamicOn(d.metaExpanded.Get, func(expanded bool) {
						ic := icChevron
						if expanded {
							ic = icChevronUp
						}
						button(buttonPlain, locales.CloudEditMetadata(), ic).OnClick(func() {
							d.metaExpanded.Set(!expanded)
						})
					})
				})
				ui.DynamicOn(d.coverErr.Get, cloudError)

				ui.Show(d.metaExpanded.Get, func() {
					ui.Column().Style(style.Gap(10), style.Padding(10, 0, 2, 0),
						style.BorderWidth(1, 0, 0, 0), style.BorderColor(adaptiveInk.Line), a.revealMotion()).Children(func() {
						a.cloudMetadataForm(d.meta, false)
					})
				})
			}

			// Automatic duplicate collision status (zero permanent toggle switch).
			type checkSnap struct {
				checking  bool
				check     *domain.CloudUploadCheckResponse
				checkErr  string
				actionErr string
			}
			ui.DynamicOn(func() checkSnap {
				_ = a.sig.revCloud.Get()
				b := s.Cloud
				if b == nil {
					return checkSnap{}
				}
				return checkSnap{checking: b.CheckingDuplicate, check: b.Check, checkErr: b.CheckErr, actionErr: b.ActionErr}
			}, func(st checkSnap) {
				if st.checking {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Spinner().Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted))
						cloudNote(locales.CloudCheckingDuplicate())
					})
				} else if st.check != nil && len(st.check.Duplicates) > 0 {
					msg := locales.CloudDuplicateSingle()
					if d.record != nil {
						if len(st.check.Duplicates) >= st.check.Total {
							msg = locales.CloudDuplicateAll()
						} else {
							msg = locales.CloudDuplicatePartial(strconv.Itoa(len(st.check.Duplicates)))
						}
					}
					inlineBanner("cloud-duplicate-banner", bannerWarn, a.revealMotion()).Children(func() {
						cloudNote(msg).Style(style.TextColor(adaptiveInk.Warn))
					})
				}
				cloudError(st.checkErr)
				cloudError(st.actionErr)
			})
		})
	})

	// Adaptive footer actions based on duplicate collision check.
	type submitSnap struct {
		busy      bool
		checking  bool
		total     int
		dups      int
		titleOK   bool
		b         *store.CloudLibrary
		accountID string
	}
	ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
		button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() { open.Set(false) })
		ui.DynamicOn(func() submitSnap {
			_ = a.sig.revCloud.Get()
			b := s.Cloud
			titleOK := d.record != nil || strings.TrimSpace(d.meta.title.Get()) != ""
			if b == nil {
				return submitSnap{titleOK: titleOK}
			}
			total, dups := 0, 0
			if b.Check != nil {
				total, dups = b.Check.Total, len(b.Check.Duplicates)
			}
			return submitSnap{
				busy: b.Pending["submit"], checking: b.CheckingDuplicate,
				total: total, dups: dups, titleOK: titleOK, b: b, accountID: b.AccountID,
			}
		}, func(st submitSnap) {
			submit := func(allowDup bool) {
				if s.Cloud != st.b {
					return
				}
				done := func() { open.Set(false) }
				if d.record != nil {
					s.UploadCloudRecord(d.record.Ref, allowDup, done)
				} else {
					opts := client.CloudLibraryFileOptions{
						AllowDuplicate: allowDup,
						Metadata:       d.meta.uploadOverride(d.probed),
					}
					if len(d.artworkData) > 0 {
						opts.Artwork = bytes.NewReader(d.artworkData)
					}
					s.UploadCloudFile(d.name, d.data, opts, done)
				}
				a.SyncStore()
			}
			busyLbl := locales.CloudUploading()
			disabled := st.busy || st.checking || !st.titleOK

			// Partial duplicates on a multi-track local record: offer both Skip existing & Re-upload all.
			if d.record != nil && st.dups > 0 && st.dups < st.total {
				remaining := st.total - st.dups
				buttonOff(buttonPlain, locales.CloudUploadAllAgain(), nil, disabled).OnClick(func() { submit(true) })
				idle := locales.CloudUploadSkipExisting(strconv.Itoa(remaining))
				buttonRooms(buttonPrimary, pick(st.busy, busyLbl, idle), nil, disabled, idle, busyLbl).OnClick(func() { submit(false) })
				return
			}
			// Single file or all tracks already exist -> prompt Upload anyway.
			if st.dups > 0 {
				idle := locales.CloudUploadAnyway()
				buttonRooms(buttonPrimary, pick(st.busy, busyLbl, idle), nil, disabled, idle, busyLbl).OnClick(func() { submit(true) })
				return
			}
			idle := locales.CloudStartUpload()
			buttonRooms(buttonPrimary, pick(st.busy, busyLbl, idle), nil, disabled, idle, busyLbl).OnClick(func() { submit(false) })
		})
	})
}

// ---------------------------------------------------------------------------
// 3. Uploaded tracks manager + full 14-field metadata editor
// ---------------------------------------------------------------------------

func (a *App) cloudTracksDialog(d *cloudTracksDraft, open *ui.Signal[bool]) {
	if d == nil {
		return
	}
	s := a.Store
	ui.DynamicOn(d.editing.Get, func(ed *domain.CloudTrack) {
		if ed != nil {
			a.cloudTrackEditView(d, *ed, open)
			return
		}
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(locales.CloudUploadedTitle()).Style(style.FontSize(16), style.FontWeight(650))
			ui.Spacer()
			button(buttonGhost, "", icCross).Label(locales.ActionClose()).Tooltip(locales.ActionClose()).OnClick(func() { open.Set(false) })
		})
		ui.DynamicOn(a.sig.revServer.Get, func(_ uint64) {
			accounts := s.CloudAccounts()
			if len(accounts) > 1 {
				a.cloudTargetRow(accounts, func(_ string) {
					d.deleting.Set(0)
				})
			}
		})
		type listSnap struct {
			b             *store.CloudLibrary
			tracks        *domain.CloudTracksResponse
			loading, busy bool
			err           string
			actionErr     string
			deleting      uint32
		}
		dialogScroll("cloud-body", style.Shrink(1), style.MinHeight(0)).Children(func() {
			ui.DynamicOn(func() listSnap {
				_ = a.sig.revCloud.Get()
				b := s.Cloud
				if b == nil {
					return listSnap{}
				}
				return listSnap{
					b: b, tracks: b.Tracks, loading: b.LoadingTracks,
					busy: b.Pending["track"], err: b.TracksErr,
					actionErr: b.ActionErr, deleting: d.deleting.Get(),
				}
			}, func(st listSnap) {
				if st.b == nil {
					return
				}
				cloudError(st.actionErr)
				if st.tracks == nil || len(st.tracks.Tracks) == 0 {
					cloudListState(st.loading, st.err, locales.CloudNoTracks())
					return
				}
				cloudError(st.err)
				ui.Column().Children(func() {
					for _, tr := range st.tracks.Tracks {
						t := tr
						cloudListRow(t.CloudID, func() {
							if st.deleting == t.CloudID {
								cloudDetail(t.Title, locales.CloudDeleteWarning(), "")
								buttonOff(buttonPlain, locales.CloudConfirmDelete(), nil, st.busy).OnClick(func() {
									if s.Cloud == st.b {
										s.DeleteCloudTracks([]uint32{t.CloudID}, func() { d.deleting.Set(0) })
										a.SyncStore()
									}
								})
								buttonOff(buttonGhost, locales.ActionCancel(), nil, st.busy).OnClick(func() { d.deleting.Set(0) })
								return
							}
							var detail []string
							for _, part := range []string{t.Artist, t.Album, strings.ToUpper(t.Format), a.songLength(int(t.DurationMS))} {
								if part != "" {
									detail = append(detail, part)
								}
							}
							cloudDetail(t.Title, joinParts(detail), "")
							buttonOff(buttonGhost, locales.CloudEdit(), nil, st.busy).OnClick(func() {
								d.deleting.Set(0)
								d.meta = newCloudMetaFromTrack(t)
								copyTrack := t
								d.editing.Set(&copyTrack)
							})
							buttonOff(buttonGhost, locales.ActionDelete(), nil, st.busy).OnClick(func() {
								d.deleting.Set(t.CloudID)
							})
						})
					}
				})
			})
		})
	})
}

func (a *App) cloudTrackEditView(d *cloudTracksDraft, orig domain.CloudTrack, open *ui.Signal[bool]) {
	s := a.Store
	back := func() {
		d.editing.Set(nil)
		d.meta = nil
	}
	ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
		button(buttonGhost, "", icBack).Label(locales.ActionBack()).Tooltip(locales.ActionBack()).OnClick(back)
		ui.Text(locales.CloudEditTitle()).Style(style.FontSize(16), style.FontWeight(650))
		ui.Spacer()
		button(buttonGhost, "", icCross).Label(locales.ActionClose()).Tooltip(locales.ActionClose()).OnClick(func() { open.Set(false) })
	})
	dialogScroll("cloud-edit-body", style.Shrink(1), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
			a.cloudMetadataForm(d.meta, true)
			ui.DynamicOn(func() string {
				_ = a.sig.revCloud.Get()
				if s.Cloud != nil {
					return s.Cloud.ActionErr
				}
				return ""
			}, cloudError)
		})
	})
	type saveSnap struct {
		edit    domain.CloudTrackEdit
		changed bool
		valid   bool
		busy    bool
		b       *store.CloudLibrary
	}
	ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
		button(buttonPlain, locales.ActionCancel(), nil).OnClick(back)
		ui.DynamicOn(func() saveSnap {
			_ = a.sig.revCloud.Get()
			edit, changed := d.meta.trackEdit(orig)
			valid := strings.TrimSpace(d.meta.title.Get()) != ""
			b := s.Cloud
			busy := b != nil && b.Pending["track"]
			return saveSnap{edit: edit, changed: changed, valid: valid, busy: busy, b: b}
		}, func(st saveSnap) {
			buttonOff(buttonPrimary, locales.ActionSave(), nil, !st.valid || !st.changed || st.busy).OnClick(func() {
				if s.Cloud != st.b {
					return
				}
				s.EditCloudTrack(st.edit, back)
				a.SyncStore()
			})
		})
	})
}

func (a *App) cloudMetadataForm(m *cloudMetaFields, includeRating bool) {
	if m == nil {
		return
	}
	fieldCol := func(key, title string, sig *ui.Signal[string]) {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Text(title).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
			box, _ := fieldBox(key, sig, "", false)
			box.Style(style.Width(style.Fill), style.MinWidth(0))
		})
	}
	pairCol := func(key, title string, numSig, cntSig *ui.Signal[string]) {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Text(title).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				b1, _ := fieldBox(key+"-num", numSig, "#", false)
				b1.Style(style.Grow(1), style.Shrink(1), style.MinWidth(0))
				ui.Text("/").Style(style.FontSize(12), style.TextColor(adaptiveInk.Faint))
				b2, _ := fieldBox(key+"-cnt", cntSig, "", false)
				b2.Style(style.Grow(1), style.Shrink(1), style.MinWidth(0))
			})
		})
	}
	fieldCol("cloud-meta-title", locales.CloudFieldTitle(), m.title)
	ui.Row().Style(style.Gap(10)).Children(func() {
		fieldCol("cloud-meta-artist", locales.CloudFieldArtist(), m.artist)
		fieldCol("cloud-meta-album-artist", locales.CloudFieldAlbumArtist(), m.albumArtist)
	})
	ui.Row().Style(style.Gap(10)).Children(func() {
		fieldCol("cloud-meta-album", locales.CloudFieldAlbum(), m.album)
		fieldCol("cloud-meta-genre", locales.CloudFieldGenre(), m.genre)
	})
	ui.Row().Style(style.Gap(10)).Children(func() {
		fieldCol("cloud-meta-year", locales.CloudFieldYear(), m.year)
		pairCol("cloud-meta-track", locales.CloudFieldTrack(), m.trackNum, m.trackCnt)
	})
	ui.Row().Style(style.Gap(10)).Children(func() {
		pairCol("cloud-meta-disc", locales.CloudFieldDisc(), m.discNum, m.discCnt)
		fieldCol("cloud-meta-composer", locales.CloudFieldComposer(), m.composer)
	})
	ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
		if includeRating {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Text(locales.CloudFieldRating()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
				segmented("cloud-meta-rating", m.rating, []string{"—", "1★", "2★", "3★", "4★", "5★"}, nil)
			})
		}
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Text(locales.CloudFieldCompilation()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
			segmented("cloud-meta-compilation", m.compilation, []string{locales.CloudNo(), locales.CloudYes()}, nil)
		})
	})
	fieldCol("cloud-meta-comment", locales.CloudFieldComment(), m.comment)
}

// ---------------------------------------------------------------------------
// 4. Left-bottom sidebar activity slot (active uploads/transfers only; no Queue tab)
// ---------------------------------------------------------------------------

func (a *App) cloudNowSlot() {
	s := a.Store
	type cardSnap struct {
		job     *domain.CloudJobSummary
		failed  bool
		pending bool
	}
	readSnap := func() cardSnap {
		_ = a.sig.revCloud.Get()
		act := &s.CloudActivity
		if len(act.Active) > 0 {
			j := act.Active[0]
			return cardSnap{job: &j, pending: act.Pending["job:"+j.ID]}
		}
		if act.Failed != nil {
			j := *act.Failed
			return cardSnap{job: &j, failed: true, pending: act.Pending["job:"+j.ID]}
		}
		return cardSnap{}
	}
	live := func() bool { return readSnap().job != nil }
	reading := ui.NewSignal(ui.Untrack(readSnap))
	shown := ui.AnimateTo(func() float32 {
		if live() {
			return 1
		}
		return 0
	}, ui.Animation{Duration: sidebarSlide, Ease: ui.EaseOut})

	ui.Watch(readSnap, func(next, _ cardSnap) {
		if next.job != nil {
			reading.Set(next)
		}
	})
	ui.Watch(func() bool {
		return !live() && shown.Get() < 0.01
	}, func(clear, _ bool) {
		if clear {
			reading.Set(cardSnap{})
		}
	})

	ui.Column().Key("cloud-now-slot").Style(
		style.Overflow(style.Clip),
		style.Height(func() style.Length {
			if reading.Get().job == nil {
				return style.Px(0)
			}
			return style.Px((nowHeight + nowGap) * shown.Get())
		}),
		ui.LiveOpacity(shown),
	).Children(func() {
		ui.DynamicOn(reading.Get, func(st cardSnap) {
			if st.job == nil {
				return
			}
			j := *st.job
			card := ui.Row().Key("cloud-now").Style(
				style.Height(nowHeight), style.Padding(8), style.Gap(10),
				style.Radius(radiusControl), style.Align(style.Center),
			)
			paintSideFill(card, adaptiveInk.Wash, adaptiveInk.Track)
			card.Children(func() {
				if j.ArtworkURL != "" {
					widgets.ShowCover(func() widgets.Cover {
						return widgets.Cover{
							ArtTemplate: j.ArtworkURL, ArtPx: 80, HoldArt: a.holdArt, ArtKey: artKey,
							Placeholder: adaptiveInk.Track, Size: 40, Radius: radiusInner, Color: 1,
						}
					})
				} else {
					bg, fg, ic := adaptiveInk.AccentSoft, adaptiveInk.Accent, icUpload
					if st.failed {
						bg, fg, ic = adaptiveInk.BadSoft, adaptiveInk.Bad, icWarn
					}
					iconWell(40, bg).Children(func() {
						ui.Icon(ic).Style(style.FontSize(16), style.TextColor(fg))
					})
				}
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					title := strings.TrimSpace(j.Title)
					if title == "" {
						title = locales.CloudUploadTitle()
					}
					ui.Text(title).Style(style.FontSize(12), style.FontWeight(600), style.Ellipsis("…"), style.SingleLine(true))
					var sub string
					subColor := adaptiveInk.Muted
					switch {
					case st.failed:
						sub = locales.CloudSidebarFailed()
						subColor = adaptiveInk.Bad
					case j.Status == domain.CloudJobQueued:
						sub = locales.CloudSidebarQueued()
					case j.Kind == domain.CloudJobKindTransfer:
						sub = locales.CloudSidebarTransferring(strings.ToUpper(j.TargetStorefront), strconv.Itoa(j.CompletedItems), strconv.Itoa(max(1, j.TotalItems)))
					default:
						sub = locales.CloudSidebarUploading(strconv.Itoa(j.CompletedItems), strconv.Itoa(max(1, j.TotalItems)))
					}
					ui.Text(sub).Tooltip(j.Error).Style(
						style.FontSize(10.5), style.FontWeight(500), style.FontFeatures("tnum"),
						style.SingleLine(true), style.Ellipsis("…"), style.TextColor(subColor),
					)
					if !st.failed {
						frac := float32(0)
						if j.TotalItems > 0 {
							frac = float32(j.CompletedItems) / float32(j.TotalItems)
						}
						if j.Status == domain.CloudJobRunning && frac < 0.08 {
							frac = 0.08
						}
						fill := ui.AnimateTo(func() float32 { return frac }, ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut})
						ui.Box().Style(style.Height(3), style.Margin(2, 0, 0, 0), style.Radius(radiusFull), style.Background(adaptiveInk.Track)).Children(func() {
							ui.Box().Style(
								style.Width(func() style.Length { return style.Percent(fill.Get() * 100) }),
								style.Height(3), style.Radius(radiusFull), style.Background(adaptiveInk.Accent),
							)
						})
					}
				})
				if st.failed {
					buttonOff(buttonGhost, "", icSync, st.pending).Label(locales.ActionRetry()).Tooltip(locales.ActionRetry()).OnClick(func() {
						s.RetryCloudJob(j.ID)
						a.SyncStore()
					})
					buttonOff(buttonGhost, "", icCross, st.pending).Label(locales.ActionClose()).Tooltip(locales.ActionClose()).OnClick(func() {
						s.DismissFailedCloudJob(j.ID)
						a.SyncStore()
					})
				} else {
					buttonOff(buttonGhost, "", icCross, st.pending).Label(locales.ActionCancel()).Tooltip(locales.ActionCancel()).OnClick(func() {
						s.CancelCloudJob(j.ID)
						a.SyncStore()
					})
				}
			})
		})
	})
}

// ---------------------------------------------------------------------------
// Shared compact visual helpers
// ---------------------------------------------------------------------------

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
