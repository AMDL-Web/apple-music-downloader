//go:build !js

package app

import (
	"math"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// MyGo's VideoPlayer.TogglePictureInPicture only targets iOS. A desktop
// floating window can show the same decoder, including during a source swap.
func (a *App) toggleVideoWindow() {
	if a.player.videoWindow != nil {
		a.closeVideoWindow()
		return
	}
	p := a.view.Player
	vp := p.Video.Peek()
	if a.win == nil || vp == nil || !vp.Ready() || a.quitting {
		return
	}
	w, h := vp.Size()
	if w <= 0 || h <= 0 {
		return
	}
	ratio := float64(w) / float64(h)
	width := min(420, int(math.Round(400*ratio)))
	height := int(math.Round(float64(width) / ratio))
	main := a.win.Bounds()
	area := mygo.Screen.DisplayNearestPoint(mygo.Point{X: main.X + main.Width/2, Y: main.Y + main.Height/2}).WorkArea
	win := mygo.NewWindow(mygo.WindowOptions{
		Title: p.Current().Title, Width: width, Height: height, MinWidth: min(width, 200),
		X: area.X + area.Width - width - 24, Y: area.Y + area.Height - height - 24,
		TitleBarStyle: mygo.TitleBarHidden, HideWindowButtons: true, Hidden: true,
		DisableFullScreen: true, AlwaysOnTop: true, SkipTaskbar: true, BackgroundColor: "#08090D",
		Content: ui.View(p.FloatingVideo),
	})
	a.player.videoWindow = win
	win.OnClosed(func() {
		if a.player.videoWindow == win {
			a.player.videoWindow = nil
			p.VideoFloating.Set(false)
		}
	})
	win.SetAspectRatio(ratio)
	win.SetVisibleOnAllWorkspaces(true)
	p.VideoFloating.Set(true)
	win.ShowInactive()
}

func (a *App) closeVideoWindow() {
	if win := a.player.videoWindow; win != nil {
		a.player.videoWindow = nil
		a.view.Player.VideoFloating.Set(false)
		win.Close()
	}
}
