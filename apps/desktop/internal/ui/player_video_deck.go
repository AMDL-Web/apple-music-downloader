package ui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/subtitles"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/playerrpc"
)

var (
	icCaptions       = icon(`<rect x="1.8" y="3" width="12.4" height="10" rx="1.8"/><path d="M6.9 6.6a1.4 1.4 0 1 0 0 2.8M10.9 6.6a1.4 1.4 0 1 0 0 2.8"/>`)
	icPiP            = icon(`<rect x="1.8" y="3" width="12.4" height="10" rx="1.6"/><rect x="7.8" y="7.4" width="5.2" height="4.2" rx="0.8" fill="currentColor" stroke="none"/>`)
	icFullscreen     = icon(`<path d="M2.5 6V3.5a1 1 0 0 1 1-1H6M10 2.5h2.5a1 1 0 0 1 1 1V6M13.5 10v2.5a1 1 0 0 1-1 1H10M6 13.5H3.5a1 1 0 0 1-1-1V10"/>`)
	icFullscreenExit = icon(`<path d="M6 2.5V5a1 1 0 0 1-1 1H2.5M10 2.5V5a1 1 0 0 0 1 1h2.5M13.5 10H11a1 1 0 0 0-1 1v2.5M2.5 10H5a1 1 0 0 1 1 1v2.5"/>`)
)

func videoQualityBadgeLabel(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "2160p", "4k":
		return "4K"
	case "1080p":
		return "1080p"
	case "720p", "hdmv":
		return "720p"
	case "480p", "sd", "sdmv":
		return "480p"
	case "local":
		return locales.PlayerLocal()
	case "preview":
		return locales.PlayerPreview()
	default:
		if q != "" {
			return strings.ToUpper(q)
		}
		return "MV"
	}
}

func videoCodecFamily(codec string) string {
	low := strings.ToLower(strings.TrimSpace(codec))
	switch {
	case strings.Contains(low, "dvh"):
		return "HEVC"
	case strings.Contains(low, "hvc") || strings.Contains(low, "hev"):
		return "HEVC"
	case strings.Contains(low, "avc") || strings.Contains(low, "h264"):
		return "H.264"
	default:
		return strings.ToUpper(strings.TrimSpace(codec))
	}
}

func videoRangeBucket(opt playerrpc.VideoStreamOption) string {
	lowCodec := strings.ToLower(strings.TrimSpace(opt.VideoCodec))
	vr := strings.ToUpper(strings.TrimSpace(opt.VideoRange))
	switch {
	case vr == "DV" || strings.Contains(lowCodec, "dvh"):
		return "DV"
	case vr == "PQ" || vr == "HDR" || vr == "HDR10":
		return "HDR"
	case vr == "HLG":
		return "HLG"
	default:
		return "SDR"
	}
}

func videoStreamTier(opt playerrpc.VideoStreamOption) string {
	tier := strings.ToLower(strings.TrimSpace(opt.Quality))
	if tier == "" || tier == "local" {
		if opt.Height >= 2000 || opt.Width >= 3200 {
			return "2160p"
		}
		if opt.Height >= 1000 || opt.Width >= 1600 {
			return "1080p"
		}
		if opt.Height >= 680 || opt.Width >= 1100 {
			return "720p"
		}
		if opt.Height >= 440 || opt.Width >= 700 {
			return "480p"
		}
		if opt.Height > 0 {
			return strconv.Itoa(opt.Height) + "p"
		}
		return ""
	}
	return tier
}

// videoStreamMediaSignature returns the protocol-independent media identity
// ("<tier>|<codec>|<range>") used to match a downloaded local file against its
// corresponding online stream, or "" when either tier or codec is unknown.
func videoStreamMediaSignature(opt playerrpc.VideoStreamOption) string {
	tier := videoStreamTier(opt)
	codec := videoCodecFamily(opt.VideoCodec)
	if tier == "" || codec == "" {
		return ""
	}
	return tier + "|" + codec + "|" + videoRangeBucket(opt)
}

func videoCodecRank(codec string) int {
	switch videoCodecFamily(codec) {
	case "HEVC":
		return 2
	case "H.264":
		return 1
	default:
		return 0
	}
}

func videoStreamGroupKey(opt playerrpc.VideoStreamOption) string {
	if opt.Protocol == "local" {
		return "local"
	}
	return opt.Protocol + "|" + videoStreamTier(opt) + "|" + videoRangeBucket(opt)
}

func videoStreamBetter(cand, prev playerrpc.VideoStreamOption) bool {
	cr, pr := videoCodecRank(cand.VideoCodec), videoCodecRank(prev.VideoCodec)
	if cr != pr {
		return cr > pr
	}
	return cand.Bandwidth > prev.Bandwidth
}

// partitionVideoStreams builds the outer quality menu and the "More" overflow:
//   - Local downloads stay in primary with their probed quality spec; any
//     online stream matching a downloaded file's (tier, codec, dynamic range)
//     is tucked into extra ("More") so the outer menu never duplicates it.
//   - Classic streams are folded into extra ("More") whenever any non-classic
//     stream (local or HLS) is present.
//   - Remaining streams promote a single winner per (Protocol, Tier, Dynamic
//     range) group into primary, preferring HEVC over H.264 first and then the
//     highest bitrate; alternate codecs (such as H.264 when HEVC exists at the
//     same resolution/range) and lower bitrates fold into extra ("More").
//   - If a group's winning stream matches an already-downloaded local file, the
//     group is omitted from primary rather than falling back to promote H.264.
//   - The currently active stream (activeID) is always kept visible in primary.
func partitionVideoStreams(streams []playerrpc.VideoStreamOption, activeID string) (primary, extra []playerrpc.VideoStreamOption) {
	if len(streams) == 0 {
		return nil, nil
	}
	hasNonClassic := false
	downloadedSigs := map[string]bool{}
	for _, opt := range streams {
		if opt.Protocol != "classic" {
			hasNonClassic = true
		}
		if opt.Protocol == "local" {
			if sig := videoStreamMediaSignature(opt); sig != "" {
				downloadedSigs[sig] = true
			}
		}
	}

	promoted := make(map[int]bool, len(streams))
	bestIdx := make(map[string]int, len(streams))
	for i, opt := range streams {
		if opt.Protocol == "local" {
			promoted[i] = true
			continue
		}
		if opt.Protocol == "classic" && hasNonClassic {
			continue
		}
		k := videoStreamGroupKey(opt)
		if prev, ok := bestIdx[k]; !ok || videoStreamBetter(opt, streams[prev]) {
			bestIdx[k] = i
		}
	}
	for _, idx := range bestIdx {
		if len(downloadedSigs) > 0 {
			if sig := videoStreamMediaSignature(streams[idx]); sig != "" && downloadedSigs[sig] {
				continue
			}
		}
		promoted[idx] = true
	}
	if activeID != "" {
		for i, opt := range streams {
			if opt.ID == activeID {
				promoted[i] = true
				break
			}
		}
	}
	primary = make([]playerrpc.VideoStreamOption, 0, len(promoted))
	extra = make([]playerrpc.VideoStreamOption, 0, len(streams)-len(promoted))
	for i, opt := range streams {
		if promoted[i] {
			primary = append(primary, opt)
		} else {
			extra = append(extra, opt)
		}
	}
	return primary, extra
}

