//go:build js

package ui

import (
	"github.com/egoist/mygo/ui"

	"amdl/internal/client"
)

// Desktop's optional executable has no browser counterpart.
type Playback struct{}

func (*App) playerCollection(bool)                        {}
func (*App) playerOverlay()                               {}
func (*App) playerSlot()                                  {}
func (*App) playerTitleSlot(func() bool, func() bool)     {}
func (*App) playerExpanded() bool                         { return false }
func (*App) playerSettings()                              {}
func (*App) playerNumber(ui.Element, string, int, string) {}
func (*App) playerSearch(client.SearchHit)                {}
