package ui

import (
	"github.com/egoist/mygo/ui"
	"slices"
)

func (a *App) lyricsSwitch(f *configField, format, title string) {
	read := func() bool {
		return slices.Contains(strs(a.configVal(f.key)), format)
	}
	on := ui.NewSignal(ui.Untrack(read))
	ui.Watch(read, func(v, _ bool) { on.Set(v) })
	off := func() bool {
		_ = a.sig.revConfig.Get()
		return a.Store.Config.LockedBy(f.key) != "" || a.Store.Config.Saving[f.key]
	}
	toggle(f.key+format, on, title).Disabled(off).OnChange(func() {
		next := f.withOption(strs(a.Store.Config.Value(f.key)), format, on.Peek())
		a.Store.SetConfig(f.key, next)
		a.Sync()
	})
}