func videoStreamTitleAndSpec(opt playerrpc.VideoStreamOption, detailed bool) (title, spec string) {
	tierKey := videoStreamTier(opt)
	rng := videoRangeBucket(opt)
	codec := videoCodecFamily(opt.VideoCodec)

	if opt.Protocol == "local" {
		var specParts []string
		if detailed && opt.Width > 0 && opt.Height > 0 {
			specParts = append(specParts, fmt.Sprintf("%d×%d", opt.Width, opt.Height))
		} else if tierKey != "" {
			specParts = append(specParts, videoQualityBadgeLabel(tierKey))
		}
		switch rng {
		case "DV":
			specParts = append(specParts, "DV")
		case "HDR":
			specParts = append(specParts, "HDR")
		case "HLG":
			specParts = append(specParts, "HLG")
		case "SDR":
			if detailed && codec != "" {
				specParts = append(specParts, "SDR")
			}
		}
		if codec != "" {
			specParts = append(specParts, codec)
		}
		if opt.FrameRate > 0 && (detailed || opt.FrameRate > 30.5) {
			if opt.FrameRate-float64(int(opt.FrameRate)) < 0.05 {
				specParts = append(specParts, fmt.Sprintf("%.0ffps", opt.FrameRate))
			} else {
				specParts = append(specParts, fmt.Sprintf("%.2ffps", opt.FrameRate))
			}
		}
		if opt.Bandwidth >= 1_000_000 {
			specParts = append(specParts, fmt.Sprintf("%.1fM", float64(opt.Bandwidth)/1_000_000))
		} else if opt.Bandwidth >= 1_000 {
			specParts = append(specParts, fmt.Sprintf("%dk", opt.Bandwidth/1_000))
		}
		return locales.PlayerLocal(), strings.Join(specParts, " · ")
	}
	tier := videoQualityBadgeLabel(opt.Quality)

	var titleParts []string
	if opt.Protocol == "classic" {
		titleParts = append(titleParts, "Classic")
	}
	titleParts = append(titleParts, tier)
	switch rng {
	case "DV":
		titleParts = append(titleParts, "Dolby Vision")
	case "HDR":
		titleParts = append(titleParts, "HDR")
	case "HLG":
		titleParts = append(titleParts, "HLG")
	}
	title = strings.Join(titleParts, " ")

	var specParts []string
	if detailed && opt.Width > 0 && opt.Height > 0 {
		specParts = append(specParts, fmt.Sprintf("%d×%d", opt.Width, opt.Height))
	}
	if codec != "" {
		specParts = append(specParts, codec)
	}
	if rng == "SDR" && opt.Protocol == "hls" && detailed {
		specParts = append(specParts, "SDR")
	}
	if opt.FrameRate > 0 && (detailed || opt.FrameRate > 30.5) {
		if opt.FrameRate-float64(int(opt.FrameRate)) < 0.05 {
			specParts = append(specParts, fmt.Sprintf("%.0ffps", opt.FrameRate))
		} else {
			specParts = append(specParts, fmt.Sprintf("%.2ffps", opt.FrameRate))
		}
	}
	if opt.Bandwidth >= 1_000_000 {
		specParts = append(specParts, fmt.Sprintf("%.1fM", float64(opt.Bandwidth)/1_000_000))
	} else if opt.Bandwidth >= 1_000 {
		specParts = append(specParts, fmt.Sprintf("%dk", opt.Bandwidth/1_000))
	}
	if detailed {
		if hdcp := strings.TrimSpace(opt.HDCP); hdcp != "" && !strings.EqualFold(hdcp, "NONE") {
			specParts = append(specParts, hdcp)
		}
		if opt.DRM != "" && opt.DRM != "classic" {
			specParts = append(specParts, "["+opt.DRM+"]")
		}
	}
	return title, strings.Join(specParts, " · ")
}

func videoStreamTriggerBadge(quality, streamID string, streams []playerrpc.VideoStreamOption) (string, bool) {
	if streamID != "" {
		for _, opt := range streams {
			if opt.ID == streamID {
				tierKey := videoStreamTier(opt)
				if opt.Protocol == "local" && tierKey == "" && videoCodecFamily(opt.VideoCodec) == "" {
					return locales.PlayerLocal(), false
				}
				tier := videoQualityBadgeLabel(tierKey)
				if tierKey == "" {
					tier = videoQualityBadgeLabel(opt.Quality)
				}
				rng := videoRangeBucket(opt)
				gold := tierKey == "2160p" || tierKey == "4k" || rng == "DV" || rng == "HDR" || rng == "HLG"
				switch rng {
				case "DV":
					return tier + " · DV", true
				case "HDR":
					return tier + " · HDR", true
				case "HLG":
					return tier + " · HLG", true
				}
				if opt.Protocol == "classic" {
					return "Classic · " + tier, false
				}
				if c := videoCodecFamily(opt.VideoCodec); c != "" {
					return tier + " · " + c, gold
				}
				return tier, gold
			}
		}
	}
	q := strings.ToLower(strings.TrimSpace(quality))
	return videoQualityBadgeLabel(quality), q == "2160p" || q == "4k"
}

func videoStreamsKey(streams []playerrpc.VideoStreamOption) string {
	if len(streams) == 0 {
		return ""
	}
	var b strings.Builder
	for i, opt := range streams {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(opt.ID)
		b.WriteByte('\t')
		b.WriteString(opt.Label)
	}
	return b.String()
}

func videoAudioTracksKey(tracks []playerrpc.VideoAudioOption) string {
	if len(tracks) == 0 {
		return ""
	}
	var b strings.Builder
	for i, tr := range tracks {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(tr.GroupID)
		b.WriteByte('\t')
		b.WriteString(tr.Label)
		b.WriteByte('\t')
		b.WriteString(tr.Spec)
	}
	return b.String()
}

func (p *Playback) videoAspect() float32 {
	_ = p.status.Get()
	if vp := p.Video.Get(); vp != nil {
		if w, h := vp.Size(); w > 0 && h > 0 {
			return float32(w) / float32(h)
		}
	}
	return 16.0 / 9
}

func (p *Playback) FloatingVideo() {
	ui.Shortcut(0, ui.KeySpace, p.space)
	ui.Shortcut(0, ui.KeyEscape, p.ToggleVideoWindow)
	root := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Group()
	root.Children(func() {
		ui.Box().DragWindow().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Bottom(0)).Children(func() {
			ui.DynamicOn(p.Video.Get, func(vp *ui.VideoPlayer) {
				if vp != nil {
					ui.Video(vp).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill)).PassThrough(true)
				}
			})
		})
		// Keep contrast over bright frames even when the pointer moves from
		// the drag surface onto the button. The cinema tools use a pale wash.
		control := func(b ui.Element) ui.Element {
			return b.Style(s.Background(s.Hex("#10121A").Alpha(.8)), s.Opacity(0),
				s.GroupHover(s.Opacity(1)), s.GroupFocusWithin(s.Opacity(1)),
				s.Hover(s.Opacity(1), s.Background(s.Hex("#282B35").Alpha(.95))),
				s.Pressed(s.Opacity(1), s.Scale(.94)), s.Cursor(s.CursorPointer),
				s.Align(s.Center), s.Justify(s.Center), ui.Animate(deckTouch))
		}
		closeBtn := control(ui.ButtonBase().Key("player-floating-close").Label(locales.ActionClose()).OnClick(p.ToggleVideoWindow)).Group()
		closeBtn.Style(s.Position(s.Absolute), s.Top(6), s.Left(6), s.Width(36), s.Height(36), s.Radius(18)).
			Children(func() { ui.Icon(icCross).Style(s.FontSize(18), s.TextColor(deckWhite), playerToolHover(icCross)) })
		play := ui.ButtonBase().Label(func() string {
			if p.Playing() {
				return locales.PlayerPause()
			}
			return locales.PlayerPlay()
		}).OnClick(p.toggle).Group().Style(s.Width(42), s.Height(42), s.Radius(21))
		control(play)
		play.Children(func() { p.transportIcon(20, deckWhite) })
	})
}

