package ui

import (
	"context"
	"math"
	"runtime"
	"slices"
	"strconv"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

const (
	qOrderRow  = float32(32)
	qOrderGap  = float32(4)
	qOrderPad  = float32(3)
	qOrderHead = float32(28)
)

var qAccent = s.Hex("#93a8ff")

// playerCodecDrag identifies a playback encoding row dragged inside "More codecs".
type playerCodecDrag string

// qualityOrderDrag tracks an in-flight drag or spring landing inside the player's
// "More codecs" dual-block list, mirroring settings' orderDrag (orderfield.go).
type qualityOrderDrag struct {
	rev          *ui.Signal[uint64]
	item         string
	on, off      []string
	press        string
	grabX, grabY float32
	needGrab     bool
	lastAt       ui.Point
	dragW        float32
	dragAt       *ui.Signal[ui.Point]
	box          ui.Element
	dragRow      ui.Element
	landed       string
	land         s.Transform
	landAt       time.Time
	landGen      uint64
	cancelLand   func()
}

func (d *qualityOrderDrag) ensureSignals() {
	if d.rev == nil {
		d.rev = ui.NewSignal(uint64(0))
	}
	if d.dragAt == nil {
		d.dragAt = ui.NewSignal(ui.Point{})
	}
}

func (d *qualityOrderDrag) bump() {
	if d.rev != nil {
		d.rev.Set(d.rev.Peek() + 1)
	}
}

func (d *qualityOrderDrag) setDragAt(at ui.Point) {
	if d.needGrab && d.dragRow.Valid() {
		rb := d.dragRow.Bounds()
		if rb.W > 0 {
			d.grabX = clampDragGrab(at.X-rb.X, rb.W)
			d.grabY = clampDragGrab(at.Y-rb.Y, rb.H)
		}
		d.needGrab = false
	}
	d.lastAt = at
	if d.dragAt != nil {
		d.dragAt.Set(at)
	}
}

type qOrderBlocks struct{ onH, offTop, offH float32 }

func qBlocksFor(n, m int) qOrderBlocks {
	span := func(k int) float32 {
		k = max(k, 1)
		return 2*qOrderPad + float32(k)*qOrderRow + float32(k-1)*qOrderGap
	}
	b := qOrderBlocks{onH: span(n), offH: span(m)}
	b.offTop = b.onH + qOrderHead
	return b
}

func (b qOrderBlocks) height() float32 { return b.offTop + b.offH }

func (b qOrderBlocks) top(inUse bool, i int) float32 {
	y := qOrderPad + float32(i)*(qOrderRow+qOrderGap)
	if !inUse {
		y += b.offTop
	}
	return y
}

func (a *App) placeQualityCodec(on, off []string, item string, y float32) ([]string, []string) {
	other := func(v string) bool { return v == item }
	on, off = slices.DeleteFunc(slices.Clone(on), other), slices.DeleteFunc(slices.Clone(off), other)
	best, inUse, at := math.Inf(1), true, len(on)
	try := func(use bool, i int) {
		n, m := len(on), len(off)
		if use {
			n++
		} else {
			m++
		}
		if n < 1 {
			return
		}
		mid := qBlocksFor(n, m).top(use, i) + qOrderRow/2
		if d := math.Abs(float64(mid - y)); d < best {
			best, inUse, at = d, use, i
		}
	}
	for i := range len(on) + 1 {
		try(true, i)
	}
	for i := range len(off) + 1 {
		try(false, i)
	}
	if inUse {
		on = slices.Insert(on, at, item)
	}
	return on, a.qualitySlots(playerstate.UnusedQualitySlots(on))
}

func (d *qualityOrderDrag) settle(now time.Time, on, off []string, px, py float32) {
	use, i := where(on, off, d.item)
	d.landGen++
	d.landed, d.landAt = d.item, now
	d.land = s.Transform{X: px - d.grabX - qOrderPad, Y: py - d.grabY - qBlocksFor(len(on), len(off)).top(use, i)}
	d.item = ""
	d.press = ""
	d.needGrab = false
}

// The queue gilds all 24-bit files. The detail describes the actual stream,
// so 24/48 is still Lossless even when Hi-Res is the preferred quality.
func qualityTitle(q qualityKey, level string) string {
	switch {
	case playerstate.IsLosslessCodec(q.codec) && q.rate > 48000:
		return locales.PlayerHiRes()
	case playerstate.IsLosslessCodec(q.codec):
		return locales.PlayerLossless()
	case playerstate.IsAtmos(level):
		return "Dolby Atmos"
	case level == "high":
		return locales.PlayerHigh()
	case level == "efficient":
		return locales.PlayerEfficient()
	default:
		return locales.PlayerAudioQuality()
	}
}

func qualitySlotLabel(slot string) string {
	switch slot {
	case playerstate.SlotLocal:
		return locales.PlayerLocal()
	case playerstate.SlotHiRes:
		return locales.PlayerHiRes()
	case playerstate.SlotLossless:
		return locales.PlayerLossless()
	case playerstate.SlotAtmosEC3:
		return locales.PlayerAtmosSpatial()
	case playerstate.SlotAtmosBinaural:
		return locales.PlayerAtmosHeadphones()
	case playerstate.SlotAtmosDownmix:
		return locales.PlayerAtmosSpeakers()
	case playerstate.SlotHigh:
		return locales.PlayerHigh()
	case playerstate.SlotEfficient:
		return locales.PlayerEfficient()
	default:
		return locales.PlayerAudioQuality()
	}
}

func formatTrackStreamSpec(st playerstate.TrackStream) string {
	if st.Codec == "" {
		return ""
	}
	if st.Slot == playerstate.SlotAtmosEC3 || st.Codec == "ec3" || st.Codec == "ec-3" {
		if st.BitRate > 0 {
			return "EC-3 · " + format.Number(float64(st.BitRate)/1000, 0) + " kbps"
		}
		return "EC-3 · 48 kHz"
	}
	if st.Slot == playerstate.SlotEfficient {
		if st.BitRate > 0 {
			return "HE-AAC " + format.Number(float64(st.BitRate)/1000, 0) + " kbps"
		}
		return "HE-AAC"
	}
	text, _ := playbackQualitySpec(st.Codec, st.BitDepth, st.SampleRate, st.BitRate)
	return text
}

// Live playback reports measured rates, rounded rather than truncated.
func playbackQualitySpec(codec string, depth, rate, bitrate int) (string, bool) {
	if codec == "ec3" || codec == "ec-3" {
		if bitrate > 0 {
			return "Dolby Atmos · EC-3 " + format.Number(float64(bitrate)/1000, 0) + " kbps", true
		}
		return "Dolby Atmos · EC-3", true
	}
	text, gold := qualitySpec(codec, depth, rate, 0)
	if codec == "aac" && bitrate > 0 {
		text += " " + format.Number(float64(bitrate)/1000, 0) + " kbps"
	}
	return text, gold
}

func currentStatusStream(st listening.Status) (playerstate.TrackStream, bool) {
	slot := playerstate.SlotOfStatus(st)
	if slot == "" || st.Codec == "" {
		return playerstate.TrackStream{}, false
	}
	return playerstate.TrackStream{
		Slot:       slot,
		LocalIndex: st.Signal.LocalIndex,
		Codec:      st.Codec,
		BitDepth:   st.Signal.BitDepth,
		SampleRate: st.Signal.SampleRate,
		BitRate:    st.Signal.Bitrate,
		Quality:    st.Signal.Quality,
	}, true
}

// Browser playback only offers streams. Keep the local slot out of both
// blocks, including their numbering and drag targets, without mutating defaults.
func (a *App) qualitySlots(slots []string) []string {
	if a.BrowserConsole || runtime.GOOS == "js" {
		if i := slices.Index(slots, playerstate.SlotLocal); i >= 0 {
			return slices.Concat(slots[:i], slots[i+1:])
		}
	}
	return slots
}

func (a *App) savedQualityMenuLists() (on, off []string) {
	raw := a.Settings.QualityMenu
	if a.Player != nil && a.Player.qualityMenu != nil {
		if v := a.Player.qualityMenu.Get(); v != "" {
			raw = v
		}
	}
	on = a.qualitySlots(playerstate.NormalizeQualityMenu(raw))
	if len(on) == 0 { // An older browser could pin only the local slot.
		on = a.qualitySlots(playerstate.DefaultQualityMenuSlots)
	}
	return on, a.qualitySlots(playerstate.UnusedQualitySlots(on))
}

func (a *App) saveQualityMenu(on []string) {
	encoded := playerstate.EncodeQualityMenu(on)
	next := a.Settings
	next.QualityMenu = encoded
	a.set.draft.QualityMenu = encoded
	if a.Player != nil && a.Player.qualityMenu != nil {
		a.Player.qualityMenu.Set(encoded)
	}
	if a.Act != nil {
		a.Act.ApplySettings(next)
	} else {
		a.Settings = next
	}
}

func (a *App) scheduleQualityLandClear(c *ui.Context) {
	p := a.Player
	if p == nil {
		return
	}
	d := &p.qualityOrder
	if d.cancelLand != nil {
		d.cancelLand()
	}
	gen := d.landGen
	d.cancelLand = c.After(orderLanding, func() {
		if d.landGen == gen {
			d.landed = ""
			d.bump()
		}
	})
}

func (a *App) cancelQualityDragAt(c *ui.Context, item string, at ui.Point) {
	p := a.Player
	if p == nil {
		return
	}
	d := &p.qualityOrder
	if item == "" || (d.item != item && d.landed != item) || !d.box.Valid() {
		return
	}
	d.item = item
	d.setDragAt(at)
	origin := d.box.Bounds()
	px, py := at.X-origin.X, at.Y-origin.Y
	on, off := a.savedQualityMenuLists()
	d.settle(c.Now(), on, off, px, py)
	a.scheduleQualityLandClear(c)
	d.bump()
}

func (a *App) bindQualityOrderRoot(root ui.Element) {
	p := a.Player
	if p == nil {
		return
	}
	c := ui.Current()
	d := &p.qualityOrder
	d.ensureSignals()
	root.OnDragMove(func(v playerCodecDrag, at ui.Point) {
		if string(v) != d.item {
			return
		}
		d.setDragAt(at)
	})
	root.OnDrop(func(v playerCodecDrag, at ui.Point) {
		a.cancelQualityDragAt(c, string(v), at)
	})
}

func trackStreamsKey(t listening.Track, fallbackID string) string {
	id := t.ID
	if id == "" {
		id = fallbackID
	}
	if id == "" {
		return ""
	}
	if t.ID != id {
		return id
	}
	return t.Account + "\x00" + t.Storefront + "\x00" + id
}

func (a *App) syncTrackStreams(t listening.Track, probe bool) {
	p := a.Player
	if p == nil {
		return
	}
	key := trackStreamsKey(t, t.ID)
	if key == "" {
		if p.streamsCancel != nil {
			p.streamsCancel()
			p.streamsCancel = nil
		}
		p.streamsSong = ""
		p.streamsSig.Set(nil)
		p.streamsLoading.Set(false)
		p.streamsResolved.Set("")
		p.streamsFailed.Set("")
		return
	}
	if cached, ok := p.streamsCache[key]; ok {
		if p.streamsSong == key && p.streamsResolved.Peek() == key {
			return
		}
		if p.streamsCancel != nil && p.streamsSong != key {
			p.streamsCancel()
			p.streamsCancel = nil
		}
		p.streamsSong = key
		p.streamsSig.Set(cached)
		p.streamsLoading.Set(false)
		p.streamsFailed.Set("")
		p.streamsResolved.Set(key)
		return
	}
	if !probe {
		if p.streamsSong != key {
			if p.streamsCancel != nil {
				p.streamsCancel()
				p.streamsCancel = nil
			}
			p.streamsSong = key
			p.streamsSig.Set(nil)
			p.streamsLoading.Set(false)
			p.streamsResolved.Set("")
			p.streamsFailed.Set("")
		}
		return
	}
	a.ensureTrackStreams(t)
}

func (a *App) ensureTrackStreams(t listening.Track) {
	p := a.Player
	key := trackStreamsKey(t, t.ID)
	if p == nil || key == "" {
		return
	}
	if cached, ok := p.streamsCache[key]; ok {
		if p.streamsSong == key && p.streamsResolved.Peek() == key {
			return
		}
		if p.streamsCancel != nil && p.streamsSong != key {
			p.streamsCancel()
			p.streamsCancel = nil
		}
		p.streamsSong = key
		p.streamsSig.Set(cached)
		p.streamsLoading.Set(false)
		p.streamsFailed.Set("")
		p.streamsResolved.Set(key)
		return
	}
	if p.streamsSong == key && p.streamsLoading.Peek() {
		return
	}
	if p.streamsCancel != nil {
		p.streamsCancel()
		p.streamsCancel = nil
	}
	p.streamsSong = key
	p.streamsSig.Set(nil)
	p.streamsResolved.Set("")
	p.streamsFailed.Set("")
	fetch := p.TrackStreams
	if fetch == nil {
		p.streamsLoading.Set(false)
		p.streamsFailed.Set(key)
		return
	}
	p.streamsLoading.Set(true)
	c := ui.Current()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	p.streamsCancel = cancel
	go func() {
		defer cancel()
		streams, err := fetch(ctx, t)
		if ctx.Err() != nil {
			return
		}
		c.Post(func() {
			if p.streamsSong != key {
				return
			}
			p.streamsLoading.Set(false)
			if err == nil {
				if streams == nil {
					streams = []playerstate.TrackStream{}
				}
				if len(p.streamsCache) > 64 {
					clear(p.streamsCache)
				}
				p.streamsCache[key] = streams
				p.streamsSig.Set(streams)
				p.streamsFailed.Set("")
				p.streamsResolved.Set(key)
				return
			}
			p.streamsFailed.Set(key)
		})
	}()
}

// effectiveTrackStreams returns the real playable streams for the active song,
// ensuring the currently playing rendition is always represented even while
// the full manifest inventory is still loading.
func (p *Playback) effectiveTrackStreams(st listening.Status) []playerstate.TrackStream {
	var list []playerstate.TrackStream
	if p.streamsSong == trackStreamsKey(p.current.Peek(), st.ID) {
		list = p.streamsSig.Get()
	}
	cur, hasCur := currentStatusStream(st)
	if len(list) == 0 {
		if hasCur {
			return []playerstate.TrackStream{cur}
		}
		return nil
	}
	if !hasCur {
		return list
	}
	for _, item := range list {
		if item.Slot == cur.Slot && (cur.Slot != playerstate.SlotLocal || item.LocalIndex == cur.LocalIndex) {
			return list
		}
	}
	return append([]playerstate.TrackStream{cur}, list...)
}

// deckPopoverGlass provides AMDL's unified translucent Liquid Glass material
// for Now Playing and Spatial Stage popovers so they inherit the active cover
// light or wallpaper theme naturally while blurring text behind them.
var deckPopoverGlass = glass.Glass{Tint: s.RGBA(12, 14, 20, 0.66)}

func (a *App) qualityBadge() {
	p := a.Player
	open := ui.NewSignal(false)
	moreMode := ui.NewSignal(false)
	ui.Watch(p.expanded.Get, func(expanded, _ bool) {
		if !expanded {
			open.Set(false)
			moreMode.Set(false)
		}
	})
	ui.Watch(func() string { return trackStreamsKey(p.Current(), p.status.Get().ID) }, func(nextID, prevID string) {
		if nextID != prevID {
			open.Set(false)
			moreMode.Set(false)
		}
	})
	ui.Watch(open.Get, func(isOpen, _ bool) {
		if !isOpen {
			moreMode.Set(false)
			return
		}
		if cur := p.current.Peek(); cur.ID != "" {
			a.ensureTrackStreams(cur)
		} else if id := p.status.Peek().ID; id != "" {
			a.ensureTrackStreams(listening.Track{ID: id})
		}
	})

	type badge struct {
		text string
		gold bool
	}
	badgeInfo := ui.NewMemo(func() badge {
		q := p.badgeQuality.Get()
		if q.codec == "" && p.status.Get().Failure == "quality" {
			return badge{text: locales.PlayerAudioQuality()}
		}
		text, gold := playbackQualitySpec(q.codec, q.depth, q.rate, q.bitrate)
		return badge{text, gold}
	})
	badgeLabel := func() string { return badgeInfo.Get().text }
	ui.Show(func() bool { return badgeLabel() != "" }, func() {
		trigger := ui.ButtonBase().Key("player-quality").Label(badgeLabel).OnClick(func() { open.Set(!open.Peek()) }).
			Style(s.Height(18), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer), s.Pressed(s.Scale(.97)), ui.Animate(deckTouch))
		trigger.Children(func() {
			ui.DynamicOn(badgeInfo.Get, func(b badge) {
				ui.Row().Style(stTagBase).Children(func() {
					if !b.gold {
						tagText(b.text, deckMuted)
						return
					}
					ui.Box().Children(func() {
						tagText(b.text, s.Hex("#efc579"))
						tagText(b.text, s.Hex("#fff4d1")).AccessHidden(true).PassThrough(true).
							Style(s.Position(s.Absolute), s.Left(0), s.Top(0)).
							Mask(ui.Mask{Image: ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
								{At: 0, Color: s.Transparent}, {At: .55, Color: deckWhite}, {At: 1, Color: s.Transparent},
							}}})
					})
				})
			})
		})
		ui.PopoverBase(trigger, open, func(panel ui.Element) {
			// Only the popover root enters on first layout. On dismissal MyGo
			// keeps just the children with an exit, so fade the whole card there.
			panel.Style(a.fadeMotion(fadeEnter))
			card := ui.Column().Key("player-quality-popover").Style(
				s.MaxWidth(func() s.Length { return s.Px(max(120, ui.Current().Size().Get().Width-24)) }),
				s.Padding(5), s.Gap(2), s.Radius(15),
				s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.17)),
				s.Shadow(s.BoxShadow{Y: 6, Blur: 18, Color: s.RGBA(0, 0, 0, .28)}),
				a.fadeMotion(fadeExit),
			)
			deckPopoverSurface(card)
			card.Children(func() {
				ui.Show(moreMode.Get, func() {
					a.qualityMoreEditor(func() { moreMode.Set(false) })
				}, func() {
					a.qualityOuterMenu(func() { moreMode.Set(true) })
				})
			})
		}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 14, EdgeMargin: 12})
	})
}

