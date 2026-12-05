package ui

import (
	"image"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/internal/client"
	"amdl/internal/domain"
)

const tagMorphSubprocessEnv = "AMDL_TEST_TAGMORPH_REGISTERED_FONTS"

// TestTagSpanMatchesTagTextFont verifies that tagSpan uses MonoFont in Latin
// locales and the system UI font in CJK locales, matching tagText.
func TestTagSpanMatchesTagTextFont(t *testing.T) {
	for _, tc := range []struct {
		locale   string
		wantFont string
	}{
		{locale: "en", wantFont: MonoFont},
		{locale: "zh-Hans", wantFont: ""},
		{locale: "zh-Hant", wantFont: ""},
		{locale: "ja", wantFont: ""},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			setTestLocale(t, tc.locale)
			var got ui.Span
			tt := ui.NewTester(func(c *ui.Context) {
				got = tagSpan(c, "ALAC 24/96")
			}, 120, 40)
			tt.SetLocale(tc.locale)
			tt.Frame()
			if got.Font != tc.wantFont || got.Size != 10 || got.Weight != 600 || got.Features != "tnum" {
				t.Fatalf("locale %q: tagSpan = %+v, want Font=%q Size=10 Weight=600 Features=\"tnum\"", tc.locale, got, tc.wantFont)
			}
		})
	}
}

// TestTagMorphWithRegisteredFonts runs the font-registered tagMorph pixel and
// flight checks in a child test process so RegisterFonts does not mutate the
// global MyGo font registry seen by unrelated tests in package ui.
func TestTagMorphWithRegisteredFonts(t *testing.T) {
	if os.Getenv(tagMorphSubprocessEnv) == "1" {
		if err := RegisterFonts(); err != nil {
			t.Fatalf("RegisterFonts: %v", err)
		}
		t.Run("EndpointParity", runTagMorphMatchesRenderedFontAcrossLocales)
		t.Run("QueueHeroFlightCJK", runQueueHeroTagMorphFlightInCJK)
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestTagMorphWithRegisteredFonts$", "-test.v")
	cmd.Env = append(os.Environ(), tagMorphSubprocessEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tagMorph registered-fonts subprocess failed: %v\n%s", err, out)
	}
}

// runTagMorphMatchesRenderedFontAcrossLocales guards against the regression
// where tagMorph measured piece positions and widths with MonoFont while
// tagText switched to the system UI font in CJK locales (zh-Hans, zh-Hant, ja),
// causing "ALAC" to ellipsize to "AL..." and "kHz" to clip at the right edge
// during Queue hero <-> Album detail flights.
func runTagMorphMatchesRenderedFontAcrossLocales(t *testing.T) {
	const (
		fromTag = "ALAC 24/96"
		toTag   = "ALAC 24-bit · 96 kHz"
	)

	for _, locale := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		t.Run(locale, func(t *testing.T) {
			setTestLocale(t, locale)
			k := &LightTokens

			var (
				srcBox, dstBox ui.Rect
				measured       map[string]float32
				curT           float32
			)
			const (
				rowX     = 20
				restSrcY = 20
				morphY   = 56
				restDstY = 92
			)

			view := func(c *ui.Context) {
				fg := ui.Hex("#1a1f2b")
				ui.Box(c).Fill().Background(ui.Hex("#f4f6f9")).Children(func() {
					sEl := tag(c.Key("rest-src"), k, fromTag, true, fg).Absolute().Left(rowX).Top(restSrcY)
					srcBox = sEl.LayoutBounds()

					dEl := tag(c.Key("rest-dst"), k, toTag, true, fg).Absolute().Left(rowX).Top(restDstY)
					dstBox = dEl.LayoutBounds()

					if srcBox.W > 0 && dstBox.W > 0 {
						box, ink := tagBox(c.Key("morph-box"), k, 1, fg)
						box.Absolute().Left(rowX).Top(morphY).Width(lerp(srcBox.W, dstBox.W, curT)).Clip()
						box.Children(func() {
							ui.Box(c.Key("words")).Absolute().Left(6).Top(0).Bottom(0).Width(max(srcBox.W, dstBox.W)).AlignItems(ui.Center).
								Children(func() {
									tagMorph(c, fromTag, toTag, curT, ink)
								})
						})
					}

					// Measure rendered piece widths using the exact font tagText renders.
					measured = map[string]float32{}
					for _, word := range []string{"ALAC", "24", "96", "bit", "kHz", fromTag, toTag} {
						w, _ := c.MeasureText(0, tagSpan(c, word))
						measured[word] = w
					}
				})
			}

			tt := ui.NewTester(view, 260, 140)
			tt.SetScale(2)
			tt.SetLocale(locale)
			tt.Frame()
			tt.Frame()

			if srcBox.W <= 0 || dstBox.W <= 0 {
				t.Fatalf("resting tag boxes not laid out: src=%+v dst=%+v", srcBox, dstBox)
			}

			checkEndpoint := func(name string, tv float32, restRect ui.Rect, words []string) {
				t.Helper()
				curT = tv
				tt.Frame()
				tt.Frame()

				for _, w := range words {
					r, ok := tt.Find(w)
					if !ok {
						t.Fatalf("%s (t=%.1f): piece %q not found in %q", name, tv, w, tt.Texts())
					}
					wantW := measured[w]
					if r.W+0.5 < wantW {
						t.Errorf("%s (t=%.1f): piece %q width %.2f < rendered text width %.2f (will ellipsize)", name, tv, w, r.W, wantW)
					}
					boxRight := float32(rowX) + restRect.W - 4
					if r.X+r.W > boxRight+1.5 {
						t.Errorf("%s (t=%.1f): piece %q right edge %.2f overflows tagBox right %.2f (will clip)", name, tv, w, r.X+r.W, boxRight)
					}
				}

				img := tt.Image()
				scale := 2
				wPx := int(restRect.W) * scale
				hPx := int(restRect.H) * scale
				rRest := image.Rect(rowX*scale, int(restRect.Y)*scale, rowX*scale+wPx, int(restRect.Y)*scale+hPx)
				rMorph := image.Rect(rowX*scale, morphY*scale, rowX*scale+wPx, morphY*scale+hPx)
				diffPx, totalPx := 0, 0
				for dy := 0; dy < hPx; dy++ {
					for dx := 0; dx < wPx; dx++ {
						p1 := img.RGBAAt(rRest.Min.X+dx, rRest.Min.Y+dy)
						p2 := img.RGBAAt(rMorph.Min.X+dx, rMorph.Min.Y+dy)
						totalPx++
						if absDiffU8(p1.R, p2.R) > 18 || absDiffU8(p1.G, p2.G) > 18 || absDiffU8(p1.B, p2.B) > 18 {
							diffPx++
						}
					}
				}
				diffRatio := float64(diffPx) / float64(max(1, totalPx))
				if diffRatio > 0.03 {
					t.Errorf("%s (t=%.1f): morph render diverges from resting tag: %d/%d pixels (%.1f%% > 3%%)", name, tv, diffPx, totalPx, diffRatio*100)
				}
			}

			checkEndpoint("start", 0, srcBox, []string{"ALAC", "24", "96"})
			checkEndpoint("end", 1, dstBox, []string{"ALAC", "24", "bit", "96", "kHz"})
		})
	}
}