func (a *App) videoDeckContent(root ui.Element, travel *ui.Animated, header func() float32, collapse func()) {
	p := a.Player
	c := ui.Current()
	bar := c.TitleBar()
	qualityOpen := ui.NewSignal(false)
	qualityToolOpen := ui.NewSignal(false)
	moreOpen := ui.NewSignal(false)
	captionsOpen := ui.NewSignal(false)
	videoOwnedFS := ui.NewSignal(false)
	var lastFSToggle time.Time
	closeQuality := func() {
		qualityOpen.Set(false)
		qualityToolOpen.Set(false)
	}

	ui.Watch(p.expanded.Get, func(expanded, _ bool) {
		if !expanded {
			closeQuality()
			moreOpen.Set(false)
			captionsOpen.Set(false)
		}
	})
	ui.Watch(func() string { return p.Current().ID }, func(nextID, prevID string) {
		if nextID != prevID {
			closeQuality()
			moreOpen.Set(false)
			captionsOpen.Set(false)
		}
	})
	ui.Watch(qualityOpen.Get, func(open, _ bool) {
		if open {
			qualityToolOpen.Set(false)
			captionsOpen.Set(false)
		} else if !qualityToolOpen.Peek() {
			moreOpen.Set(false)
		}
	})
	ui.Watch(qualityToolOpen.Get, func(open, _ bool) {
		if open {
			qualityOpen.Set(false)
			captionsOpen.Set(false)
		} else if !qualityOpen.Peek() {
			moreOpen.Set(false)
		}
	})
	ui.Watch(captionsOpen.Get, func(open, _ bool) {
		if open {
			closeQuality()
		}
	})

	toggleFullscreen := func() {
		if p.ToggleFullscreen == nil {
			return
		}
		now := c.Now()
		if !lastFSToggle.IsZero() && now.Sub(lastFSToggle) < 250*time.Millisecond {
			return
		}
		lastFSToggle = now
		entering := p.Fullscreen == nil || !p.Fullscreen.Peek()
		videoOwnedFS.Set(entering)
		p.ToggleFullscreen()
	}
	exitOrCollapse := func() {
		if qualityOpen.Peek() || qualityToolOpen.Peek() {
			closeQuality()
			return
		}
		if captionsOpen.Peek() {
			captionsOpen.Set(false)
			return
		}
		if videoOwnedFS.Peek() && p.Fullscreen != nil && p.Fullscreen.Peek() && p.ToggleFullscreen != nil {
			videoOwnedFS.Set(false)
			p.ToggleFullscreen()
			return
		}
		collapse()
	}
	root.OverlayShortcut(0, ui.KeyF, toggleFullscreen).OverlayShortcut(0, ui.KeyEscape, exitOrCollapse)

	var back, mute, volume, sliderEl, qualityBtn, qualityToolBtn, ccBtn, queueBtn, pipBtn, fsBtn, surface, artistLink, previewSignInBtn ui.Element
	previewSignInHover := ui.NewSignal(false)
	var transportBtns []ui.Element
	var chromeShown *ui.Memo[bool]

	previewIntro := ui.NewSignal(false)
	var cancelPreviewIntro func()
	armPreviewIntro := func() {
		if cancelPreviewIntro != nil {
			cancelPreviewIntro()
			cancelPreviewIntro = nil
		}
		previewIntro.Set(true)
		cancelPreviewIntro = c.After(4*time.Second, func() {
			cancelPreviewIntro = nil
			previewIntro.Set(false)
		})
	}
	ui.OnCleanup(func() {
		if cancelPreviewIntro != nil {
			cancelPreviewIntro()
			cancelPreviewIntro = nil
		}
	})
	type previewIntroKey struct {
		id       string
		quality  string
		expanded bool
	}
	readPreviewIntro := func() previewIntroKey {
		return previewIntroKey{
			id:       p.Current().ID,
			quality:  strings.ToLower(strings.TrimSpace(p.VideoQuality.Get())),
			expanded: p.expanded.Get(),
		}
	}
	if init := ui.Untrack(readPreviewIntro); init.expanded && init.quality == "preview" && init.id != "" {
		armPreviewIntro()
	}
	ui.Watch(readPreviewIntro, func(next, prev previewIntroKey) {
		if next.expanded && next.quality == "preview" && next.id != "" {
			if !prev.expanded || prev.quality != "preview" || prev.id != next.id {
				armPreviewIntro()
			}
			return
		}
		if cancelPreviewIntro != nil {
			cancelPreviewIntro()
			cancelPreviewIntro = nil
		}
		previewIntro.Set(false)
	})

	openAccountSettings := func() {
		closeQuality()
		captionsOpen.Set(false)
		if videoOwnedFS.Peek() && p.Fullscreen != nil && p.Fullscreen.Peek() && p.ToggleFullscreen != nil {
			videoOwnedFS.Set(false)
			p.ToggleFullscreen()
		}
		p.expanded.Set(false)
		a.GoSettings("account")
	}

	// Pure dark cinema canvas behind the video frame.
	ui.Box().Key("player-video-bg").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
		s.Background(s.Hex("#08090D")),
		ui.LiveOpacity(func() float32 { return unit(travel.Get() / deckOpaqueAt) }),
	)

	// Right-side queue drawer reveal (matches audio deck's 440ms reveal curve).
	queueOpen := func() bool { return p.pane.Get() == queuePane }
	split := a.deckReveal(queueOpen, 440*time.Millisecond, ui.CubicBezier(.32, 0, .28, 1))
	drawerW := func() float32 {
		w := c.Size().Get().Width
		return min(360, max(280, w*0.28))
	}
	stageW := func() float32 {
		return max(320, c.Size().Get().Width-drawerW()*split())
	}
	stageRight := func() s.Length { return s.Px(drawerW() * split()) }
	// Move one live surface all the way back to its slot. With the sidebar
	// hidden, use the title player's cover or fade into the page instead.
	ui.Watch(func() bool { return travel.Get() > 0 }, func(on, _ bool) { p.present.Set(on) })
	ui.OnCleanup(func() { p.present.Set(false) })
	origin := func() ui.Rect {
		if p.videoOrigin.Valid() {
			return p.videoOrigin.Bounds()
		}
		if p.origin.Valid() {
			return p.origin.Bounds()
		}
		return ui.Rect{}
	}
	stage := func() ui.Rect {
		size := c.Size().Get()
		to := ui.Rect{W: size.Width - drawerW()*split(), H: size.Height}
		k := travel.Get()
		if k >= 1 {
			return to
		}
		from := origin()
		if from.W <= 0 || from.H <= 0 {
			return to
		}
		return ui.Rect{X: from.X * (1 - k), Y: from.Y * (1 - k), W: lerp(from.W, to.W, k), H: lerp(from.H, to.H, k)}
	}
	capsuleWidth := func() float32 {
		w := stageW()
		return min(680, max(320, w-24))
	}
	sideZoneWidth := func() float32 {
		cw := capsuleWidth()
		if cw < 520 {
			return 116
		}
		if cw < 600 {
			return 146
		}
		return 172
	}

	// Main video stage + optional right queue drawer.
	ui.Box().Key("player-video-body").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
	).Children(func() {
		// Full-bleed video canvas preserving original aspect ratio (never cropped).
		surface = ui.ButtonBase().Key("player-video-surface").Label(func() string {
			if p.Playing() {
				return locales.PlayerPause()
			}
			return locales.PlayerPlay()
		}).OnClick(func() {
			if qualityOpen.Peek() || qualityToolOpen.Peek() || captionsOpen.Peek() {
				closeQuality()
				captionsOpen.Set(false)
				return
			}
			p.toggle()
		}).Style(
			s.Position(s.Absolute),
			s.Left(func() s.Length { return s.Px(stage().X) }), s.Top(func() s.Length { return s.Px(stage().Y) }),
			s.Width(func() s.Length { return s.Px(stage().W) }), s.Height(func() s.Length { return s.Px(stage().H) }),
			s.Radius(func() float32 { return (radiusControl - 2) * (1 - travel.Get()) }),
			ui.LiveOpacity(func() float32 {
				k := travel.Get()
				if k == 0 || !p.videoOrigin.Valid() {
					return unit(k / deckOpaqueAt)
				}
				return 1
			}),
			s.Align(s.Center), s.Justify(s.Center),
			s.Overflow(s.Clip),
		)
		surface.Children(func() {
			ui.DynamicOn(p.mainVideo, func(vp *ui.VideoPlayer) {
				if vp != nil {
					ui.Video(vp).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill))
				}
			})
			// Calm frameless slow-buffering hint (shared with deckSlowNotice in the
			// audio player — no center spinner ring during normal loads).
			ui.Show(func() bool {
				return !p.VideoFloating.Get() && p.status.Get().Failure == ""
			}, func() {
				a.slowBufferingNotice("player-video-slow-notice", s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0))
			})
		})

		// Sliding right queue drawer when toggled open.
		ui.Show(func() bool { return split() > 0.005 }, func() {
			ui.Column().Key("player-video-queue").Style(
				s.Position(s.Absolute), s.Top(func() s.Length { return s.Px(header() + 8) }),
				s.Right(0), s.Bottom(24),
				s.Width(func() s.Length { return s.Px(drawerW()) }),
				s.Padding(0, 20, 0, 12),
				ui.LivePose(func() s.Transform { return s.Transform{X: (1 - split()) * drawerW()} }),
				ui.LiveOpacity(func() float32 { return smoothstep(0.15, 1, split()) * travel.Get() }),
			).Children(a.playerQueue)
		})
	})

	// Persistent full-width top window drag strip (behind head's controls and
	// independent of idle fade, matching audio Now Playing).
	ui.Box().Key("player-video-drag-strip").Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0),
		s.Height(func() s.Length { return s.Px(header()) }),
	).DragWindow()

	// Top-left floating bar: Liquid Glass collapse pill + title/artist pill.
	head := ui.Row().Key("player-video-head").PassThrough(true).Style(
		s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0),
		s.Height(func() s.Length { return s.Px(header()) }),
		s.PaddingStart(func() float32 { return max(20, bar.Get().Left+captionGap) }),
		s.PaddingEnd(func() float32 { return max(20, bar.Get().Right+captionGap) }),
		s.Align(s.Center), s.Gap(10),
	)
	deckPart(head, travel, .48, -10).Children(func() {
		collapsePill := glassRow().Style(
			s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.17)),
			s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, .28)}),
		)
		a.deckPopoverSurface(collapsePill)
		collapsePill.Children(func() {
			back = deckTool("collapse", locales.PlayerCollapse(), icChevron, nil, exitOrCollapse)
		})

		titlePill := ui.Row().Key("player-video-title-pill").
			PassThrough(func() bool { return chromeShown != nil && !chromeShown.Get() }).
			Style(
				s.Height(deckCapsule), s.Radius(deckCapsule/2), s.Padding(0, 14, 0, 14),
				s.Align(s.Center), s.Gap(6), s.Overflow(s.Clip),
				s.MaxWidth(func() s.Length { return s.Px(min(680, max(240, c.Size().Get().Width-140))) }),
				s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.17)),
				s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, .28)}),
			)
		a.deckPopoverSurface(titlePill)
		titlePill.Children(func() {
			ui.Text(func() string { return p.Current().Title }).Style(
				s.FontSize(13.5), s.FontWeight(600), s.TextColor(deckWhite),
				s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
			)
			ui.Show(func() bool { return p.Current().Artist != "" && !p.failed() }, func() {
				ui.Text("·").Style(s.FontSize(12.5), s.TextColor(deckWhite.Alpha(0.45)), s.NoShrink(true))
				ui.DynamicOn(func() listening.Track {
					t := p.Current()
					return listening.Track{Artist: t.Artist, ArtistID: t.ArtistID, Storefront: t.Storefront}
				}, func(t listening.Track) {
					artistTextStyle := s.Of(s.FontSize(12.5), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
					if !ampapi.IsCatalogID(t.ArtistID) {
						ui.Text(t.Artist).Style(artistTextStyle, s.TextColor(deckMuted))
						return
					}
					b := ui.ButtonBase().Key("player-video-artist").Role(ui.RoleLink).Label(t.Artist).
						PassThrough(func() bool { return chromeShown != nil && !chromeShown.Get() }).
						Style(
							s.Shrink(1), s.MinWidth(0), s.Cursor(s.CursorPointer), s.TextColor(deckMuted),
							s.Hover(s.TextColor(deckWhite), s.Underline(true)),
							s.FocusVisible(s.Underline(true)),
						).OnClick(func() {
						qualityOpen.Set(false)
						captionsOpen.Set(false)
						if videoOwnedFS.Peek() && p.Fullscreen != nil && p.Fullscreen.Peek() && p.ToggleFullscreen != nil {
							videoOwnedFS.Set(false)
							p.ToggleFullscreen()
						}
						p.expanded.Set(false)
						a.openArtistDirect(client.SearchHit{Type: "artist", ID: t.ArtistID, Name: t.Artist}, t.Storefront)
					})
					artistLink = b
					ui.OnCleanup(func() {
						if artistLink == b {
							artistLink = ui.Element{}
						}
					})
					b.Children(func() {
						ui.Text(t.Artist).Style(artistTextStyle)
					})
				})
			})
			ui.Show(func() bool { return p.failed() }, func() {
				ui.Text("·").Style(s.FontSize(12.5), s.TextColor(deckWhite.Alpha(0.45)), s.NoShrink(true))
				ui.Text(p.artistOrError).Style(
					s.FontSize(12.5), s.TextColor(s.Hex("#ffe2d9")),
					s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0),
				)
			})
		})
	})

	// Floating bottom Liquid Glass cinema capsule (aligned with main audio & spatial HUDs).
	foot := ui.Row().Key("player-video-foot").Style(
		s.Position(s.Absolute), s.Left(0), s.Right(stageRight), s.Bottom(22),
		s.Justify(s.Center), s.Align(s.End),
	).PassThrough(true)
	deckPart(foot, travel, .6, 10).Children(func() {
		capsule := ui.Column().Key("player-video-capsule").Style(
			s.Width(func() s.Length { return s.Px(capsuleWidth()) }),
			s.Padding(10, 18, 10, 18), s.Gap(6), s.Radius(22),
			s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.17)),
			s.Shadow(s.BoxShadow{Y: 8, Blur: 24, Color: s.RGBA(0, 0, 0, .34)}),
		)
		a.deckPopoverSurface(capsule)
		capsule.Children(func() {
			// Row 1: full-width seekable timeline + centered quality badge between timestamps
			// (matching playingDeck's exact elapsed | qualityBadge | remaining rhythm).
			var elapsed, remaining func() string
			ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
				ui.Row().Style(s.Width(s.Fill)).Children(func() {
					sliderEl, elapsed, remaining = p.playerSlider(fullTimeline)
				})
				ui.Row().Style(s.Width(s.Fill), s.Height(24), s.Align(s.Center)).Children(func() {
					clock := s.Of(s.Grow(1), s.Basis(0), s.MinWidth(0), s.SingleLine(true), s.TextColor(deckMuted))
					monoFn(elapsed, 11.5).Style(clock)
					qualityBtn = a.videoQualityBadge(qualityOpen, moreOpen, openAccountSettings)
					monoFn(remaining, 11.5).Style(clock, s.TextAlign(s.End))
				})
			})

			// Row 2: symmetric 3-zone controls so Play/Pause sits dead-center.
			ui.Row().Style(s.Width(s.Fill), s.Height(38), s.Align(s.Center), s.Gap(8)).Children(func() {
				// Left zone: volume mute + slider.
				ui.Row().Style(s.Width(func() s.Length { return s.Px(sideZoneWidth()) }), s.NoShrink(true), s.Align(s.Center)).Children(func() {
					mute, volume = p.volumeRow(true)
				})

				// Center zone: compact transport controls (shared parameterized primitive).
				transportBtns = p.transportControls(transportSpec{
					edge: 34, center: 40, skip: 19, main: 22,
					ink: deckWhite, modes: true, gap: 4, grow: true,
				})

				// Right zone: clean tool cluster [CC (when available)] [Quality] [Queue] [PiP] [Fullscreen].
				ui.Row().Style(s.Width(func() s.Length { return s.Px(sideZoneWidth()) }), s.NoShrink(true), s.Align(s.Center), s.Justify(s.End), s.Gap(2)).Children(func() {
					ccBtn = a.videoCaptionsTool(captionsOpen, qualityOpen)

					qualityToolBtn = a.videoQualityTool(qualityToolOpen, moreOpen, openAccountSettings)

					queueBtn = deckTool("queue", locales.PlayerQueue(), icQueue, queueOpen, func() {
						closeQuality()
						captionsOpen.Set(false)
						p.togglePane(queuePane)
					})

					if p.ToggleVideoWindow != nil {
						pipDisabled := func() bool {
							vp := p.Video.Get()
							return vp == nil || !vp.Ready()
						}
						pipBtn = deckTool("pip", locales.PlayerPiP(), icPiP, p.VideoFloating.Get, func() {
							closeQuality()
							captionsOpen.Set(false)
							p.ToggleVideoWindow()
						}).Disabled(pipDisabled).Style(s.When(pipDisabled, s.Opacity(.35)))
					}

					fsActive := func() bool { return p.Fullscreen != nil && p.Fullscreen.Get() }
					fsLabel := func() string {
						if fsActive() {
							return locales.PlayerExitFullscreen()
						}
						return locales.PlayerFullscreen()
					}
					fsBtn = transportTarget(ui.ButtonBase().Key("player-fullscreen").Label(fsLabel).Checked(fsActive).OnClick(toggleFullscreen), deckButton)
					fsBtn.Children(func() {
						ui.Icon(func() *ui.SVG {
							if fsActive() {
								return icFullscreenExit
							}
							return icFullscreen
						}).Style(s.FontSize(18), s.TextColor(deckWhite), transportHover())
					})
				})
			})
		})
	})

	// Cinema closed-caption / subtitle overlay above the bottom HUD.
	a.videoSubtitleOverlay(stageRight)

	// Liquid Glass preview notice above the bottom HUD when playback degraded
	// to Apple's cleartext preview (e.g. remote-wrapper-only or signed-out mode).
	previewNotice := ui.Row().Key("player-video-preview-notice").Style(
		s.Position(s.Absolute), s.Left(0), s.Right(stageRight), s.Bottom(162),
		s.Padding(0, 16), s.Justify(s.Center),
	).PassThrough(true)
	deckPart(previewNotice, travel, .55, 8).Children(func() {
		ui.DynamicOn(func() string {
			if p.VideoFloating.Get() || p.VideoSwitchFailed.Get() || p.failed() || qualityOpen.Get() || qualityToolOpen.Get() || captionsOpen.Get() {
				return ""
			}
			return a.videoPreviewReason()
		}, func(reason string) {
			if reason == "" {
				return
			}
			pill, btn := a.videoPreviewNoticePill(reason, stageW, func() bool {
				return chromeShown != nil && !chromeShown.Get()
			}, func(in bool) {
				previewSignInHover.Set(in)
			}, openAccountSettings)
			_ = pill
			if btn.Valid() {
				previewSignInBtn = btn
				ui.OnCleanup(func() {
					if previewSignInBtn == btn {
						previewSignInBtn = ui.Element{}
						previewSignInHover.Set(false)
					}
				})
			}
		})
	})

	// Liquid Glass transient toast when an explicit stream switch fails.
	ui.Show(p.VideoSwitchFailed.Get, func() {
		ui.OnCleanup(c.After(3*time.Second, func() { p.VideoSwitchFailed.Set(false) }))
		ui.Row().Style(s.Position(s.Absolute), s.Left(0), s.Right(stageRight), s.Bottom(124), s.Justify(s.Center)).PassThrough(true).Children(func() {
			toast := ui.Row().Style(
				s.Height(32), s.Padding(0, 14), s.Radius(16), s.Align(s.Center),
				s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.17)),
				s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, .28)}),
				a.fadePresence(),
			)
			a.deckPopoverSurface(toast)
			toast.Children(func() {
				ui.Text(locales.PlayerVideoUnavailable()).Style(s.FontSize(12), s.TextColor(deckWhite), s.SingleLine(true))
			})
		})
	})

	// Auto-fade top-left header and bottom floating capsule while playing,
	// registering every interactive leaf so focus keeps chrome awake and faded
	// buttons pass pointer hits cleanly to the video stage.
	keepChrome := func() bool {
		return qualityOpen.Get() || qualityToolOpen.Get() || captionsOpen.Get() || queueOpen() || previewIntro.Get() || p.VideoSwitching.Get() || !p.Playing() || p.status.Get().Loading || (artistLink.Valid() && artistLink.FocusVisible()) || previewSignInHover.Get() || (previewSignInBtn.Valid() && previewSignInBtn.FocusVisible())
	}
	controls := make([]ui.Element, 0, 16)
	controls = append(controls, back, mute, volume, sliderEl, queueBtn, fsBtn)
	if qualityBtn.Valid() {
		controls = append(controls, qualityBtn)
	}
	if qualityToolBtn.Valid() {
		controls = append(controls, qualityToolBtn)
	}
	if ccBtn.Valid() {
		controls = append(controls, ccBtn)
	}
	if pipBtn.Valid() {
		controls = append(controls, pipBtn)
	}
	controls = append(controls, transportBtns...)
	var fade s.Attr
	fade, chromeShown = a.deckEdgeFadeState(root, keepChrome, controls...)
	active, hidden := c.WindowActive(), c.WindowHidden()
	stageCursor := func() s.CursorShape {
		if p.expanded.Get() && p.Current().IsVideo && active.Get() && !hidden.Get() && !chromeShown.Get() {
			return s.CursorNone
		}
		return s.CursorDefault
	}
	root.Style(s.Cursor(stageCursor))
	surface.Style(s.Cursor(stageCursor))
	head.Style(fade)
	previewNotice.Style(fade)
	foot.Style(fade)
}

