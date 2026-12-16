package app

import (
	"fmt"
	"syscall/js"
	"time"
)

// ExportRuleJSON initiates the download synchronously within the user gesture.
func (a *App) ExportRuleJSON(filename, data string, done func(bool, error)) {
	err := downloadRule(filename, data)
	done(err == nil, err)
}

func downloadRule(filename, data string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("download JSON: %v", r)
		}
	}()
	g := js.Global()
	blob := g.Get("Blob").New([]any{data}, map[string]any{"type": "application/json;charset=utf-8"})
	urls := g.Get("URL")
	objectURL := urls.Call("createObjectURL", blob)
	// Browsers can read the blob after the activation event returns.
	time.AfterFunc(time.Minute, func() { urls.Call("revokeObjectURL", objectURL) })
	page := g.Get("document")
	anchor := page.Call("createElement", "a")
	anchor.Set("href", objectURL)
	anchor.Set("download", filename)
	page.Get("body").Call("appendChild", anchor)
	defer anchor.Call("remove")
	anchor.Call("click")
	return nil
}
