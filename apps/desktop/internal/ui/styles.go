package ui

import "github.com/egoist/mygo/style"

// Package-level pre-decoded style bundles interned once per window by MyGo's
// styleTable. Every color references adaptiveInk (package-level style.LightDark
// tokens) so these bundles follow Light <-> Dark changes at paint time with
// zero bindings and zero per-frame decoding.
//
// Locale-dependent typography (Latin vs. CJK) is split into separate constant
// bundles chosen at runtime via isCJK() so live locale switches stay accurate.
var (
	// Typography bundles.
	stLabelLatin = style.Of(
		style.FontSize(11), style.FontWeight(600), style.LetterSpacing(0.77),
		style.TextColor(adaptiveInk.Faint), style.SingleLine(true),
	)
	stLabelCJK = style.Of(
		style.FontSize(11), style.FontWeight(600), style.LetterSpacing(0.2),
		style.TextColor(adaptiveInk.Faint), style.SingleLine(true),
	)
	stTagTextMono = style.Of(
		style.Font(MonoFont), style.FontSize(10), style.FontWeight(600), style.FontFeatures("tnum"),
	)
	stTagTextCJK = style.Of(
		style.FontSize(10), style.FontWeight(600), style.FontFeatures("tnum"),
	)
	stMono105 = style.Of(
		style.Font(MonoFont), style.FontSize(10.5), style.FontWeight(500),
		style.FontFeatures("tnum"), style.SingleLine(true),
	)
	stMono11 = style.Of(
		style.Font(MonoFont), style.FontSize(11), style.FontWeight(500),
		style.FontFeatures("tnum"), style.SingleLine(true),
	)
	stMono12 = style.Of(
		style.Font(MonoFont), style.FontSize(12), style.FontWeight(500),
		style.FontFeatures("tnum"), style.SingleLine(true),
	)
	stMetaCJK105 = style.Of(
		style.FontSize(10.5), style.FontWeight(500),
		style.FontFeatures("tnum"), style.SingleLine(true),
	)
	stMetaCJK11 = style.Of(
		style.FontSize(11), style.FontWeight(500),
		style.FontFeatures("tnum"), style.SingleLine(true),
	)
	stMetaCJK12 = style.Of(
		style.FontSize(12), style.FontWeight(500),
		style.FontFeatures("tnum"), style.SingleLine(true),
	)
	stRowSub   = style.Of(style.FontSize(12), style.Ellipsis("…"), style.SingleLine(true))
	stRowTitle = style.Of(
		style.FontSize(13.5), style.FontWeight(600),
		style.Ellipsis("…"), style.SingleLine(true),
	)
	stSmallCardTitle = style.Of(
		style.FontSize(11), style.FontWeight(600), style.TextColor(adaptiveInk.Muted),
	)

	// Pills, tags, and chips.
	stPillBase = style.Of(
		style.Height(20), style.Padding(0, 8, 0, 8), style.Gap(5),
		style.Radius(radiusInner), style.Align(style.Center),
	)
	stPillText = style.Of(
		style.FontSize(11), style.FontWeight(600), style.SingleLine(true),
	)
	stTagBase = style.Of(
		style.Height(18), style.Padding(0, 6, 0, 6), style.Radius(radiusInner),
		style.Align(style.Center), style.NoShrink(true),
	)
	stWarnTag = style.Of(
		stTagBase,
		style.Background(adaptiveInk.Warn.Alpha(0.18)),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Warn.Alpha(0.55)),
	)
	stChipBase = style.Of(
		style.Padding(2, 7, 2, 7), style.Radius(radiusInner), style.Background(adaptiveInk.Track),
	)

	// Interactive cursor and single-line text input bundles. Disabled states
	// automatically restore the default arrow (including via an ancestor's
	// Disabled flag) with zero per-control reactive bindings.
	stPointerCursor = style.Of(
		style.Cursor(style.CursorPointer),
		style.Disabled(style.Cursor(style.CursorDefault)),
	)
	stTextCursor = style.Of(
		style.Cursor(style.CursorText),
		style.Disabled(style.Cursor(style.CursorDefault)),
	)
	stSingleLineInput = style.Of(
		style.Grow(1), style.Shrink(1), style.MinWidth(0),
		style.Height(style.Fill), style.Overflow(style.Clip),
		stTextCursor,
	)

	// Buttons.
	stBtnBase = style.Of(
		style.Height(30), style.Padding(0, 12, 0, 12), style.Gap(6),
		style.Radius(radiusControl), style.Align(style.Center), style.Justify(style.Center),
		stPointerCursor,
	)
	stBtnPlain = style.Of(
		stBtnBase,
		style.Background(adaptiveInk.Raise),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
		style.Hover(style.Opacity(0.92)),
	)
	stBtnPrimary = style.Of(
		stBtnBase,
		style.Background(adaptiveInk.Accent),
		style.Hover(style.Opacity(0.92)),
		style.Disabled(style.Background(adaptiveInk.PrimaryDisabledBg), style.Opacity(1)),
	)
	stBtnGhost = style.Of(
		stBtnBase,
		style.TextColor(adaptiveInk.Muted),
		style.Hover(style.Background(adaptiveInk.Track), style.TextColor(adaptiveInk.Fg)),
		style.Pressed(style.Background(adaptiveInk.TrackPressed), style.TextColor(adaptiveInk.Fg)),
	)
	stBtnPill = style.Of(
		style.Height(44), style.Padding(0, 34), style.Gap(6),
		style.Radius(radiusFull), style.Align(style.Center), style.Justify(style.Center),
		stPointerCursor,
		style.Background(adaptiveInk.Pill),
		style.Hover(style.Opacity(0.92)),
	)
	stBtnOnArt = style.Of(
		stBtnBase,
		style.Background(style.RGBA(255, 255, 255, 0.08)),
		style.BorderWidth(1), style.BorderColor(style.RGBA(247, 235, 246, 0.16)),
		style.Hover(style.Opacity(0.92)),
	)
	stArtBtnBase = style.Of(
		style.Height(30), style.Padding(0, 12, 0, 12), style.Radius(radiusControl),
		style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Opacity(0.92)), stPointerCursor,
	)
	stMoreBtn = style.Of(
		style.Width(28), style.Height(28), style.Radius(radiusControl),
		style.Align(style.Center), style.Justify(style.Center),
		style.Hover(style.Background(adaptiveInk.Track)), stPointerCursor,
	)
	stMoreIcon = style.Of(
		style.FontSize(16), style.TextColor(adaptiveInk.Faint),
		style.GroupHover(style.TextColor(adaptiveInk.Fg)),
	)
	stGhostChildInk = style.Of(
		style.TextColor(adaptiveInk.Muted),
		style.GroupHover(style.TextColor(adaptiveInk.Fg)),
		style.GroupPressed(style.TextColor(adaptiveInk.Fg)),
	)
	stForwardChevron = style.Of(
		style.FontSize(15), style.TextColor(adaptiveInk.Faint),
		style.GroupHover(style.TextColor(adaptiveInk.Fg)),
	)
	stTrackDownloadBtn = style.Of(
		style.Width(trackControl), style.Height(trackControl),
		style.Radius(radiusFull), style.Align(style.Center), style.Justify(style.Center),
		stPointerCursor,
		style.Opacity(0.28), style.Background(style.Transparent),
		style.GroupHover(style.Opacity(1), style.Background(adaptiveInk.Raise2)),
		style.GroupFocusWithin(style.Opacity(1), style.Background(adaptiveInk.Raise2)),
		style.Hover(style.Opacity(1), style.Background(adaptiveInk.Track)),
	)

	// Cards and high-frequency list rows.
	stCard = style.Of(
		style.Padding(padCard), style.Gap(10), style.Radius(radiusCard),
		style.Background(adaptiveInk.Raise),
	)
	stSmallCard = style.Of(
		style.Padding(10, 12), style.Gap(6), style.Radius(radiusControl),
		style.Background(adaptiveInk.Fg.Alpha(0.05)), style.MinWidth(0),
	)
	stQueueRow = style.Of(
		style.Padding(10, 18), style.Gap(14), style.Align(style.Center),
		style.BorderColor(adaptiveInk.Line), style.BorderWidth(0, 0, 1, 0),
	)
	stTrackRow = style.Of(
		style.Gap(16), style.Padding(trackPadY, trackPadX), style.Align(style.Center),
		style.Radius(radiusControl),
	)
	stSongCardBase = style.Of(
		style.Height(songHeight), style.Padding(padTile), style.PaddingEnd(10),
		style.Gap(12), style.Radius(radiusTile), style.Align(style.Center),
		style.Background(adaptiveInk.Raise), style.Hover(style.Background(adaptiveInk.Raise2)),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
	)
)

func monoStyle(size float32) style.Attr {
	switch size {
	case 10.5:
		return stMono105
	case 11:
		return stMono11
	case 12:
		return stMono12
	default:
		return style.Of(style.Font(MonoFont), style.FontSize(size), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true))
	}
}

func metaCJKStyle(size float32) style.Attr {
	switch size {
	case 10.5:
		return stMetaCJK105
	case 11:
		return stMetaCJK11
	case 12:
		return stMetaCJK12
	default:
		return style.Of(style.FontSize(size), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true))
	}
}