func (a *App) qualityOuterMenu(openMore func()) {
	p := a.Player
	type outerKey struct {
		id         string
		codec      string
		local      bool
		localIndex int
		depth      int
		rate       int
		bitrate    int
		quality    string
		pinnedKey  string
		switching  string
		loading    bool
		streamsLen int
	}
	keyFn := func() outerKey {
		st := p.status.Get()
		on, _ := a.savedQualityMenuLists()
		streams := p.effectiveTrackStreams(st)
		return outerKey{
			id:         st.ID,
			codec:      st.Codec,
			local:      st.Local,
			localIndex: st.Signal.LocalIndex,
			depth:      st.Signal.BitDepth,
			rate:       st.Signal.SampleRate,
			bitrate:    st.Signal.Bitrate,
			quality:    st.Signal.Quality,
			pinnedKey:  playerstate.EncodeQualityMenu(on),
			switching:  p.SwitchingStream.Get(),
			loading:    p.streamsLoading.Get(),
			streamsLen: len(streams),
		}
	}

	ui.DynamicOn(keyFn, func(ok outerKey) {
		st := p.status.Peek()
		streams := p.effectiveTrackStreams(st)
		pinned := playerstate.NormalizeQualityMenu(ok.pinnedKey)
		activeSlot := playerstate.SlotOfStatus(st)
		activeLocal := st.Signal.LocalIndex

		// Project user's pinned slot order onto the streams actually available
		// on this song. Multiple local copies expand in place under SlotLocal.
		var outer []playerstate.TrackStream
		added := func(it playerstate.TrackStream) bool {
			for _, x := range outer {
				if x.Slot == it.Slot && (it.Slot != playerstate.SlotLocal || x.LocalIndex == it.LocalIndex) {
					return true
				}
			}
			return false
		}
		for _, slot := range pinned {
			for _, it := range streams {
				if it.Slot == slot && !added(it) {
					outer = append(outer, it)
				}
			}
		}
		// Always keep the currently playing rendition visible so an unpinned
		// choice or a track lacking all pinned slots never yields an empty menu.
		if cur, hasCur := currentStatusStream(st); hasCur && !added(cur) {
			matched := cur
			for _, it := range streams {
				if it.Slot == cur.Slot && (cur.Slot != playerstate.SlotLocal || it.LocalIndex == cur.LocalIndex) {
					matched = it
					break
				}
			}
			outer = append(outer, matched)
		}

		hiddenAvail := 0
		for _, it := range streams {
			if !added(it) {
				hiddenAvail++
			}
		}

		ui.Column().Style(s.MinWidth(256), s.MaxWidth(func() s.Length {
			w := ui.Current().Size().Get().Width
			return s.Px(max(120, w-24))
		}), s.Gap(2)).Children(func() {
			for _, item := range outer {
				it := item
				isActive := it.Slot == activeSlot && (it.Slot != playerstate.SlotLocal || it.LocalIndex == activeLocal)
				isSwitching := ok.switching != "" && ok.switching == it.Slot && (it.Slot != playerstate.SlotLocal || !isActive)
				label := qualitySlotLabel(it.Slot)
				spec := formatTrackStreamSpec(it)
				rowKey := "player-stream-" + it.Slot
				if it.Slot == playerstate.SlotLocal {
					rowKey += "-" + strconv.Itoa(it.LocalIndex)
				}
				btn := ui.ButtonBase().Key(rowKey).Label(label).Style(
					s.Height(func() s.Length {
						if a.isTouch() {
							return s.Px(40)
						}
						return s.Px(31)
					}),
					s.Padding(0, 10), s.Align(s.Center), s.Gap(8), s.Radius(10),
					s.Cursor(s.CursorPointer), s.Focused(s.Background(deckWash)), s.Hover(s.Background(deckWash)),
				)
				btn.OnClick(func() {
					if isActive || p.SwitchStream == nil {
						return
					}
					p.SwitchStream(playerstate.StreamSwitch{
						Slot:       it.Slot,
						LocalIndex: it.LocalIndex,
						AudioGroup: it.AudioGroup,
					})
				})
				btn.Children(func() {
					if it.Slot == playerstate.SlotLocal {
						ui.Icon(icDownloaded).Style(s.FontSize(13), s.TextColor(deckWhite.Alpha(.85)), s.NoShrink(true))
					}
					ui.Text(label).Style(s.TextColor(deckWhite), s.FontSize(12.5), s.FontWeight(550), s.SingleLine(true))
					ui.Spacer()
					if spec != "" {
						col := deckWhite.Alpha(.56)
						if isActive {
							col = deckWhite.Alpha(.84)
						}
						ui.Text(spec).Style(s.FontSize(11), s.FontFeatures("tnum"), s.TextColor(col), s.SingleLine(true))
					}
					ui.Box().Style(s.Width(14), s.Height(14), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
						if isSwitching {
							ui.Spinner().Style(s.FontSize(11), s.TextColor(deckWhite))
						} else {
							ui.Icon(icCheck).Style(s.FontSize(13), s.TextColor(deckWhite), s.When(func() bool { return !isActive }, s.Opacity(0)))
						}
					})
				})
			}

			ui.Box().Style(s.Height(1), s.Margin(3, 6), s.Background(deckWhite.Alpha(.10)))

			moreBtn := ui.ButtonBase().Key("player-more-codecs").Label(locales.PlayerMoreCodecs()).OnClick(openMore).Style(
				s.Height(func() s.Length {
					if a.isTouch() {
						return s.Px(40)
					}
					return s.Px(30)
				}),
				s.Padding(0, 10), s.Align(s.Center), s.Gap(6), s.Radius(10),
				s.Cursor(s.CursorPointer), s.Focused(s.Background(deckWash)), s.Hover(s.Background(deckWash)),
			)
			moreBtn.Children(func() {
				ui.Text(locales.PlayerMoreCodecs()).Style(s.TextColor(deckWhite.Alpha(.86)), s.FontSize(12), s.FontWeight(550), s.SingleLine(true))
				ui.Spacer()
				if ok.loading {
					ui.Spinner().Style(s.FontSize(11), s.TextColor(deckWhite.Alpha(.6)))
				} else if hiddenAvail > 0 {
					ui.Text("+"+strconv.Itoa(hiddenAvail)).Style(s.FontSize(11), s.FontFeatures("tnum"), s.TextColor(deckWhite.Alpha(.50)), s.SingleLine(true))
				}
				ui.Icon(icForward).Style(s.FontSize(11), s.TextColor(deckWhite.Alpha(.50)), s.NoShrink(true))
			})
		})
	})
}