// runQueueHeroTagMorphFlightInCJK exercises the real Queue hero -> Album page
// -> Queue hero flight in zh-Hans with embedded MonoFont registered, verifying
// that mid-flight quality tag pieces keep their full rendered width and never
// ellipsize or overflow their tagBox in either direction.
func runQueueHeroTagMorphFlightInCJK(t *testing.T) {
	setTestLocale(t, "zh-Hans")

	var alacWantW float32
	measureTT := ui.NewTester(func(c *ui.Context) {
		alacWantW, _ = c.MeasureText(0, tagSpan(c, "ALAC"))
	}, 100, 40)
	measureTT.SetLocale("zh-Hans")
	measureTT.Frame()
	if alacWantW <= 0 {
		t.Fatalf("failed to measure ALAC width in zh-Hans")
	}

	a, _ := newTestApp(remoteSettings())
	a.Theme = "light"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Screen = ScreenQueue
	s := a.Store
	job := domain.Job{
		ID:             "j-michi",
		Type:           "album",
		Status:         domain.JobCompleted,
		Input:          "https://music.apple.com/cn/album/1770000001",
		ResourceKind:   domain.ResourceAlbum,
		ResourceID:     "1770000001",
		Title:          "跡暖空",
		ArtistName:     "MyGO!!!!!",
		TotalItems:     12,
		CompletedItems: 12,
		Storefront:     "cn",
		UpdatedAt:      time.Now(),
	}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job}})
	s.Job("j-michi").Items = []domain.JobItem{
		{ID: "i-1", JobID: "j-michi", Index: 1, Title: "歩拾道", Codec: "alac", BitDepth: 24, SampleRate: 96000, Status: domain.ItemCompleted, DurationMS: 262000, FileSize: 105400000},
	}

	tt := ui.NewTester(a.View, 1100, 720)
	tt.SetScale(2)
	tt.SetLocale("zh-Hans")
	tt.Frame()
	tt.Frame()

	if !tt.HasText("ALAC 24/96") {
		t.Fatalf("queue hero missing quality tag ALAC 24/96: %q", tt.Texts())
	}

	checkFlight := func(dir string) {
		t.Helper()
		sawMorph := false
		for frame := 0; frame < 90; frame++ {
			tt.Advance(filmFrame)
			if !a.fly.moving {
				break
			}
			if a.fly.paired[partTag] != morphs {
				continue
			}
			sawMorph = true
			rAlac, ok := tt.Find("ALAC")
			if !ok {
				t.Fatalf("%s frame %d: ALAC piece missing during tag morph", dir, frame)
			}
			if rAlac.W+0.5 < alacWantW {
				t.Errorf("%s frame %d (q=%.2f): ALAC box width %.2f < rendered width %.2f (will ellipsize)", dir, frame, a.fly.q, rAlac.W, alacWantW)
			}
		}
		if !sawMorph {
			t.Fatalf("%s: expected quality tag to morph during flight", dir)
		}
		if a.fly.moving {
			t.Fatalf("%s: flight did not settle within 90 frames", dir)
		}
	}

	// Open the album page from the queue hero.
	a.openingFrom(heroFrom(s.Job(job.ID)))
	a.OpenJob(job.ID)
	tt.Frame()
	checkFlight("open")
	if a.Screen != ScreenAlbum || !tt.HasText("ALAC 24-bit · 96 kHz") {
		t.Fatalf("after open: screen=%v texts=%q", a.Screen, tt.Texts())
	}

	// Return to the queue hero and verify the reverse morph too.
	a.Back()
	tt.Frame()
	checkFlight("close")
	if a.Screen != ScreenQueue || !tt.HasText("ALAC 24/96") {
		t.Fatalf("after close: screen=%v texts=%q", a.Screen, tt.Texts())
	}
}

func absDiffU8(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}