func (a *App) videoPreviewReason() string {
	p := a.Player
	if p == nil || !strings.EqualFold(strings.TrimSpace(p.VideoQuality.Get()), "preview") {
		return ""
	}
	if p.VideoFallbackReason != nil {
		if r := strings.TrimSpace(p.VideoFallbackReason.Get()); r != "" {
			return r
		}
	}
	if a.localAccountMissing() {
		return "account"
	}
	return "unavailable"
}

func videoPreviewReasonText(reason string) string {
	switch reason {
	case "account":
		return locales.PlayerVideoPreviewAccount()
	case "browser":
		return locales.PlayerVideoPreviewBrowser()
	default:
		return locales.PlayerVideoPreviewUnavailable()
	}
}

func (a *App) videoPreviewNoticePill(reason string, stageW func() float32, passThrough func() bool, onHover func(bool), onSignIn func()) (pill, signInBtn ui.Element) {
	showSignIn := reason == "account"
	pill = ui.Row().Key("player-video-preview-pill").
		PassThrough(passThrough).
		Style(
			s.Height(34), s.Radius(17),
			s.Align(s.Center), s.Gap(8),
			s.MaxWidth(func() s.Length { return s.Px(max(240, stageW()-32)) }),
			s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.17)),
			s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, .28)}),
			a.fadePresence(),
		)
	if showSignIn {
		// 1px border + 4px inset = 5px visual margin on top/right/bottom;
		// inner Fill-height button (24px) gets R = 17 - 5 = 12 for concentric geometry.
		pill.Style(s.Padding(4, 4, 4, 12))
	} else {
		pill.Style(s.Padding(0, 14, 0, 12))
	}
	a.deckPopoverSurface(pill)
	pill.Children(func() {
		ui.Icon(icInfo).Style(s.FontSize(13.5), s.TextColor(deckWhite.Alpha(.84)), s.NoShrink(true))
		msg := videoPreviewReasonText(reason)
		ui.Text(msg).TooltipTruncated().Style(
			s.FontSize(12), s.FontWeight(550), s.TextColor(deckWhite),
			s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
		)
		if showSignIn {
			signInBtn = ui.ButtonBase().Key("player-video-preview-signin").
				Label(locales.PlayerVideoPreviewSignIn()).
				PassThrough(passThrough).
				OnHover(onHover).
				OnClick(onSignIn).
				Style(
					s.Height(s.Fill), s.Radius(12), s.Padding(0, 11),
					s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
					s.Background(deckWhite.Alpha(.16)),
					s.Hover(s.Background(deckWhite.Alpha(.26))),
					s.Pressed(s.Scale(.97)),
					s.Cursor(s.CursorPointer), ui.Animate(deckTouch),
				)
			signInBtn.Children(func() {
				ui.Text(locales.PlayerVideoPreviewSignIn()).Style(
					s.FontSize(11.5), s.FontWeight(600), s.TextColor(deckWhite), s.SingleLine(true),
				)
			})
		}
	})
	return pill, signInBtn
}