func (a *App) qualityMoreEditor(goBack func()) {
	c := ui.Current()
	p := a.Player
	d := &p.qualityOrder
	d.ensureSignals()

	curLists := func() (on, off []string) {
		_ = d.rev.Get()
		if d.item != "" {
			return d.on, d.off
		}
		return a.savedQualityMenuLists()
	}
	blocks := func() qOrderBlocks {
		on, off := curLists()
		return qBlocksFor(len(on), len(off))
	}

	ui.OnCleanup(func() {
		if d.cancelLand != nil {
			d.cancelLand()
			d.cancelLand = nil
		}
		if d.item != "" {
			d.item = ""
			d.press = ""
			d.needGrab = false
		}
	})

	boxH := ui.AnimateTo(func() float32 { return blocks().height() }, orderMotion)

	ui.Column().Key("player-more-codecs-view").Style(s.Width(316), s.MaxWidth(func() s.Length {
		w := c.Size().Get().Width
		return s.Px(max(120, min(316, w-24)))
	}), s.Gap(4)).Children(func() {
		ui.Row().Style(s.Height(28), s.Padding(0, 2), s.Align(s.Center)).Children(func() {
			back := ui.ButtonBase().Key("player-more-codecs-back").Label(locales.PlayerMoreCodecs()).OnClick(goBack).Style(
				s.Height(26), s.Padding(0, 8, 0, 4), s.Gap(4), s.Radius(8), s.Align(s.Center),
				s.Cursor(s.CursorPointer), s.Hover(s.Background(deckWash)), s.Focused(s.Background(deckWash)),
			)
			back.Children(func() {
				ui.Icon(icBack).Style(s.FontSize(12), s.TextColor(deckWhite.Alpha(.88)))
				ui.Text(locales.PlayerMoreCodecs()).Style(s.FontSize(12.5), s.FontWeight(600), s.TextColor(deckWhite), s.SingleLine(true))
			})
		})

		box := ui.Box().Key("player-quality-order").Ref(&d.box).FocusGroup(ui.Vertical).Style(
			s.Width(s.Fill),
			s.Height(func() s.Length { return s.Px(snapAnimatedHeight(c, boxH.Get(), boxH.Target())) }),
		)
		box.OnDragMove(func(v playerCodecDrag, at ui.Point) {
			if string(v) != d.item {
				return
			}
			d.setDragAt(at)
			origin := box.Bounds()
			py := at.Y - origin.Y
			nextOn, nextOff := a.placeQualityCodec(d.on, d.off, d.item, py-d.grabY+qOrderRow/2)
			if !slices.Equal(nextOn, d.on) || !slices.Equal(nextOff, d.off) {
				d.on, d.off = nextOn, nextOff
				d.bump()
			}
		})
		box.OnDrop(func(v playerCodecDrag, at ui.Point) {
			item := string(v)
			if item == "" || (d.item != item && d.landed != item) {
				return
			}
			d.item = item
			d.setDragAt(at)
			origin := box.Bounds()
			px, py := at.X-origin.X, at.Y-origin.Y
			d.on, d.off = a.placeQualityCodec(d.on, d.off, item, py-d.grabY+qOrderRow/2)
			on, off := d.on, d.off
			d.settle(c.Now(), on, off, px, py)
			a.scheduleQualityLandClear(c)
			saved, _ := a.savedQualityMenuLists()
			if !slices.Equal(on, saved) {
				a.saveQualityMenu(on)
			}
			d.bump()
		})

		box.Children(func() {
			ui.Text(locales.PlayerHiddenInMore()).Key("player-more-heading").Style(
				s.FontSize(11), s.FontWeight(600), s.TextColor(deckWhite.Alpha(.50)),
				s.Position(s.Absolute),
				s.Top(func() s.Length { return s.Px(blocks().onH + 7) }),
				s.Left(6),
				ui.Animate(orderSlide),
			)
			ui.Show(func() bool {
				_, off := curLists()
				return len(off) == 0
			}, func() {
				ui.Box().Key("player-more-empty").Style(
					s.Position(s.Absolute), s.Top(func() s.Length { return s.Px(blocks().offTop + qOrderPad) }),
					s.Left(qOrderPad), s.Right(qOrderPad), s.Height(qOrderRow),
					s.Radius(radiusControl), s.BorderWidth(1), s.BorderStyle(s.Dashed), s.BorderColor(deckWhite.Alpha(.18)),
				).PassThrough(true)
			})
			for _, slot := range a.qualitySlots(playerstate.AllStreamSlots) {
				a.qualityCodecRow(box, slot, curLists)
			}
			ui.Show(func() bool {
				_ = d.rev.Get()
				return d.item != ""
			}, func() {
				ui.Box().Key("player-quality-slot").Style(
					s.Position(s.Absolute),
					s.Top(func() s.Length {
						_ = d.rev.Get()
						if d.item == "" {
							return s.Px(0)
						}
						use, i := where(d.on, d.off, d.item)
						return s.Px(qBlocksFor(len(d.on), len(d.off)).top(use, i))
					}),
					s.Left(qOrderPad), s.Right(qOrderPad), s.Height(qOrderRow),
					s.Radius(radiusControl), s.Background(qAccent.Alpha(.16)),
					s.BorderWidth(1.5), s.BorderColor(qAccent), s.BorderStyle(s.Dashed),
					ui.Animate(orderSlide),
				).PassThrough(true)
			})
		})
	})
}

