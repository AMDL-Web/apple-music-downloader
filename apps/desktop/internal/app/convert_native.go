//go:build !js

package app

import (
	"context"

	"github.com/egoist/mygo"

	"amdl/internal/convert"
	"amdl/internal/media"

	appui "amdl/apps/desktop/internal/ui"
)

// convertHost is what the Convert screen runs on, or nil where this computer
// has no encoders or the library is made up.
func (a *App) convertHost() *appui.ConvertHost {
	formats := convert.Formats()
	if a.demo != nil || a.opts.BrowserConsole || len(formats) == 0 {
		return nil
	}
	return &appui.ConvertHost{
		Formats: formats,
		Scan:    convert.Scan,
		Run: func(ctx context.Context, r convert.Request, report func(convert.Progress)) (convert.Progress, error) {
			r.CopyTags = media.CopyTagsToConverted
			return convert.Run(ctx, r, report)
		},
		ChooseFolder: func(title, start string, done func(string)) {
			go func() {
				paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent: a.win, Title: title, DefaultPath: start, Directory: true, CreateDirectories: true,
				})
				if err != nil {
					a.log.Warn("folder chooser", "error", err)
					return
				}
				if len(paths) > 0 {
					a.post(func() { done(paths[0]) })
				}
			}()
		},
	}
}
