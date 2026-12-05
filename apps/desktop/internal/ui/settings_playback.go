package ui

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/player"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

type playbackChoice struct {
	id    string
	label func() string
}

var playbackQualities = []playbackChoice{
	{"efficient", locales.PlaybackQualityEfficient},
	{"high", locales.PlaybackQualityHigh},
	{"lossless", locales.PlaybackQualityLossless},
	{"hires", locales.PlaybackQualityHiRes},
}

var playbackAtmosChoices = []playbackChoice{
	{"off", locales.PlaybackAtmosOff},
	{"headphones", locales.PlaybackAtmosHeadphones},
	{"speakers", locales.PlaybackAtmosSpeakers},
}

var playbackLyricsExtraChoices = []playbackChoice{
	{"translation", locales.PlaybackLyricsExtraTranslation},
	{"pronunciation", locales.PlaybackLyricsExtraPronunciation},
	{"off", locales.PlaybackLyricsExtraOff},
}

type cacheLimitChoice struct {
	mb    int
	label func() string
}

var playbackCacheChoices = []cacheLimitChoice{
	{0, locales.PlaybackCacheOff},
	{512, func() string { return "512 MB" }},
	{1024, func() string { return "1 GB" }},
	{2048, func() string { return "2 GB" }},
	{5120, func() string { return "5 GB" }},
}

func (a *App) playbackSettings(c *ui.Context, k *Tokens) {
	supported := player.Supported() && !a.Demo
	on := a.Settings.Playback && supported
	help := locales.PlaybackEnableHelp()
	if !supported {
		help = locales.PlaybackUnsupportedDemo()
	}
	if playbackToggleRow(c, k, "playback-enable", &on, locales.PlaybackEnableTitle(), help, !supported).Changed() && supported {
		next := a.Settings
		next.Playback = on
		a.Act.ApplySettings(next)
	}

	if !on {
		return
	}

	// Online streaming fallback toggle.
	online := a.Settings.PlaybackOnline
	if playbackToggleRow(c, k, "playback-online", &online, locales.PlaybackOnlineTitle(), locales.PlaybackOnlineHelp(), false).Changed() {
		next := a.Settings
		next.PlaybackOnline = online
		a.Act.ApplySettings(next)
	}

	// Quality & Dolby Atmos (only relevant when online streaming is enabled).
	if online {
		qVal := a.Settings.PlaybackQuality
		if qVal == "" {
			qVal = "hires"
		}
		qDesc := locales.PlaybackQualityHiResDesc()
		switch qVal {
		case "efficient":
			qDesc = locales.PlaybackQualityEfficientDesc()
		case "high":
			qDesc = locales.PlaybackQualityHighDesc()
		case "lossless":
			qDesc = locales.PlaybackQualityLosslessDesc()
		}
		if chosen, changed := playbackSelectRow(c, k, "playback-quality", locales.PlaybackQualityTitle(), qDesc, qVal, playbackQualities); changed {
			next := a.Settings
			next.PlaybackQuality = chosen
			a.Act.ApplySettings(next)
		}

		atmosVal := a.Settings.PlaybackAtmos
		if atmosVal == "" {
			atmosVal = "off"
		}
		if chosen, changed := playbackSelectRow(c, k, "playback-atmos", locales.PlaybackAtmosTitle(), locales.PlaybackAtmosHelp(), atmosVal, playbackAtmosChoices); changed {
			next := a.Settings
			next.PlaybackAtmos = chosen
			a.Act.ApplySettings(next)
		}
	}

	// Sound Check & macOS Match Sample Rate.
	sc := a.Settings.PlaybackSoundCheck
	if playbackToggleRow(c, k, "playback-soundcheck", &sc, locales.PlaybackSoundCheckTitle(), locales.PlaybackSoundCheckHelp(), false).Changed() {
		next := a.Settings
		next.PlaybackSoundCheck = sc
		a.Act.ApplySettings(next)
	}
	if player.SetsDeviceRate {
		mr := a.Settings.PlaybackMatchRate
		if playbackToggleRow(c, k, "playback-matchrate", &mr, locales.PlaybackMatchRateTitle(), locales.PlaybackMatchRateHelp(), false).Changed() {
			next := a.Settings
			next.PlaybackMatchRate = mr
			a.Act.ApplySettings(next)
		}
	}

	// Lyrics subtitle mode.
	extraVal := a.Settings.PlaybackLyricsExtra
	if extraVal == "" {
		extraVal = "translation"
	}
	if chosen, changed := playbackSelectRow(c, k, "playback-lyrics-extra", locales.PlaybackLyricsExtraTitle(), locales.PlaybackLyricsExtraHelp(), extraVal, playbackLyricsExtraChoices); changed {
		next := a.Settings
		next.PlaybackLyricsExtra = chosen
		a.Act.ApplySettings(next)
	}

	// Online song cache size + Clear button.
	if a.Player != nil && (a.pb.cacheAt.IsZero() || c.Now().Sub(a.pb.cacheAt) > 5*time.Second) {
		a.pb.cacheBytes = a.Player.CacheSize()
		a.pb.cacheAt = c.Now()
	}
	cacheHelp := locales.PlaybackCacheHelp()
	if a.pb.cacheBytes > 0 {
		cacheHelp += " " + locales.PlaybackCacheUsed(format.Bytes(a.pb.cacheBytes))
	}
	cacheChoices := make([]playbackChoice, len(playbackCacheChoices))
	curCacheID := "1024"
	for i, ch := range playbackCacheChoices {
		id := formatInt(ch.mb)
		cacheChoices[i] = playbackChoice{id: id, label: ch.label}
		if ch.mb == a.Settings.PlaybackCacheMB {
			curCacheID = id
		}
	}
	ui.Row(c).Gap(12).Padding(12, 16).Radius(radiusControl).Border(1, k.Line).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, locales.PlaybackCacheTitle()).FontSize(13).FontWeight(600)
			ui.Text(c, cacheHelp).FontSize(12).TextColor(k.Muted).LineHeight(1.45)
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
			if chosen, changed := playbackSelectControl(c, k, "playback-cache", locales.PlaybackCacheTitle(), curCacheID, cacheChoices); changed {
				for _, ch := range playbackCacheChoices {
					if formatInt(ch.mb) == chosen {
						next := a.Settings
						next.PlaybackCacheMB = ch.mb
						a.Act.ApplySettings(next)
						a.pb.cacheAt = time.Time{}
						break
					}
				}
			}
			if buttonOff(c, k, buttonPlain, locales.PlaybackCacheClear(), nil, a.pb.cacheBytes <= 0).Clicked() && a.Player != nil {
				a.Player.ClearCache()
				a.pb.cacheBytes = 0
				a.pb.cacheAt = c.Now()
			}
		})
	})
}