func (a *App) streamForSlot(slot string) (playerstate.TrackStream, bool) {
	p := a.Player
	st := p.status.Get()
	for _, it := range p.effectiveTrackStreams(st) {
		if it.Slot == slot {
			return it, true
		}
	}
	return playerstate.TrackStream{}, false
}

func (a *App) qualityCodecRow(box ui.Element, slot string, curLists func() ([]string, []string)) {
	c := ui.Current()
	p := a.Player
	d := &p.qualityOrder
	label := qualitySlotLabel(slot)

	pos := func() (use bool, i int, on, off []string) {
		on, off = curLists()
		use, i = where(on, off, slot)
		return use, i, on, off
	}
	targetTop := func() float32 {
		use, i, on, off := pos()
		return qBlocksFor(len(on), len(off)).top(use, i)
	}

	animX := ui.NewAnimated(0, orderMotion)
	animY := ui.NewAnimated(0, orderMotion)
	prevTop := ui.Untrack(targetTop)
	var seenLandGen uint64
	type rowAnimState struct {
		top     float32
		landGen uint64
		dragged bool
	}
	ui.Watch(func() rowAnimState {
		top := targetTop()
		var gen uint64
		if d.landed == slot {
			gen = d.landGen
		}
		return rowAnimState{top: top, landGen: gen, dragged: d.item == slot}
	}, func(st, _ rowAnimState) {
		switch {
		case st.landGen != 0 && st.landGen != seenLandGen:
			seenLandGen = st.landGen
			prevTop = st.top
			animX.Jump(d.land.X)
			animY.Jump(d.land.Y)
			animX.Set(0)
			animY.Set(0)
		case st.dragged:
			prevTop = st.top
			animX.Jump(0)
			animY.Jump(0)
		case st.top != prevTop:
			delta := (prevTop + animY.Peek()) - st.top
			prevTop = st.top
			animY.Jump(delta)
			animY.Set(0)
		}
	})

	row := ui.Row().Key("player-codec-"+slot).Focusable().Label(label).Description(moveHint()).
		Value(func() string {
			use, i, on, _ := pos()
			if use {
				return locales.FieldOrderInUse(i+1, len(on))
			}
			return locales.PlayerHiddenInMore()
		}).
		Style(
			s.Position(s.Absolute),
			s.Top(func() s.Length { return s.Px(targetTop()) }),
			s.Left(qOrderPad), s.Right(qOrderPad), s.Height(qOrderRow),
			s.Padding(0, 8, 0, 10), s.Gap(7), s.Radius(radiusControl),
			s.Align(s.Center), s.Background(func() s.Color {
				if use, _, _, _ := pos(); use {
					return deckWhite.Alpha(.09)
				}
				return s.Transparent
			}),
			s.Cursor(s.CursorGrab),
			s.ZIndex(func() int {
				_ = d.rev.Get()
				if d.landed == slot && c.Now().Sub(d.landAt) < orderLanding {
					return 2
				}
				return 1
			}),
			ui.LiveOpacity(func() float32 {
				_ = d.rev.Get()
				if d.item == slot {
					return 0
				}
				return 1
			}),
			ui.LivePose(ui.AnimatedPose{X: animX, Y: animY}),
			s.Dynamic(func() s.Attr {
				_ = d.rev.Get()
				if d.item == "" {
					return s.Hover(s.Background(deckWhite.Alpha(.14)))
				}
				return s.Of()
			}),
			ui.Animate(orderColor),
		).Drag(playerCodecDrag(slot))

	togPressed := false
	row.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			d.press, d.grabX, d.grabY = slot, ev.X, ev.Y
			d.lastAt = ev.Window
		case ui.PointerRelease:
			wasTap := d.press == slot && d.item == "" && !togPressed
			togPressed = false
			if d.press == slot && d.item == "" {
				d.press = ""
			}
			if wasTap && p.SwitchStream != nil {
				if st, ok := a.streamForSlot(slot); ok {
					activeSlot := playerstate.SlotOfStatus(p.status.Peek())
					if st.Slot != activeSlot {
						p.SwitchStream(playerstate.StreamSwitch{
							Slot:       st.Slot,
							LocalIndex: st.LocalIndex,
							AudioGroup: st.AudioGroup,
						})
					}
				}
			}
		}
	})
	row.OnDragging(func(dragging bool) {
		switch {
		case dragging && d.item == "":
			on, off := a.savedQualityMenuLists()
			d.item, d.on, d.off, d.landed = slot, slices.Clone(on), slices.Clone(off), ""
			d.dragRow = row
			rb := row.Bounds()
			d.dragW = rb.W
			if d.press != slot {
				d.needGrab = true
				d.grabX, d.grabY = rb.W/2, qOrderRow/2
				if d.grabX <= 0 {
					d.grabX = qOrderRow
				}
				d.lastAt = ui.Point{X: rb.X + d.grabX, Y: rb.Y + d.grabY}
			} else {
				d.needGrab = false
			}
			if d.dragAt != nil {
				d.dragAt.Set(d.lastAt)
			}
			d.bump()
		case !dragging && d.item == slot:
			origin := box.Bounds()
			px, py := d.lastAt.X-origin.X, d.lastAt.Y-origin.Y
			on, off := a.savedQualityMenuLists()
			d.settle(c.Now(), on, off, px, py)
			a.scheduleQualityLandClear(c)
			d.bump()
		}
	})
	row.OnDragMissed(func(at ui.Point) {
		a.cancelQualityDragAt(c, slot, at)
	})
	for _, mv := range []struct {
		key ui.Key
		by  int
	}{{ui.KeyUp, -1}, {ui.KeyDown, 1}} {
		by := mv.by
		row.OnShortcut(ui.Alt, mv.key, func() {
			if d.item != "" {
				return
			}
			on, off := a.savedQualityMenuLists()
			if next, _, ok := moveCodec(on, off, slot, by, 1); ok {
				a.saveQualityMenu(next)
				d.bump()
			}
		})
	}

	row.Children(func() {
		ui.Text(func() string {
			use, i, _, _ := pos()
			if !use {
				return ""
			}
			return strconv.Itoa(i + 1)
		}).Style(
			s.Font(MonoFont), s.FontSize(11), s.FontWeight(500),
			s.FontFeatures("tnum"), s.SingleLine(true),
			s.TextColor(qAccent), s.Width(13), s.NoShrink(true),
		)
		avail := func() bool { _, ok := a.streamForSlot(slot); return ok }
		playing := func() bool { return playerstate.SlotOfStatus(p.status.Get()) == slot }
		if slot == playerstate.SlotLocal {
			ui.Icon(icDownloaded).Style(
				s.FontSize(12), s.NoShrink(true),
				s.TextColor(func() s.Color {
					if avail() {
						return deckWhite.Alpha(.85)
					}
					return deckWhite.Alpha(.38)
				}),
			)
		}
		ui.Text(label).Style(
			s.FontSize(12), s.FontWeight(540), s.SingleLine(true), s.Ellipsis("…"),
			s.TextColor(func() s.Color {
				use, _, _, _ := pos()
				if !avail() {
					return deckWhite.Alpha(.40)
				}
				if use {
					return deckWhite
				}
				return deckWhite.Alpha(.74)
			}),
		)
		ui.Show(playing, func() {
			ui.Box().Style(s.Width(5), s.Height(5), s.Radius(3), s.Background(qAccent), s.NoShrink(true))
		})
		ui.Spacer()
		ui.Text(func() string {
			if st, ok := a.streamForSlot(slot); ok {
				return formatTrackStreamSpec(st)
			}
			return locales.PlayerNotAvailableOnTrack()
		}).Style(
			s.FontSize(10.5), s.FontFeatures("tnum"), s.SingleLine(true),
			s.TextColor(func() s.Color {
				if avail() {
					return deckWhite.Alpha(.54)
				}
				return deckWhite.Alpha(.34)
			}),
		)
		togDisabled := func() bool {
			use, _, on, _ := pos()
			return use && len(on) <= 1
		}
		togLabel := func() string {
			use, _, _, _ := pos()
			if use {
				return locales.PlayerMoveToMore(label)
			}
			return locales.PlayerPinToMenu(label)
		}
		tog := ui.ButtonBase().Key("player-toggle-"+slot).Label(togLabel).Tooltip(togLabel).Disabled(togDisabled).DimDisabled(false).Style(
			s.Dynamic(func() s.Attr {
				if a.isTouch() {
					return s.Of(s.Width(30), s.Height(30))
				}
				return s.Of(s.Width(22), s.Height(22))
			}),
			s.Radius(radiusInner), s.NoShrink(true),
			s.Align(s.Center), s.Justify(s.Center),
			ui.LiveOpacity(func() float32 {
				if togDisabled() {
					return 0.30
				}
				return 1
			}),
			s.Dynamic(func() s.Attr {
				if togDisabled() {
					return s.Of()
				}
				return s.Of(s.Cursor(s.CursorPointer), s.Hover(s.Background(deckWhite.Alpha(.16))))
			}),
		)
		tog.OnPointer(func(ev ui.PointerEvent) {
			if ev.Kind == ui.PointerPress {
				togPressed = true
			}
		})
		tog.OnClick(func() {
			if togDisabled() {
				return
			}
			use, _, on, _ := pos()
			if use {
				next := slices.DeleteFunc(slices.Clone(on), func(x string) bool { return x == slot })
				a.saveQualityMenu(next)
			} else {
				next := append(slices.Clone(on), slot)
				a.saveQualityMenu(next)
			}
			d.bump()
		})
		tog.Children(func() {
			ui.Icon(func() *ui.SVG {
				use, _, _, _ := pos()
				if use {
					return icMinus
				}
				return icPlus
			}).Style(s.FontSize(11), s.TextColor(deckWhite.Alpha(.72)))
		})
		ui.Icon(icGrip).Style(s.FontSize(12), s.TextColor(deckWhite.Alpha(.34)), s.NoShrink(true))
	})
}