func hasVideoQualityChoices(p *Playback) bool {
	return p.VideoQuality.Get() != "" || p.VideoStreamID.Get() != "" || len(p.VideoStreams.Get()) > 0 || len(p.VideoQualities.Get()) > 0
}

func (a *App) videoQualityPopover(trigger ui.Element, open, moreOpen *ui.Signal[bool], key string, align s.Alignment, offset float32, openAccountSettings func()) {
	a.deckStreamPopover(trigger, open, key, ui.Placement{Side: ui.SideTop, Align: align, Offset: offset, EdgeMargin: 12}, func() {
		ui.Show(moreOpen.Get, func() {
			a.videoStreamMoreMenu(open, func() { moreOpen.Set(false) })
		}, func() {
			a.videoStreamOuterMenu(open, func() { moreOpen.Set(true) }, openAccountSettings)
		})
	})
}

func (a *App) videoQualityTool(open, moreOpen *ui.Signal[bool], openAccountSettings func()) ui.Element {
	p := a.Player
	hasAny := func() bool { return hasVideoQualityChoices(p) }
	btn := deckTool("video-quality-tool", locales.PlayerVideoQuality(), icSliders, open.Get, func() {
		p.VideoSwitchFailed.Set(false)
		if !open.Peek() && p.LoadVideoChoices != nil {
			p.LoadVideoChoices()
		}
		open.Set(!open.Peek())
	}).Hidden(func() bool { return !hasAny() }).PassThrough(func() bool { return !hasAny() })

	a.videoQualityPopover(btn, open, moreOpen, "player-video-quality-tool-menu", s.End, 84, openAccountSettings)
	return btn
}

