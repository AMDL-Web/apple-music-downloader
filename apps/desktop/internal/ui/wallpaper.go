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
	"github.com/egoist/mygo/ui/shader"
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

var (
	// wallpaperCrossfade blends smoothly between consecutive Album Glass covers
	// (or custom wallpapers) inside one shared blur pass (zero double-blur cost).
	wallpaperCrossfade = ui.Animation{Duration: 460 * time.Millisecond, Ease: ui.EaseInOut}
	// wallpaperReveal gently fades in the first wallpaper bitmap after async decode.
	wallpaperReveal = ui.Animation{Duration: 260 * time.Millisecond, Ease: ui.EaseOut}

	// wallpaperVeilShader blurs the wallpaper backdrop and mixes the dim veil in
	// a single full-float32 pass with triangular Interleaved Gradient Noise
	// dithering, eliminating 8-bit Mach banding on large blurred dark gradients.
	wallpaperVeilShader = shader.MustCompile(`package main

var Veil vec4

func Fragment(dst vec4, pos vec2) vec4 {
	bg := backdropSample(pos)
	c := mix(bg.rgb, Veil.rgb, Veil.a)
	n1 := fract(52.982919 * fract(dot(dst.xy, vec2(0.06711056, 0.00583715))))
	n2 := fract(52.982919 * fract(dot(dst.xy + vec2(5.588238, 13.17392), vec2(0.06711056, 0.00583715))))
	d := (n1 - n2) / 255.0
	return vec4(clamp(c + vec3(d), vec3(0), vec3(1)), 1)
}
`)
	wallpaperVeilUniform = wallpaperVeilShader.Uniform("Veil")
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
		type wallID struct {
			mode string
			key  string
		}
		type wallTarget struct {
			mode string
			url  string
			key  string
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
				u := a.wallpaperURLFor(th)
				return wallTarget{mode: mode, url: u, key: u}
			case "album":
				u := a.currentWallpaperCoverTpl()
				k := u
				if norm, _ := artKey(u, 600); norm != "" {
					k = norm
				}
				return wallTarget{mode: mode, url: u, key: k}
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

		// Keep retained prev/curr ui.Images inside one shared blur layer so cover
		// switches crossfade smoothly without double-blurring or blank flashes,
		// while same-cover resolution upgrades (peekArt -> 600px) swap in place.
		var (
			heldRel     func()
			prevHeldRel func()
			heldSig     *ui.Signal[ui.ImageSource]
			currID      wallID
			prevID      wallID
			lastTarget  wallTarget
		)
		heldSigRef := ui.NewSignal[*ui.Signal[ui.ImageSource]](nil)
		currImgSig := ui.NewSignal[ui.ImageSource](nil)
		prevImgSig := ui.NewSignal[ui.ImageSource](nil)
		fadeAnim := ui.NewAnimated(1, wallpaperCrossfade)

		releasePrevHold := func() {
			if prevHeldRel != nil {
				prevHeldRel()
				prevHeldRel = nil
			}
		}
		releaseActiveHold := func(keepForCrossfade bool) {
			if heldRel != nil {
				if keepForCrossfade {
					releasePrevHold()
					prevHeldRel = heldRel
				} else {
					heldRel()
				}
				heldRel = nil
			}
			heldSig = nil
			heldSigRef.Set(nil)
		}
		ui.OnCleanup(func() {
			releaseActiveHold(false)
			releasePrevHold()
		})

		presentImage := func(id wallID, img ui.ImageSource, initial bool) {
			if img == nil {
				return
			}
			if id == currID {
				if currImgSig.Peek() != img {
					currImgSig.Set(img)
				}
				return
			}
			oldImg := currImgSig.Peek()
			oldID := currID
			instant := !a.PageMotion || ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
			if initial || oldImg == nil {
				currID = id
				currImgSig.Set(img)
				prevID = wallID{}
				prevImgSig.Set(nil)
				releasePrevHold()
				if initial || instant {
					fadeAnim.Jump(1)
				} else {
					fadeAnim.Jump(0)
					fadeAnim.Animate(1, a.tune.slowed(wallpaperReveal))
				}
				return
			}
			if instant {
				currID = id
				currImgSig.Set(img)
				prevID = wallID{}
				prevImgSig.Set(nil)
				releasePrevHold()
				fadeAnim.Jump(1)
				return
			}
			p := fadeAnim.Peek()
			if prevImgSig.Peek() != nil && id == prevID && p > 0 && p < 1 {
				// Pixel-continuous reversal back to the outgoing cover mid-fade.
				prevID = oldID
				prevImgSig.Set(oldImg)
				currID = id
				currImgSig.Set(img)
				fadeAnim.Jump(1 - p)
				fadeAnim.Animate(1, a.tune.slowed(wallpaperCrossfade))
				return
			}
			if prevImgSig.Peek() == nil || p >= 0.5 {
				prevID = oldID
				prevImgSig.Set(oldImg)
			}
			currID = id
			currImgSig.Set(img)
			fadeAnim.Jump(0)
			fadeAnim.Animate(1, a.tune.slowed(wallpaperCrossfade))
		}

		ui.Watch(fadeAnim.Settled, func(settled, _ bool) {
			if settled && fadeAnim.Peek() >= 0.999 {
				releasePrevHold()
				if prevImgSig.Peek() != nil {
					prevID = wallID{}
					prevImgSig.Set(nil)
				}
			}
		})

		syncTarget := func(t wallTarget, force, initial bool) {
			if !force && t == lastTarget && (t.mode != "album" || heldSig != nil || t.url == "") {
				return
			}
			lastTarget = t
			id := wallID{mode: t.mode, key: t.key}
			switch t.mode {
			case "image":
				releaseActiveHold(true)
				if t.url == "" {
					releasePrevHold()
					currID, prevID = wallID{}, wallID{}
					currImgSig.Set(nil)
					prevImgSig.Set(nil)
					fadeAnim.Jump(1)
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
								presentImage(wallID{mode: cur.mode, key: cur.key}, ready, false)
							}
						}
						bumpSignal(a.sig.revWallpaper)
					})
				})
				if bmp != nil {
					presentImage(id, bmp, initial)
				}
			case "album":
				if t.url == "" {
					releaseActiveHold(false)
					return
				}
				releaseActiveHold(true)
				sig, rel := a.holdArt(t.url, 600)
				heldSig, heldRel = sig, rel
				heldSigRef.Set(sig)
				if sig != nil {
					if src := sig.Peek(); src != nil {
						presentImage(id, src, initial)
						return
					}
				}
				// Prefer any already-decoded size of this cover on frame 0 so
				// Queue/Album transitions start crossfading immediately while 600px loads.
				for _, px := range []int{600, 480, heroCover * 2, 300, 160, 88} {
					if src := a.peekArt(t.url, px); src != nil {
						presentImage(id, src, initial)
						break
					}
				}
			default:
				releaseActiveHold(false)
				releasePrevHold()
				currID, prevID = wallID{}, wallID{}
				currImgSig.Set(nil)
				prevImgSig.Set(nil)
				fadeAnim.Jump(1)
			}
		}

		syncTarget(ui.Untrack(targetMemo.Get), true, true)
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
			syncTarget(next.t, next.rev != prev.rev && next.t.mode == "image", false)
		})

		ui.Watch(func() ui.ImageSource {
			hs := heldSigRef.Get()
			if hs == nil {
				return nil
			}
			return hs.Get()
		}, func(src, _ ui.ImageSource) {
			if src != nil && lastTarget.mode == "album" {
				presentImage(wallID{mode: lastTarget.mode, key: lastTarget.key}, src, false)
			}
		})

		veilValues := wallpaperVeilShader.NewValues()
		ui.Box().Key("wallpaper-layer").Style(
			style.Position(style.Absolute),
			style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
			style.Overflow(style.Clip),
			style.Background(adaptiveInk.Ground),
		).PassThrough(true).Children(func() {
			// Crossfade prev (1.0) + curr (fadeAnim) directly into the backdrop,
			// then let wallpaper-veil blur + dim + dither in one float32 pass
			// (BackdropBlur clamps cleanly at edges with zero dark edge bleed).
			ui.Image(prevImgSig).Fit(ui.Cover).Key("wallpaper-prev").Style(
				style.Position(style.Absolute),
				style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
			)
			ui.Image(currImgSig).Fit(ui.Cover).Key("wallpaper-curr").Style(
				style.Position(style.Absolute),
				style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
				ui.LiveOpacity(fadeAnim),
			)
			// Ground scrim veil ensures WCAG legibility over bright or busy
			// wallpapers and eliminates 8-bit banding when blur > 0.
			veilEl := ui.Box().Key("wallpaper-veil").Style(
				style.Position(style.Absolute),
				style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
			)
			ui.Effect(func() {
				_ = blurMemo.Get()
				_ = veilMemo.Get()
				veilEl.Repaint()
			})
			veilEl.Draw(func(p *ui.Painter, r ui.Rect) {
				blur := blurMemo.Peek()
				veil := veilMemo.Peek()
				if blur <= 0 {
					if veil.A > 0 {
						p.Fill(r, veil, 0)
					}
					return
				}
				veilValues.Color(wallpaperVeilUniform, veil)
				wallpaperVeilShader.Draw(p, r, shader.Options{
					Values:       veilValues,
					BackdropBlur: blur,
				})
			})
		})
	})
}
