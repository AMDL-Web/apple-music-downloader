//go:build !js

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/render"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/themes"
)

const (
	defaultPreviewFPS     = 60
	defaultPreviewFrames  = 50
	defaultPreviewTrigger = 4
	defaultPreviewScenes  = "queue-hero-to-detail,detail-to-queue-hero"
	defaultPreviewQuery   = "迷跡波"
)

// previewQueue buffers async store/artwork/setup callbacks during -preview and
// drains them deterministically on the render worker goroutine.
type previewQueue struct {
	mu       sync.Mutex
	tasks    []headlessTask
	closed   bool
	done     chan struct{}
	libItem  domain.AppleLibraryItem
	libAlbum client.Album
	hasLib   bool
}

func newPreviewQueue() *previewQueue {
	return &previewQueue{done: make(chan struct{})}
}

func (q *previewQueue) push(t headlessTask) bool {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	q.tasks = append(q.tasks, t)
	q.mu.Unlock()
	return true
}

func (q *previewQueue) tryPost(fn func()) bool {
	return q.push(headlessTask{fn: fn, sync: true})
}

func (q *previewQueue) tryPostNoSync(fn func()) bool {
	return q.push(headlessTask{fn: fn, sync: false})
}

func (q *previewQueue) tryPostWith(fn, post func()) bool {
	return q.push(headlessTask{fn: fn, post: post})
}

func (q *previewQueue) do(fn func()) bool {
	done := make(chan struct{})
	wrapped := func() {
		defer close(done)
		fn()
	}
	if !q.push(headlessTask{fn: wrapped, sync: true}) {
		return false
	}
	select {
	case <-done:
		return true
	case <-q.done:
		return false
	}
}

func (q *previewQueue) drain(a *App) int {
	total := 0
	for {
		q.mu.Lock()
		batch := q.tasks
		q.tasks = nil
		q.mu.Unlock()
		if len(batch) == 0 {
			return total
		}
		for _, item := range batch {
			item.fn()
			if item.post != nil {
				item.post()
			} else if item.sync && a.view != nil {
				a.view.Sync()
			}
			total++
		}
	}
}

func (q *previewQueue) close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		q.tasks = nil
		close(q.done)
	}
	q.mu.Unlock()
}

type previewTriggerResult struct {
	Click    ui.Point
	HasClick bool
	ZoomDIP  *ui.Rect
	StatDIPs []ui.Rect
}

type previewScene struct {
	ID                string
	Label             string
	Description       string
	WarmupFrames      int
	NeedsSearch       bool
	NeedsAlbumsPage   bool
	NeedsAlbum        bool
	NeedsAppleLibrary bool
	ThemeOverride     string
	PresetDefault     string
	Init              func(a *App) error
	WarmupStep        func(a *App, frame int, rec *ui.Recorder) error
	Trigger           func(a *App, rec *ui.Recorder) (previewTriggerResult, error)
}