func (a *App) videoQualityBadge(open, moreOpen *ui.Signal[bool], openAccountSettings func()) ui.Element {
	p := a.Player
	type badge struct {
		text string
		gold bool
	}
	hasAny := func() bool { return hasVideoQualityChoices(p) }
	trigger := ui.ButtonBase().Key("player-video-quality").Label(locales.PlayerVideoQuality()).OnClick(func() {
		p.VideoSwitchFailed.Set(false)
		if !open.Peek() && p.LoadVideoChoices != nil {
			p.LoadVideoChoices()
		}
		open.Set(!open.Peek())
	}).Group().Style(
		s.Height(24), s.MinWidth(48), s.Padding(0, 10), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center),
		s.Cursor(s.CursorPointer),
		s.When(func() bool { return !hasAny() }, s.Opacity(0)),
	).PassThrough(func() bool { return !hasAny() })
	trigger.Children(func() {
		// Scale the inner visual wrapper so PopoverBase's anchor (trigger)
		// keeps untransformed bounds during press/release and never bobs.
		ui.Box().Style(
			s.Align(s.Center), s.Justify(s.Center),
			s.GroupPressed(s.Scale(.97)), ui.Animate(deckTouch),
		).Children(func() {
			ui.DynamicOn(func() badge {
				lbl, gold := videoStreamTriggerBadge(p.VideoQuality.Get(), p.VideoStreamID.Get(), p.VideoStreams.Get())
				return badge{text: lbl, gold: gold}
			}, func(b badge) {
				ui.Row().Style(stTagBase, s.When(p.VideoSwitching.Get, s.Opacity(.52))).Children(func() {
					if !b.gold {
						tagText(b.text, deckMuted)
						return
					}
					goldTagText(b.text)
				})
			})
		})
	})

	a.videoQualityPopover(trigger, open, moreOpen, "player-video-quality-menu", s.Center, 54, openAccountSettings)

	return trigger
}