func (a *App) qualityCodecDragGhost() {
	p := a.Player
	if p == nil {
		return
	}
	d := &p.qualityOrder
	d.ensureSignals()
	ui.Show(func() bool {
		_ = d.rev.Get()
		return d.item != ""
	}, func() {
		ui.Overlay(func() {
			pos := func() (slot string, use bool, i int) {
				_ = d.rev.Get()
				slot = d.item
				use, i = where(d.on, d.off, slot)
				return slot, use, i
			}
			ui.Row().Key("player-codec-drag-ghost").IgnoreInput(true).Style(
				s.Position(s.Absolute), s.Top(0), s.Left(0),
				s.Width(func() s.Length {
					_ = d.rev.Get()
					return s.Px(d.dragW)
				}),
				s.Height(qOrderRow),
				s.Padding(0, 8, 0, 10), s.Gap(7), s.Radius(radiusControl),
				s.Align(s.Center),
				s.BorderWidth(1), s.BorderColor(deckWhite.Alpha(.22)),
				s.Shadow(s.BoxShadow{X: 0, Y: 12, Blur: 28, Color: s.RGBA(0, 0, 0, 0.42)}),
				s.Opacity(0.92),
				ui.LivePose(func() s.Transform {
					pt := d.dragAt.Get()
					return s.Transform{X: pt.X - d.grabX, Y: pt.Y - d.grabY}
				}),
			).Style(s.Background(s.RGBA(16, 19, 28, .92))).Children(func() {
				ui.Text(func() string {
					_, use, i := pos()
					if !use {
						return ""
					}
					return strconv.Itoa(i + 1)
				}).Style(
					s.Font(MonoFont), s.FontSize(11), s.FontWeight(500),
					s.FontFeatures("tnum"), s.SingleLine(true),
					s.TextColor(qAccent), s.Width(13), s.NoShrink(true),
				)
				ui.Text(func() string {
					slot, _, _ := pos()
					return qualitySlotLabel(slot)
				}).Style(s.FontSize(12), s.FontWeight(540), s.TextColor(deckWhite), s.SingleLine(true), s.Ellipsis("…"))
				ui.Spacer()
				ui.Text(func() string {
					slot, _, _ := pos()
					if st, ok := a.streamForSlot(slot); ok {
						return formatTrackStreamSpec(st)
					}
					return locales.PlayerNotAvailableOnTrack()
				}).Style(s.FontSize(10.5), s.FontFeatures("tnum"), s.TextColor(deckWhite.Alpha(.54)), s.SingleLine(true))
				ui.Icon(icGrip).Style(s.FontSize(12), s.TextColor(deckWhite.Alpha(.45)), s.NoShrink(true))
			})
		})
	})
}

// The popovers already have a hairline border. WebGL uses a translucent
// fill to avoid copying and blurring the animated framebuffer on every tick.
func deckPopoverSurface(el ui.Element) {
	if runtime.GOOS == "js" {
		el.Style(s.Background(s.RGBA(16, 19, 28, .88)))
	} else {
		el.Material(deckPopoverGlass)
	}
}
