//go:build js

package app

import "amdl/apps/desktop/internal/mode"

type notchHost struct{}

func newNotchHost(*App) *notchHost { return nil }

func (*notchHost) applySettings(mode.Settings) {}
func (*notchHost) syncPlayback()               {}
func (*notchHost) syncSpectrum()               {}
func (*notchHost) needsSpectrum() bool         { return false }
func (*notchHost) needsArtwork() bool          { return false }
func (*notchHost) close()                      {}
