package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/themes"
)

const (
	wallpaperMaxSide   = 2560
	wallpaperMaxBytes  = themes.MaxAssetBytes
	wallpaperCacheKeep = 16
	wallpaperFullKeep  = 2
	wallpaperSmallSide = 256
)

var (
	// wallpaperCrossfade blends smoothly between consecutive Album Glass covers
	// (or custom wallpapers) in full float32.
	wallpaperCrossfade = ui.Animation{Duration: 460 * time.Millisecond, Ease: ui.EaseInOut}
	// wallpaperReveal gently fades in the first wallpaper bitmap after async decode.
	wallpaperReveal = ui.Animation{Duration: 260 * time.Millisecond, Ease: ui.EaseOut}

	// wallpaperBlur16Shader reconstructs 16-bit-per-channel (65,536-level)
	// Gaussian-blurred RGB packed across hi/lo byte textures, performs bilinear
	// filtering (in full float32 via MyGo's software/shader exact bilinear
	// expansion, which is affine-linear across hi and lo), weighted prev/curr/
	// ground blending, and dim veil blending in float32, then applies half-level
	// Interleaved Gradient Noise dithering anchored to physical pixels. This
	// avoids rounding the intermediate blur to 8 bits.
	wallpaperBlur16Shader = widgets.MustPrepareShader(`package main

var Veil vec4
var PrevWeight float
var CurrWeight float
var PrevMap vec4
var CurrMap vec4

func Fragment(dst vec4, pos vec2) vec4 {
	col := Veil.rgb * max(0.0, 1.0 - PrevWeight - CurrWeight)
	if PrevWeight > 0.0005 {
		up := pos*PrevMap.xy + PrevMap.zw
		prev := (image0Sample(up).rgb*256.0 + image1Sample(up).rgb) / 257.0
		col += prev * PrevWeight
	}
	if CurrWeight > 0.0005 {
		uc := pos*CurrMap.xy + CurrMap.zw
		curr := (image2Sample(uc).rgb*256.0 + image3Sample(uc).rgb) / 257.0
		col += curr * CurrWeight
	}
	col = mix(col, Veil.rgb, Veil.a)
	n := (fract(52.982919*fract(dot(dst.xy, vec2(0.06711056, 0.00583715)))) - 0.5) / 255.0
	return vec4(clamp(col+vec3(n), vec3(0), vec3(1)), 1)
}
`)
	wallpaperBlur16Veil       = wallpaperBlur16Shader.Uniform("Veil")
	wallpaperBlur16PrevWeight = wallpaperBlur16Shader.Uniform("PrevWeight")
	wallpaperBlur16CurrWeight = wallpaperBlur16Shader.Uniform("CurrWeight")
	wallpaperBlur16PrevMap    = wallpaperBlur16Shader.Uniform("PrevMap")
	wallpaperBlur16CurrMap    = wallpaperBlur16Shader.Uniform("CurrMap")

	// Sharp images keep their native cover fit and alpha handling. Blend
	// their dim veil in float too, before glass samples the background.
	wallpaperDim = widgets.MustCompileBackdrop(`package main

var Veil vec4

func Fragment(dst vec4, pos vec2) vec4 {
	bg := backdropAt(pos)
	if bg.a < 1 {
		return vec4(Veil.rgb * Veil.a, Veil.a)
	}
	return finishBackdrop(vec4(mix(bg.rgb, Veil.rgb, Veil.a), 1), dst.xy)
}
`)
	wallpaperDimVeil = wallpaperDim.Uniform("Veil")
)

type blur16Pair struct {
	hi *ui.Bitmap
	lo *ui.Bitmap
}

type wallpaperEntry struct {
	key                string
	bmp                *ui.Bitmap
	small              []float32 // sw * sh * 3 RGB in [0, 1]
	sw, sh             int
	avgColor           style.Color
	topAvgColor        style.Color // mean tone of the top ~19% strip behind window controls
	brightColor        style.Color // ~90th percentile bright tone (worst-case for dark theme text)
	darkColor          style.Color // ~10th percentile dark tone (worst-case for light theme text)
	sidebarBrightColor style.Color // ~95th percentile bright tone within the left sidebar strip
	sidebarDarkColor   style.Color // ~5th percentile dark tone within the left sidebar strip
	hasStats           bool
	raw                []byte // unused/nil; full-res decode re-fetches on demand instead of pinning raw bytes in RAM
	rawDigest          [sha256.Size]byte
	hasDigest          bool
	fetchURL           string
	fetchFn            func(context.Context, string) ([]byte, error)
	fullInflight       bool
	fullSubs           []func()
	fullErr            string
	fullErrGen         uint64
	blurred            map[int]*blur16Pair // keyed by int(math.Round(blur * 2))
	blurKeys           []int
	blurGen            uint64
	blurReady          func() // latest UI invalidation while one radius is being built
	err                string
	loaded             bool
}

func populateWallpaperStats(ent *wallpaperEntry) {
	if ent == nil || len(ent.small) < 3 {
		return
	}
	w, h := ent.sw, ent.sh
	if w <= 0 || h <= 0 || w*h*3 > len(ent.small) {
		w = len(ent.small) / 3
		h = 1
	}
	// 2D stratified grid-center sampling (up to 32x16 = 512 cells) avoids
	// periodic column aliasing that 1D fixed-step striding hits on power-of-two
	// widths while staying sub-millisecond.
	cols := min(w, 32)
	rows := min(h, 16)
	topRows := max(1, (rows+4)/5)
	// Cover the left ~25% strip behind the desktop sidebar (adjusted for
	// horizontal center-cropping on panoramic w > 2*h images under Cover fit)
	// using 97th/3rd percentiles so localized bright/dark patches behind even a
	// couple of navigation rows cannot slip past whole-image 90th/10th percentiles.
	sideStart := 0
	if w > h*2 {
		// On a 16:10 viewport, Cover fit crops (w - 1.6*h)/2 from each side.
		leftFrac := (float64(w) - 1.6*float64(h)) / (2 * float64(w))
		sideStart = max(0, min(cols-1, int(leftFrac*float64(cols))))
	}
	sideSpan := max(1, (cols+3)/4)
	sideEnd := min(cols, sideStart+sideSpan)
	type sample struct {
		lum     float64
		r, g, b float32
	}
	samples := make([]sample, 0, cols*rows)
	sideSamples := make([]sample, 0, (sideEnd-sideStart)*rows)
	var sumR, sumG, sumB float64
	var topR, topG, topB float64
	var topCnt float64
	for gy := range rows {
		y := (gy*2 + 1) * h / (2 * rows)
		if y >= h {
			y = h - 1
		}
		rowOff := y * w
		for gx := range cols {
			x := (gx*2 + 1) * w / (2 * cols)
			if x >= w {
				x = w - 1
			}
			o := (rowOff + x) * 3
			r, g, b := ent.small[o], ent.small[o+1], ent.small[o+2]
			sumR += float64(r)
			sumG += float64(g)
			sumB += float64(b)
			if gy < topRows {
				topR += float64(r)
				topG += float64(g)
				topB += float64(b)
				topCnt++
			}
			c := style.RGB(uint8(r*255+0.5), uint8(g*255+0.5), uint8(b*255+0.5))
			sm := sample{lum: luminance(c), r: r, g: g, b: b}
			samples = append(samples, sm)
			if gx >= sideStart && gx < sideEnd {
				sideSamples = append(sideSamples, sm)
			}
		}
	}
	if len(samples) == 0 {
		return
	}
	sortSamples := func(s []sample) {
		for i := 1; i < len(s); i++ {
			cur := s[i]
			j := i - 1
			for j >= 0 && s[j].lum > cur.lum {
				s[j+1] = s[j]
				j--
			}
			s[j+1] = cur
		}
	}
	sortSamples(samples)
	sortSamples(sideSamples)
	toColor := func(r, g, b float64) style.Color {
		clamp := func(v float64) uint8 { return uint8(math.Round(max(0, min(1, v)) * 255)) }
		return style.RGB(clamp(r), clamp(g), clamp(b))
	}
	cnt := float64(len(samples))
	ent.avgColor = toColor(sumR/cnt, sumG/cnt, sumB/cnt)
	if topCnt > 0 {
		ent.topAvgColor = toColor(topR/topCnt, topG/topCnt, topB/topCnt)
	} else {
		ent.topAvgColor = ent.avgColor
	}
	lo := samples[len(samples)/10]
	hi := samples[(len(samples)*9)/10]
	ent.darkColor = toColor(float64(lo.r), float64(lo.g), float64(lo.b))
	ent.brightColor = toColor(float64(hi.r), float64(hi.g), float64(hi.b))
	if len(sideSamples) > 0 {
		tail := len(sideSamples) / 33 // ~3rd / 97th percentile
		sLo := sideSamples[tail]
		sHi := sideSamples[len(sideSamples)-1-tail]
		ent.sidebarDarkColor = toColor(float64(sLo.r), float64(sLo.g), float64(sLo.b))
		ent.sidebarBrightColor = toColor(float64(sHi.r), float64(sHi.g), float64(sHi.b))
	} else {
		ent.sidebarDarkColor = ent.darkColor
		ent.sidebarBrightColor = ent.brightColor
	}
	ent.hasStats = true
}

// opaqueColor returns c with A=255 (unlike style.Color.Alpha(1), which scales
// existing alpha and leaves translucent colors translucent).
func opaqueColor(c style.Color) style.Color {
	c.A = 255
	return c
}

// compositeOver blends an alpha-bearing overlay color over opaque bg.
func compositeOver(bg, overlay style.Color) style.Color {
	bg = opaqueColor(bg)
	if overlay.A == 0 {
		return bg
	}
	if overlay.A == 255 {
		return overlay
	}
	return bg.Mix(opaqueColor(overlay), float32(overlay.A)/255)
}

// contrastChecksPass reports whether every (fg, overlay) pair that already
// meets minRatio on refBg also meets minRatio on candidateBg.
func contrastChecksPass(candidateBg, refBg style.Color, minRatio float64, pairs [][2]style.Color) bool {
	for _, p := range pairs {
		fg, overlay := p[0], p[1]
		if fg.A == 0 {
			continue
		}
		if Contrast(opaqueColor(fg), compositeOver(refBg, overlay)) < minRatio {
			continue
		}
		if Contrast(opaqueColor(fg), compositeOver(candidateBg, overlay)) < minRatio {
			return false
		}
	}
	return true
}

func entryWorstColor(ent *wallpaperEntry, dark bool) (style.Color, bool) {
	if ent == nil || !ent.hasStats {
		return style.Color{}, false
	}
	worst := ent.darkColor
	if dark {
		worst = ent.brightColor
	}
	if worst.A == 0 {
		worst = ent.avgColor
	}
	if worst.A == 0 {
		return style.Color{}, false
	}
	return opaqueColor(worst), true
}

