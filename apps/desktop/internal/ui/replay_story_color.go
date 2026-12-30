package ui

import (
	"bytes"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	s "github.com/egoist/mygo/style"
	_ "golang.org/x/image/webp"

	"amdl/apps/desktop/internal/artwork"
	"amdl/internal/client"
)

var (
	replayCoverFallbackRGB = [3]uint8{0xF2, 0x8D, 0x09} // #F28D09
	replayMilestoneRGB     = [3]uint8{0x0A, 0x99, 0xF8} // #0A99F8
	replayMilestoneDeepRGB = [3]uint8{0x07, 0x5E, 0xB8} // #075EB8
	replayOutroFallbackRGB = [3]uint8{0xFF, 0x9B, 0x24} // #FF9B24

	replayWhite    = s.RGB(255, 255, 255)
	replayGoldText = s.Hex("#f5d88b")
)

func replayIsNeutralRGB(rgb [3]uint8) bool {
	hi := max(rgb[0], max(rgb[1], rgb[2]))
	lo := min(rgb[0], min(rgb[1], rgb[2]))
	return int(hi)-int(lo) < 22
}

func (a *App) resolveReplaySlideRGB(periodID string, period *client.ReplayPeriod, slide replayHighlightSlide) (uint8, uint8, uint8) {
	if slide.FixedColor {
		return slide.FallbackRGB[0], slide.FallbackRGB[1], slide.FallbackRGB[2]
	}
	artURL := strings.TrimSpace(slide.PrimaryArtwork)
	if artURL != "" {
		if rgb, ok := a.replay.sampledColors[artURL]; ok && !replayIsNeutralRGB(rgb) {
			return rgb[0], rgb[1], rgb[2]
		}
	}
	if slide.FallbackRGB != ([3]uint8{}) {
		return slide.FallbackRGB[0], slide.FallbackRGB[1], slide.FallbackRGB[2]
	}
	year := parseReplayPeriodYear(periodID)
	if year <= 0 && period != nil {
		year = period.Year
	}
	rgb := replayStopRGB(periodID, year, 0)
	return rgb[0], rgb[1], rgb[2]
}

// Keep a cool counterpoint to the warmer period inks. The first and last
// chapters share their palette as well as their sleeves.
func (a *App) replayInks(p *client.ReplayPeriod, slide replayHighlightSlide) [2]s.Color {
	r, g, b := a.resolveReplaySlideRGB(p.ID, p, slide)
	ink, shade := s.RGB(r, g, b), replayHeroColors(r, g, b).Text4
	switch slide.Kind {
	case slideCover, slideOutro:
		return [2]s.Color{ink.Mix(s.Hex("#fb2054"), .87), s.Hex("#ad0c75")}
	case slideIntro:
		return [2]s.Color{ink.Mix(s.Hex("#4639ed"), .87), s.Hex("#9c27cf")}
	case slideTopArtist:
		shade = shade.Mix(s.Hex("#9716ac"), .76)
	case slideMonthlyArtists:
		return [2]s.Color{ink.Mix(s.Hex("#184ed0"), .87), s.Hex("#5a22ce")}
	case slideStreakGenres:
		return [2]s.Color{ink.Mix(s.Hex("#0066c6"), .88), s.Hex("#087f83")}
	case slideTopListener:
		shade = shade.Mix(s.Hex("#bc395c"), .62)
	case slideTopAlbum, slideTopSong:
		shade = shade.Mix(s.Hex("#6726bd"), .49)
	case slideMilestones:
		shade = s.RGB(slide.DeepRGB[0], slide.DeepRGB[1], slide.DeepRGB[2])
	}
	return [2]s.Color{ink, shade}
}

// One dithered mesh across the entire stage. The brighter pigment sits
// behind the artwork, with enough dark ground left for white text.
func replayPrismColors(col, deep s.Color, stops [3]s.Color) [5]s.Color {
	return [5]s.Color{
		deep.Mix(stops[2], .19).Alpha(.32),
		deep.Alpha(.55),
		col.Mix(stops[1], .12).Alpha(.20),
		deep.Mix(s.Hex("#32118c"), .64).Alpha(.47),
		col.Mix(deep, .18).Alpha(.49),
	}
}

// trySampleReplayArtworkColor reads already-cached compressed bytes from a.Art
// (zero extra network fetches), runs artwork.ExtractReplayColor off the UI
// thread, caches the RGB result on a.replay.sampledColors, and smoothly
// updates a.replay.slideColor when the sampled slide is still active.
func (a *App) trySampleReplayArtworkColor(artURL string, inFlight map[string]bool) {
	url := strings.TrimSpace(artURL)
	if url == "" || a.Art == nil {
		return
	}
	if _, cached := a.replay.sampledColors[url]; cached {
		return
	}
	if inFlight[url] {
		return
	}
	raw, ok := a.Art.PeekBytes(url)
	if !ok || len(raw) == 0 {
		return
	}
	inFlight[url] = true
	data := bytes.Clone(raw)
	c := a.sig.ctx
	extract := func() ([3]uint8, bool) {
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil || img == nil {
			return [3]uint8{}, false
		}
		r, g, b, ok := artwork.ExtractReplayColor(img)
		if !ok {
			return [3]uint8{}, false
		}
		return [3]uint8{r, g, b}, true
	}
	finish := func(rgb [3]uint8, extracted bool) {
		delete(inFlight, url)
		if !extracted {
			return
		}
		if a.replay.sampledColors == nil {
			a.replay.sampledColors = map[string][3]uint8{}
		}
		a.replay.sampledColors[url] = rgb
		if a.replay.highlightsOpen {
			_, slides := a.replayDeck(a.replay.periodID)
			if idx := a.replay.highlightsSlide; idx >= 0 && idx < len(slides) && slides[idx].PrimaryArtwork == url && !slides[idx].FixedColor {
				a.bumpReplayUI()
			}
		}
	}
	if c == nil {
		rgb, extracted := extract()
		finish(rgb, extracted)
		return
	}
	go func() {
		rgb, extracted := extract()
		c.Post(func() {
			finish(rgb, extracted)
		})
	}()
}

// ---------------------------------------------------------------------------
// Playback & Share Handoffs from Highlight Reel
// ---------------------------------------------------------------------------
