package store

import (
	"errors"
	"os"
	"strings"

	"amdl/internal/themes"
)

var errNoBackend = errors.New("not connected to backend")

// ThemesState holds the backend-synced active theme selection and saved custom
// themes for desktop and WASM clients.
type ThemesState struct {
	Loaded    bool
	Loading   bool
	Saving    bool
	Uploading bool
	Err       string
	Active    themes.Selection
	Custom    []themes.Theme
	Rev       uint64
	dirty     bool
	writeGen  uint64
}

func defaultThemesState() ThemesState {
	themeID := "default"
	if envTheme := strings.TrimSpace(os.Getenv("BROWSER_DEFAULT_THEME")); themes.IsBuiltin(envTheme) {
		themeID = envTheme
	}
	return ThemesState{Active: themes.Selection{ThemeID: themeID}}
}

// sanitizeRemoteTheme strips invalid asset IDs from remote/saved theme payloads
// so malformed server data can never poison asset URLs or panic UI formatters.
func sanitizeRemoteTheme(t themes.Theme) themes.Theme {
	out := t.Clone()
	scrub := func(bg *themes.Background) {
		if bg == nil || bg.AssetID == "" {
			return
		}
		if themes.ValidateAssetID(bg.AssetID) != nil {
			bg.AssetID = ""
		}
	}
	scrub(out.Background)
	scrub(out.DarkBackground)
	scrub(out.LightBackground)
	return out
}

// CustomTheme finds a saved custom theme by id, or nil if absent.
func (ts *ThemesState) CustomTheme(id string) *themes.Theme {
	for i := range ts.Custom {
		if ts.Custom[i].ID == id {
			return &ts.Custom[i]
		}
	}
	return nil
}

// LoadThemes fetches GET /api/v1/themes from the connected backend off the UI thread.
func (s *Store) LoadThemes() {
	if s.client == nil || s.Themes.Loading {
		return
	}
	c, ctx := s.client, s.ctx
	gen := s.Themes.writeGen
	s.Themes.Loading = true
	s.Themes.dirty = false
	s.markDirty(DirtyThemes)
	go func() {
		snap, err := c.Themes(ctx)
		s.postIf(ctx, func() {
			s.Themes.Loading = false
			if err != nil {
				s.Themes.Err = err.Error()
				s.markDirty(DirtyThemes)
				return
			}
			// Drop snapshots captured before or during a local theme mutation
			// so a slower GET /api/v1/themes never overwrites newer state.
			if gen != s.Themes.writeGen {
				if s.Themes.dirty || !s.Themes.Loaded {
					s.LoadThemes()
				}
				return
			}
			s.Themes.Loaded = true
			s.Themes.Err = ""
			if snap.Active.ThemeID == "" {
				snap.Active.ThemeID = "default"
			}
			s.Themes.Active = snap.Active
			clean := make([]themes.Theme, len(snap.Themes))
			for i, th := range snap.Themes {
				clean[i] = sanitizeRemoteTheme(th)
			}
			s.Themes.Custom = clean
			s.Themes.Rev++
			s.confirmThemes(s.Themes.Active, s.Themes.Custom)
			s.markDirty(DirtyThemes)
			if s.Themes.dirty {
				s.LoadThemes()
			}
		})
	}()
}

// SetActiveTheme optimistically activates sel on this client and syncs it to
// the backend via PUT /api/v1/themes/active.
func (s *Store) SetActiveTheme(sel themes.Selection) {
	if strings.TrimSpace(sel.ThemeID) == "" {
		sel.ThemeID = "default"
	}
	prev := s.Themes.Active
	s.Themes.Active = sel
	s.Themes.Err = ""
	s.Themes.Rev++
	s.Themes.writeGen++
	s.markDirty(DirtyThemes)
	if s.client == nil {
		return
	}
	c, ctx := s.client, s.ctx
	s.Themes.Saving = true
	go func() {
		saved, err := c.SetActiveTheme(ctx, sel)
		s.postIf(ctx, func() {
			s.Themes.Saving = false
			if err != nil {
				s.Themes.Active = prev
				s.Themes.Err = err.Error()
				s.Themes.Rev++
				s.Themes.writeGen++
				s.markDirty(DirtyThemes)
				return
			}
			s.Themes.Active = saved
			s.Themes.Err = ""
			s.Themes.Rev++
			s.Themes.writeGen++
			s.confirmThemes(s.Themes.Active, s.Themes.Custom)
			s.markDirty(DirtyThemes)
		})
	}()
}

