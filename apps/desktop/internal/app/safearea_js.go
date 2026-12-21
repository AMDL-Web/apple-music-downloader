//go:build js

package app

import (
	"strconv"
	"strings"
	"syscall/js"

	"github.com/egoist/mygo/ui"
)

// watchWebSafeArea bridges CSS env(safe-area-inset-*) and visualViewport
// keyboard occlusion into App.SetWebSafeArea on mobile browsers, because MyGo's
// web surface does not currently implement platform.InsetSurface.
func (a *App) watchWebSafeArea() func() {
	if a.view == nil {
		return nil
	}
	doc := js.Global().Get("document")
	win := js.Global().Get("window")
	if doc.IsUndefined() || doc.IsNull() || win.IsUndefined() || win.IsNull() {
		return nil
	}
	body := doc.Get("body")
	if body.IsUndefined() || body.IsNull() {
		return nil
	}

	probe := doc.Call("createElement", "div")
	probe.Set("ariaHidden", "true")
	probe.Get("style").Set("cssText",
		"position:fixed;inset:0;width:0;height:0;pointer-events:none;visibility:hidden;"+
			"padding:env(safe-area-inset-top,0px) env(safe-area-inset-right,0px) "+
			"env(safe-area-inset-bottom,0px) env(safe-area-inset-left,0px);")
	body.Call("appendChild", probe)

	parsePx := func(raw string) float32 {
		raw = strings.TrimSpace(strings.TrimSuffix(raw, "px"))
		if raw == "" {
			return 0
		}
		v, err := strconv.ParseFloat(raw, 32)
		if err != nil {
			return 0
		}
		return float32(v)
	}

	readInsets := func() ui.Insets {
		cs := win.Call("getComputedStyle", probe)
		top := parsePx(cs.Get("paddingTop").String())
		right := parsePx(cs.Get("paddingRight").String())
		bottom := parsePx(cs.Get("paddingBottom").String())
		left := parsePx(cs.Get("paddingLeft").String())

		var canvasH, visualTop, visualH float32
		if host := doc.Call("querySelector", ".mygo-window"); !host.IsUndefined() && !host.IsNull() {
			canvasH = float32(host.Call("getBoundingClientRect").Get("height").Float())
		}
		if canvasH <= 0 {
			canvasH = float32(win.Get("innerHeight").Float())
		}
		if vv := win.Get("visualViewport"); !vv.IsUndefined() && !vv.IsNull() {
			visualTop = float32(vv.Get("offsetTop").Float())
			visualH = float32(vv.Get("height").Float())
		}
		return computeWebSafeArea(top, right, bottom, left, canvasH, visualTop, visualH)
	}

	var last ui.Insets
	var hasLast bool
	sync := func() {
		next := readInsets()
		if hasLast && next == last {
			return
		}
		last, hasLast = next, true
		a.post(func() {
			if a.view != nil {
				a.view.SetWebSafeArea(next)
			}
		})
	}

	sync()
	cb := js.FuncOf(func(js.Value, []js.Value) any {
		sync()
		return nil
	})
	win.Call("addEventListener", "resize", cb)
	win.Call("addEventListener", "orientationchange", cb)
	vv := win.Get("visualViewport")
	hasVV := !vv.IsUndefined() && !vv.IsNull()
	if hasVV {
		vv.Call("addEventListener", "resize", cb)
		vv.Call("addEventListener", "scroll", cb)
	}

	return func() {
		win.Call("removeEventListener", "resize", cb)
		win.Call("removeEventListener", "orientationchange", cb)
		if hasVV {
			vv.Call("removeEventListener", "resize", cb)
			vv.Call("removeEventListener", "scroll", cb)
		}
		if parent := probe.Get("parentNode"); !parent.IsUndefined() && !parent.IsNull() {
			parent.Call("removeChild", probe)
		}
		cb.Release()
	}
}
