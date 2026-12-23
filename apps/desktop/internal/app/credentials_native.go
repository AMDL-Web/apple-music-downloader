//go:build !js

package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/listening"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/credstore"
	"amdl/internal/wrapper"
)

// CanManageLocalCredentials reports whether Desktop owns its embedded backend
// in-process (never true for remote mode, demo mode, or a shared service).
func (a *App) CanManageLocalCredentials() bool {
	return a.backend != nil && a.localPlayer != nil && a.demo == nil
}

// ExportAccountBundle opens a native save dialog off the UI thread (without
// holding the embedded backend's borrow while the dialog is open), re-checks
// the backend generation after the dialog returns, exports validated plaintext
// account files into a ZIP archive, and writes it with 0600 permissions.
func (a *App) ExportAccountBundle(selector, defaultName string, done func(savedName, errText string)) {
	if done == nil {
		return
	}
	if !a.CanManageLocalCredentials() {
		done("", "local credential export is only available with the embedded backend")
		return
	}
	gen := a.gen
	bindingID := a.localPlayer.BindingID()
	if bindingID == 0 {
		done("", listening.ErrBackendChanged.Error())
		return
	}
	title := locales.DialogExportCredentials()
	filename := credentialExportFilename(defaultName, selector)

	go func() {
		dest, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:      a.win,
			Title:       title,
			DefaultPath: defaultDiagnosticsExportPath(filename),
			Filters:     []mygo.FileFilter{{Name: "ZIP", Extensions: []string{"zip"}}},
		})
		if err != nil {
			a.post(func() { done("", err.Error()) })
			return
		}
		if dest == "" {
			a.post(func() { done("", "") })
			return
		}

		var lp *listening.Library
		if !a.runOnMain(func() {
			if gen == a.gen && !a.quitting && a.backend != nil && a.localPlayer != nil && a.demo == nil {
				lp = a.localPlayer
			}
		}) || lp == nil {
			a.post(func() { done("", listening.ErrBackendChanged.Error()) })
			return
		}

		files, err := lp.ExportAccountFiles(bindingID, selector)
		if err != nil {
			a.post(func() { done("", err.Error()) })
			return
		}
		zipBytes, err := credstore.PackAccountBundle(files)
		if err != nil {
			a.post(func() { done("", err.Error()) })
			return
		}
		if err := writePrivateFile(dest, zipBytes); err != nil {
			a.post(func() { done("", err.Error()) })
			return
		}
		a.post(func() { done(filepath.Base(dest), "") })
	}()
}

// ImportAccountBundle opens a native file picker (allowing one .zip bundle or
// multiple raw .json credential files) off the UI thread without holding a
// backend borrow, unpacks and validates the files, and imports them in-process
// after re-checking both backend generation and binding ID.
func (a *App) ImportAccountBundle(done func(res appui.AccountImportResult)) {
	if done == nil {
		return
	}
	if !a.CanManageLocalCredentials() {
		done(appui.AccountImportResult{Err: "local credential import is only available with the embedded backend"})
		return
	}
	gen := a.gen
	bindingID := a.localPlayer.BindingID()
	if bindingID == 0 {
		done(appui.AccountImportResult{Err: listening.ErrBackendChanged.Error()})
		return
	}
	title := locales.DialogImportCredentials()

	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.win,
			Title:    title,
			Multiple: true,
			Filters: []mygo.FileFilter{{
				Name:       "Account credentials (.zip, .json)",
				Extensions: []string{"zip", "json"},
			}},
		})
		if err != nil {
			a.post(func() { done(appui.AccountImportResult{Err: err.Error()}) })
			return
		}
		if len(paths) == 0 {
			a.post(func() { done(appui.AccountImportResult{Cancelled: true}) })
			return
		}
		files, err := credstore.UnpackAccountBundlePaths(paths)
		if err != nil {
			a.post(func() { done(appui.AccountImportResult{Err: err.Error()}) })
			return
		}
		a.runAccountBundleImport(gen, bindingID, files, false, done)
	}()
}

func (a *App) runAccountBundleImport(gen int, bindingID uint64, files amcore.AccountFiles, overwrite bool, done func(appui.AccountImportResult)) {
	var lp *listening.Library
	if !a.runOnMain(func() {
		if gen == a.gen && !a.quitting && a.backend != nil && a.localPlayer != nil && a.demo == nil {
			lp = a.localPlayer
		}
	}) || lp == nil {
		a.post(func() { done(appui.AccountImportResult{Err: listening.ErrBackendChanged.Error()}) })
		return
	}

	info, err := lp.ImportAccountFiles(context.Background(), bindingID, files, overwrite)
	if err != nil {
		if !overwrite && errors.Is(err, wrapper.ErrAccountExists) {
			a.post(func() {
				done(appui.AccountImportResult{
					Exists: true,
					RetryOverwrite: func(nextDone func(appui.AccountImportResult)) {
						if nextDone == nil {
							return
						}
						go a.runAccountBundleImport(gen, bindingID, files, true, nextDone)
					},
				})
			})
			return
		}
		a.post(func() { done(appui.AccountImportResult{Err: err.Error()}) })
		return
	}
	a.post(func() {
		if a.store != nil {
			a.store.RefreshAccounts()
		}
		done(appui.AccountImportResult{
			AccountID:   info.ID,
			AccountName: info.Name,
			Region:      info.Region,
		})
	})
}

