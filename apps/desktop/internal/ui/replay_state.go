package ui

import (
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
)

// replayUIState holds transient UI state for ScreenReplay (Dashboard, drill-in
// views, share card modal, and the vertical-snap Highlight Reel overlay).
type replayUIState struct {
	account  string // explicit account override, "" for default eligible account
	periodID string // active period ("year-2026", "month-2026-11", "all-time")
	section  string // "" | "highlights" | "milestones" | "view:<name>"
	scrollY  float32

	// Share card modal state.
	shareOpen      bool
	shareAssetKind string
	shareURL       string
	shareLoading   bool
	shareErr       string

	// Highlight Reel 2026 vertical-snap stage & preview audio state.
	highlightsOpen     bool
	highlightsViaClick bool // true only on direct user click gesture (allows audio unlock & main-player auto-pause)
	highlightsSlide    int
	highlightsMuted    bool
	highlightsExcl     bool // audio.ErrExclusive triggered; Reel stays muted cleanly
	highlightsResume   map[string]int
	highlightsWatched  map[string]bool
	preview            *listening.PreviewDeck
	previewSlideURL    string
	wasMainPlaying     bool
	windowHidden       bool
	prevSlideAt        time.Time // ~150ms discrete wheel cooldown
	slideAnim          *ui.Animated
	slideFrom          int
	slideDir           int // +1 forward/down, -1 backward/up
	slideColor         *ui.AnimatedColor
	sampledColors      map[string][3]uint8 // artworkURL -> extracted RGB
}