func (a *App) videoStreamOuterMenu(open *ui.Signal[bool], openMore, openAccountSettings func()) {
	p := a.Player
	type outerKey struct {
		streamsSig    string
		tiersSig      string
		audioSig      string
		activeID      string
		activeQ       string
		activeAG      string
		previewReason string
		switching     bool
		loading       bool
	}
	keyFn := func() outerKey {
		return outerKey{
			streamsSig:    videoStreamsKey(p.VideoStreams.Get()),
			tiersSig:      strings.Join(p.VideoQualities.Get(), ","),
			audioSig:      videoAudioTracksKey(p.VideoAudioTracks.Get()),
			activeID:      p.VideoStreamID.Get(),
			activeQ:       p.VideoQuality.Get(),
			activeAG:      p.VideoAudioGroup.Get(),
			previewReason: a.videoPreviewReason(),
			switching:     p.VideoSwitching.Get(),
			loading:       p.VideoChoicesLoading.Get(),
		}
	}
	ui.DynamicOn(keyFn, func(ok outerKey) {
		streams := p.VideoStreams.Peek()
		audioTracks := p.VideoAudioTracks.Peek()
		ui.Column().Style(s.MinWidth(272), s.Gap(2)).Children(func() {
			if len(streams) > 0 {
				primary, extra := partitionVideoStreams(streams, ok.activeID)
				for _, opt := range primary {
					item := opt
					title, spec := videoStreamTitleAndSpec(item, false)
					isActive := (ok.activeID != "" && ok.activeID == item.ID) || (ok.activeID == "" && (strings.EqualFold(ok.activeQ, item.Quality) || (item.Protocol == "local" && strings.EqualFold(ok.activeQ, "local"))))
					isSwitching := ok.switching && isActive
					a.deckStreamRow(deckStreamRowSpec{
						key:       "video-stream-" + item.ID,
						isLocal:   item.Protocol == "local",
						title:     title,
						spec:      spec,
						active:    isActive,
						switching: isSwitching,
						onClick: func() {
							open.Set(false)
							if p.SwitchVideoQuality != nil && (!isActive || ok.switching) {
								p.SwitchVideoQuality(item.ID)
							}
						},
					})
				}

				// Orthogonal audio track selector: shown only when the active
				// HLS stream offers >= 2 distinct audio codecs (e.g. Atmos / AC-3 / AAC).
				isHLS := strings.HasPrefix(ok.activeID, "hls:") || ok.activeAG != ""
				if isHLS && len(audioTracks) >= 2 && p.SwitchVideoAudio != nil {
					deckStreamDivider()
					ui.Text(locales.FieldMVAudioLabel()).Style(
						s.Padding(2, 10), s.FontSize(11), s.FontWeight(550), s.TextColor(deckWhite.Alpha(.50)), s.SingleLine(true),
					)
					for _, tr := range audioTracks {
						audio := tr
						activeAudio := strings.EqualFold(ok.activeAG, audio.GroupID)
						switchingAudio := ok.switching && activeAudio
						a.deckStreamRow(deckStreamRowSpec{
							key:       "video-audio-" + audio.GroupID,
							title:     audio.Label,
							spec:      audio.Spec,
							active:    activeAudio,
							switching: switchingAudio,
							onClick: func() {
								open.Set(false)
								if !activeAudio || ok.switching {
									p.SwitchVideoAudio(audio.GroupID)
								}
							},
						})
					}
				}

				if len(extra) > 0 || ok.loading {
					a.deckStreamMoreButton("player-video-more", len(extra), ok.loading, openMore)
				}
				return
			}

			// Fallback tier list when only VideoQualities is populated (e.g. legacy callers/tests).
			if ok.tiersSig == "" {
				if ok.previewReason != "" {
					ui.Row().Key("video-preview-menu-info").Style(s.Padding(6, 10), s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Icon(icInfo).Style(s.FontSize(13), s.TextColor(deckWhite.Alpha(.78)), s.NoShrink(true))
						ui.Text(videoPreviewReasonText(ok.previewReason)).Style(
							s.FontSize(12), s.TextColor(deckWhite.Alpha(.88)), s.SingleLine(true),
						)
					})
					if ok.previewReason == "account" && openAccountSettings != nil {
						deckStreamDivider()
						a.deckStreamRow(deckStreamRowSpec{
							key:   "video-preview-menu-signin",
							title: locales.PlayerVideoPreviewSignIn(),
							onClick: func() {
								open.Set(false)
								openAccountSettings()
							},
						})
					}
				}
				return
			}
			tiers := strings.Split(ok.tiersSig, ",")
			for _, tier := range tiers {
				t := tier
				isActive := strings.EqualFold(ok.activeQ, t)
				isSwitching := ok.switching && isActive
				a.deckStreamRow(deckStreamRowSpec{
					key:       "video-tier-" + t,
					isLocal:   t == "local",
					title:     videoQualityBadgeLabel(t),
					active:    isActive,
					switching: isSwitching,
					onClick: func() {
						open.Set(false)
						if p.SwitchVideoQuality != nil && (!isActive || ok.switching) {
							p.SwitchVideoQuality(t)
						}
					},
				})
			}
			if ok.tiersSig == "local" {
				ui.Row().Style(s.Height(28), s.Align(s.Center), s.Padding(0, 10), s.Gap(6)).Children(func() {
					if ok.loading {
						ui.Text(locales.PlayerOnline()).Style(s.FontSize(11.5), s.TextColor(deckMuted))
						ui.Spinner().Style(s.FontSize(11.5), s.TextColor(deckMuted))
					} else {
						ui.Text(locales.PlayerVideoUnavailable()).Style(s.FontSize(11.5), s.TextColor(deckMuted))
					}
				})
			}
		})
	})
}

func (a *App) videoStreamMoreMenu(open *ui.Signal[bool], goBack func()) {
	p := a.Player
	type moreKey struct {
		streamsSig string
		activeID   string
		activeQ    string
		switching  bool
	}
	keyFn := func() moreKey {
		return moreKey{
			streamsSig: videoStreamsKey(p.VideoStreams.Get()),
			activeID:   p.VideoStreamID.Get(),
			activeQ:    p.VideoQuality.Get(),
			switching:  p.VideoSwitching.Get(),
		}
	}
	ui.DynamicOn(keyFn, func(mk moreKey) {
		streams := p.VideoStreams.Peek()
		ui.Column().Style(s.Width(368), s.Gap(2)).Children(func() {
			a.deckStreamMoreHeader("player-video-more-back", goBack)
			ui.Box().Style(s.Height(1), s.Margin(2, 6), s.Background(deckWhite.Alpha(.10)))
			ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(300)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
					for _, opt := range streams {
						item := opt
						title, spec := videoStreamTitleAndSpec(item, true)
						isActive := (mk.activeID != "" && mk.activeID == item.ID) || (mk.activeID == "" && (strings.EqualFold(mk.activeQ, item.Quality) || (item.Protocol == "local" && strings.EqualFold(mk.activeQ, "local"))))
						isSwitching := mk.switching && isActive
						a.deckStreamRow(deckStreamRowSpec{
							key:       "video-more-" + item.ID,
							isLocal:   item.Protocol == "local",
							title:     title,
							spec:      spec,
							active:    isActive,
							switching: isSwitching,
							onClick: func() {
								open.Set(false)
								if p.SwitchVideoQuality != nil && (!isActive || mk.switching) {
									p.SwitchVideoQuality(item.ID)
								}
							},
						})
					}
				})
			})
		})
	})
}

