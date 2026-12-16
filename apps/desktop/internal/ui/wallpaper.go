package ui

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/themes"
)

const (
	wallpaperMaxSide   = 2560
	wallpaperMaxBytes  = themes.MaxAssetBytes
	wallpaperCacheKeep = 4
)

type wallpaperEntry struct {
	bmp    *ui.Bitmap
	err    string
	loaded bool
}

// wallpaperCache asynchronously fetches, decodes, and caches custom background
// image bitmaps (both backend /api/v1/themes/assets/* and direct http(s) URLs).
type wallpaperCache struct {
	mu       sync.Mutex
	entries  map[string]*wallpaperEntry
	order    []string
	inflight map[string]bool
	client   *http.Client
}

func newWallpaperCache() *wallpaperCache {
	return &wallpaperCache{
		entries:  map[string]*wallpaperEntry{},
		inflight: map[string]bool{},
		client:   &http.Client{Timeout: 20 * time.Second},
	}
}

func (wc *wallpaperCache) get(url string, fetchFn func(context.Context, string) ([]byte, error), onReady func()) (*ui.Bitmap, string) {
	url = strings.TrimSpace(url)
	if url == "" {
		return nil, ""
	}
	wc.mu.Lock()
	if ent, ok := wc.entries[url]; ok {
		wc.mu.Unlock()
		return ent.bmp, ent.err
	}
	if wc.inflight[url] {
		wc.mu.Unlock()
		return nil, ""
	}
	wc.inflight[url] = true
	wc.mu.Unlock()

	go func() {
		bmp, errMsg := wc.fetch(url, fetchFn)
		wc.mu.Lock()
		delete(wc.inflight, url)
		wc.putLocked(url, &wallpaperEntry{bmp: bmp, err: errMsg, loaded: true})
		wc.mu.Unlock()
		if onReady != nil {
			onReady()
		}
	}()
	return nil, ""
}

func (wc *wallpaperCache) putBytes(key string, raw []byte) (*ui.Bitmap, error) {
	bmp, err := decodeWallpaperBitmap(raw)
	if err != nil {
		return nil, err
	}
	wc.mu.Lock()
	wc.putLocked(key, &wallpaperEntry{bmp: bmp, loaded: true})
	wc.mu.Unlock()
	return bmp, nil
}

func (wc *wallpaperCache) putLocked(key string, ent *wallpaperEntry) {
	if _, exists := wc.entries[key]; !exists {
		wc.order = append(wc.order, key)
	}
	wc.entries[key] = ent
	for len(wc.order) > wallpaperCacheKeep {
		old := wc.order[0]
		wc.order = wc.order[1:]
		delete(wc.entries, old)
	}
}

func (wc *wallpaperCache) fetch(url string, fetchFn func(context.Context, string) ([]byte, error)) (*ui.Bitmap, string) {
	if fetchFn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		raw, err := fetchFn(ctx, url)
		cancel()
		if err != nil {
			return nil, err.Error()
		}
		bmp, err := decodeWallpaperBitmap(raw)
		if err != nil {
			return nil, err.Error()
		}
		return bmp, ""
	}
	resp, err := wc.client.Get(url)
	if err != nil {
		return nil, err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.Status
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, wallpaperMaxBytes+1))
	if err != nil {
		return nil, err.Error()
	}
	if len(raw) > wallpaperMaxBytes {
		return nil, "image exceeds 12 MiB limit"
	}
	bmp, err := decodeWallpaperBitmap(raw)
	if err != nil {
		return nil, err.Error()
	}
	return bmp, ""
}