func adaptiveAlbumVeilDimForColor(baseDim float32, worst style.Color, rk *Tokens) float32 {
	if rk == nil || worst.A == 0 {
		return baseDim
	}
	worst = opaqueColor(worst)
	ground := opaqueColor(rk.Ground)
	pairs := [][2]style.Color{
		{rk.Fg, {}},
		{rk.Muted, {}},
		{rk.Muted, rk.Wash},
		{rk.OK, rk.OKSoft},
		{rk.Warn, rk.WarnSoft},
		{rk.Bad, rk.BadSoft},
		{rk.Accent, rk.AccentSoft},
	}
	okAt := func(dim float32) bool {
		comp := worst.Mix(ground, dim)
		return contrastChecksPass(comp, ground, 4.5, pairs)
	}
	if okAt(baseDim) {
		return baseDim
	}
	lo, hi := baseDim, float32(0.92)
	for range 12 {
		mid := (lo + hi) / 2
		if okAt(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi
}

// adaptiveAlbumVeilDim raises the veil opacity on automatic Album Glass cover
// art when a strongly opposing cover (e.g. pitch-black cover on Light mode, or
// bright pink / pure-white cover on Dark mode) would drop primary/muted text,
// wash cards, or semantic status badges below WCAG 4.5:1.
func adaptiveAlbumVeilDim(baseDim float32, ent *wallpaperEntry, rk *Tokens) float32 {
	if rk == nil {
		return baseDim
	}
	worst, ok := entryWorstColor(ent, rk.Dark)
	if !ok {
		return baseDim
	}
	return adaptiveAlbumVeilDimForColor(baseDim, worst, rk)
}

// adaptiveAlbumVeilDimBlended computes the adaptive veil dim for a live
// weighted blend of prevEnt (wPrev), currEnt (wCurr), and Ground (1-wPrev-wCurr)
// so bright->dark crossfades never drop veil protection early and flash bright.
func adaptiveAlbumVeilDimBlended(baseDim float32, prevEnt *wallpaperEntry, wPrev float32, currEnt *wallpaperEntry, wCurr float32, rk *Tokens) float32 {
	if rk == nil {
		return baseDim
	}
	cPrev, okPrev := entryWorstColor(prevEnt, rk.Dark)
	cCurr, okCurr := entryWorstColor(currEnt, rk.Dark)
	fallbackWorst := style.RGB(45, 45, 45)
	if rk.Dark {
		fallbackWorst = style.RGB(210, 210, 210)
	}
	if !okPrev {
		if wPrev > 0.0005 {
			cPrev = fallbackWorst
		} else {
			wPrev = 0
		}
	}
	if !okCurr {
		if wCurr > 0.0005 {
			cCurr = fallbackWorst
		} else {
			wCurr = 0
		}
	}
	if wPrev <= 0.0005 && wCurr <= 0.0005 {
		return baseDim
	}
	ground := opaqueColor(rk.Ground)
	wGround := max(float32(0), 1-wPrev-wCurr)
	r := float32(ground.R)*wGround + float32(cPrev.R)*wPrev + float32(cCurr.R)*wCurr
	g := float32(ground.G)*wGround + float32(cPrev.G)*wPrev + float32(cCurr.G)*wCurr
	b := float32(ground.B)*wGround + float32(cPrev.B)*wPrev + float32(cCurr.B)*wCurr
	clamp := func(v float32) uint8 { return uint8(math.Round(max(0, min(255, float64(v))))) }
	blendedWorst := style.RGB(clamp(r), clamp(g), clamp(b))
	return adaptiveAlbumVeilDimForColor(baseDim, blendedWorst, rk)
}

// adaptiveSidebarGlassOpacity preserves the airy frosted-glass sidebar fill
// whenever contrast holds (including Dark/Light Album Glass across all covers)
// and only lifts opacity under extreme opposing low-dim wallpapers or localized
// bright/dark patches behind the sidebar so navigation, selected pills,
// mini-player, and server status cards stay >= 4.5:1.
func adaptiveSidebarGlassOpacity(baseOp float32, ent *wallpaperEntry, dim float32, rk *Tokens) float32 {
	if ent == nil || !ent.hasStats || rk == nil || baseOp >= 0.995 {
		return baseOp
	}
	worst, ok := entryWorstColor(ent, rk.Dark)
	if !ok {
		return baseOp
	}
	if rk.Dark {
		if ent.sidebarBrightColor.A != 0 && luminance(opaqueColor(ent.sidebarBrightColor)) > luminance(worst) {
			worst = opaqueColor(ent.sidebarBrightColor)
		}
	} else {
		if ent.sidebarDarkColor.A != 0 && luminance(opaqueColor(ent.sidebarDarkColor)) < luminance(worst) {
			worst = opaqueColor(ent.sidebarDarkColor)
		}
	}
	under := worst.Mix(opaqueColor(rk.Ground), dim)
	sbOpaque := opaqueColor(rk.SidebarBg)
	pairs := [][2]style.Color{
		{rk.Fg, {}},
		{rk.Muted, {}},
		{rk.Fg, rk.Track},
		{rk.Muted, rk.Track},
		{rk.Fg, rk.Wash},
		{rk.Muted, rk.Wash},
		{rk.Warn, rk.Wash},
		{rk.Bad, rk.Wash},
		{rk.OK, rk.OKSoft},
		{rk.Warn, rk.WarnSoft},
		{rk.Bad, rk.BadSoft},
	}
	okAt := func(op float32) bool {
		comp := under.Mix(sbOpaque, op)
		return contrastChecksPass(comp, sbOpaque, 4.5, pairs)
	}
	if okAt(baseOp) {
		return baseOp
	}
	lo, hi := baseOp, float32(0.92)
	for range 12 {
		mid := (lo + hi) / 2
		if okAt(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi
}

// effectiveSidebarBg resolves the sidebar's frosted-glass background color over
// an active wallpaper, keeping adaptiveInk.SidebarBg untouched when contrast
// already passes and lifting opacity smoothly only on extreme opposing walls.
func (a *App) effectiveSidebarBg(c *ui.Context, th *themes.Theme, dark bool) style.Color {
	_ = a.sig.revWallpaper.Get()
	if !ThemeHasWallpaperFor(th, dark) {
		return adaptiveInk.SidebarBg
	}
	var osAccent style.Color
	if c != nil {
		osAccent = ui.Untrack(func() style.Color { return c.Preferences().Accent })
	}
	tok := CompileTokens(th, dark, osAccent)
	if tok.SidebarBg.A == 255 {
		return adaptiveInk.SidebarBg
	}
	stats, dim := a.wallpaperActiveEntryAndDim(th, dark, &tok)
	if !stats.hasStats {
		return adaptiveInk.SidebarBg
	}
	baseOp := float32(tok.SidebarBg.A) / 255
	effOp := adaptiveSidebarGlassOpacity(baseOp, &stats, dim, &tok)
	if effOp <= baseOp+0.005 {
		return adaptiveInk.SidebarBg
	}
	return opaqueColor(tok.SidebarBg).Alpha(effOp)
}

// isValidWallpaperURL reports whether raw is a supported wallpaper URL:
// empty (cleared), a server theme-asset path (/api/v1/themes/assets/<id>), or
// an http(s) URL with a non-empty host. Local paths, arbitrary /api/ paths,
// file://, and data: URIs are rejected with an inline error guiding the user
// to Choose image.
func isValidWallpaperURL(raw string) bool {
	u := strings.TrimSpace(raw)
	if u == "" {
		return true
	}
	if strings.ContainsAny(u, " \t\r\n") {
		return false
	}
	const assetPrefix = "/api/v1/themes/assets/"
	if strings.HasPrefix(u, assetPrefix) {
		rest := strings.TrimPrefix(u, assetPrefix)
		return themes.ValidateAssetID(rest) == nil
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	return strings.TrimSpace(parsed.Hostname()) != ""
}

func (a *App) setWallpaperErr(targetURL, msg string) {
	if a.wallpaperErrURL == targetURL && a.wallpaperErrMsg == msg {
		return
	}
	a.wallpaperErrURL = targetURL
	a.wallpaperErrMsg = msg
	bumpSignal(a.sig.revWallpaper)
}

func (a *App) wallpaperErrFor(targetURL string) string {
	_ = a.sig.revWallpaper.Get()
	u := strings.TrimSpace(targetURL)
	if u == "" || a.wallpaperErrMsg == "" {
		return ""
	}
	if a.wallpaperErrURL == u {
		return a.wallpaperErrMsg
	}
	return ""
}

func (wc *wallpaperCache) hasImage(ent *wallpaperEntry) bool {
	if wc == nil || ent == nil {
		return false
	}
	wc.mu.Lock()
	ok := wc.hasImageLocked(ent)
	wc.mu.Unlock()
	return ok
}

func (wc *wallpaperCache) hasSmall(ent *wallpaperEntry) bool {
	if wc == nil || ent == nil {
		return false
	}
	wc.mu.Lock()
	ok := len(ent.small) > 0 && ent.sw > 0 && ent.sh > 0
	wc.mu.Unlock()
	return ok
}

func (wc *wallpaperCache) entryFullErr(ent *wallpaperEntry) string {
	if wc == nil || ent == nil {
		return ""
	}
	wc.mu.Lock()
	defer wc.mu.Unlock()
	if ent.fullErr == "" || ent.fullErrGen != wc.errGen[ent.key] {
		return ""
	}
	return ent.fullErr
}

func (wc *wallpaperCache) entryStats(ent *wallpaperEntry) wallpaperEntry {
	if ent == nil {
		return wallpaperEntry{}
	}
	if wc != nil {
		wc.mu.Lock()
		defer wc.mu.Unlock()
	}
	return wallpaperEntry{
		avgColor:           ent.avgColor,
		topAvgColor:        ent.topAvgColor,
		brightColor:        ent.brightColor,
		darkColor:          ent.darkColor,
		sidebarBrightColor: ent.sidebarBrightColor,
		sidebarDarkColor:   ent.sidebarDarkColor,
		hasStats:           ent.hasStats,
	}
}

func (wc *wallpaperCache) entryKey(ent *wallpaperEntry) string {
	if wc == nil || ent == nil {
		return ""
	}
	wc.mu.Lock()
	k := ent.key
	wc.mu.Unlock()
	return k
}

// wallpaperCache asynchronously fetches, decodes, and caches custom background
// images and Album Glass cover bitmaps along with high-precision float32
// thumbnails for zero-banding 16-bit Gaussian blur rendering.
type wallpaperCache struct {
	mu        sync.Mutex
	entries   map[string]*wallpaperEntry
	order     []string
	fullOrder []string
	inflight  map[string][]func()
	lastErr   map[string]string
	errGen    map[string]uint64
	client    *http.Client
}

func newWallpaperCache() *wallpaperCache {
	return &wallpaperCache{
		entries:  map[string]*wallpaperEntry{},
		inflight: map[string][]func(){},
		lastErr:  map[string]string{},
		errGen:   map[string]uint64{},
		client:   &http.Client{Timeout: 20 * time.Second},
	}
}

func (wc *wallpaperCache) clearError(key string) {
	key = strings.TrimSpace(key)
	if wc == nil || key == "" {
		return
	}
	wc.mu.Lock()
	delete(wc.lastErr, key)
	wc.errGen[key]++
	if ent := wc.entries[key]; ent != nil {
		ent.fullErr = ""
	}
	wc.mu.Unlock()
}

func (wc *wallpaperCache) getCached(key string) (*wallpaperEntry, string) {
	key = strings.TrimSpace(key)
	if wc == nil || key == "" {
		return nil, ""
	}
	wc.mu.Lock()
	ent := wc.entries[key]
	errText := wc.lastErr[key]
	wc.mu.Unlock()
	if ent != nil {
		return ent, ""
	}
	return nil, errText
}

func (wc *wallpaperCache) getEntry(key string, fetchFn func(context.Context, string) ([]byte, error), fetchURL string, needFull bool, onReady func()) (*wallpaperEntry, string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, ""
	}
	if fetchURL == "" {
		fetchURL = key
	}
	wc.mu.Lock()
	if ent, ok := wc.entries[key]; ok {
		wc.touchOrderLocked(key)
		if fetchFn != nil && ent.fetchFn == nil {
			ent.fetchFn = fetchFn
		}
		if fetchURL != "" && ent.fetchURL == "" {
			ent.fetchURL = fetchURL
		}
		hasBmp := ent.bmp != nil
		if needFull && hasBmp {
			wc.touchFullLocked(key, ent)
		}
		wc.mu.Unlock()
		if needFull && !hasBmp {
			wc.ensureFull(ent, onReady)
		}
		return ent, ""
	}
	if errText := wc.lastErr[key]; errText != "" {
		wc.mu.Unlock()
		return nil, errText
	}
	if subs, ok := wc.inflight[key]; ok {
		if onReady != nil {
			wc.inflight[key] = append(subs, onReady)
		}
		wc.mu.Unlock()
		return nil, ""
	}
	var subs []func()
	if onReady != nil {
		subs = []func(){onReady}
	}
	wc.inflight[key] = subs
	gen := wc.errGen[key]
	wc.mu.Unlock()

	go func() {
		ent := wc.fetch(fetchURL, fetchFn, needFull)
		if ent != nil {
			ent.fetchURL = fetchURL
			ent.fetchFn = fetchFn
		}
		wc.mu.Lock()
		callbacks := wc.inflight[key]
		delete(wc.inflight, key)
		if wc.hasImageLocked(ent) {
			delete(wc.lastErr, key)
			wc.putLocked(key, ent)
		} else if wc.errGen[key] == gen {
			// Only record failure when this key was not cleared/switched away
			// while the fetch was in flight; abandoned failures must not block
			// a subsequent retry when the user returns to the URL.
			errText := "load failed"
			if ent != nil && ent.err != "" {
				errText = ent.err
			}
			wc.lastErr[key] = errText
		}
		wc.mu.Unlock()
		for _, cb := range callbacks {
			if cb != nil {
				cb()
			}
		}
	}()
	return nil, ""
}

func (wc *wallpaperCache) getEntryFromBytes(key string, raw []byte, needFull bool, onReady func()) *wallpaperEntry {
	key = strings.TrimSpace(key)
	if key == "" || len(raw) == 0 {
		return nil
	}
	wc.mu.Lock()
	if ent, ok := wc.entries[key]; ok && wc.hasImageLocked(ent) {
		wc.touchOrderLocked(key)
		hasBmp := ent.bmp != nil
		if needFull && hasBmp {
			wc.touchFullLocked(key, ent)
		}
		wc.mu.Unlock()
		if needFull && !hasBmp {
			wc.ensureFull(ent, onReady)
		}
		return ent
	}
	if subs, ok := wc.inflight[key]; ok {
		if onReady != nil {
			wc.inflight[key] = append(subs, onReady)
		}
		wc.mu.Unlock()
		return nil
	}
	var subs []func()
	if onReady != nil {
		subs = []func(){onReady}
	}
	wc.inflight[key] = subs
	gen := wc.errGen[key]
	wc.mu.Unlock()

	go func() {
		ent, err := decodeWallpaperEntry(raw, needFull)
		if err != nil {
			ent = &wallpaperEntry{err: err.Error(), loaded: true}
		} else if strings.HasPrefix(key, "http://") || strings.HasPrefix(key, "https://") {
			ent.fetchURL = key
		}
		wc.mu.Lock()
		callbacks := wc.inflight[key]
		delete(wc.inflight, key)
		if wc.hasImageLocked(ent) {
			delete(wc.lastErr, key)
			wc.putLocked(key, ent)
		} else if wc.errGen[key] == gen {
			errText := "decode failed"
			if ent != nil && ent.err != "" {
				errText = ent.err
			}
			wc.lastErr[key] = errText
		}
		wc.mu.Unlock()
		for _, cb := range callbacks {
			if cb != nil {
				cb()
			}
		}
	}()
	return nil
}

func (wc *wallpaperCache) hasImageLocked(ent *wallpaperEntry) bool {
	if ent == nil {
		return false
	}
	return (len(ent.small) > 0 && ent.sw > 0 && ent.sh > 0) || ent.bmp != nil
}

func (wc *wallpaperCache) ensureFull(ent *wallpaperEntry, onReady func()) {
	if ent == nil {
		return
	}
	wc.mu.Lock()
	if ent.bmp != nil {
		if ent.key != "" && wc.entries[ent.key] == ent {
			wc.touchFullLocked(ent.key, ent)
		}
		wc.mu.Unlock()
		return
	}
	gen := wc.errGen[ent.key]
	// Do not auto-retry a same-generation full-load failure (e.g., 404 after
	// revWallpaper bump); explicit clearError/URL change advances errGen.
	if ent.fullErr != "" && ent.fullErrGen == gen {
		wc.mu.Unlock()
		return
	}
	raw := ent.raw
	fetchURL := ent.fetchURL
	fetchFn := ent.fetchFn
	prevDigest := ent.rawDigest
	hasPrevDigest := ent.hasDigest
	canFetch := fetchFn != nil || strings.HasPrefix(fetchURL, "http://") || strings.HasPrefix(fetchURL, "https://")
	if len(raw) == 0 && !canFetch {
		wc.mu.Unlock()
		return
	}
	if ent.fullInflight {
		if onReady != nil {
			ent.fullSubs = append(ent.fullSubs, onReady)
		}
		wc.mu.Unlock()
		return
	}
	ent.fullInflight = true
	if onReady != nil {
		ent.fullSubs = []func(){onReady}
	}
	wc.mu.Unlock()

	go func() {
		var err error
		if len(raw) == 0 {
			raw, err = wc.fetchRaw(fetchURL, fetchFn)
		}
		var (
			bmp     *ui.Bitmap
			rebuilt *wallpaperEntry
			sum     [sha256.Size]byte
			changed bool
		)
		if err == nil {
			sum = sha256.Sum256(raw)
			if !hasPrevDigest || sum != prevDigest {
				changed = true
				rebuilt, err = decodeWallpaperEntry(raw, true)
				if err == nil && rebuilt != nil {
					bmp = rebuilt.bmp
				}
			} else {
				bmp, err = decodeWallpaperFull(raw)
			}
		}
		wc.mu.Lock()
		ent.fullInflight = false
		subs := ent.fullSubs
		ent.fullSubs = nil
		if err == nil && bmp != nil {
			ent.bmp = bmp
			ent.raw = nil
			ent.fullErr = ""
			ent.rawDigest = sum
			ent.hasDigest = true
			if changed && rebuilt != nil {
				ent.small = rebuilt.small
				ent.sw = rebuilt.sw
				ent.sh = rebuilt.sh
				ent.avgColor = rebuilt.avgColor
				ent.topAvgColor = rebuilt.topAvgColor
				ent.brightColor = rebuilt.brightColor
				ent.darkColor = rebuilt.darkColor
				ent.sidebarBrightColor = rebuilt.sidebarBrightColor
				ent.sidebarDarkColor = rebuilt.sidebarDarkColor
				ent.hasStats = rebuilt.hasStats
				ent.blurred = nil
				ent.blurKeys = nil
				ent.blurGen++
			}
			if ent.key != "" && wc.entries[ent.key] == ent {
				wc.touchFullLocked(ent.key, ent)
			}
		} else if wc.errGen[ent.key] == gen {
			errText := "load failed"
			if err != nil && err.Error() != "" {
				errText = err.Error()
			}
			ent.fullErr = errText
			ent.fullErrGen = gen
		}
		wc.mu.Unlock()
		for _, cb := range subs {
			if cb != nil {
				cb()
			}
		}
	}()
}

func (wc *wallpaperCache) entryBitmap(ent *wallpaperEntry) *ui.Bitmap {
	if ent == nil {
		return nil
	}
	wc.mu.Lock()
	bmp := ent.bmp
	wc.mu.Unlock()
	return bmp
}

func (wc *wallpaperCache) entryImage(ent *wallpaperEntry) ui.ImageSource {
	if bmp := wc.entryBitmap(ent); bmp != nil {
		return bmp
	}
	return nil
}

func (wc *wallpaperCache) putBytes(key string, raw []byte) (*ui.Bitmap, error) {
	ent, err := decodeWallpaperEntry(raw, true)
	if err != nil {
		return nil, err
	}
	wc.mu.Lock()
	wc.putLocked(key, ent)
	wc.mu.Unlock()
	return ent.bmp, nil
}

func wallpaperBlurKey(blur float32) int {
	if blur <= 0 {
		return 0
	}
	return max(1, int(blur*2+.5))
}

// Coalesce slider input: one worker per image. Its completion invalidates
// the live layer, which will request only the latest radius if it changed.
func (wc *wallpaperCache) requestBlur(ent *wallpaperEntry, blur float32, onReady func()) *blur16Pair {
	if ent == nil {
		return nil
	}
	wc.mu.Lock()
	defer wc.mu.Unlock()
	if len(ent.small) == 0 || ent.sw <= 0 || ent.sh <= 0 {
		return nil
	}
	if p := ent.blurred[wallpaperBlurKey(blur)]; p != nil {
		return p
	}
	if ent.blurReady == nil {
		go func() {
			wc.blurPair(ent, blur)
			wc.mu.Lock()
			done := ent.blurReady
			ent.blurReady = nil
			wc.mu.Unlock()
			if done != nil {
				done()
			}
		}()
	}
	ent.blurReady = onReady
	return nil
}

func (wc *wallpaperCache) blurPair(ent *wallpaperEntry, blur float32) *blur16Pair {
	if ent == nil {
		return nil
	}
	bkey := wallpaperBlurKey(blur)
	wc.mu.Lock()
	if len(ent.small) == 0 || ent.sw <= 0 || ent.sh <= 0 {
		wc.mu.Unlock()
		return nil
	}
	if p := ent.blurred[bkey]; p != nil {
		wc.mu.Unlock()
		return p
	}
	small, sw, sh, bgen := ent.small, ent.sw, ent.sh, ent.blurGen
	wc.mu.Unlock()

	pair := buildBlur16(small, sw, sh, float32(bkey)/2)

	wc.mu.Lock()
	if ent.blurGen != bgen {
		wc.mu.Unlock()
		return nil
	}
	if ent.blurred == nil {
		ent.blurred = map[int]*blur16Pair{}
	}
	if existing := ent.blurred[bkey]; existing != nil {
		wc.mu.Unlock()
		return existing
	}
	ent.blurred[bkey] = pair
	ent.blurKeys = append(ent.blurKeys, bkey)
	for len(ent.blurKeys) > 4 {
		old := ent.blurKeys[0]
		ent.blurKeys = ent.blurKeys[1:]
		delete(ent.blurred, old)
	}
	wc.mu.Unlock()
	return pair
}

func (wc *wallpaperCache) touchOrderLocked(key string) {
	if idx := slices.Index(wc.order, key); idx >= 0 {
		if idx == len(wc.order)-1 {
			return
		}
		wc.order = slices.Delete(wc.order, idx, idx+1)
	}
	wc.order = append(wc.order, key)
}

func (wc *wallpaperCache) removeFullLocked(key string) {
	if idx := slices.Index(wc.fullOrder, key); idx >= 0 {
		wc.fullOrder = slices.Delete(wc.fullOrder, idx, idx+1)
	}
}

func (wc *wallpaperCache) touchFullLocked(key string, ent *wallpaperEntry) {
	if idx := slices.Index(wc.fullOrder, key); idx >= 0 {
		if idx < len(wc.fullOrder)-1 {
			wc.fullOrder = slices.Delete(wc.fullOrder, idx, idx+1)
			wc.fullOrder = append(wc.fullOrder, key)
		}
	} else {
		wc.fullOrder = append(wc.fullOrder, key)
	}
	for len(wc.fullOrder) > wallpaperFullKeep {
		old := wc.fullOrder[0]
		wc.fullOrder = wc.fullOrder[1:]
		if oldEnt := wc.entries[old]; oldEnt != nil && oldEnt != ent {
			oldEnt.bmp = nil
		}
	}
}

func (wc *wallpaperCache) putLocked(key string, ent *wallpaperEntry) {
	ent.key = key
	wc.touchOrderLocked(key)
	wc.entries[key] = ent
	if ent.bmp != nil {
		wc.touchFullLocked(key, ent)
	} else {
		wc.removeFullLocked(key)
	}
	for len(wc.order) > wallpaperCacheKeep {
		old := wc.order[0]
		wc.order = wc.order[1:]
		delete(wc.entries, old)
		wc.removeFullLocked(old)
	}
}

func (wc *wallpaperCache) fetchRaw(rawURL string, fetchFn func(context.Context, string) ([]byte, error)) ([]byte, error) {
	if fetchFn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		raw, err := fetchFn(ctx, rawURL)
		cancel()
		if err != nil {
			return nil, err
		}
		if len(raw) > wallpaperMaxBytes {
			return nil, themes.ErrTooLarge
		}
		return raw, nil
	}
	resp, err := wc.client.Get(rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &wallpaperStatusError{status: resp.Status}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, wallpaperMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > wallpaperMaxBytes {
		return nil, themes.ErrTooLarge
	}
	return raw, nil
}

type wallpaperStatusError struct{ status string }

func (e *wallpaperStatusError) Error() string { return e.status }

func (wc *wallpaperCache) fetch(url string, fetchFn func(context.Context, string) ([]byte, error), needFull bool) *wallpaperEntry {
	raw, err := wc.fetchRaw(url, fetchFn)
	if err != nil {
		return &wallpaperEntry{err: err.Error(), loaded: true}
	}
	ent, err := decodeWallpaperEntry(raw, needFull)
	if err != nil {
		return &wallpaperEntry{err: err.Error(), loaded: true}
	}
	return ent
}

func validateWallpaperDimensions(raw []byte) error {
	if len(raw) == 0 {
		return themes.ErrInvalid
	}
	if len(raw) > wallpaperMaxBytes {
		return themes.ErrTooLarge
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return themes.ValidateAssetDimensions(cfg.Width, cfg.Height)
}

func decodeWallpaperEntryGo(raw []byte, needFull bool) (*wallpaperEntry, error) {
	if err := validateWallpaperDimensions(raw); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var bmp *ui.Bitmap
	scaleSrc := img
	if needFull {
		full := img
		if w > wallpaperMaxSide || h > wallpaperMaxSide {
			nw, nh := fitInside(w, h, wallpaperMaxSide)
			dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
			draw.BiLinear.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
			full = dst
		}
		scaleSrc = full
		bmp = ui.NewBitmap(full)
	}
	sw, sh := fitInside(w, h, wallpaperSmallSide)
	smallRGBA := image.NewRGBA(image.Rect(0, 0, sw, sh))
	draw.BiLinear.Scale(smallRGBA, smallRGBA.Bounds(), scaleSrc, scaleSrc.Bounds(), draw.Src, nil)
	small := rgbaBytesToFloatRGB(smallRGBA.Pix, sw, sh)
	ent := &wallpaperEntry{
		bmp:       bmp,
		small:     small,
		sw:        sw,
		sh:        sh,
		rawDigest: sha256.Sum256(raw),
		hasDigest: true,
		loaded:    true,
	}
	populateWallpaperStats(ent)
	return ent, nil
}

func decodeWallpaperFullGo(raw []byte) (*ui.Bitmap, error) {
	if err := validateWallpaperDimensions(raw); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	full := img
	if w > wallpaperMaxSide || h > wallpaperMaxSide {
		nw, nh := fitInside(w, h, wallpaperMaxSide)
		dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
		draw.BiLinear.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		full = dst
	}
	return ui.NewBitmap(full), nil
}

func rgbaBytesToFloatRGB(pix []byte, w, h int) []float32 {
	small := make([]float32, w*h*3)
	for i := range w * h {
		p := i * 4
		o := i * 3
		small[o] = float32(pix[p]) / 255
		small[o+1] = float32(pix[p+1]) / 255
		small[o+2] = float32(pix[p+2]) / 255
	}
	return small
}

func fitInside(w, h, maxSide int) (int, int) {
	if w <= maxSide && h <= maxSide {
		return max(1, w), max(1, h)
	}
	if w >= h {
		return maxSide, max(1, h*maxSide/w)
	}
	return max(1, w*maxSide/h), maxSide
}

// coverTexMap computes the Cover-fit affine map from rect DIP pos to texel
// coordinates for imageNSample: u = pos*xy + zw.
func coverTexMap(r ui.Rect, bmp *ui.Bitmap) [4]float32 {
	if bmp == nil || r.W <= 0 || r.H <= 0 {
		return [4]float32{1, 1, 0, 0}
	}
	sw, sh := bmp.Size()
	if sw <= 0 || sh <= 0 {
		return [4]float32{1, 1, 0, 0}
	}
	fsw, fsh := float32(sw), float32(sh)
	scale := max(r.W/fsw, r.H/fsh)
	if scale <= 0 {
		return [4]float32{1, 1, 0, 0}
	}
	inv := 1 / scale
	offX := (fsw*scale - r.W) * 0.5 * inv
	offY := (fsh*scale - r.H) * 0.5 * inv
	return [4]float32{inv, inv, offX, offY}
}

// buildBlur16 computes a true floating-point separable Gaussian blur on src
// and packs each RGB channel at 16-bit precision (65,536 levels) into hi/lo
// byte bitmaps for zero-banding reconstruction in wallpaperBlur16Shader.
func buildBlur16(src []float32, w, h int, blurDIP float32) *blur16Pair {
	pack := func(v float32) (uint8, uint8) {
		if v <= 0 {
			return 0, 0
		}
		if v >= 1 {
			return 255, 255
		}
		q := uint16(float64(v)*65535.0 + .5)
		return uint8(q >> 8), uint8(q & 0xff)
	}
	if blurDIP <= 0.05 {
		hiImg := image.NewRGBA(image.Rect(0, 0, w, h))
		loImg := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				o := (y*w + x) * 3
				rh, rl := pack(src[o])
				ghb, gl := pack(src[o+1])
				bh, bl := pack(src[o+2])
				i := (y*w + x) * 4
				hi, lo := hiImg.Pix[i:i+4], loImg.Pix[i:i+4]
				hi[0], hi[1], hi[2], hi[3] = rh, ghb, bh, 255
				lo[0], lo[1], lo[2], lo[3] = rl, gl, bl, 255
			}
		}
		return &blur16Pair{hi: ui.NewBitmap(hiImg), lo: ui.NewBitmap(loImg)}
	}
	work, gw, gh := src, w, h
	// For medium/large blur radii (>= 6 DIPs), downsample 2× in float32 once so
	// Gaussian convolution stays sub-millisecond even in single-threaded WASM.
	if blurDIP >= 6 && max(gw, gh) > 128 {
		nw, nh := max(1, gw/2), max(1, gh/2)
		down := make([]float32, nw*nh*3)
		for y := range nh {
			y0 := y * 2
			y1 := min(gh-1, y0+1)
			for x := range nw {
				x0 := x * 2
				x1 := min(gw-1, x0+1)
				i00 := (y0*gw + x0) * 3
				i10 := (y0*gw + x1) * 3
				i01 := (y1*gw + x0) * 3
				i11 := (y1*gw + x1) * 3
				o := (y*nw + x) * 3
				down[o] = 0.25 * (work[i00] + work[i10] + work[i01] + work[i11])
				down[o+1] = 0.25 * (work[i00+1] + work[i10+1] + work[i01+1] + work[i11+1])
				down[o+2] = 0.25 * (work[i00+2] + work[i10+2] + work[i01+2] + work[i11+2])
			}
		}
		work, gw, gh = down, nw, nh
	}

	sigma := float64(blurDIP) * float64(max(gw, gh)) / 1280.0
	if sigma < 0.35 {
		sigma = 0.35
	}
	rad := int(math.Ceil(3.0 * sigma))
	if rad < 1 {
		rad = 1
	}
	if rad > 48 {
		rad = 48
	}
	kernel := make([]float32, 2*rad+1)
	var ksum float64
	inv2s2 := 1.0 / (2.0 * sigma * sigma)
	for i := -rad; i <= rad; i++ {
		v := math.Exp(-float64(i*i) * inv2s2)
		kernel[i+rad] = float32(v)
		ksum += v
	}
	invSum := float32(1.0 / ksum)
	for i := range kernel {
		kernel[i] *= invSum
	}

	// Horizontal separable pass (edge-clamped).
	tmp := make([]float32, gw*gh*3)
	for y := range gh {
		rowOff := y * gw * 3
		for x := range gw {
			var r, g, b float32
			for k := -rad; k <= rad; k++ {
				sx := x + k
				if sx < 0 {
					sx = 0
				} else if sx >= gw {
					sx = gw - 1
				}
				wgt := kernel[k+rad]
				o := rowOff + sx*3
				r += work[o] * wgt
				g += work[o+1] * wgt
				b += work[o+2] * wgt
			}
			o := rowOff + x*3
			tmp[o], tmp[o+1], tmp[o+2] = r, g, b
		}
	}

	// Vertical separable pass (edge-clamped) + 16-bit packing into hi/lo bitmaps.
	hiImg := image.NewRGBA(image.Rect(0, 0, gw, gh))
	loImg := image.NewRGBA(image.Rect(0, 0, gw, gh))
	for y := range gh {
		for x := range gw {
			var r, g, b float32
			for k := -rad; k <= rad; k++ {
				sy := y + k
				if sy < 0 {
					sy = 0
				} else if sy >= gh {
					sy = gh - 1
				}
				wgt := kernel[k+rad]
				o := (sy*gw + x) * 3
				r += tmp[o] * wgt
				g += tmp[o+1] * wgt
				b += tmp[o+2] * wgt
			}
			rh, rl := pack(r)
			ghb, gl := pack(g)
			bh, bl := pack(b)
			i := (y*gw + x) * 4
			hi, lo := hiImg.Pix[i:i+4], loImg.Pix[i:i+4]
			hi[0], hi[1], hi[2], hi[3] = rh, ghb, bh, 255
			lo[0], lo[1], lo[2], lo[3] = rl, gl, bl, 255
		}
	}
	return &blur16Pair{
		hi: ui.NewBitmap(hiImg),
		lo: ui.NewBitmap(loImg),
	}
}

// wallpaperURLFor resolves the image URL for th's custom image wallpaper on the
// requested appearance side.
func (a *App) wallpaperURLForSide(th *themes.Theme, dark bool) string {
	bg := th.BackgroundFor(dark)
	if bg == nil || bg.Mode != "image" {
		return ""
	}
	if id := strings.TrimSpace(bg.AssetID); id != "" {
		if a.Store != nil {
			return a.Store.ThemeAssetURL(id)
		}
		return themes.AssetURL(id)
	}
	raw := strings.TrimSpace(bg.ImageURL)
	if strings.HasPrefix(raw, "/api/v1/themes/assets/") && isValidWallpaperURL(raw) {
		if a.Store != nil && a.Store.Client() != nil {
			return strings.TrimRight(a.Store.Client().Base(), "/") + raw
		}
	}
	return raw
}

// wallpaperURLFor resolves the image URL for th's custom image wallpaper.
func (a *App) wallpaperURLFor(th *themes.Theme) string {
	return a.wallpaperURLForSide(th, true)
}

// wallpaperActiveEntryAndDim returns the cached luminance statistics and
// effective veil opacity for th on dark/light.
func (a *App) wallpaperActiveEntryAndDim(th *themes.Theme, dark bool, tok *Tokens) (wallpaperEntry, float32) {
	if !ThemeHasWallpaperFor(th, dark) {
		return wallpaperEntry{}, 0
	}
	bg := th.BackgroundFor(dark)
	dim := ThemeBackgroundDim(th, dark)
	var ent *wallpaperEntry
	if a.wallpapers != nil && bg != nil {
		switch bg.Mode {
		case "image":
			u := a.wallpaperURLForSide(th, dark)
			if u != "" {
				ent, _ = a.wallpapers.getCached(u)
			}
		case "album":
			u := a.currentWallpaperCoverTpl()
			k := u
			if norm, _ := artKey(u, 600); norm != "" {
				k = norm
			}
			if k != "" {
				ent, _ = a.wallpapers.getCached("album:" + k)
			}
		}
	}
	stats := a.wallpapers.entryStats(ent)
	if bg != nil && bg.Mode == "album" {
		dim = adaptiveAlbumVeilDim(dim, &stats, tok)
	}
	return stats, dim
}

// wallpaperEffectiveCanvasColor computes the live composited canvas tone
// (full-page mean and top-edge strip mean) over the decoded wallpaper + dim
// veil. Returns ok=false when no wallpaper is active or its pixels have not
// been decoded yet, so bare text never falsely flips before stats exist.
func (a *App) wallpaperEffectiveCanvasColor(th *themes.Theme, dark bool, osAccent style.Color) (effCanvas, effTopCanvas style.Color, ok bool) {
	if !ThemeHasWallpaperFor(th, dark) {
		return style.Color{}, style.Color{}, false
	}
	tok := CompileTokens(th, dark, osAccent)
	stats, dim := a.wallpaperActiveEntryAndDim(th, dark, &tok)
	if !stats.hasStats {
		return style.Color{}, style.Color{}, false
	}
	ground := tok.Ground.Alpha(1)
	effCanvas = stats.avgColor.Mix(ground, dim)
	topTone := stats.topAvgColor
	if topTone.A == 0 {
		topTone = stats.avgColor
	}
	effTopCanvas = topTone.Mix(ground, dim)
	return effCanvas, effTopCanvas, true
}

// wallpaperBackdropPalette holds ink and gentle wash colors for bare typography
// sitting directly over the wallpaper canvas (Settings sub-navigation & bare
// section headings). When inverted is false, every field resolves to the
// standard theme token with zero visual difference.
type wallpaperBackdropPalette struct {
	inverted bool
	fg       style.Color
	muted    style.Color
	accent   style.Color
	line     style.Color
	activeBg style.Color
	hoverBg  style.Color
}

func defaultWallpaperBackdropPalette() wallpaperBackdropPalette {
	return wallpaperBackdropPalette{
		fg:       adaptiveInk.Fg,
		muted:    adaptiveInk.Muted,
		accent:   adaptiveInk.Accent,
		line:     adaptiveInk.Line,
		activeBg: adaptiveInk.Raise,
		hoverBg:  adaptiveInk.Track,
	}
}

func nudgeAccentForContrast(accent, target, bg style.Color, minRatio float64) style.Color {
	accent = accent.Alpha(1)
	if Contrast(accent, bg) >= minRatio {
		return accent
	}
	lo, hi := float32(0), float32(1)
	for range 12 {
		mid := (lo + hi) / 2
		if Contrast(accent.Mix(target, mid), bg) >= minRatio {
			hi = mid
		} else {
			lo = mid
		}
	}
	return accent.Mix(target, hi)
}

// wallpaperBackdropPalette reactively computes bare-text contrast colors over
// the active wallpaper canvas. It leaves solid themes and already-legible
// wallpapers (including Light Album Glass) completely untouched, flipping ink
// to high-contrast dark charcoal or soft white only when decoded wallpaper
// contrast drops below 4.5:1.
func (a *App) wallpaperBackdropPalette(c *ui.Context) wallpaperBackdropPalette {
	_ = a.sig.revThemes.Get()
	_ = a.sig.revThemeDraft.Get()
	_ = a.sig.revWallpaper.Get()
	th := a.activeThemeDef()
	dark := a.isDark(c)
	if !ThemeHasWallpaperFor(th, dark) {
		return defaultWallpaperBackdropPalette()
	}
	var osAccent style.Color
	if c != nil {
		osAccent = ui.Untrack(func() style.Color { return c.Preferences().Accent })
	}
	effCanvas, _, ok := a.wallpaperEffectiveCanvasColor(th, dark, osAccent)
	if !ok {
		return defaultWallpaperBackdropPalette()
	}
	tok := CompileTokens(th, dark, osAccent)
	baseRatio := Contrast(tok.Fg, effCanvas)
	if baseRatio >= 4.5 {
		return defaultWallpaperBackdropPalette()
	}
	darkInk := style.Hex("#161822")
	lightInk := style.Hex("#eef0f7")
	darkRatio := Contrast(darkInk, effCanvas)
	lightRatio := Contrast(lightInk, effCanvas)
	toDark := darkRatio >= lightRatio
	altRatio := lightRatio
	if toDark {
		altRatio = darkRatio
	}
	if altRatio < 4.5 || altRatio <= baseRatio {
		return defaultWallpaperBackdropPalette()
	}
	if toDark {
		return wallpaperBackdropPalette{
			inverted: true,
			fg:       darkInk,
			muted:    style.RGBA(22, 24, 34, 0.72),
			accent:   nudgeAccentForContrast(tok.Accent, darkInk, effCanvas, 4.5),
			line:     style.RGBA(22, 24, 34, 0.14),
			activeBg: style.RGBA(22, 24, 34, 0.12),
			hoverBg:  style.RGBA(22, 24, 34, 0.07),
		}
	}
	return wallpaperBackdropPalette{
		inverted: true,
		fg:       lightInk,
		muted:    style.RGBA(238, 240, 247, 0.76),
		accent:   nudgeAccentForContrast(tok.Accent, lightInk, effCanvas, 4.5),
		line:     style.RGBA(238, 240, 247, 0.16),
		activeBg: style.RGBA(238, 240, 247, 0.14),
		hoverBg:  style.RGBA(238, 240, 247, 0.08),
	}
}

type wallpaperTopFeatherSpec struct {
	active    bool
	tint      style.Color
	peakAlpha float32
}

// wallpaperTopEdgeFeatherSpec computes whether the native top-right window
// controls (—, □, ×) need a borderless top-edge linear feather gradient over
// an extreme low-contrast wallpaper. Returns active=false whenever the top
// strip already meets 4.5:1 contrast (including Light Album Glass).
func (a *App) wallpaperTopEdgeFeatherSpec(c *ui.Context) wallpaperTopFeatherSpec {
	_ = a.sig.revThemes.Get()
	_ = a.sig.revThemeDraft.Get()
	_ = a.sig.revWallpaper.Get()
	th := a.activeThemeDef()
	dark := a.isDark(c)
	if !ThemeHasWallpaperFor(th, dark) {
		return wallpaperTopFeatherSpec{}
	}
	var osAccent style.Color
	if c != nil {
		osAccent = ui.Untrack(func() style.Color { return c.Preferences().Accent })
	}
	_, effTop, ok := a.wallpaperEffectiveCanvasColor(th, dark, osAccent)
	if !ok {
		return wallpaperTopFeatherSpec{}
	}
	ctrlFg := style.Hex("#161822")
	tint := style.RGB(247, 247, 250)
	if dark {
		ctrlFg = style.Hex("#eef0f7")
		tint = style.RGB(11, 12, 18)
	}
	if Contrast(ctrlFg, effTop) >= 4.5 {
		return wallpaperTopFeatherSpec{}
	}
	// Solve the minimum opacity at the window-control centerline (~y=26 in a
	// 68 DIP feather, where the smooth S-curve holds 0.85 * peakAlpha) needed
	// to lift control contrast >= 4.6:1 while keeping the wash as subtle as
	// possible.
	lo, hi := float32(0), float32(0.80)
	for range 12 {
		mid := (lo + hi) / 2
		if Contrast(ctrlFg, effTop.Mix(tint, mid)) >= 4.6 {
			hi = mid
		} else {
			lo = mid
		}
	}
	peak := min(float32(0.68), max(float32(0.28), hi/0.85))
	return wallpaperTopFeatherSpec{
		active:    true,
		tint:      tint,
		peakAlpha: peak,
	}
}

// wallpaperCanvasContrast evaluates real worst-case WCAG contrast for th on
// dark/light taking active wallpaper luminance, veil dim, and card opacity into
// account (never ignoring extreme pure-white/pure-black wallpapers at low dim).
func (a *App) wallpaperCanvasContrast(th *themes.Theme, dark bool, osAccent style.Color) float64 {
	tok := CompileTokens(th, dark, osAccent)
	groundContrast := Contrast(tok.Fg, tok.Ground)
	if !ThemeHasWallpaperFor(th, dark) {
		return groundContrast
	}
	stats, dim := a.wallpaperActiveEntryAndDim(th, dark, &tok)
	var sample style.Color
	if stats.hasStats {
		if dark {
			sample = stats.brightColor
		} else {
			sample = stats.darkColor
		}
	} else {
		// Before image bytes decode (or when previewing an album-glass theme
		// without a loaded cover), conservatively model an opposing tone so
		// low-dim warnings stay honest.
		if dark {
			sample = style.RGB(210, 210, 210)
		} else {
			sample = style.RGB(45, 45, 45)
		}
	}
	effCanvas := sample.Mix(tok.Ground.Alpha(1), dim)
	canvasRatio := Contrast(tok.Fg, effCanvas)
	cardOp := ThemeBackgroundCardOpacityFor(th, dark)
	effCard := effCanvas.Mix(tok.Raise.Alpha(1), cardOp)
	cardRatio := Contrast(tok.Fg, effCard)
	return min(groundContrast, min(canvasRatio, cardRatio))
}

// currentWallpaperCoverTpl picks the best album cover template for "album" wallpaper mode.
// Active playback (playing or paused) always takes priority so switching tabs
// stays anchored to what is playing; when nothing is playing, it falls back
// cleanly to the focused screen context and then to active/recent download jobs.
func (a *App) currentWallpaperCoverTpl() string {
	if p := a.Player; p != nil && p.active() {
		if cur := p.Current(); cur.Cover != "" {
			return cur.Cover
		}
	}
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
		if a.Store.Search.Album.Hit.ArtworkURL != "" {
			return a.Store.Search.Album.Hit.ArtworkURL
		}
		if j := a.Store.Detail(); j != nil && j.ArtworkURL != "" {
			return j.ArtworkURL
		}
	case ScreenRecognize:
		_ = a.sig.revRecognize.Get()
		if r := a.Store.Recognize.Result; r != nil && r.Song != nil && r.Song.ArtworkURL != "" {
			return r.Song.ArtworkURL
		}
	case ScreenHome:
		_ = a.sig.revSearch.Get()
		_ = a.sig.revArtist.Get()
		_ = a.sig.revOmni.Get()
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
	}
	_ = a.sig.revJobStatus.Get()
	if j := a.heroJob(); j != nil && j.ArtworkURL != "" {
		return j.ArtworkURL
	}
	for _, j := range a.Store.Jobs {
		if j != nil && j.ArtworkURL != "" {
			return j.ArtworkURL
		}
	}
	return ""
}

// wallpaperLayer paints the optional full-window custom wallpaper (or album
// artwork backdrop) beneath sidebar + main. Blurred wallpapers use a true
// 16-bit-per-channel float Gaussian blur + single-pass dithered shader. Sharp
// wallpapers keep full-resolution ui.Images and a separate dithered veil.
func (a *App) wallpaperLayer() {
	c := ui.Current()
	if a.wallpapers == nil {
		a.wallpapers = newWallpaperCache()
	}
	hasWallpaper := ui.NewMemo(func() bool {
		_ = a.sig.revThemes.Get()
		_ = a.sig.revThemeDraft.Get()
		return ThemeHasWallpaperFor(a.activeThemeDef(), a.isDark(c))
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
			dark := a.isDark(c)
			if !ThemeHasWallpaperFor(th, dark) {
				return wallTarget{}
			}
			bg := th.BackgroundFor(dark)
			mode := bg.Mode
			switch mode {
			case "image":
				u := a.wallpaperURLForSide(th, dark)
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
			return ThemeBackgroundBlurFor(a.activeThemeDef(), a.isDark(c))
		})
		type wallBlend struct {
			prevStart  float32
			currStart  float32
			currTarget float32
		}
		var (
			alive            = true
			heldRel          func()
			prevHeldRel      func()
			heldSig          *ui.Signal[ui.ImageSource]
			currID           wallID
			prevID           wallID
			fadingCurrID     wallID
			lastTarget       wallTarget
			clearWallpaper   func()
			fadeOutWallpaper func()
			currImgSig       *ui.Signal[ui.ImageSource]
			currEntSig       *ui.Signal[*wallpaperEntry]
			prevImgSig       *ui.Signal[ui.ImageSource]
			prevEntSig       *ui.Signal[*wallpaperEntry]
		)
		type pendingCover struct {
			id      wallID
			img     ui.ImageSource
			ent     *wallpaperEntry
			initial bool
		}
		pending := ui.NewSignal[*pendingCover](nil)
		blurRev := ui.NewSignal(uint64(0))
		blurDone := func() {
			c.Post(func() {
				if !alive {
					return
				}
				bumpSignal(blurRev)
			})
		}
		present := func(id wallID, img ui.ImageSource, ent *wallpaperEntry, initial bool) {
			if !alive {
				return
			}
			// Preserve an existing WallpaperEntry / ImageSource for the same target
			// so sharp heldSigRef updates never clobber decoded luminance stats.
			if curP := pending.Peek(); curP != nil && curP.id == id {
				if ent == nil && curP.ent != nil {
					ent = curP.ent
				}
				if img == nil && curP.img != nil {
					img = curP.img
				}
			}
			if ent == nil {
				if id == currID && currEntSig != nil && currEntSig.Peek() != nil {
					ent = currEntSig.Peek()
				} else if id.mode == "album" && id.key != "" {
					if cached, _ := a.wallpapers.getCached("album:" + id.key); cached != nil {
						ent = cached
					}
				}
			}
			pending.Set(&pendingCover{id, img, ent, initial})
		}

		// Seed initial wallpaper state before creating signals so frame 1 paints
		// with zero flash, zero component-body signal writes, and all memos/closures
		// capture one stable set of signal pointers.
		initTarget := ui.Untrack(targetMemo.Get)
		initBlur := ui.Untrack(blurMemo.Get)
		var (
			initHeld *ui.Signal[ui.ImageSource]
			initImg  ui.ImageSource
			initEnt  *wallpaperEntry
		)
		seedInitialWallpaper := func() {
			lastTarget = initTarget
			id := wallID{mode: initTarget.mode, key: initTarget.key}
			switch initTarget.mode {
			case "image":
				if initTarget.url == "" {
					return
				}
				if !isValidWallpaperURL(initTarget.url) {
					badURL := initTarget.url
					c.Post(func() {
						if alive {
							a.setWallpaperErr(badURL, locales.SettingsThemeInvalidURL())
						}
					})
					return
				}
				var fetchFn func(context.Context, string) ([]byte, error)
				if a.Store != nil && a.Store.Client() != nil && strings.HasPrefix(initTarget.url, a.Store.Client().Base()) {
					cl := a.Store.Client()
					fetchFn = cl.FetchThemeAssetBytes
				}
				u := initTarget.url
				ent, cachedErr := a.wallpapers.getEntry(u, fetchFn, u, initBlur <= 0, func() {
					c.Post(func() {
						if !alive {
							return
						}
						cur := ui.Untrack(targetMemo.Get)
						if cur.mode == "image" && cur.url == u {
							ready, errText := a.wallpapers.getCached(u)
							if a.wallpapers.hasImage(ready) {
								if a.wallpapers.entryFullErr(ready) != "" && blurMemo.Peek() <= 0 && a.wallpapers.entryBitmap(ready) == nil {
									a.setWallpaperErr(u, locales.SettingsThemeWallpaperLoadFailed())
								} else {
									a.setWallpaperErr("", "")
								}
								bumpSignal(blurRev)
								present(wallID{mode: cur.mode, key: cur.key}, a.wallpapers.entryImage(ready), ready, false)
							} else if errText != "" {
								if clearWallpaper != nil {
									clearWallpaper()
								}
								a.setWallpaperErr(u, locales.SettingsThemeWallpaperLoadFailed())
							}
						}
						bumpSignal(a.sig.revWallpaper)
					})
				})
				if a.wallpapers.hasImage(ent) {
					img := a.wallpapers.entryImage(ent)
					if a.wallpapers.entryFullErr(ent) != "" && initBlur <= 0 && img == nil {
						c.Post(func() {
							if alive {
								a.setWallpaperErr(u, locales.SettingsThemeWallpaperLoadFailed())
							}
						})
					}
					if a.wallpapers.hasSmall(ent) && (initBlur > 0 || img == nil) {
						if a.wallpapers.requestBlur(ent, initBlur, blurDone) == nil {
							c.Post(func() {
								if alive {
									present(id, img, ent, true)
								}
							})
							return
						}
					}
					currID = id
					initImg = img
					initEnt = ent
				} else if cachedErr != "" {
					c.Post(func() {
						if alive {
							a.setWallpaperErr(u, locales.SettingsThemeWallpaperLoadFailed())
						}
					})
				}
			case "album":
				if initTarget.url == "" {
					return
				}
				cacheKey := "album:" + initTarget.key
				tpl := initTarget.url
				artCache := a.Art
				onAlbumReady := func() {
					c.Post(func() {
						if !alive {
							return
						}
						cur := ui.Untrack(targetMemo.Get)
						if cur.mode == "album" && cur.key == initTarget.key {
							ready, errText := a.wallpapers.getCached(cacheKey)
							if a.wallpapers.hasImage(ready) {
								present(wallID{mode: cur.mode, key: cur.key}, a.wallpapers.entryImage(ready), ready, false)
								if a.wallpapers.entryStats(ready).hasStats {
									bumpSignal(a.sig.revWallpaper)
								}
							} else if errText != "" {
								hasSharp := blurMemo.Peek() <= 0 && heldSig != nil && heldSig.Peek() != nil
								if !hasSharp && fadeOutWallpaper != nil {
									hadWall := (currImgSig != nil && currImgSig.Peek() != nil) ||
										(currEntSig != nil && currEntSig.Peek() != nil) ||
										(prevImgSig != nil && prevImgSig.Peek() != nil) ||
										(prevEntSig != nil && prevEntSig.Peek() != nil)
									fadeOutWallpaper()
									if hadWall {
										bumpSignal(a.sig.revWallpaper)
									}
								}
							}
						}
					})
				}
				var ent *wallpaperEntry
				decodedFromRaw := false
				if artCache != nil {
					if raw, ok := artCache.PeekBytes(tpl); ok {
						ent = a.wallpapers.getEntryFromBytes(cacheKey, raw, false, onAlbumReady)
						decodedFromRaw = true
					}
				}
				if !decodedFromRaw {
					var albumFetch func(context.Context, string) ([]byte, error)
					if artCache != nil {
						albumFetch = func(ctx context.Context, _ string) ([]byte, error) {
							return artCache.FetchBytes(ctx, tpl, 256)
						}
					}
					ent, _ = a.wallpapers.getEntry(cacheKey, albumFetch, tpl, false, onAlbumReady)
				}
				var sharp ui.ImageSource
				if initBlur <= 0 {
					sig, rel := a.holdArt(initTarget.url, 600)
					heldSig, heldRel = sig, rel
					initHeld = sig
					if sig != nil {
						sharp = sig.Peek()
					}
					if sharp == nil {
						for _, px := range []int{1200, 768, 512, 256, 128, 64} {
							if src := a.peekArt(initTarget.url, px); src != nil {
								sharp = src
								break
							}
						}
					}
				}
				if a.wallpapers.hasImage(ent) {
					if sharp == nil {
						sharp = a.wallpapers.entryImage(ent)
					}
					if a.wallpapers.hasSmall(ent) && (initBlur > 0 || sharp == nil) {
						if a.wallpapers.requestBlur(ent, initBlur, blurDone) == nil {
							c.Post(func() {
								if alive {
									present(id, sharp, ent, true)
								}
							})
							return
						}
					}
					currID = id
					initImg = sharp
					initEnt = ent
				} else if sharp != nil && initBlur <= 0 {
					currID = id
					initImg = sharp
				}
			}
		}
		seedInitialWallpaper()

		initBlend := wallBlend{}
		if initImg != nil || initEnt != nil {
			initBlend = wallBlend{currStart: 1, currTarget: 1}
		}
		heldSigRef := ui.NewSignal(initHeld)
		currImgSig = ui.NewSignal(initImg)
		currEntSig = ui.NewSignal(initEnt)
		prevImgSig = ui.NewSignal[ui.ImageSource](nil)
		prevEntSig = ui.NewSignal[*wallpaperEntry](nil)
		blendSig := ui.NewSignal(initBlend)
		fadeAnim := ui.NewAnimated(1, wallpaperCrossfade)

		weightsAt := func(b wallBlend, t float32) (wPrev, wCurr float32) {
			t = max(0, min(1, t))
			wPrev = max(0, min(1, b.prevStart*(1-t)))
			wCurr = max(0, min(1, b.currStart+(b.currTarget-b.currStart)*t))
			if sum := wPrev + wCurr; sum > 1 {
				inv := 1 / sum
				wPrev *= inv
				wCurr *= inv
			}
			return wPrev, wCurr
		}
		liveWeights := func() (wPrev, wCurr float32) {
			b := blendSig.Get()
			t := fadeAnim.Peek()
			if !fadeAnim.Settled() {
				t = fadeAnim.Get()
			}
			return weightsAt(b, t)
		}
		peekWeights := func() (wPrev, wCurr float32) {
			return weightsAt(blendSig.Peek(), fadeAnim.Peek())
		}

		veilMemo := ui.NewMemo(func() style.Color {
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			th := a.activeThemeDef()
			dark := a.isDark(c)
			rk := a.rawTokens(c)
			dim := ThemeBackgroundDim(th, dark)
			if bg := th.BackgroundFor(dark); bg != nil && bg.Mode == "album" {
				ce := currEntSig.Get()
				pe := prevEntSig.Get()
				wPrev, wCurr := liveWeights()
				var currStats, prevStats wallpaperEntry
				var currPtr, prevPtr *wallpaperEntry
				if ce != nil {
					currStats = a.wallpapers.entryStats(ce)
					currPtr = &currStats
				}
				if pe != nil {
					prevStats = a.wallpapers.entryStats(pe)
					prevPtr = &prevStats
				}
				dim = adaptiveAlbumVeilDimBlended(dim, prevPtr, wPrev, currPtr, wCurr, rk)
			}
			return rk.Ground.Alpha(dim)
		})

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
			if alive && heldSigRef.Peek() != nil {
				heldSigRef.Set(nil)
			}
		}
		ui.OnCleanup(func() {
			alive = false
			releaseActiveHold(false)
			releasePrevHold()
		})

		showReady := func(id wallID, img ui.ImageSource, ent *wallpaperEntry, initial bool) {
			if img == nil && ent != nil {
				img = a.wallpapers.entryImage(ent)
			}
			if img == nil && ent == nil {
				return
			}
			if id == currID && blendSig.Peek().currTarget > 0.5 {
				if img != nil && currImgSig.Peek() != img {
					currImgSig.Set(img)
				}
				if ent != nil && currEntSig.Peek() != ent {
					currEntSig.Set(ent)
				}
				return
			}
			instant := !a.PageMotion || ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
			if initial || instant {
				currID, prevID, fadingCurrID = id, wallID{}, wallID{}
				currImgSig.Set(img)
				currEntSig.Set(ent)
				prevImgSig.Set(nil)
				prevEntSig.Set(nil)
				releasePrevHold()
				blendSig.Set(wallBlend{prevStart: 0, currStart: 1, currTarget: 1})
				fadeAnim.Jump(1)
				return
			}
			wPrev, wCurr := peekWeights()
			prvImg, prvEnt := prevImgSig.Peek(), prevEntSig.Peek()
			curImg, curEnt := currImgSig.Peek(), currEntSig.Peek()
			hasPrev := (prvImg != nil || prvEnt != nil) && wPrev > 0.001
			hasCurr := (curImg != nil || curEnt != nil) && wCurr > 0.001

			// Returning to the layer currently fading out in prev: reverse smoothly
			// from its exact live weight without jumping.
			if hasPrev && id == prevID {
				if hasCurr {
					oldID := currID
					if oldID == (wallID{}) {
						oldID = fadingCurrID
					}
					prevID = oldID
					prevImgSig.Set(curImg)
					prevEntSig.Set(curEnt)
					currID, fadingCurrID = id, wallID{}
					currImgSig.Set(img)
					currEntSig.Set(ent)
					blendSig.Set(wallBlend{prevStart: wCurr, currStart: wPrev, currTarget: 1})
				} else {
					prevID = wallID{}
					prevImgSig.Set(nil)
					prevEntSig.Set(nil)
					releasePrevHold()
					currID, fadingCurrID = id, wallID{}
					currImgSig.Set(img)
					currEntSig.Set(ent)
					blendSig.Set(wallBlend{prevStart: 0, currStart: wPrev, currTarget: 1})
				}
				fadeAnim.Jump(0)
				fadeAnim.Animate(1, a.tune.slowed(wallpaperCrossfade))
				return
			}

			// Returning to the cover currently fading out in curr (mid-dual-fade-out).
			if hasCurr && id == fadingCurrID {
				currID, fadingCurrID = id, wallID{}
				currImgSig.Set(img)
				currEntSig.Set(ent)
				if hasPrev {
					blendSig.Set(wallBlend{prevStart: wPrev, currStart: wCurr, currTarget: 1})
				} else {
					prevID = wallID{}
					prevImgSig.Set(nil)
					prevEntSig.Set(nil)
					releasePrevHold()
					blendSig.Set(wallBlend{prevStart: 0, currStart: wCurr, currTarget: 1})
				}
				fadeAnim.Jump(0)
				fadeAnim.Animate(1, a.tune.slowed(wallpaperCrossfade))
				return
			}

			// Clean reveal from solid Ground when nothing is visible.
			if !hasPrev && !hasCurr {
				currID, prevID, fadingCurrID = id, wallID{}, wallID{}
				currImgSig.Set(img)
				currEntSig.Set(ent)
				prevImgSig.Set(nil)
				prevEntSig.Set(nil)
				releasePrevHold()
				blendSig.Set(wallBlend{prevStart: 0, currStart: 0, currTarget: 1})
				fadeAnim.Jump(0)
				fadeAnim.Animate(1, a.tune.slowed(wallpaperReveal))
				return
			}

			// Crossfade to a new cover while preserving the stronger currently-visible
			// layer at its exact live weight (never dropping a mid-fade-out layer or
			// snapping a partial layer back to full intensity).
			if hasCurr && (!hasPrev || wCurr >= wPrev) {
				oldID := currID
				if oldID == (wallID{}) {
					oldID = fadingCurrID
				}
				prevID = oldID
				prevImgSig.Set(curImg)
				prevEntSig.Set(curEnt)
				blendSig.Set(wallBlend{prevStart: wCurr, currStart: 0, currTarget: 1})
			} else {
				blendSig.Set(wallBlend{prevStart: wPrev, currStart: 0, currTarget: 1})
			}
			currID, fadingCurrID = id, wallID{}
			currImgSig.Set(img)
			currEntSig.Set(ent)
			fadeAnim.Jump(0)
			fadeAnim.Animate(1, a.tune.slowed(wallpaperCrossfade))
		}

		type readyKey struct {
			req    *pendingCover
			target wallTarget
			blur   float32
			rev    uint64
		}
		ui.Watch(func() readyKey {
			req := pending.Get()
			if req == nil {
				return readyKey{}
			}
			return readyKey{
				req:    req,
				target: targetMemo.Get(),
				blur:   blurMemo.Get(),
				rev:    blurRev.Get(),
			}
		}, func(next, _ readyKey) {
			req := next.req
			if req == nil || req.id.mode != next.target.mode || req.id.key != next.target.key {
				return
			}
			if a.wallpapers.hasSmall(req.ent) && (next.blur > 0 || req.img == nil) {
				if a.wallpapers.requestBlur(req.ent, next.blur, blurDone) == nil {
					return
				}
			}
			pending.Set(nil)
			showReady(req.id, req.img, req.ent, req.initial)
		})

		ui.Watch(fadeAnim.Settled, func(settled, _ bool) {
			if !settled || fadeAnim.Peek() < 0.999 {
				return
			}
			releasePrevHold()
			if prevImgSig.Peek() != nil || prevEntSig.Peek() != nil {
				prevID = wallID{}
				prevImgSig.Set(nil)
				prevEntSig.Set(nil)
			}
			b := blendSig.Peek()
			if b.currTarget <= 0.001 {
				releaseActiveHold(false)
				currID, fadingCurrID = wallID{}, wallID{}
				if currImgSig.Peek() != nil {
					currImgSig.Set(nil)
				}
				if currEntSig.Peek() != nil {
					currEntSig.Set(nil)
				}
				blendSig.Set(wallBlend{})
			} else if b.prevStart != 0 || b.currStart != 1 || b.currTarget != 1 {
				blendSig.Set(wallBlend{prevStart: 0, currStart: 1, currTarget: 1})
			}
		})

		clearWallpaper = func() {
			pending.Set(nil)
			releasePrevHold()
			currID, prevID, fadingCurrID = wallID{}, wallID{}, wallID{}
			currImgSig.Set(nil)
			prevImgSig.Set(nil)
			currEntSig.Set(nil)
			prevEntSig.Set(nil)
			blendSig.Set(wallBlend{})
			fadeAnim.Jump(1)
		}

		fadeOutWallpaper = func() {
			pending.Set(nil)
			curImg, curEnt := currImgSig.Peek(), currEntSig.Peek()
			prvImg, prvEnt := prevImgSig.Peek(), prevEntSig.Peek()
			wPrev, wCurr := peekWeights()
			hasPrev := (prvImg != nil || prvEnt != nil) && wPrev > 0.001
			hasCurr := (curImg != nil || curEnt != nil) && wCurr > 0.001
			if !hasPrev && !hasCurr {
				releaseActiveHold(false)
				clearWallpaper()
				return
			}
			instant := !a.PageMotion || ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
			if instant {
				releaseActiveHold(false)
				clearWallpaper()
				return
			}
			if hasPrev && hasCurr {
				// Mid-crossfade stop: keep both layers at their live blend weights
				// and fade them proportionally toward Ground with zero jump.
				if currID != (wallID{}) {
					fadingCurrID = currID
				}
				currID = wallID{}
				blendSig.Set(wallBlend{prevStart: wPrev, currStart: wCurr, currTarget: 0})
				fadeAnim.Jump(0)
				fadeAnim.Animate(1, a.tune.slowed(wallpaperCrossfade))
				return
			}
			if hasCurr {
				// Mid-reveal or settled cover stop: keep its exact live weight wCurr
				// (never jumping back to full intensity 1.0).
				releaseActiveHold(true)
				prevID = currID
				if prevID == (wallID{}) {
					prevID = fadingCurrID
				}
				fadingCurrID = wallID{}
				prevImgSig.Set(curImg)
				prevEntSig.Set(curEnt)
				currID = wallID{}
				currImgSig.Set(nil)
				currEntSig.Set(nil)
				blendSig.Set(wallBlend{prevStart: wCurr, currStart: 0, currTarget: 0})
				fadeAnim.Jump(0)
				fadeAnim.Animate(1, a.tune.slowed(wallpaperCrossfade))
				return
			}
			// Already fading out prev alone: continue from its current weight.
			releaseActiveHold(false)
			fadingCurrID = wallID{}
			currID = wallID{}
			currImgSig.Set(nil)
			currEntSig.Set(nil)
			blendSig.Set(wallBlend{prevStart: wPrev, currStart: 0, currTarget: 0})
			fadeAnim.Jump(0)
			fadeAnim.Animate(1, a.tune.slowed(wallpaperCrossfade))
		}

		syncTarget := func(t wallTarget, force, initial bool) {
			needSharp := blurMemo.Peek() <= 0
			if !force && t == lastTarget {
				return
			}
			prevTarget := lastTarget
			lastTarget = t
			if prevTarget.mode != t.mode || prevTarget.key != t.key || prevTarget.url != t.url {
				switch prevTarget.mode {
				case "image":
					if prevTarget.url != "" {
						a.wallpapers.clearError(prevTarget.url)
					}
				case "album":
					if prevTarget.key != "" {
						a.wallpapers.clearError("album:" + prevTarget.key)
					}
				}
				switch t.mode {
				case "image":
					if t.url != "" {
						a.wallpapers.clearError(t.url)
					}
				case "album":
					if t.key != "" {
						a.wallpapers.clearError("album:" + t.key)
					}
				}
			}
			id := wallID{mode: t.mode, key: t.key}
			switch t.mode {
			case "image":
				releaseActiveHold(true)
				if t.url == "" {
					clearWallpaper()
					a.setWallpaperErr("", "")
					return
				}
				if !isValidWallpaperURL(t.url) {
					clearWallpaper()
					a.setWallpaperErr(t.url, locales.SettingsThemeInvalidURL())
					return
				}
				var fetchFn func(context.Context, string) ([]byte, error)
				if a.Store != nil && a.Store.Client() != nil && strings.HasPrefix(t.url, a.Store.Client().Base()) {
					cl := a.Store.Client()
					fetchFn = cl.FetchThemeAssetBytes
				}
				u := t.url
				needFull := blurMemo.Peek() <= 0
				ent, cachedErr := a.wallpapers.getEntry(u, fetchFn, u, needFull, func() {
					c.Post(func() {
						if !alive {
							return
						}
						cur := ui.Untrack(targetMemo.Get)
						if cur.mode == "image" && cur.url == u {
							ready, errText := a.wallpapers.getCached(u)
							if a.wallpapers.hasImage(ready) {
								if a.wallpapers.entryFullErr(ready) != "" && blurMemo.Peek() <= 0 && a.wallpapers.entryBitmap(ready) == nil {
									a.setWallpaperErr(u, locales.SettingsThemeWallpaperLoadFailed())
								} else {
									a.setWallpaperErr("", "")
								}
								bumpSignal(blurRev)
								present(wallID{mode: cur.mode, key: cur.key}, a.wallpapers.entryImage(ready), ready, false)
							} else if errText != "" {
								clearWallpaper()
								a.setWallpaperErr(u, locales.SettingsThemeWallpaperLoadFailed())
							}
						}
						bumpSignal(a.sig.revWallpaper)
					})
				})
				if a.wallpapers.hasImage(ent) {
					if a.wallpapers.entryFullErr(ent) != "" && needFull && a.wallpapers.entryBitmap(ent) == nil {
						a.setWallpaperErr(u, locales.SettingsThemeWallpaperLoadFailed())
					} else {
						a.setWallpaperErr("", "")
					}
					present(id, a.wallpapers.entryImage(ent), ent, initial)
				} else if cachedErr != "" {
					clearWallpaper()
					a.setWallpaperErr(u, locales.SettingsThemeWallpaperLoadFailed())
				}
			case "album":
				if t.url == "" {
					hadWallpaper := currImgSig.Peek() != nil || currEntSig.Peek() != nil || prevImgSig.Peek() != nil || prevEntSig.Peek() != nil
					fadeOutWallpaper()
					if hadWallpaper {
						bumpSignal(a.sig.revWallpaper)
					}
					return
				}
				wPrevNow, wCurrNow := peekWeights()
				keepHold := !(prevHeldRel != nil && wPrevNow > wCurrNow)
				releaseActiveHold(keepHold)
				// Populate the high-precision float thumbnail cache for zero-banding
				// 16-bit Gaussian blur rendering. Prefer already-fetched cover bytes
				// in a.Art's RAM cache so opening an album from Search/Queue/Library
				// starts crossfading immediately without a redundant HTTP fetch.
				cacheKey := "album:" + t.key
				tpl := t.url
				artCache := a.Art
				onAlbumReady := func() {
					c.Post(func() {
						if !alive {
							return
						}
						cur := ui.Untrack(targetMemo.Get)
						if cur.mode == "album" && cur.key == t.key {
							ready, errText := a.wallpapers.getCached(cacheKey)
							if a.wallpapers.hasImage(ready) {
								present(wallID{mode: cur.mode, key: cur.key}, a.wallpapers.entryImage(ready), ready, false)
								if a.wallpapers.entryStats(ready).hasStats {
									bumpSignal(a.sig.revWallpaper)
								}
							} else if errText != "" {
								hasSharp := blurMemo.Peek() <= 0 && heldSig != nil && heldSig.Peek() != nil
								if !hasSharp {
									hadWall := currImgSig.Peek() != nil || currEntSig.Peek() != nil || prevImgSig.Peek() != nil || prevEntSig.Peek() != nil
									fadeOutWallpaper()
									if hadWall {
										bumpSignal(a.sig.revWallpaper)
									}
								}
							}
						}
					})
				}
				var (
					ent       *wallpaperEntry
					cachedErr string
				)
				decodedFromRaw := false
				if artCache != nil {
					if raw, ok := artCache.PeekBytes(tpl); ok {
						ent = a.wallpapers.getEntryFromBytes(cacheKey, raw, false, onAlbumReady)
						decodedFromRaw = true
					}
				}
				if !decodedFromRaw {
					var albumFetch func(context.Context, string) ([]byte, error)
					if artCache != nil {
						albumFetch = func(ctx context.Context, _ string) ([]byte, error) {
							return artCache.FetchBytes(ctx, tpl, 256)
						}
					}
					ent, cachedErr = a.wallpapers.getEntry(cacheKey, albumFetch, tpl, false, onAlbumReady)
				}
				// Only hold the 600px sharp bitmap when blur == 0; blurred Album Glass
				// renders directly from the 16-bit float thumbnail without needing 600px.
				var sharp ui.ImageSource
				if needSharp {
					sig, rel := a.holdArt(t.url, 600)
					heldSig, heldRel = sig, rel
					heldSigRef.Set(sig)
					if sig != nil {
						sharp = sig.Peek()
					}
					if sharp == nil {
						for _, px := range []int{1200, 768, 512, 256, 128, 64} {
							if src := a.peekArt(t.url, px); src != nil {
								sharp = src
								break
							}
						}
					}
				}
				if a.wallpapers.hasImage(ent) {
					if sharp == nil {
						sharp = a.wallpapers.entryImage(ent)
					}
					present(id, sharp, ent, initial)
				} else if sharp != nil && needSharp {
					present(id, sharp, nil, initial)
				} else if cachedErr != "" {
					hadWall := currImgSig.Peek() != nil || currEntSig.Peek() != nil || prevImgSig.Peek() != nil || prevEntSig.Peek() != nil
					fadeOutWallpaper()
					if hadWall {
						bumpSignal(a.sig.revWallpaper)
					}
				}
			default:
				releaseActiveHold(false)
				clearWallpaper()
			}
		}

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
			if src != nil && lastTarget.mode == "album" && lastTarget.url != "" && lastTarget.key != "" {
				wk := wallID{mode: lastTarget.mode, key: lastTarget.key}
				var ent *wallpaperEntry
				if wk == currID {
					ent = currEntSig.Peek()
				} else {
					if curP := pending.Peek(); curP != nil && curP.id == wk {
						ent = curP.ent
					}
					if ent == nil && wk.key != "" {
						ent, _ = a.wallpapers.getCached("album:" + wk.key)
					}
				}
				if wk == currID || blurMemo.Peek() <= 0 {
					present(wk, src, ent, false)
				}
			}
		})

		// When the user lowers blur to 0 on a lazily decoded image wallpaper,
		// decode its full-res bitmap off-main-thread without flashing blank.
		type fullReq struct {
			zeroBlur bool
			ent      *wallpaperEntry
		}
		ui.Watch(func() fullReq {
			return fullReq{zeroBlur: blurMemo.Get() <= 0, ent: currEntSig.Get()}
		}, func(next, _ fullReq) {
			if !next.zeroBlur {
				if cur := ui.Untrack(targetMemo.Get); cur.mode == "image" && cur.url == a.wallpaperErrURL && next.ent != nil && a.wallpapers.entryKey(next.ent) == cur.key && a.wallpapers.hasSmall(next.ent) && a.wallpapers.entryFullErr(next.ent) != "" {
					a.setWallpaperErr("", "")
				}
				return
			}
			if lastTarget.mode == "album" && heldSig == nil && lastTarget.url != "" {
				syncTarget(lastTarget, true, false)
				return
			}
			if next.ent == nil || currImgSig.Peek() != nil {
				return
			}
			if bmp := a.wallpapers.entryBitmap(next.ent); bmp != nil {
				currImgSig.Set(bmp)
				return
			}
			ent := next.ent
			if a.wallpapers.entryFullErr(ent) != "" {
				if cur := ui.Untrack(targetMemo.Get); cur.mode == "image" {
					a.setWallpaperErr(cur.url, locales.SettingsThemeWallpaperLoadFailed())
				}
				return
			}
			a.wallpapers.ensureFull(ent, func() {
				c.Post(func() {
					if !alive || currEntSig.Peek() != ent {
						return
					}
					if bmp := a.wallpapers.entryBitmap(ent); bmp != nil {
						a.setWallpaperErr("", "")
						currImgSig.Set(bmp)
						bumpSignal(blurRev)
					} else if a.wallpapers.entryFullErr(ent) != "" && blurMemo.Peek() <= 0 {
						if cur := ui.Untrack(targetMemo.Get); cur.mode == "image" {
							a.setWallpaperErr(cur.url, locales.SettingsThemeWallpaperLoadFailed())
						}
					}
				})
			})
		})

		useBlur16 := ui.NewMemo(func() bool {
			ent := currEntSig.Get()
			if a.wallpapers.hasSmall(ent) {
				// Stay on the 16-bit shader while blur > 0, or while full-res bmp
				// finishes lazy decoding after dragging blur down to 0.
				return blurMemo.Get() > 0 || currImgSig.Get() == nil
			}
			// Keep fading out on the 16-bit shader when clearing back to Ground.
			if prev := prevEntSig.Get(); a.wallpapers.hasSmall(prev) {
				return blurMemo.Get() > 0 || prevImgSig.Get() == nil
			}
			return false
		})

		ui.Box().Key("wallpaper-layer").Style(
			style.Position(style.Absolute),
			style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
			style.Overflow(style.Clip),
			style.Background(adaptiveInk.Ground),
		).PassThrough(true).Children(func() {
			// Sharp (blur == 0) path or transient fallback while float thumbnail decodes.
			ui.Show(func() bool { return !useBlur16.Get() }, func() {
				ui.Image(prevImgSig).Fit(ui.Cover).Key("wallpaper-prev").Style(
					style.Position(style.Absolute),
					style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					style.Opacity(func() float32 {
						if prevImgSig.Get() == nil {
							return 0
						}
						wPrev, wCurr := liveWeights()
						if wPrev <= 0.0005 {
							return 0
						}
						rem := 1 - wCurr
						if rem <= 0.0005 {
							return 0
						}
						return min(float32(1), wPrev/rem)
					}),
				)
				ui.Image(currImgSig).Fit(ui.Cover).Key("wallpaper-curr").Style(
					style.Position(style.Absolute),
					style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					style.Opacity(func() float32 {
						if currImgSig.Get() == nil {
							return 0
						}
						_, wCurr := liveWeights()
						return wCurr
					}),
				)
				veil := ui.Box().Key("wallpaper-veil-flat").Style(
					style.Position(style.Absolute),
					style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
				)
				values := wallpaperDim.NewValues()
				ui.Effect(func() {
					tint := veilMemo.Get()
					if tint.A == 0 || (currImgSig.Get() == nil && prevImgSig.Get() == nil) {
						veil.Draw(nil)
						return
					}
					if c.PreparingGPU() {
						veil.Draw(func(p *ui.Painter, r ui.Rect) { p.Fill(r, tint, 0) })
						veil.Repaint()
						return
					}
					values.Color(wallpaperDimVeil, tint)
					veil.Draw(func(p *ui.Painter, r ui.Rect) {
						wallpaperDim.Draw(p, r, shader.Options{Values: values})
					})
					veil.Repaint()
				})
			}, func() {
				// True 16-bit blurred wallpaper + float32 weighted blend + veil + IGN
				// dither. Draw directly to the main pass while fading so every fade
				// step stays float32-dithered without reallocating a cache FBO per frame;
				// switch to a cached static layer once settled so steady frames pay zero
				// shader cost.
				fadeSettled := ui.NewMemo(func() bool {
					b := blendSig.Get()
					return fadeAnim.Settled() && fadeAnim.Peek() >= 0.999 && b.prevStart == 0 && b.currTarget > 0.5 && prevEntSig.Get() == nil && currEntSig.Get() != nil
				})
				drawBlur16 := func(p *ui.Painter, r ui.Rect, values *shader.Values, currPair, prevPair *blur16Pair, veil style.Color, wPrev, wCurr float32) {
					if prevPair == nil {
						wPrev = 0
					}
					if currPair == nil {
						wCurr = 0
					}
					if wPrev <= 0.0005 && wCurr <= 0.0005 {
						return
					}
					ref := currPair
					if ref == nil {
						ref = prevPair
					}
					imgs := [4]*ui.Bitmap{ref.hi, ref.lo, ref.hi, ref.lo}
					currMap := coverTexMap(r, ref.hi)
					prevMap := currMap
					if prevPair != nil {
						imgs[0], imgs[1] = prevPair.hi, prevPair.lo
						prevMap = coverTexMap(r, prevPair.hi)
					}
					if currPair != nil {
						imgs[2], imgs[3] = currPair.hi, currPair.lo
						currMap = coverTexMap(r, currPair.hi)
					}
					values.Color(wallpaperBlur16Veil, veil).
						Float(wallpaperBlur16PrevWeight, wPrev).
						Float(wallpaperBlur16CurrWeight, wCurr).
						Vec4(wallpaperBlur16PrevMap, prevMap[0], prevMap[1], prevMap[2], prevMap[3]).
						Vec4(wallpaperBlur16CurrMap, currMap[0], currMap[1], currMap[2], currMap[3])
					wallpaperBlur16Shader.Draw(p, r, shader.Options{Values: values, Images: imgs})
				}
				ui.Show(fadeSettled.Get, func() {
					canvas := ui.Box().Key("wallpaper-blur16").Style(
						style.Position(style.Absolute),
						style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					).Cache()
					values := wallpaperBlur16Shader.NewValues()
					var pair *blur16Pair
					var veil style.Color
					ui.Effect(func() {
						_ = blurRev.Get()
						ent := currEntSig.Get()
						next := a.wallpapers.requestBlur(ent, blurMemo.Get(), blurDone)
						if next == nil && ent != nil {
							return
						}
						tint := veilMemo.Get()
						if next != pair || tint != veil {
							pair, veil = next, tint
							canvas.Cache()
							canvas.Repaint()
						}
					})
					canvas.Draw(func(p *ui.Painter, r ui.Rect) {
						drawBlur16(p, r, values, pair, nil, veil, 0, 1)
					})
				}, func() {
					canvas := ui.Box().Key("wallpaper-blur16-fade").Style(
						style.Position(style.Absolute),
						style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					)
					values := wallpaperBlur16Shader.NewValues()
					var currPair, prevPair *blur16Pair
					var veil style.Color
					ui.Effect(func() {
						_ = blurRev.Get()
						blur := blurMemo.Get()
						ce := currEntSig.Get()
						if next := a.wallpapers.requestBlur(ce, blur, blurDone); next != nil || ce == nil {
							currPair = next
						}
						pe := prevEntSig.Get()
						if nextPrev := a.wallpapers.requestBlur(pe, blur, blurDone); nextPrev != nil || pe == nil {
							prevPair = nextPrev
						}
						veil = veilMemo.Get()
						_ = blendSig.Get()
						_ = fadeAnim.Get()
						canvas.Repaint()
					})
					canvas.Draw(func(p *ui.Painter, r ui.Rect) {
						wPrev, wCurr := peekWeights()
						drawBlur16(p, r, values, currPair, prevPair, veil, wPrev, wCurr)
					})
				})
			})
		})
	})
}