func (a *App) videoCaptionsTool(open, qualityOpen *ui.Signal[bool]) ui.Element {
	p := a.Player
	hasSubs := func() bool { return len(p.VideoSubtitles.Get()) > 0 }
	active := func() bool { return p.VideoSubtitleID.Get() != "" }

	btn := deckTool("captions", locales.PlayerCaptions(), icCaptions, active, func() {
		qualityOpen.Set(false)
		if len(p.VideoSubtitles.Peek()) == 0 {
			return
		}
		open.Set(!open.Peek())
	}).Hidden(func() bool { return !hasSubs() }).PassThrough(func() bool { return !hasSubs() })

	a.deckStreamPopover(btn, open, "player-video-captions-menu", ui.Placement{Side: ui.SideTop, Align: s.End, Offset: 14, EdgeMargin: 12}, func() {
		type capKey struct {
			sig    string
			active string
		}
		ui.DynamicOn(func() capKey {
			subs := p.VideoSubtitles.Get()
			var b strings.Builder
			for _, sub := range subs {
				b.WriteString(sub.ID)
				b.WriteByte('|')
			}
			return capKey{sig: b.String(), active: p.VideoSubtitleID.Get()}
		}, func(ck capKey) {
			subs := p.VideoSubtitles.Peek()
			a.deckStreamRow(deckStreamRowSpec{
				key:    "video-sub-off",
				title:  locales.PlayerCaptionsOff(),
				active: ck.active == "",
				onClick: func() {
					open.Set(false)
					if p.SelectVideoSubtitle != nil {
						p.SelectVideoSubtitle("")
					}
				},
			})
			for _, opt := range subs {
				item := opt
				isAct := ck.active == item.ID
				spec := strings.ToUpper(strings.TrimSpace(item.Language))
				a.deckStreamRow(deckStreamRowSpec{
					key:    "video-sub-" + item.ID,
					title:  item.Name,
					spec:   spec,
					active: isAct,
					onClick: func() {
						open.Set(false)
						if p.SelectVideoSubtitle != nil {
							p.SelectVideoSubtitle(item.ID)
						}
					},
				})
			}
		})

		ui.Box().Style(s.Height(1), s.Margin(3, 6), s.Background(deckWhite.Alpha(.10)))

		offsetMS := func() int {
			if p.subtitleOffsetRev != nil {
				_ = p.subtitleOffsetRev.Get()
			}
			return mode.NormalizeSubtitleOffsetMS(a.Settings.SubtitleOffsetMS)
		}
		nudge := func(delta int) {
			a.changePlayback(func(next *mode.Settings) {
				next.SubtitleOffsetMS = mode.NormalizeSubtitleOffsetMS(next.SubtitleOffsetMS + delta)
			})
		}
		resetOffset := func() {
			if mode.NormalizeSubtitleOffsetMS(a.Settings.SubtitleOffsetMS) == 0 {
				return
			}
			a.changePlayback(func(next *mode.Settings) {
				next.SubtitleOffsetMS = 0
			})
		}
		atMin := func() bool { return offsetMS() <= mode.SubtitleOffsetMinMS }
		atMax := func() bool { return offsetMS() >= mode.SubtitleOffsetMaxMS }
		isZero := func() bool { return offsetMS() == 0 }

		stepBtn := func(key, label, glyph string, disabled func() bool, onClick func()) {
			ui.ButtonBase().Key(key).Label(label).Disabled(disabled).OnClick(onClick).Style(
				s.Width(24), s.Height(24), s.Radius(7), s.NoShrink(true),
				s.Align(s.Center), s.Justify(s.Center),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(deckWhite.Alpha(.12))),
				s.Pressed(s.Scale(.94), s.Background(deckWhite.Alpha(.16))),
				s.When(disabled, s.Opacity(.32), s.Cursor(s.CursorDefault)),
				ui.Animate(deckTouch),
			).Children(func() {
				ui.Text(glyph).Style(
					s.FontSize(14), s.FontWeight(550), s.LineHeight(1),
					s.TextColor(deckWhite), s.SingleLine(true),
				)
			})
		}

		ui.Row().Key("video-sub-offset-row").Style(
			s.Width(s.Fill), s.Height(34), s.Padding(0, 8, 0, 10),
			s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10),
		).Children(func() {
			ui.Text(locales.PlayerCaptionsOffset()).Style(
				s.FontSize(12.5), s.FontWeight(500), s.TextColor(deckWhite.Alpha(.78)),
				s.SingleLine(true),
			)
			ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
				stepBtn("video-sub-offset-minus", locales.PlayerCaptionsEarlier(), "−", atMin, func() {
					nudge(-mode.SubtitleOffsetStepMS)
				})
				ui.ButtonBase().Key("video-sub-offset-reset").Label(locales.PlayerCaptionsReset()).
					Disabled(isZero).OnClick(resetOffset).Style(
					s.Width(52), s.Height(24), s.Radius(7), s.NoShrink(true),
					s.Align(s.Center), s.Justify(s.Center),
					s.When(func() bool { return !isZero() }, s.Cursor(s.CursorPointer), s.Hover(s.Background(deckWhite.Alpha(.1)))),
					s.Pressed(s.Scale(.96)),
					ui.Animate(deckTouch),
				).Children(func() {
					monoFn(func() string { return formatSubtitleOffset(offsetMS()) }, 12).Style(
						s.FontWeight(550), s.SingleLine(true), s.TextAlign(s.Center),
						s.TextColor(func() s.Color {
							if isZero() {
								return deckMuted
							}
							return deckWhite
						}),
					)
				})
				stepBtn("video-sub-offset-plus", locales.PlayerCaptionsLater(), "+", atMax, func() {
					nudge(mode.SubtitleOffsetStepMS)
				})
			})
		})
	}, s.MinWidth(220))

	return btn
}

func formatSubtitleOffset(ms int) string {
	ms = mode.NormalizeSubtitleOffsetMS(ms)
	if ms == 0 {
		return "0.0s"
	}
	sign := "+"
	if ms < 0 {
		sign = "-"
		ms = -ms
	}
	return fmt.Sprintf("%s%d.%ds", sign, ms/1000, (ms%1000)/100)
}

func (a *App) videoSubtitleOverlay(stageRight func() s.Length) {
	p := a.Player
	activeText := func() string {
		if p.VideoFloating.Get() || p.VideoSubtitleID.Get() == "" {
			return ""
		}
		cues := p.VideoSubtitleCues.Get()
		if len(cues) == 0 {
			return ""
		}
		if p.subtitleOffsetRev != nil {
			_ = p.subtitleOffsetRev.Get()
		}
		pos := p.State.Get().Position
		if vp := p.Video.Get(); vp != nil && vp.Ready() {
			if live := vp.Position(); live > 0 {
				pos = live
			}
		}
		offset := time.Duration(mode.NormalizeSubtitleOffsetMS(a.Settings.SubtitleOffsetMS)) * time.Millisecond
		return activeSubtitleCueText(cues, pos-offset)
	}
	ui.Show(func() bool { return activeText() != "" }, func() {
		fontSize := func() float32 { return max(12, min(34, 17*a.lyricSizeScale())) }
		maxW := func() s.Length { return s.Px(min(840, max(560, 640*a.lyricSizeScale()))) }
		ui.Row().Key("player-video-subtitle").Style(
			s.Position(s.Absolute), s.Left(0), s.Right(stageRight),
			s.Padding(0, 24), s.Bottom(128), s.Justify(s.Center),
		).PassThrough(true).Children(func() {
			ui.Box().Style(
				s.MaxWidth(maxW), s.Padding(7, 16), s.Radius(12),
				s.Background(s.RGBA(8, 10, 16, .74)),
				s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.12)),
				s.Shadow(s.BoxShadow{Y: 4, Blur: 14, Color: s.RGBA(0, 0, 0, .38)}),
			).PassThrough(true).Children(func() {
				ui.Text(activeText).Style(
					s.FontSize(fontSize), s.FontWeight(550), s.LineHeight(1.38),
					s.TextColor(deckWhite), s.TextAlign(s.Center),
				)
			})
		})
	})
}

func activeSubtitleCueText(cues []subtitles.Cue, pos time.Duration) string {
	if len(cues) == 0 {
		return ""
	}
	// Binary search the last cue with Start <= pos.
	idx := sort.Search(len(cues), func(i int) bool { return cues[i].Start > pos }) - 1
	if idx < 0 {
		return ""
	}
	if pos < cues[idx].End {
		return cues[idx].Text
	}
	return ""
}