var previewSceneRegistry = []previewScene{
	{
		ID:           "queue-hero-to-detail",
		Label:        "1. 队列 Hero → 详情",
		Description:  "Click Details on the Queue hero card to capture the hero cover flight into Job Detail",
		WarmupFrames: 2,
		Init: func(a *App) error {
			if len(a.store.Jobs) == 0 {
				return errors.New("queue-hero-to-detail requires at least one job in Queue")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			if a.demo != nil {
				return a.waitDemoQueueHero()
			}
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			pt, err := rec.Click(locales.ActionDetails())
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click Details button (%q): %w", locales.ActionDetails(), err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:           "detail-to-queue-hero",
		Label:        "2. 详情 → 队列 Hero",
		Description:  "Open Queue hero detail during warmup, settle, then click the topbar Back button to capture the reverse flight",
		WarmupFrames: 90,
		Init: func(a *App) error {
			if len(a.store.Jobs) == 0 {
				return errors.New("detail-to-queue-hero requires at least one job in Queue")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			return nil
		},
		WarmupStep: func(_ *App, frame int, rec *ui.Recorder) error {
			if frame == 2 {
				if _, err := rec.Click(locales.ActionDetails()); err != nil {
					return fmt.Errorf("warmup click Details (%q): %w", locales.ActionDetails(), err)
				}
			}
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			// The topbar Back button shows the previous screen's name (NavQueue),
			// which also appears in the sidebar; pick the topbar instance (Y < 80).
			for _, rect := range rec.FindAll(locales.NavQueue()) {
				if rect.W > 0 && rect.H > 0 && rect.Y < 80 {
					pt := rect.Center()
					rec.ClickAt(pt)
					return previewTriggerResult{Click: pt, HasClick: true}, nil
				}
			}
			pt, err := rec.Click(locales.ActionBack())
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click topbar back button (%q / %q): %w", locales.NavQueue(), locales.ActionBack(), err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:            "queue-wall-to-detail",
		Label:         "队列最近封面墙 → 详情",
		Description:   "Click a Queue recentWall cover under Album Glass wallpaper to capture the flight into Job Detail",
		WarmupFrames:  24,
		PresetDefault: "album-glass",
		Init: func(a *App) error {
			if _, ok := firstRecentWallJob(a); !ok {
				return errors.New("queue-wall-to-detail requires at least two distinct finished jobs in Queue")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			return nil
		},
		Trigger: func(a *App, rec *ui.Recorder) (previewTriggerResult, error) {
			pt, err := clickRecentWallTile(a, rec)
			if err != nil {
				return previewTriggerResult{}, err
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:            "detail-to-queue-wall",
		Label:         "详情 → 队列最近封面墙",
		Description:   "Open a Queue recentWall cover under Album Glass wallpaper during warmup, settle, then click Back to capture the return flight",
		WarmupFrames:  90,
		PresetDefault: "album-glass",
		Init: func(a *App) error {
			if _, ok := firstRecentWallJob(a); !ok {
				return errors.New("detail-to-queue-wall requires at least two distinct finished jobs in Queue")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			return nil
		},
		WarmupStep: func(a *App, frame int, rec *ui.Recorder) error {
			if frame == 2 {
				if _, err := clickRecentWallTile(a, rec); err != nil {
					return fmt.Errorf("warmup click recentWall cover: %w", err)
				}
			}
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			for _, rect := range rec.FindAll(locales.NavQueue()) {
				if rect.W > 0 && rect.H > 0 && rect.Y < 80 {
					pt := rect.Center()
					rec.ClickAt(pt)
					return previewTriggerResult{Click: pt, HasClick: true}, nil
				}
			}
			pt, err := rec.Click(locales.ActionBack())
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click topbar back button (%q / %q): %w", locales.NavQueue(), locales.ActionBack(), err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:           "search-to-album",
		Label:        "3. 搜索结果 → 专辑详情",
		Description:  "Search Apple Music on Home, then click the first real album result card into Album Detail",
		WarmupFrames: 60,
		NeedsSearch:  true,
		Init: func(a *App) error {
			if _, ok := firstSearchAlbumHit(a); !ok {
				return errors.New("search-to-album requires at least one album search result")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenHome)
			return nil
		},
		Trigger: func(a *App, rec *ui.Recorder) (previewTriggerResult, error) {
			hit, ok := firstSearchAlbumHit(a)
			if !ok {
				return previewTriggerResult{}, errors.New("no album hit in search results")
			}
			// Pick the result card below the omni search input (Y > 150) so we
			// never click the search text box itself when query == album name.
			for _, rect := range rec.FindAll(hit.Name) {
				if rect.W > 0 && rect.H > 0 && rect.Y > 150 {
					pt := rect.Center()
					rec.ClickAt(pt)
					return previewTriggerResult{Click: pt, HasClick: true}, nil
				}
			}
			pt, err := rec.Click(hit.Name)
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click search album %q: %w", hit.Name, err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:              "search-overview-to-albums",
		Label:           "搜索概览 → 专辑分类",
		Description:     "Switch Search from Overview to the Albums tab and verify consistent column width and glide",
		WarmupFrames:    60,
		NeedsSearch:     true,
		NeedsAlbumsPage: true,
		Init: func(a *App) error {
			if _, ok := firstSearchAlbumHit(a); !ok {
				return errors.New("search-overview-to-albums requires at least one album search result")
			}
			a.store.CloseDetail()
			a.store.FocusGroup("")
			a.view.Go(appui.ScreenHome)
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			pt, err := rec.Click(locales.SearchGroupAlbums())
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click Albums tab %q: %w", locales.SearchGroupAlbums(), err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:              "search-albums-to-overview",
		Label:           "专辑分类 → 搜索概览",
		Description:     "Return from the Search Albums tab to Overview with consistent column width",
		WarmupFrames:    60,
		NeedsSearch:     true,
		NeedsAlbumsPage: true,
		Init: func(a *App) error {
			if _, ok := firstSearchAlbumHit(a); !ok {
				return errors.New("search-albums-to-overview requires at least one album search result")
			}
			a.store.CloseDetail()
			a.store.FocusGroup("albums")
			a.view.Go(appui.ScreenHome)
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			pt, err := rec.Click(locales.SearchOverview())
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click Overview tab %q: %w", locales.SearchOverview(), err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:                "library-album-ready",
		Label:             "资料库专辑加载四指标同步淡入",
		Description:       "Open an undownloaded Apple Library album, settle on four dashes, then deliver SearchReady to capture synchronized 4-figure fade-in",
		WarmupFrames:      90,
		NeedsAppleLibrary: true,
		Init: func(a *App) error {
			if !a.preview.hasLib {
				return errors.New("library-album-ready requires an undownloaded Apple Library catalog album")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenLibrary)
			a.view.AppleKind("albums")
			return nil
		},
		WarmupStep: func(a *App, frame int, rec *ui.Recorder) error {
			switch {
			case frame == 2:
				it := a.preview.libItem
				_, displayTitle := store.AlbumKind(it.Name)
				for _, target := range []string{displayTitle, it.Name} {
					if target == "" {
						continue
					}
					for _, rect := range rec.FindAll(target) {
						if rect.W > 0 && rect.H > 0 && rect.Y > 120 {
							rec.ClickAt(rect.Center())
							a.store.Search.Album.Status = store.SearchLoading
							a.store.MarkDirty(store.DirtyAlbum)
							a.view.SyncStore()
							return nil
						}
					}
				}
				if _, err := rec.Click(displayTitle); err != nil {
					return fmt.Errorf("warmup click Apple Library album %q (%q): %w", displayTitle, it.Name, err)
				}
				a.store.Search.Album.Status = store.SearchLoading
				a.store.MarkDirty(store.DirtyAlbum)
				a.view.SyncStore()
			case frame > 2:
				// Hold SearchLoading until the trigger frame so the opening
				// cover flight settles cleanly on all four "—" placeholders
				// even when the backend responds quickly.
				if a.store.Search.Album.Status != store.SearchLoading {
					a.store.Search.Album.Status = store.SearchLoading
					a.store.MarkDirty(store.DirtyAlbum)
					a.view.SyncStore()
				}
			}
			return nil
		},
		Trigger: func(a *App, rec *ui.Recorder) (previewTriggerResult, error) {
			if !a.preview.hasLib {
				return previewTriggerResult{}, errors.New("prefetched Apple Library album missing")
			}
			labels := []string{
				locales.AlbumFigureReleased(),
				locales.AlbumFigureGenre(),
				locales.AlbumFigureLength(),
				locales.AlbumFigureTracks(),
			}
			var statDIPs []ui.Rect
			var minX, minY, maxX, maxY float32
			findHeroStatLabel := func(lbl string, refY float32) (ui.Rect, bool) {
				for _, cand := range []string{strings.ToUpper(lbl), lbl} {
					for _, r := range rec.FindAll(cand) {
						if r.W <= 0 || r.H <= 0 || r.Y < 80 || r.Y > 360 {
							continue
						}
						if refY > 0 && math.Abs(float64(r.Y-refY)) > 16 {
							continue
						}
						return r, true
					}
				}
				return ui.Rect{}, false
			}
			var rowY float32
			for i, lbl := range labels {
				lr, ok := findHeroStatLabel(lbl, rowY)
				if !ok {
					return previewTriggerResult{}, fmt.Errorf("missing stat label %q before SearchReady (texts=%q)", lbl, rec.Texts())
				}
				if i == 0 {
					rowY = lr.Y
				}
				cell := ui.Rect{X: lr.X, Y: lr.Y + lr.H + 2, W: 140, H: 28}
				statDIPs = append(statDIPs, cell)
				if i == 0 || lr.X < minX {
					minX = lr.X
				}
				if i == 0 || lr.Y < minY {
					minY = lr.Y
				}
				if cell.X+cell.W > maxX {
					maxX = cell.X + cell.W
				}
				if cell.Y+cell.H > maxY {
					maxY = cell.Y + cell.H
				}
			}
			a.store.Search.Album.Status = store.SearchReady
			a.store.Search.Album.Album = a.preview.libAlbum
			a.store.MarkDirty(store.DirtyAlbum)
			a.view.SyncStore()
			zoom := ui.Rect{
				X: max(0, minX-16),
				Y: max(0, minY-12),
				W: max(360, (maxX-minX)+32),
				H: max(64, (maxY-minY)+24),
			}
			return previewTriggerResult{ZoomDIP: &zoom, StatDIPs: statDIPs}, nil
		},
	},
	{
		ID:           "release-date-toggle",
		Label:        "4. 发行日期切换（年份 ↔ 完整日期）",
		Description:  "Open an album page and click the Released stat to capture year-prefix stability vs suffix fade",
		WarmupFrames: 60,
		NeedsSearch:  true,
		NeedsAlbum:   true,
		Init: func(a *App) error {
			hit, ok := firstCatalogSearchAlbumHit(a)
			if !ok {
				return errors.New("release-date-toggle requires at least one catalog album search result")
			}
			a.view.OpenAlbum(hit)
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			label, rect, ok := findReleaseDateButton(rec)
			if !ok {
				return previewTriggerResult{}, fmt.Errorf("release date button not found among texts %q", rec.Texts())
			}
			pt, err := rec.Click(label)
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click release date %q: %w", label, err)
			}
			zoom := ui.Rect{
				X: max(0, rect.X-40),
				Y: max(0, rect.Y-36),
				W: max(220, rect.W+120),
				H: max(96, rect.H+64),
			}
			return previewTriggerResult{Click: pt, HasClick: true, ZoomDIP: &zoom}, nil
		},
	},
	{
		ID:           "theme-switch",
		Label:        "5. 深浅主题切换",
		Description:  "Switch live between Dark and Light appearance on Queue",
		WarmupFrames: 2,
		Init: func(a *App) error {
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			return nil
		},
		Trigger: func(a *App, rec *ui.Recorder) (previewTriggerResult, error) {
			nextDark := !a.headlessDark()
			if nextDark {
				a.view.Theme = "dark"
			} else {
				a.view.Theme = "light"
			}
			a.view.Sync()
			rec.SetDark(nextDark)
			return previewTriggerResult{}, nil
		},
	},
	{
		ID:           "settings-tabs",
		Label:        "6. 设置页切签",
		Description:  "Switch from Quality to Files inside Settings",
		WarmupFrames: 2,
		Init: func(a *App) error {
			a.view.GoSettings("quality")
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			pt, err := rec.Click(locales.SettingsNavFiles())
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click Settings Files tab (%q): %w", locales.SettingsNavFiles(), err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:           "home-to-queue",
		Label:        "7. 首页 → 队列",
		Description:  "Navigate from Home to Queue via the sidebar",
		WarmupFrames: 2,
		Init: func(a *App) error {
			a.store.CloseDetail()
			a.view.Go(appui.ScreenHome)
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			pt, err := rec.Click(locales.NavQueue())
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click sidebar Queue (%q): %w", locales.NavQueue(), err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:           "queue-to-home",
		Label:        "8. 队列 → 首页",
		Description:  "Navigate from a lit Queue screen to Home via the sidebar while the album backdrop eases out",
		WarmupFrames: 2,
		Init: func(a *App) error {
			if len(a.store.Jobs) == 0 {
				return errors.New("queue-to-home requires at least one job in Queue")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			return nil
		},
		Trigger: func(_ *App, rec *ui.Recorder) (previewTriggerResult, error) {
			pt, err := rec.Click(locales.NavHome())
			if err != nil {
				return previewTriggerResult{}, fmt.Errorf("click sidebar Home (%q): %w", locales.NavHome(), err)
			}
			return previewTriggerResult{Click: pt, HasClick: true}, nil
		},
	},
	{
		ID:            "banding-home",
		Label:         "8. 色带门禁 · 首页与搜索栏（壁纸暗态）",
		Description:   "Static wallpaper-dark Home render auditing sidebar, blurred wallpaper, and translucent search bar",
		WarmupFrames:  3,
		ThemeOverride: "dark",
		PresetDefault: "album-glass",
		Init: func(a *App) error {
			a.store.CloseDetail()
			a.view.Go(appui.ScreenHome)
			return nil
		},
	},
	{
		ID:            "banding-settings",
		Label:         "9. 色带门禁 · 设置页玻璃卡片（壁纸暗态）",
		Description:   "Static wallpaper-dark Settings render auditing translucent settings cards and scroll glass compositing",
		WarmupFrames:  3,
		ThemeOverride: "dark",
		PresetDefault: "album-glass",
		Init: func(a *App) error {
			a.store.CloseDetail()
			a.view.Go(appui.ScreenSettings)
			return nil
		},
	},
	{
		ID:            "banding-modal",
		Label:         "10. 色带门禁 · 弹窗黑幕与面板（壁纸暗态）",
		Description:   "Static wallpaper-dark modal dialog render auditing full-window 45% scrim and translucent dialog card",
		WarmupFrames:  3,
		ThemeOverride: "dark",
		PresetDefault: "album-glass",
		Init: func(a *App) error {
			a.store.CloseDetail()
			a.view.Go(appui.ScreenHome)
			a.view.OpenHookSheet("")
			return nil
		},
	},
	{
		ID:            "banding-light",
		Label:         "11. 色带门禁 · 设置页玻璃卡片（壁纸亮态）",
		Description:   "Static wallpaper-light Settings render auditing bright translucent cards over blurred artwork",
		WarmupFrames:  3,
		ThemeOverride: "light",
		PresetDefault: "album-glass",
		Init: func(a *App) error {
			a.store.CloseDetail()
			a.view.Go(appui.ScreenSettings)
			return nil
		},
	},
	{
		ID:            "banding-queue-solid",
		Label:         "12. 色带门禁 · 队列 Hero 封面投影（默认暗态）",
		Description:   "Static default-dark Queue render auditing radial album backdrop and large Hero cover shadow",
		WarmupFrames:  3,
		ThemeOverride: "dark",
		PresetDefault: "default",
		Init: func(a *App) error {
			if len(a.store.Jobs) == 0 {
				return errors.New("banding-queue-solid requires at least one job in Queue")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			return nil
		},
	},
	{
		ID:            "banding-queue-wall",
		Label:         "13. 色带门禁 · 队列 Hero 封面投影（壁纸暗态）",
		Description:   "Static wallpaper-dark Queue render auditing blurred wallpaper, radial glow, and Hero cover shadow",
		WarmupFrames:  3,
		ThemeOverride: "dark",
		PresetDefault: "album-glass",
		Init: func(a *App) error {
			if len(a.store.Jobs) == 0 {
				return errors.New("banding-queue-wall requires at least one job in Queue")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			return nil
		},
	},
	{
		ID:            "banding-album-solid",
		Label:         "14. 色带门禁 · 专辑详情 Hero 封面投影（默认暗态）",
		Description:   "Static default-dark Album Detail render auditing radial backdrop and 248 DIP Hero cover shadow",
		WarmupFrames:  50,
		ThemeOverride: "dark",
		PresetDefault: "default",
		Init: func(a *App) error {
			if len(a.store.Jobs) == 0 {
				return errors.New("banding-album-solid requires at least one job in Queue")
			}
			a.store.CloseDetail()
			a.view.Go(appui.ScreenQueue)
			return nil
		},
		WarmupStep: func(_ *App, frame int, rec *ui.Recorder) error {
			if frame == 2 {
				if _, err := rec.Click(locales.ActionDetails()); err != nil {
					return fmt.Errorf("warmup click Details (%q): %w", locales.ActionDetails(), err)
				}
			}
			return nil
		},
	},
	{
		ID:            "banding-home-solid",
		Label:         "15. 色带门禁 · 首页搜索栏大投影（默认暗态）",
		Description:   "Static default-dark Home render auditing dark ground and omnibox drop shadow",
		WarmupFrames:  3,
		ThemeOverride: "dark",
		PresetDefault: "default",
		Init: func(a *App) error {
			a.store.CloseDetail()
			a.view.Go(appui.ScreenHome)
			return nil
		},
	},
	{
		ID:            "banding-prism",
		Label:         "16. 色带门禁 · 引导页五色流光背景（默认暗态）",
		Description:   "Static default-dark Setup render auditing five-color domain-warped prismGlow mesh for spatial and chromatic Mach rings",
		WarmupFrames:  3,
		ThemeOverride: "dark",
		PresetDefault: "default",
		Init: func(a *App) error {
			a.store.CloseDetail()
			a.view.Go(appui.ScreenSetup)
			return nil
		},
	},
}

func parsePreviewScenes(raw string) ([]previewScene, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		s = defaultPreviewScenes
	}
	if strings.EqualFold(s, "list") {
		return previewSceneRegistry, true, nil
	}
	if strings.EqualFold(s, "all") {
		out := make([]previewScene, len(previewSceneRegistry))
		copy(out, previewSceneRegistry)
		return out, false, nil
	}
	if strings.EqualFold(s, "banding") {
		var out []previewScene
		for _, sc := range previewSceneRegistry {
			if strings.HasPrefix(sc.ID, "banding-") {
				out = append(out, sc)
			}
		}
		if len(out) == 0 {
			return nil, false, errors.New("banding scene group resolved to zero scenes")
		}
		return out, false, nil
	}
	byID := make(map[string]previewScene, len(previewSceneRegistry))
	for _, sc := range previewSceneRegistry {
		byID[sc.ID] = sc
	}
	var out []previewScene
	seen := make(map[string]bool)
	for part := range strings.SplitSeq(s, ",") {
		id := strings.ToLower(strings.TrimSpace(part))
		if id == "" {
			continue
		}
		sc, ok := byID[id]
		if !ok {
			var known []string
			for _, k := range previewSceneRegistry {
				known = append(known, k.ID)
			}
			return nil, false, fmt.Errorf("unknown -preview-scenes entry %q (available: %s)", id, strings.Join(known, ", "))
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, sc)
		}
	}
	if len(out) == 0 {
		return nil, false, errors.New("-preview-scenes resolved to zero scenes")
	}
	return out, false, nil
}

func parsePreviewFormat(raw string) (string, error) {
	f := strings.ToLower(strings.TrimSpace(raw))
	if f == "" {
		return "png", nil
	}
	switch f {
	case "png", "jpg":
		return f, nil
	case "jpeg":
		return "jpg", nil
	default:
		return "", fmt.Errorf("invalid -preview-format %q: want png or jpg", raw)
	}
}

func parsePreviewRenderer(raw string) (render.Renderer, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return render.Auto, nil
	case "gpu":
		return render.GPU, nil
	case "cpu":
		return render.CPU, nil
	default:
		return render.Auto, fmt.Errorf("invalid -preview-renderer %q: want auto, gpu, or cpu", raw)
	}
}

// previewSceneMeta matches both motion-lint --meta and human/script inspection.
type previewSceneMeta struct {
	SceneID      string   `json:"scene_id"`
	Label        string   `json:"label"`
	FPS          float64  `json:"fps"`
	Frames       int      `json:"frames"`
	TriggerFrame int      `json:"trigger_frame"`
	ClickX       *float64 `json:"click_x,omitempty"`
	ClickY       *float64 `json:"click_y,omitempty"`
	ZoomROI      string   `json:"zoom_roi,omitempty"`
	StatROIs     []string `json:"stat_rois,omitempty"`
	Width        int      `json:"width"`
	Height       int      `json:"height"`
	Scale        float32  `json:"scale"`
	Theme        string   `json:"theme"`
	ThemePreset  string   `json:"theme_preset,omitempty"`
	Renderer     string   `json:"renderer"`
	ElapsedMS    int64    `json:"elapsed_ms"`
}

// previewManifest matches motion-player --manifest JSON schema directly.
type previewManifest struct {
	Title        string                 `json:"title,omitempty"`
	BeforeLabel  string                 `json:"beforeLabel,omitempty"`
	AfterLabel   string                 `json:"afterLabel,omitempty"`
	DefaultSpeed float64                `json:"defaultSpeed,omitempty"`
	Scenes       []previewManifestScene `json:"scenes"`
}

type previewManifestScene struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	After        string   `json:"after"`
	TriggerFrame int      `json:"triggerFrame"`
	FPS          float64  `json:"fps"`
	ClickX       *float64 `json:"clickX,omitempty"`
	ClickY       *float64 `json:"clickY,omitempty"`
	ZoomROI      string   `json:"zoomROI,omitempty"`
}

func (a *App) runPreview() error {
	scenes, listOnly, err := parsePreviewScenes(a.opts.PreviewScenes)
	if err != nil {
		return err
	}
	if listOnly {
		for _, sc := range scenes {
			fmt.Printf("%-24s %s — %s\n", sc.ID, sc.Label, sc.Description)
		}
		return nil
	}
	format, err := parsePreviewFormat(a.opts.PreviewFormat)
	if err != nil {
		return err
	}
	renderer, err := parsePreviewRenderer(a.opts.PreviewRenderer)
	if err != nil {
		return err
	}
	fps := a.opts.PreviewFPS
	if fps == 0 {
		fps = defaultPreviewFPS
	}
	if math.IsNaN(fps) || math.IsInf(fps, 0) || fps < 1 || fps > 240 {
		return fmt.Errorf("invalid -preview-fps %v: must be in [1, 240]", fps)
	}
	frames := a.opts.PreviewFrames
	if frames == 0 {
		frames = defaultPreviewFrames
	}
	if frames < 1 || frames > 600 {
		return fmt.Errorf("invalid -preview-frames %d: must be in [1, 600]", frames)
	}
	trigger := a.opts.PreviewTrigger
	if trigger < 0 || trigger >= frames {
		return fmt.Errorf("invalid -preview-trigger %d: must be in [0, %d)", trigger, frames)
	}

	outDir, err := filepath.Abs(a.opts.Preview)
	if err != nil {
		return fmt.Errorf("resolve -preview dir: %w", err)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create -preview dir: %w", err)
	}

	a.preview = newPreviewQueue()
	defer func() {
		a.preview.close()
		a.quit()
	}()

	if err := a.initView(); err != nil {
		return err
	}
	if a.opts.fastShaders {
		a.view.FlatBackdrop, a.view.EdgeFades = true, false
	}
	a.view.PageMotion = true
	a.connect()

	if err := a.waitPreviewLoaded(); err != nil {
		return err
	}
	if preset := strings.TrimSpace(a.opts.PreviewThemePreset); preset != "" {
		if appui.BuiltinThemeByID(preset) == nil {
			return fmt.Errorf("unknown -preview-theme-preset %q", preset)
		}
		a.store.SetActiveTheme(themes.Selection{ThemeID: preset})
		a.view.SyncStore()
	}
	if a.opts.Submit != "" {
		a.submitForShots(a.opts.Submit)
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			a.preview.drain(a)
			if len(a.store.Jobs) > 0 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	pxW := int(math.Round(float64(a.shotW) * float64(a.shotScale)))
	pxH := int(math.Round(float64(a.shotH) * float64(a.shotScale)))
	if err := a.warmPreviewData(scenes, pxW, pxH); err != nil {
		return err
	}

	manifest := previewManifest{
		Title:        "AMDL Desktop UI Preview",
		AfterLabel:   "After",
		DefaultSpeed: 0.25,
	}

	baseTheme := a.view.Theme
	baseSelection := a.store.Themes.Active
	for _, sc := range scenes {
		a.view.CloseHookSheet()
		a.view.Theme = baseTheme
		if sc.ThemeOverride != "" {
			a.view.Theme = sc.ThemeOverride
		}
		if strings.TrimSpace(a.opts.PreviewThemePreset) == "" && sc.PresetDefault != "" && (baseSelection.ThemeID == "" || baseSelection.ThemeID == "default") {
			a.store.SetActiveTheme(themes.Selection{ThemeID: sc.PresetDefault})
			a.view.SyncStore()
		} else {
			a.store.SetActiveTheme(baseSelection)
			a.view.SyncStore()
		}
		a.view.Sync()
		meta, sceneDir, err := a.recordPreviewScene(sc, outDir, pxW, pxH, fps, frames, trigger, format, renderer)
		if err != nil {
			return fmt.Errorf("preview scene %q: %w", sc.ID, err)
		}
		manifest.Scenes = append(manifest.Scenes, previewManifestScene{
			ID:           meta.SceneID,
			Label:        meta.Label,
			After:        sceneDir,
			TriggerFrame: meta.TriggerFrame,
			FPS:          meta.FPS,
			ClickX:       meta.ClickX,
			ClickY:       meta.ClickY,
			ZoomROI:      meta.ZoomROI,
		})
		clickDesc := "none"
		if meta.ClickX != nil && meta.ClickY != nil {
			clickDesc = fmt.Sprintf("(%.1f, %.1f)", *meta.ClickX, *meta.ClickY)
		}
		fmt.Printf("preview [OK] %-22s | %dx%d @%.2gx | %df @ %.0ffps | trigger=F%d click=%s | %s | %dms\n",
			meta.SceneID, meta.Width, meta.Height, meta.Scale, meta.Frames, meta.FPS, meta.TriggerFrame, clickDesc, meta.Renderer, meta.ElapsedMS)
	}

	manifestPath := filepath.Join(outDir, "manifest.json")
	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(manifestPath, rawManifest, 0o644); err != nil {
		return err
	}
	return nil
}

func (a *App) waitPreviewLoaded() error {
	deadline := time.Now().Add(shotTimeout)
	for time.Now().Before(deadline) {
		a.preview.drain(a)
		if a.startErr != "" {
			return errors.New(a.startErr)
		}
		if a.store.Loaded {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return errors.New("timed out waiting for backend store to load")
}

func firstSearchAlbumHit(a *App) (client.SearchHit, bool) {
	for _, h := range a.store.Search.ShownHits() {
		if h.Type == "album" {
			return h, true
		}
	}
	return client.SearchHit{}, false
}

// firstCatalogSearchAlbumHit returns the first album search hit that is not
// backed by an active download job so catalog figures (including Released)
// are rendered rather than live download figures.
func firstCatalogSearchAlbumHit(a *App) (client.SearchHit, bool) {
	for _, h := range a.store.Search.ShownHits() {
		if h.Type != "album" {
			continue
		}
		if a.store.AlbumJob(domain.ResourceAlbum, h.ID) != "" {
			continue
		}
		return h, true
	}
	return firstSearchAlbumHit(a)
}

func firstRecentWallJob(a *App) (*store.Job, bool) {
	finished := a.store.Finished()
	if len(finished) < 2 {
		return nil, false
	}
	heroKey := finished[0].Type + "\x00" + finished[0].Name() + "\x00" + finished[0].By()
	for _, j := range finished[1:] {
		key := j.Type + "\x00" + j.Name() + "\x00" + j.By()
		if key != heroKey {
			return j, true
		}
	}
	return nil, false
}

func clickRecentWallTile(a *App, rec *ui.Recorder) (ui.Point, error) {
	j, ok := firstRecentWallJob(a)
	if !ok {
		return ui.Point{}, errors.New("queue recentWall requires at least two distinct finished jobs")
	}
	for _, rect := range rec.FindAll(j.Name()) {
		if rect.W >= 40 && rect.W <= 80 && rect.H >= 40 && rect.H <= 80 && rect.Y >= 240 && rect.Y <= 440 {
			pt := rect.Center()
			rec.ClickAt(pt)
			return pt, nil
		}
	}
	return ui.Point{}, fmt.Errorf("find recentWall cover %q", j.Name())
}

func isReleaseDateText(s string) bool {
	if len(s) != 4 && len(s) != 7 && len(s) != 10 {
		return false
	}
	for i := range len(s) {
		if i == 4 || i == 7 {
			if s[i] != '.' {
				return false
			}
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s[0] == '1' || s[0] == '2'
}

func findReleaseDateButton(rec *ui.Recorder) (string, ui.Rect, bool) {
	for _, txt := range rec.Texts() {
		if !isReleaseDateText(txt) {
			continue
		}
		if rect, ok := rec.Find(txt); ok && rect.W > 0 && rect.H > 0 {
			return txt, rect, true
		}
	}
	return "", ui.Rect{}, false
}

func firstUndownloadedAppleAlbum(a *App) (domain.AppleLibraryItem, bool) {
	for _, it := range a.store.Library.Apple.Items {
		if it.CatalogID == "" {
			continue
		}
		if a.store.AlbumJob(domain.ResourceAlbum, it.CatalogID) != "" {
			continue
		}
		if it.Resource != nil && it.Resource.State == domain.RecordComplete {
			continue
		}
		if m := a.store.Library.Mark(domain.ResourceAlbum, it.CatalogID); m != nil && m.State == domain.RecordComplete {
			continue
		}
		return it, true
	}
	return domain.AppleLibraryItem{}, false
}

// A quiet preview queue can still have a decode in flight. Hold the full-size
// demo cover until it is ready so its reveal cannot overlap the first capture.
func (a *App) waitDemoQueueHero() error {
	hero := a.store.Now()
	if hero == nil || hero.ArtworkURL == "" {
		return nil
	}
	const heroPx = 2 * 196 // queue_hero.go, non-compact cover
	_, release := a.view.Art.Hold(hero.ArtworkURL, heroPx)
	defer release()
	deadline := time.Now().Add(shotTimeout)
	for a.view.Art.Peek(hero.ArtworkURL, heroPx) == nil {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out decoding queue hero %s", hero.ID)
		}
		time.Sleep(time.Millisecond)
		a.preview.drain(a)
	}
	return nil
}

// warmPreviewData runs a layout-only Recorder pass (zero rasterization) so
// lazy artwork covers, job details, and optional catalog search results finish
// loading before deterministic 60fps capture begins.
func (a *App) warmPreviewData(scenes []previewScene, pxW, pxH int) error {
	needsSearch, needsAlbumsPage, needsAlbum, needsAppleLibrary := false, false, false, false
	for _, sc := range scenes {
		needsSearch = needsSearch || sc.NeedsSearch
		needsAlbumsPage = needsAlbumsPage || sc.NeedsAlbumsPage
		needsAlbum = needsAlbum || sc.NeedsAlbum
		needsAppleLibrary = needsAppleLibrary || sc.NeedsAppleLibrary
	}
	a.view.Go(appui.ScreenQueue)
	var detailID string
	if len(a.store.Jobs) > 0 {
		detailID = a.store.Jobs[0].ID
		a.store.OpenDetail(detailID)
	}
	searchStarted := false
	startSearch := func() {
		if searchStarted || !needsSearch {
			return
		}
		query := strings.TrimSpace(a.opts.PreviewQuery)
		if query == "" {
			query = defaultPreviewQuery
		}
		a.view.Go(appui.ScreenHome)
		a.store.SetOmniText(query)
		searchStarted = true
	}
	// When both Apple Library and Search are requested (e.g. -preview-scenes all),
	// keep ScreenLibrary mounted first so the library page loads and prefetches
	// its album before transitioning to Home for search warmup.
	if needsAppleLibrary {
		a.view.Go(appui.ScreenLibrary)
		a.view.AppleKind("albums")
	} else {
		startSearch()
	}
	rec := ui.NewRecorder(a.view.View, ui.RecorderOptions{
		Width:     pxW,
		Height:    pxH,
		Scale:     a.shotScale,
		Dark:      a.headlessDark(),
		Locale:    locales.Current(),
		FrameRate: defaultPreviewFPS,
	})
	defer rec.Close()

	maxWait := 6 * time.Second
	quietNeeded := 450 * time.Millisecond
	if a.demo != nil {
		maxWait = 1200 * time.Millisecond
		quietNeeded = 120 * time.Millisecond
	}
	start := time.Now()
	lastActivity := start
	albumOpened := false
	albumsPageRequested := false
	libAlbumRequested := false
	var elapsed time.Duration
	for time.Since(start) < maxWait {
		var ran int
		rec.Do(func() {
			ran = a.preview.drain(a)
			if needsAppleLibrary && !a.preview.hasLib {
				if it, ok := firstUndownloadedAppleAlbum(a); ok {
					if !libAlbumRequested {
						a.store.OpenAlbumFrom(client.SearchHit{
							Type: "album", ID: it.CatalogID, Name: it.Name,
							ArtistName: it.ArtistName, ArtworkURL: it.ArtworkURL, URL: it.URL,
						}, store.PageSource{Account: a.store.Library.AppleAccount})
						libAlbumRequested = true
						ran++
					} else if a.store.Search.Album.Status == store.SearchReady && a.store.Search.Album.ID == it.CatalogID {
						a.preview.libItem = it
						a.preview.libAlbum = a.store.Search.Album.Album
						a.preview.hasLib = true
						a.store.CloseAlbum()
						if needsSearch {
							startSearch()
						}
						ran++
					}
				}
			}
			if needsSearch && !searchStarted && (!needsAppleLibrary || a.preview.hasLib) {
				startSearch()
				ran++
			}
			if needsAlbumsPage && !albumsPageRequested && searchStarted {
				if hg := store.HitGroup(a.store.Search.Result, "albums"); hg != nil && len(hg.Items) > 0 {
					a.store.FocusGroup("albums")
					if hg.NextOffset > 0 {
						a.store.MoreSearch("albums")
					}
					a.view.Sync()
					albumsPageRequested = true
					ran++
				}
			}
			if needsAlbum && !albumOpened && searchStarted && (!needsAppleLibrary || a.preview.hasLib) {
				if hit, ok := firstCatalogSearchAlbumHit(a); ok {
					a.view.OpenAlbum(hit)
					albumOpened = true
					ran++
				}
			}
		})
		rec.Frame(elapsed, nil)
		elapsed += time.Second / 60
		if ran > 0 {
			lastActivity = time.Now()
		}
		ready := true
		if detailID != "" {
			if j := a.store.Detail(); j != nil && j.Items == nil {
				ready = false
			}
		}
		if needsAppleLibrary && !a.preview.hasLib {
			ready = false
		}
		if needsSearch {
			if _, ok := firstSearchAlbumHit(a); !ok {
				ready = false
			}
		}
		if needsAlbumsPage {
			hg := store.HitGroup(a.store.Search.Result, "albums")
			if !albumsPageRequested || hg == nil || a.store.Search.More["albums"] == store.PageLoading {
				ready = false
			}
		}
		if needsAlbum {
			if !albumOpened || a.store.Search.Album.Status != store.SearchReady {
				ready = false
			}
		}
		if ready && time.Since(lastActivity) >= quietNeeded {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	rec.Do(func() {
		a.preview.drain(a)
		a.store.CloseDetail()
		a.store.CloseAlbum()
		prevMotion := a.view.PageMotion
		a.view.PageMotion = false
		a.view.Go(appui.ScreenQueue)
		a.view.Sync()
		a.view.PageMotion = prevMotion
	})
	// Settle Queue screen state and cover holds after warmup navigation.
	for range 4 {
		rec.Frame(elapsed, nil)
		elapsed += time.Second / 60
	}
	return nil
}

func (a *App) recordPreviewScene(
	sc previewScene,
	outDir string,
	pxW, pxH int,
	fps float64,
	frames, trigger int,
	format string,
	renderer render.Renderer,
) (previewSceneMeta, string, error) {
	sceneDir := filepath.Join(outDir, sc.ID)
	if err := os.RemoveAll(sceneDir); err != nil {
		return previewSceneMeta{}, "", err
	}
	if err := os.MkdirAll(sceneDir, 0o755); err != nil {
		return previewSceneMeta{}, "", err
	}

	a.preview.drain(a)
	if sc.Init != nil {
		if err := sc.Init(a); err != nil {
			return previewSceneMeta{}, "", err
		}
	}
	a.view.Sync()

	warmup := max(sc.WarmupFrames, 0)
	totalFrames := warmup + frames
	targetTrigger := warmup + trigger
	startDark := a.headlessDark()

	var (
		triggerRes   previewTriggerResult
		rendererName string
	)

	comp := render.Composition{
		Width:  pxW,
		Height: pxH,
		Scale:  a.shotScale,
		FPS:    fps,
		Frames: totalFrames,
		Dark:   startDark,
		Locale: locales.Current(),
		View: func(_ render.Frame) {
			a.view.View()
		},
		BeforeFrame: func(frame int, rec *ui.Recorder) error {
			// Drain async store/artwork callbacks during warmup only so live
			// background SSE ticks (e.g. active download progress) never leak
			// spurious pre-trigger motion into deterministic 60fps capture.
			if frame < warmup {
				rec.Do(func() {
					a.preview.drain(a)
				})
				if sc.WarmupStep != nil {
					if err := sc.WarmupStep(a, frame, rec); err != nil {
						return err
					}
				}
			}
			if frame == targetTrigger && sc.Trigger != nil {
				res, err := sc.Trigger(a, rec)
				if err != nil {
					return err
				}
				triggerRes = res
			}
			return nil
		},
	}

	opts := render.Options{
		From:     warmup,
		To:       totalFrames,
		Renderer: renderer,
		Workers:  1,
		Quality:  90,
		Progress: func(p render.Progress) {
			if rendererName == "" {
				rendererName = p.Renderer
			}
		},
	}

	pattern := filepath.Join(sceneDir, "frame_%04d."+format)
	t0 := time.Now()
	if err := render.Images(context.Background(), comp, pattern, opts); err != nil {
		return previewSceneMeta{}, "", err
	}
	elapsed := time.Since(t0)

	// Normalize frame numbers so the directory always starts at frame_0000.<ext>
	// matching trigger_frame directly for motion-player and motion-lint.
	if warmup > 0 {
		for i := range frames {
			src := filepath.Join(sceneDir, fmt.Sprintf("frame_%04d.%s", warmup+i, format))
			dst := filepath.Join(sceneDir, fmt.Sprintf("frame_%04d.%s", i, format))
			if err := os.Rename(src, dst); err != nil {
				return previewSceneMeta{}, "", fmt.Errorf("normalize frame %d: %w", i, err)
			}
		}
	}

	themeName := "light"
	if startDark {
		themeName = "dark"
	}
	meta := previewSceneMeta{
		SceneID:      sc.ID,
		Label:        sc.Label,
		FPS:          fps,
		Frames:       frames,
		TriggerFrame: trigger,
		Width:        pxW,
		Height:       pxH,
		Scale:        a.shotScale,
		Theme:        themeName,
		ThemePreset:  a.opts.PreviewThemePreset,
		Renderer:     rendererName,
		ElapsedMS:    elapsed.Milliseconds(),
	}
	if triggerRes.HasClick {
		cx := math.Round(float64(triggerRes.Click.X)*float64(a.shotScale)*10) / 10
		cy := math.Round(float64(triggerRes.Click.Y)*float64(a.shotScale)*10) / 10
		meta.ClickX = &cx
		meta.ClickY = &cy
	}
	if triggerRes.ZoomDIP != nil {
		zx := max(0, int(math.Round(float64(triggerRes.ZoomDIP.X)*float64(a.shotScale))))
		zy := max(0, int(math.Round(float64(triggerRes.ZoomDIP.Y)*float64(a.shotScale))))
		zw := min(pxW-zx, max(1, int(math.Round(float64(triggerRes.ZoomDIP.W)*float64(a.shotScale)))))
		zh := min(pxH-zy, max(1, int(math.Round(float64(triggerRes.ZoomDIP.H)*float64(a.shotScale)))))
		meta.ZoomROI = fmt.Sprintf("%d,%d,%d,%d", zx, zy, zw, zh)
	}
	for _, r := range triggerRes.StatDIPs {
		sx := max(0, int(math.Round(float64(r.X)*float64(a.shotScale))))
		sy := max(0, int(math.Round(float64(r.Y)*float64(a.shotScale))))
		sw := min(pxW-sx, max(1, int(math.Round(float64(r.W)*float64(a.shotScale)))))
		sh := min(pxH-sy, max(1, int(math.Round(float64(r.H)*float64(a.shotScale)))))
		meta.StatROIs = append(meta.StatROIs, fmt.Sprintf("%d,%d,%d,%d", sx, sy, sw, sh))
	}

	rawMeta, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return previewSceneMeta{}, "", err
	}
	if err := os.WriteFile(filepath.Join(sceneDir, "meta.json"), rawMeta, 0o644); err != nil {
		return previewSceneMeta{}, "", err
	}
	return meta, sceneDir, nil
}