func decodeWallpaperBitmap(raw []byte) (*ui.Bitmap, error) {
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > wallpaperMaxSide || h > wallpaperMaxSide {
		if w >= h {
			h = max(1, h*wallpaperMaxSide/w)
			w = wallpaperMaxSide
		} else {
			w = max(1, w*wallpaperMaxSide/h)
			h = wallpaperMaxSide
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.BiLinear.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
		img = dst
	}
	return ui.NewBitmap(img), nil
}

// wallpaperURLFor resolves the image URL for th's custom image wallpaper.
func (a *App) wallpaperURLFor(th *themes.Theme) string {
	if th == nil || th.Background == nil || th.Background.Mode != "image" {
		return ""
	}
	if id := strings.TrimSpace(th.Background.AssetID); id != "" {
		if a.Store != nil {
			return a.Store.ThemeAssetURL(id)
		}
		return themes.AssetURL(id)
	}
	return strings.TrimSpace(th.Background.ImageURL)
}

// currentWallpaperCoverTpl picks the best album cover template for "album" wallpaper mode.
func (a *App) currentWallpaperCoverTpl() string {
	if a.Store == nil {
		return ""
	}
	switch a.sig.screen.Get() {
	case ScreenAlbum:
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobStatus.Get()
		if a.Store.Search.Album.Album.ArtworkURL != "" {
			return a.Store.Search.Album.Album.ArtworkURL
		}
		if j := a.Store.Detail(); j != nil && j.ArtworkURL != "" {
			return j.ArtworkURL
		}
	case ScreenQueue:
		_ = a.sig.revJobStatus.Get()
		if j := a.heroJob(); j != nil && j.ArtworkURL != "" {
			return j.ArtworkURL
		}
	case ScreenHome:
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revOmni.Get()
		_ = a.sig.revJobStatus.Get()
		if a.Store.Search.Artist.ID != "" {
			if a.Store.Search.Artist.Artist.ArtworkURL != "" {
				return a.Store.Search.Artist.Artist.ArtworkURL
			}
			for _, h := range a.Store.Search.Artist.Albums.Items {
				if h.ArtworkURL != "" {
					return h.ArtworkURL
				}
			}
		}
		for _, l := range a.Store.Omni.Links {
			if l.State == store.LinkReady && l.Lookup.ArtworkURL != "" {
				return l.Lookup.ArtworkURL
			}
		}
		for _, h := range a.Store.Search.ShownHits() {
			if h.ArtworkURL != "" {
				return h.ArtworkURL
			}
		}
		if j := a.heroJob(); j != nil && j.ArtworkURL != "" {
			return j.ArtworkURL
		}
	default:
		_ = a.sig.revJobStatus.Get()
		if j := a.heroJob(); j != nil && j.ArtworkURL != "" {
			return j.ArtworkURL
		}
		for _, j := range a.Store.Jobs {
			if j != nil && j.ArtworkURL != "" {
				return j.ArtworkURL
			}
		}
	}
	return ""
}

// wallpaperLayer paints the optional full-window custom wallpaper (or album
// artwork backdrop) with GPU blur and ground tint veil beneath sidebar + main.
func (a *App) wallpaperLayer() {
	c := ui.Current()
	if a.wallpapers == nil {
		a.wallpapers = newWallpaperCache()
	}
	hasWallpaper := ui.NewMemo(func() bool {
		_ = a.sig.revThemes.Get()
		_ = a.sig.revThemeDraft.Get()
		return ThemeHasWallpaper(a.activeThemeDef())
	})

	ui.Show(hasWallpaper.Get, func() {
		type wallTarget struct {
			mode string
			url  string
		}
		targetMemo := ui.NewMemo(func() wallTarget {
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			th := a.activeThemeDef()
			if !ThemeHasWallpaper(th) {
				return wallTarget{}
			}
			mode := th.Background.Mode
			switch mode {
			case "image":
				return wallTarget{mode: mode, url: a.wallpaperURLFor(th)}
			case "album":
				return wallTarget{mode: mode, url: a.currentWallpaperCoverTpl()}
			default:
				return wallTarget{}
			}
		})
		blurMemo := ui.NewMemo(func() float32 {
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			return ThemeBackgroundBlur(a.activeThemeDef())
		})
		veilMemo := ui.NewMemo(func() style.Color {
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			th := a.activeThemeDef()
			dark := a.isDark(c)
			rk := a.rawTokens(c)
			return rk.Ground.Alpha(ThemeBackgroundDim(th, dark))
		})

		// Keep ONE retained ui.Image and update its ImageSource reactively so
		// slider drags, album transitions, and async artwork decodes never
		// unmount the wallpaper or flash blank ground.
		var (
			heldRel    func()
			heldSig    *ui.Signal[ui.ImageSource]
			lastImg    ui.ImageSource
			lastTarget wallTarget
		)
		heldSigRef := ui.NewSignal[*ui.Signal[ui.ImageSource]](nil)
		imageSig := ui.NewSignal[ui.ImageSource](nil)

		releaseHold := func() {
			if heldRel != nil {
				heldRel()
				heldRel = nil
			}
			heldSig = nil
			heldSigRef.Set(nil)
		}
		ui.OnCleanup(releaseHold)

		syncTarget := func(t wallTarget, force bool) {
			if !force && t == lastTarget && (t.mode != "album" || heldSig != nil || t.url == "") {
				return
			}
			lastTarget = t
			switch t.mode {
			case "image":
				releaseHold()
				if t.url == "" {
					lastImg = nil
					imageSig.Set(nil)
					return
				}
				var fetchFn func(context.Context, string) ([]byte, error)
				if a.Store != nil && a.Store.Client() != nil && strings.HasPrefix(t.url, a.Store.Client().Base()) {
					cl := a.Store.Client()
					fetchFn = cl.FetchThemeAssetBytes
				}
				u := t.url
				bmp, _ := a.wallpapers.get(u, fetchFn, func() {
					c.Post(func() {
						cur := ui.Untrack(targetMemo.Get)
						if cur.mode == "image" && cur.url == u {
							if ready, _ := a.wallpapers.get(u, nil, nil); ready != nil {
								lastImg = ready
								imageSig.Set(ready)
							}
						}
						bumpSignal(a.sig.revWallpaper)
					})
				})
				if bmp != nil {
					lastImg = bmp
					imageSig.Set(bmp)
				}
			case "album":
				releaseHold()
				if t.url == "" {
					return
				}
				// Prefer any already-decoded size of this cover on frame 0 so
				// Queue/Album transitions show artwork immediately while 600px loads.
				for _, px := range []int{600, 480, heroCover * 2, 300, 160, 88} {
					if src := a.peekArt(t.url, px); src != nil {
						lastImg = src
						imageSig.Set(src)
						break
					}
				}
				sig, rel := a.holdArt(t.url, 600)
				heldSig, heldRel = sig, rel
				heldSigRef.Set(sig)
				if sig != nil {
					if src := sig.Peek(); src != nil {
						lastImg = src
						imageSig.Set(src)
					}
				}
			default:
				releaseHold()
				lastImg = nil
				imageSig.Set(nil)
			}
		}

		syncTarget(ui.Untrack(targetMemo.Get), true)
		ui.Watch(func() struct {
			t   wallTarget
			rev uint64
		} {
			return struct {
				t   wallTarget
				rev uint64
			}{t: targetMemo.Get(), rev: a.sig.revWallpaper.Get()}
		}, func(next, prev struct {
			t   wallTarget
			rev uint64
		}) {
			syncTarget(next.t, next.rev != prev.rev && next.t.mode == "image")
		})

		resolvedSource := func() ui.ImageSource {
			if hs := heldSigRef.Get(); hs != nil {
				if src := hs.Get(); src != nil {
					lastImg = src
					return src
				}
			}
			if src := imageSig.Get(); src != nil {
				return src
			}
			return lastImg
		}

		ui.Box().Key("wallpaper-layer").Style(
			style.Position(style.Absolute),
			style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
			style.Overflow(style.Clip),
			style.Background(adaptiveInk.Ground),
		).PassThrough(true).Children(func() {
			// Slight overscan (negative inset by blur) avoids dark edge bleed from Gaussian blur.
			ui.Image(resolvedSource).Fit(ui.Cover).Style(
				style.Position(style.Absolute),
				style.Top(func() style.Length { return style.Px(-blurMemo.Get() * 1.2) }),
				style.Left(func() style.Length { return style.Px(-blurMemo.Get() * 1.2) }),
				style.Right(func() style.Length { return style.Px(-blurMemo.Get() * 1.2) }),
				style.Bottom(func() style.Length { return style.Px(-blurMemo.Get() * 1.2) }),
				style.Blur(blurMemo.Get),
			)
			// Ground scrim veil ensures WCAG legibility over bright or busy wallpapers.
			ui.Box().Key("wallpaper-veil").Style(
				style.Position(style.Absolute),
				style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
				style.Background(veilMemo.Get),
			)
		})
	})
}
