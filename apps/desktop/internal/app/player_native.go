//go:build !js

package app

func playerOutputSelectable() bool      { return true }
func unlockPlayer() error               { return nil }
func closePlayerOutput(<-chan struct{}) {}