func formatInt(n int) string {
	switch n {
	case 0:
		return "0"
	case 512:
		return "512"
	case 1024:
		return "1024"
	case 2048:
		return "2048"
	case 5120:
		return "5120"
	default:
		return "1024"
	}
}

func playbackToggleRow(c *ui.Context, k *Tokens, key string, v *bool, title, help string, disabled bool) ui.Element {
	var sw ui.Element
	ui.Row(c).Gap(12).Padding(12, 16).Radius(radiusControl).Border(1, k.Line).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, title).FontSize(13).FontWeight(600)
			if help != "" {
				ui.Text(c, help).FontSize(12).TextColor(k.Muted).LineHeight(1.45)
			}
		})
		sw = toggle(c, k, key, v, title)
		if disabled {
			sw.Disabled(true).Opacity(0.45)
		}
	})
	return sw
}

func playbackSelectRow(c *ui.Context, k *Tokens, key, title, help, currentID string, choices []playbackChoice) (string, bool) {
	chosen, changed := currentID, false
	ui.Row(c).Gap(12).Padding(12, 16).Radius(radiusControl).Border(1, k.Line).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, title).FontSize(13).FontWeight(600)
			if help != "" {
				ui.Text(c, help).FontSize(12).TextColor(k.Muted).LineHeight(1.45)
			}
		})
		chosen, changed = playbackSelectControl(c, k, key, title, currentID, choices)
	})
	return chosen, changed
}

func playbackSelectControl(c *ui.Context, k *Tokens, key, ariaLabel, currentID string, choices []playbackChoice) (string, bool) {
	cur := ""
	width := float32(0)
	labels := make([]string, len(choices))
	for i, ch := range choices {
		lbl := ch.label()
		labels[i] = lbl
		if ch.id == currentID {
			cur = lbl
		}
		if w, _ := c.MeasureText(0, ui.Span{Text: lbl, Size: 12.5}); w > width {
			width = w
		}
	}
	if cur == "" && len(labels) > 0 {
		cur = labels[0]
	}
	width = float32(math.Ceil(float64(width + 2*fieldPadX + 8 + 12 + 2)))
	sel := ui.SelectBase(c.Key(key), &cur)
	trigger := sel.Trigger.Width(width).Height(32).PaddingX(10).Gap(8).Radius(radiusControl).Background(k.Raise2).Border(1, k.Line2).
		AlignItems(ui.Center).Justify(ui.SpaceBetween).Label(ariaLabel)
	if sel.Open() {
		trigger.Border(1, k.Accent)
	}
	trigger.Cursor(ui.CursorPointer).Children(func() {
		ui.Text(c, cur).FontSize(12.5).SingleLine()
		ui.Icon(c, icChevron).FontSize(12).TextColor(k.Muted)
	})
	sel.Popup(func(panel ui.Element) {
		panel.MinWidth(width).Padding(padControl).Gap(1).Radius(radiusMenu).Background(k.Raise2).Border(1, k.Line2).Shadow(0, 8, 24, 0, ui.RGBA(0, 0, 0, 0.3))
		for i, lbl := range labels {
			item := sel.Item(lbl).Height(28).PaddingX(10).Radius(radiusControl).AlignItems(ui.Center)
			col := k.Fg
			switch {
			case item.Highlighted():
				item.Background(k.Accent)
				col = k.AccentInk
			case lbl == cur:
				item.Background(k.Raise)
			}
			item.Cursor(ui.CursorPointer).Children(func() { ui.Text(c, lbl).FontSize(12.5).TextColor(col).SingleLine() })
			_ = i
		}
	})
	if trigger.Changed() {
		for i, lbl := range labels {
			if lbl == cur {
				return choices[i].id, true
			}
		}
	}
	return currentID, false
}