// SaveCustomTheme persists custom theme t via PUT /api/v1/themes/{id}.
func (s *Store) SaveCustomTheme(t themes.Theme, activate bool, done func(themes.Theme, error)) {
	if s.client == nil {
		// Offline / test fallback: keep in memory so local preview still works.
		t.Version = themes.SchemaVersion
		s.upsertCustomThemeLocal(t)
		if activate {
			s.Themes.Active.ThemeID = t.ID
		}
		s.Themes.Rev++
		s.markDirty(DirtyThemes)
		if done != nil {
			done(t, nil)
		}
		return
	}
	c, ctx := s.client, s.ctx
	baseSel := s.Themes.Active
	s.Themes.Saving = true
	s.Themes.Err = ""
	s.Themes.writeGen++
	s.markDirty(DirtyThemes)
	go func() {
		saved, err := c.PutTheme(ctx, t.ID, t)
		if err == nil && activate {
			sel := baseSel
			sel.ThemeID = saved.ID
			if nextSel, selErr := c.SetActiveTheme(ctx, sel); selErr == nil {
				sel = nextSel
			}
			s.postIf(ctx, func() {
				s.Themes.Saving = false
				s.Themes.Err = ""
				s.upsertCustomThemeLocal(sanitizeRemoteTheme(saved))
				s.Themes.Active = sel
				s.Themes.Rev++
				s.Themes.writeGen++
				s.confirmThemes(s.Themes.Active, s.Themes.Custom)
				s.markDirty(DirtyThemes)
				if done != nil {
					done(sanitizeRemoteTheme(saved), nil)
				}
			})
			return
		}
		s.postIf(ctx, func() {
			s.Themes.Saving = false
			if err != nil {
				s.Themes.Err = err.Error()
				s.markDirty(DirtyThemes)
				if done != nil {
					done(themes.Theme{}, err)
				}
				return
			}
			s.Themes.Err = ""
			cleanSaved := sanitizeRemoteTheme(saved)
			s.upsertCustomThemeLocal(cleanSaved)
			s.Themes.Rev++
			s.Themes.writeGen++
			s.confirmThemes(s.Themes.Active, s.Themes.Custom)
			s.markDirty(DirtyThemes)
			if done != nil {
				done(cleanSaved, nil)
			}
		})
	}()
}

// DeleteCustomTheme deletes custom theme id via DELETE /api/v1/themes/{id}.
func (s *Store) DeleteCustomTheme(id string, done func(error)) {
	if s.client == nil {
		s.removeCustomThemeLocal(id)
		s.Themes.Rev++
		s.markDirty(DirtyThemes)
		if done != nil {
			done(nil)
		}
		return
	}
	c, ctx := s.client, s.ctx
	s.Themes.Saving = true
	s.Themes.Err = ""
	s.Themes.writeGen++
	s.markDirty(DirtyThemes)
	go func() {
		err := c.DeleteTheme(ctx, id)
		s.postIf(ctx, func() {
			s.Themes.Saving = false
			if err != nil {
				s.Themes.Err = err.Error()
				s.markDirty(DirtyThemes)
				if done != nil {
					done(err)
				}
				return
			}
			s.Themes.Err = ""
			s.removeCustomThemeLocal(id)
			s.Themes.Rev++
			s.Themes.writeGen++
			s.confirmThemes(s.Themes.Active, s.Themes.Custom)
			s.markDirty(DirtyThemes)
			if done != nil {
				done(nil)
			}
		})
	}()
}

// UploadThemeAsset uploads a PNG/JPEG/WebP wallpaper image to the backend.
// When done is non-nil, the caller owns generation- and side-scoped error
// reporting so a late failure from a superseded side cannot leak into global
// Themes.Err.
func (s *Store) UploadThemeAsset(contentType string, data []byte, done func(themes.AssetMeta, error)) {
	if s.client == nil {
		if done != nil {
			done(themes.AssetMeta{}, errNoBackend)
		}
		return
	}
	c, ctx := s.client, s.ctx
	s.Themes.Uploading = true
	if done == nil {
		s.Themes.Err = ""
	}
	s.markDirty(DirtyThemes)
	go func() {
		meta, err := c.UploadThemeAsset(ctx, contentType, data)
		s.postIf(ctx, func() {
			s.Themes.Uploading = false
			if done == nil {
				if err != nil {
					s.Themes.Err = err.Error()
				} else {
					s.Themes.Err = ""
				}
			}
			s.markDirty(DirtyThemes)
			if done != nil {
				done(meta, err)
			}
		})
	}()
}

// ThemeAssetURL resolves a theme background asset id or path against the backend origin.
// When no backend client is attached yet (cold launch before connect), a bare
// valid asset ID still resolves to its canonical "/api/v1/themes/assets/<id>"
// path so wallpaper validation and disk-cache lookup work on frame 0.
func (s *Store) ThemeAssetURL(assetIDOrPath string) string {
	trimmed := strings.TrimSpace(assetIDOrPath)
	if trimmed == "" {
		return ""
	}
	if s == nil || s.client == nil {
		if themes.ValidateAssetID(trimmed) == nil {
			return themes.AssetURL(trimmed)
		}
		return trimmed
	}
	return s.client.ThemeAssetURL(trimmed)
}

func (s *Store) upsertCustomThemeLocal(t themes.Theme) {
	for i := range s.Themes.Custom {
		if s.Themes.Custom[i].ID == t.ID {
			s.Themes.Custom[i] = t.Clone()
			return
		}
	}
	s.Themes.Custom = append(s.Themes.Custom, t.Clone())
}

func (s *Store) removeCustomThemeLocal(id string) {
	dst := s.Themes.Custom[:0]
	for _, t := range s.Themes.Custom {
		if t.ID != id {
			dst = append(dst, t)
		}
	}
	s.Themes.Custom = dst
	if s.Themes.Active.ThemeID == id {
		s.Themes.Active.ThemeID = "default"
	}
	if s.Themes.Active.LightThemeID == id {
		s.Themes.Active.LightThemeID = ""
	}
	if s.Themes.Active.DarkThemeID == id {
		s.Themes.Active.DarkThemeID = ""
	}
}
