//go:build js

package app

import appui "amdl/apps/desktop/internal/ui"

func (a *App) CanManageLocalCredentials() bool { return false }

func (a *App) ExportAccountBundle(_, _ string, done func(savedName, errText string)) {
	if done != nil {
		done("", "local credential export is unavailable in the browser")
	}
}

func (a *App) ImportAccountBundle(done func(res appui.AccountImportResult)) {
	if done != nil {
		done(appui.AccountImportResult{Err: "local credential import is unavailable in the browser"})
	}
}

func (a *App) ImportWrapperDir(done func(res appui.AccountImportResult)) {
	if done != nil {
		done(appui.AccountImportResult{Err: "local wrapper import is unavailable in the browser"})
	}
}

func (a *App) ResetLockedAccount(_ string, done func(errText string)) {
	if done != nil {
		done("local credential reset is unavailable in the browser")
	}
}