// ImportWrapperDir opens a native folder picker for a legacy Wrapper or Native
// Lite data directory off the UI thread without holding a backend borrow, then
// imports the account in-process after re-checking backend generation and
// binding ID.
func (a *App) ImportWrapperDir(done func(res appui.AccountImportResult)) {
	if done == nil {
		return
	}
	if !a.CanManageLocalCredentials() {
		done(appui.AccountImportResult{Err: "local wrapper import is only available with the embedded backend"})
		return
	}
	gen := a.gen
	bindingID := a.localPlayer.BindingID()
	if bindingID == 0 {
		done(appui.AccountImportResult{Err: listening.ErrBackendChanged.Error()})
		return
	}
	title := locales.DialogImportWrapperDir()

	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.win,
			Title:     title,
			Directory: true,
		})
		if err != nil {
			a.post(func() { done(appui.AccountImportResult{Err: err.Error()}) })
			return
		}
		if len(paths) == 0 {
			a.post(func() { done(appui.AccountImportResult{Cancelled: true}) })
			return
		}
		a.runWrapperDirImport(gen, bindingID, paths[0], false, done)
	}()
}

func (a *App) runWrapperDirImport(gen int, bindingID uint64, srcDir string, overwrite bool, done func(appui.AccountImportResult)) {
	var lp *listening.Library
	if !a.runOnMain(func() {
		if gen == a.gen && !a.quitting && a.backend != nil && a.localPlayer != nil && a.demo == nil {
			lp = a.localPlayer
		}
	}) || lp == nil {
		a.post(func() { done(appui.AccountImportResult{Err: listening.ErrBackendChanged.Error()}) })
		return
	}

	res, err := lp.ImportWrapperDir(context.Background(), bindingID, srcDir, overwrite)
	if err != nil {
		if !overwrite && errors.Is(err, wrapper.ErrAccountExists) {
			a.post(func() {
				done(appui.AccountImportResult{
					Exists: true,
					RetryOverwrite: func(nextDone func(appui.AccountImportResult)) {
						if nextDone == nil {
							return
						}
						go a.runWrapperDirImport(gen, bindingID, srcDir, true, nextDone)
					},
				})
			})
			return
		}
		a.post(func() { done(appui.AccountImportResult{Err: err.Error()}) })
		return
	}
	a.post(func() {
		if a.store != nil {
			a.store.RefreshAccounts()
		}
		done(appui.AccountImportResult{
			AccountID:   res.Account.ID,
			AccountName: res.Account.Name,
			Region:      res.Account.Region,
			Warnings:    res.Warnings,
		})
	})
}

// ResetLockedAccount removes confirmed credential files of a locked account on
// the embedded backend in-process so the user can sign in again.
func (a *App) ResetLockedAccount(selector string, done func(errText string)) {
	if done == nil {
		return
	}
	if !a.CanManageLocalCredentials() {
		done("local credential reset is only available with the embedded backend")
		return
	}
	gen := a.gen
	bindingID := a.localPlayer.BindingID()
	if bindingID == 0 {
		done(listening.ErrBackendChanged.Error())
		return
	}
	lp := a.localPlayer

	go func() {
		err := lp.ResetLockedAccount(context.Background(), bindingID, selector)
		a.post(func() {
			if gen != a.gen || a.quitting {
				return
			}
			if err != nil {
				done(err.Error())
				return
			}
			if a.store != nil {
				a.store.RefreshAccounts()
			}
			done("")
		})
	}()
}

func credentialExportFilename(name, selector string) string {
	raw := strings.TrimSpace(name)
	if raw == "" {
		raw = strings.TrimSpace(selector)
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		case r == '@':
			b.WriteRune('-')
		}
	}
	safe := strings.Trim(b.String(), ".-_")
	if safe == "" {
		return "amdl-account.zip"
	}
	return "amdl-account-" + safe + ".zip"
}

// writePrivateFile writes data atomically into path via a 0600 (and on Windows,
// owner-only DACL) temporary file in the destination directory, so symlinks at
// path are replaced rather than followed and partial exports are never left
// behind on failure.
func writePrivateFile(path string, data []byte) (retErr error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".amdl-cred-export-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if retErr != nil {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := restrictPrivateFileACL(tmpPath); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
