package ui

import (
	"image"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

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
			tt := stillTester(func() {
				got = tagSpan("ALAC 24/96")
			}, 120, 40)
			defer tt.Close()
			defer tt.SetLocale("")
			tt.SetLocale(tc.locale)
			tt.Frame()
			resolved := style.Resolve(got.Style)
			if resolved.Font() != tc.wantFont || resolved.FontSize() != 10 || resolved.FontWeight() != 600 || resolved.FontFeatures() != "tnum" {
				t.Fatalf("locale %q: tagSpan = %+v, want Font=%q Size=10 Weight=600 Features=\"tnum\"", tc.locale, got, tc.wantFont)
			}
			// Verify the base-style shaping path actually propagates "tnum" into
			// text.Params.Style (ui.Span.Style drops FontFeatures in MyGo).
			l := ui.ShapeRichText([]ui.Span{{Text: "ALAC 16/44.1"}}, tagTextStyle(), 0)
			if l.Params.Style.Features != "tnum" || l.Params.Spans != "" {
				t.Fatalf("locale %q: shaped tag layout Features=%q Spans=%q, want Features=\"tnum\" Spans=\"\"",
					tc.locale, l.Params.Style.Features, l.Params.Spans)
			}
			if gotW := tagTextWidth("ALAC 16/44.1"); gotW != l.Width {
				t.Fatalf("locale %q: tagTextWidth = %.2f, want %.2f", tc.locale, gotW, l.Width)
			}
		})
	}
}

// TestTagMorphPreservesTabularNumeralAlignment is a regression test for
// proportional system UI fonts (e.g. SF Pro on macOS, Adwaita Sans on Linux)
// where '1' is narrower without OpenType "tnum". Before the fix, tagMorph
// passed FontFeatures("tnum") only inside ui.Span.Style (which MyGo drops when
// encoding text.Span), causing "/" in "ALAC 16/44.1" to collide with "6",
// erasing the space in "44.1 kHz", and popping at every Open/Close handoff.
func TestTagMorphPreservesTabularNumeralAlignment(t *testing.T) {
	t.Parallel()
	skipHeadlessPixelProbe(t)
	ui.TakeTurn(t)

	// Pick a font whose '1' width genuinely changes under "tnum", falling back
	// to the system UI font if none of the candidates are installed.
	var st style.Attr
	for _, fam := range []string{"Adwaita Sans", "SF Pro Text", "Inter", ""} {
		prop := ui.ShapeText("111111", style.Of(style.Font(fam), style.FontSize(10), style.FontWeight(600)), 0).Width
		tnum := ui.ShapeText("111111", style.Of(style.Font(fam), style.FontSize(10), style.FontWeight(600), style.FontFeatures("tnum")), 0).Width
		st = style.Of(style.Font(fam), style.FontSize(10), style.FontWeight(600), style.FontFeatures("tnum"))
		if math.Abs(float64(tnum-prop)) >= 0.5 {
			break
		}
	}

	const (
		fromText = "ALAC 16/44.1"
		toText   = "ALAC 16-bit · 44.1 kHz"
	)
	ink := style.Hex("#18181b")

	renderSingle := func(label string) (*image.RGBA, float32) {
		var pillEl ui.Element
		tt := stillTester(func() {
			ui.Box().Style(style.Width(200), style.Height(40), style.Background(style.Hex("#ffffff"))).Children(func() {
				pillEl = ui.Row().Style(
					style.Position(style.Absolute), style.Left(10), style.Top(10),
					style.Height(18), style.Padding(0, 6, 0, 6),
					style.Radius(radiusInner), style.Align(style.Center),
					style.BorderWidth(1), style.BorderColor(ink.Alpha(0.3)),
				).Children(func() {
					ui.Text(label).Style(st, style.SingleLine(true), style.TextColor(ink))
				})
			})
		}, 200, 40)
		tt.SetScale(2)
		tt.Frame()
		return cloneRGBAForTest(testImage(t, tt)), pillEl.Bounds().W
	}

	renderMorph := func(from, to string, tVal float32, boxW float32) *image.RGBA {
		tt := stillTester(func() {
			ui.Box().Style(style.Width(200), style.Height(40), style.Background(style.Hex("#ffffff"))).Children(func() {
				ui.Row().Style(
					style.Position(style.Absolute), style.Left(10), style.Top(10),
					style.Width(boxW), style.Height(18), style.Padding(0, 6, 0, 6),
					style.Radius(radiusInner), style.Align(style.Center),
					style.BorderWidth(1), style.BorderColor(ink.Alpha(0.3)),
					style.Overflow(style.Clip),
				).Children(func() {
					ui.Box().Style(
						style.Position(style.Absolute), style.Left(6), style.Right(4), style.Top(0), style.Bottom(0),
						style.Overflow(style.Clip),
					).Children(func() {
						tagMorphStyled(from, to, st,
							func() float32 { return tVal },
							func() float32 { return tVal },
							func() style.Color { return ink },
						)
					})
				})
			})
		}, 200, 40)
		tt.SetScale(2)
		tt.Frame()
		return cloneRGBAForTest(testImage(t, tt))
	}

	for _, tc := range []struct {
		name  string
		from  string
		to    string
		label string
		tVal  float32
	}{
		{name: "from_endpoint_t0", from: fromText, to: toText, label: fromText, tVal: 0},
		{name: "to_endpoint_t1", from: fromText, to: toText, label: toText, tVal: 1},
		{name: "mixed_cjk_baseline_t1", from: "ALAC 24/48", to: "ALAC 24位 · 48 kHz", label: "ALAC 24位 · 48 kHz", tVal: 1},
		{name: "mixed_cjk_baseline_t0", from: "ALAC 24位 · 48 kHz", to: "ALAC 24/48", label: "ALAC 24位 · 48 kHz", tVal: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, boxW := renderSingle(tc.label)
			got := renderMorph(tc.from, tc.to, tc.tVal, boxW)
			mad, maxD := regionMAD(t, want, got, 18, int(math.Ceil(float64(10+boxW)*2))+2, 18, 58)
			if mad > 0.5 || maxD > 12 {
				t.Fatalf("%s (%q) diverged from real single-string tag: MAD=%.3f max=%d", tc.name, tc.label, mad, maxD)
			}
		})
	}
}

// TestTagMorphNonOverlappingFadeAndSepPairing verifies that tagMorph never
// drags "/" across an inserted "-bit" word, still pairs pure word-free
// separator swaps, keeps departing/arriving opacities strictly non-overlapping,
// and eases width ahead of arriving text when widening (or holds open when
// narrowing).
func TestTagMorphNonOverlappingFadeAndSepPairing(t *testing.T) {
	t.Parallel()

	// Word-inserting gaps must NOT pair "/" with " · ".
	for _, pair := range [][2]string{
		{"ALAC 16/44.1", "ALAC 16-bit · 44.1 kHz"},
		{"ALAC 24/96", "ALAC 24-bit · 96 kHz"},
		{"ALAC 24/192", "ALAC 24-bit · 192 kHz"},
	} {
		a, b := tagPieces(pair[0]), tagPieces(pair[1])
		matchTagWords(a, b)
		matchTagSeps(a, b)
		for _, p := range a {
			if !p.word && p.match >= 0 {
				t.Errorf("%q -> %q: non-word separator %q unexpectedly paired with %q across word-inserting gap",
					pair[0], pair[1], p.text, b[p.match].text)
			}
		}
	}

	// Pure word-free separator swap still pairs "/" with " · ".
	{
		a, b := tagPieces("ALAC 24/96"), tagPieces("ALAC 24 · 96")
		matchTagWords(a, b)
		matchTagSeps(a, b)
		pairedSep := false
		for _, p := range a {
			if !p.word && p.text == "/" && p.match >= 0 && b[p.match].text == " · " {
				pairedSep = true
			}
		}
		if !pairedSep {
			t.Errorf("expected pure word-free separator swap \"ALAC 24/96\" -> \"ALAC 24 · 96\" to pair \"/\" with \" · \"")
		}
	}

	// Opacity windows must be strictly disjoint (outOp*inOp == 0) for all t.
	for _, mode := range []struct {
		name      string
		widening  bool
		narrowing bool
	}{
		{"widening", true, false},
		{"narrowing", false, true},
		{"equal", false, false},
	} {
		out0, in0 := tagMorphFade(0, mode.widening, mode.narrowing)
		if out0 != 1 || in0 != 0 {
			t.Errorf("%s at t=0: got (%.2f, %.2f), want (1, 0)", mode.name, out0, in0)
		}
		out1, in1 := tagMorphFade(1, mode.widening, mode.narrowing)
		if out1 != 0 || in1 != 1 {
			t.Errorf("%s at t=1: got (%.2f, %.2f), want (0, 1)", mode.name, out1, in1)
		}
		for i := 0; i <= 100; i++ {
			k := float32(i) / 100
			outOp, inOp := tagMorphFade(k, mode.widening, mode.narrowing)
			if outOp > 0 && inOp > 0 {
				t.Errorf("%s at t=%.2f: departing (%.3f) and arriving (%.3f) opacities overlap", mode.name, k, outOp, inOp)
			}
		}
	}

	// tagMorphExpand leads when widening, trails when narrowing, and hits exact endpoints.
	if got := tagMorphExpand(80, 122, 0); got != 0 {
		t.Errorf("widening t=0: got %.3f, want 0", got)
	}
	if got := tagMorphExpand(80, 122, 1); got != 1 {
		t.Errorf("widening t=1: got %.3f, want 1", got)
	}
	if got := tagMorphExpand(80, 122, 0.5); got <= 0.5 {
		t.Errorf("widening t=0.5: got %.3f, want > 0.5 so room opens ahead of fade-in", got)
	}
	if got := tagMorphExpand(122, 80, 0.5); got >= 0.5 {
		t.Errorf("narrowing t=0.5: got %.3f, want < 0.5 so room stays open during fade-out", got)
	}
}

// TestHeroQualityTagFlightKeepsTrailTagAlignedAndZeroPop verifies that opening
// and closing an album from the queue hero (lossless and bitrate labels):
//  1. Keeps the sibling track-count capsule aligned on the same row and clear
//     of the flying quality tag's live right edge whenever visible during Open
//     and Close (never dropping onto a lower line or overlapping borders).
//  2. Keeps the morphing quality tag text pixel-aligned at both Open and Close
//     settlement (zero handoff jump).
func TestHeroQualityTagFlightKeepsTrailTagAlignedAndZeroPop(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, tc := range []struct {
		name     string
		title    string
		artist   string
		codec    string
		bitDepth int
		sampleHz int
		bitrate  int
		tracks   int
	}{
		{
			name:     "alac_16_441_long_title",
			title:    "月姫 -A piece of blue glass moon- Original Soundtrack",
			artist:   "群星",
			codec:    "alac",
			bitDepth: 16,
			sampleHz: 44100,
			tracks:   96,
		},
		{
			name:     "alac_24_96_hires",
			title:    "迷跡波",
			artist:   "MyGO!!!!!",
			codec:    "alac",
			bitDepth: 24,
			sampleHz: 96000,
			tracks:   13,
		},
		{
			name:     "aac_bitrate",
			title:    "ソードアート・オンライン ミュージックコレクション",
			artist:   "梶浦由記",
			codec:    "aac",
			sampleHz: 44100,
			bitrate:  256000,
			tracks:   131,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.Theme = "light"
			a.PageMotion = true
			a.FlatBackdrop = true
			a.Screen = ScreenQueue

			now := time.Now()
			started := now.Add(-52 * time.Second)
			jobID := "j-" + tc.name
			job := domain.Job{
				ID: jobID, Type: "album", Status: domain.JobCompleted,
				Input:        "https://music.apple.com/cn/album/test/1",
				ResourceKind: domain.ResourceAlbum, ResourceID: "1",
				Title: tc.title, ArtistName: tc.artist, Storefront: "cn",
				TotalItems: tc.tracks, CompletedItems: tc.tracks,
				StartedAt: &started, FinishedAt: &now,
			}
			a.Store.ApplySnapshot(client.DownloadList{
				StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
				Downloads:    []domain.Job{job},
			})
			a.Store.Job(jobID).Items = []domain.JobItem{
				{
					ID: "it-1", JobID: jobID, Index: 1, Title: "Track 1", AdamID: "t-1",
					Status: domain.ItemCompleted, DurationMS: 220_000,
					Codec: tc.codec, BitDepth: tc.bitDepth, SampleRate: tc.sampleHz, Bitrate: tc.bitrate,
				},
			}
			a.Sync()

			tt := ui.NewTester(a.View, 1600, 900)
			tt.SetScale(1)
			tt.SetDark(false)
			for range 6 {
				tt.Advance(20 * time.Millisecond)
			}

			tracksLabel := locales.CountTracks(tc.tracks)
			if _, ok := tt.Find(tracksLabel); !ok {
				t.Fatalf("missing queue hero track-count tag %q in %q", tracksLabel, tt.Texts())
			}

			checkTrailAlignment := func(phase string, step int) bool {
				f := &a.fly
				if !f.moving || f.paired[partTag] != morphs || f.underShown() <= 0.05 {
					return false
				}
				tr, ok := tt.Find(tracksLabel)
				if !ok {
					return false
				}
				tv := f.travel()
				wt := f.tagExpand()
				src, dst := f.src[partTag].box, f.tag.box
				if dst.W <= src.W {
					t.Fatalf("detail quality should expand: queue width %.1f, detail width %.1f", src.W, dst.W)
				}
				tagX := lerp(src.X, dst.X, tv)
				tagY := lerp(src.Y, dst.Y, tv)
				tagW := lerp(src.W, dst.W, wt)
				tagRight := tagX + tagW

				// Track-count text sits vertically centered inside its 18 DIP pill,
				// matching the quality tag pill's vertical center.
				tagMidY := tagY + src.H/2
				trMidY := tr.Y + tr.H/2
				if math.Abs(float64(trMidY-tagMidY)) > 2.5 {
					t.Fatalf("%s step %d (q=%.3f t=%.3f under=%.2f): track-count tag dropped off quality tag row: trMidY=%.1f vs tagMidY=%.1f (tr=%+v tagY=%.1f)",
						phase, step, f.q, tv, f.underShown(), trMidY, tagMidY, tr, tagY)
				}
				// Track-count pill left border sits 10 DIP right of tagRight, and
				// its inner text starts 6-7 DIP inside the pill border, so tr.X
				// must stay well clear of tagRight (zero border overlap).
				if tr.X < tagRight+10 {
					t.Fatalf("%s step %d (q=%.3f t=%.3f under=%.2f): track-count tag overlaps quality tag: tr.X=%.1f < tagRight+10=%.1f (tagX=%.1f tagW=%.1f)",
						phase, step, f.q, tv, f.underShown(), tr.X, tagRight+10, tagX, tagW)
				}
				return true
			}

			// Open Detail from Queue Hero.
			a.openingFrom(heroFrom(a.Store.Job(jobID)))
			a.OpenJob(jobID)
			a.Store.Search.Album.Status = store.SearchReady
			a.Store.Search.Album.Album = client.Album{
				ID: "1", Title: tc.title, ArtistName: tc.artist,
				Storefront: "cn", TrackCount: tc.tracks, DiscCount: 1,
			}
			a.Sync()
			tt.Frame()

			checkedOpen := false
			var lastOpenImg = cloneRGBAForTest(testImage(t, tt))
			var dstTagBox ui.Rect
			for step := range 50 {
				tt.Advance(16 * time.Millisecond)
				if checkTrailAlignment("open", step) {
					checkedOpen = true
				}
				if a.fly.moving && a.fly.paired[partTag] == morphs && a.fly.q > 0.96 {
					lastOpenImg = cloneRGBAForTest(testImage(t, tt))
					dstTagBox = a.fly.tag.box
				}
				if !a.fly.moving && a.fly.q == 1 {
					break
				}
			}
			if !checkedOpen {
				t.Fatal("never observed visible track-count tag during Open flight")
			}
			if a.fly.moving || a.fly.q != 1 {
				t.Fatalf("open did not settle: moving=%v q=%.3f", a.fly.moving, a.fly.q)
			}
			if dstTagBox.W > 0 {
				settledOpen := cloneRGBAForTest(testImage(t, tt))
				mad, maxD := regionMAD(t,
					lastOpenImg, settledOpen,
					int(math.Floor(float64(dstTagBox.X)))-1, int(math.Ceil(float64(dstTagBox.X+dstTagBox.W)))+1,
					int(math.Floor(float64(dstTagBox.Y)))-1, int(math.Ceil(float64(dstTagBox.Y+dstTagBox.H)))+1,
				)
				if mad > 1.5 || maxD > 20 {
					t.Fatalf("quality tag popped on Open settle: MAD=%.3f max=%d", mad, maxD)
				}
			}

			// Close Back to Queue Hero.
			a.Back()
			a.Sync()
			tt.Frame()

			checkedClose := false
			var lastCloseImg = cloneRGBAForTest(testImage(t, tt))
			var srcTagBox ui.Rect
			for step := range 60 {
				tt.Advance(16 * time.Millisecond)
				if checkTrailAlignment("close", step) {
					checkedClose = true
				}
				if a.fly.moving && a.fly.paired[partTag] == morphs && a.fly.q < 0.20 {
					lastCloseImg = cloneRGBAForTest(testImage(t, tt))
					srcTagBox = a.fly.src[partTag].box
				}
				if !a.fly.moving && a.fly.q == 0 {
					break
				}
			}
			if !checkedClose {
				t.Fatal("never observed visible track-count tag during Close flight")
			}
			if a.fly.moving || a.fly.q != 0 {
				t.Fatalf("close did not settle: moving=%v q=%.3f", a.fly.moving, a.fly.q)
			}
			if srcTagBox.W > 0 {
				settledClose := cloneRGBAForTest(testImage(t, tt))
				mad, maxD := regionMAD(t,
					lastCloseImg, settledClose,
					int(math.Floor(float64(srcTagBox.X)))-1, int(math.Ceil(float64(srcTagBox.X+srcTagBox.W)))+1,
					int(math.Floor(float64(srcTagBox.Y)))-1, int(math.Ceil(float64(srcTagBox.Y+srcTagBox.H)))+1,
				)
				if mad > 1.5 || maxD > 20 {
					t.Fatalf("quality tag popped on Close settle: MAD=%.3f max=%d", mad, maxD)
				}
			}
		})
	}
}

// TestHeroSharedALACBadgeFliesSmoothlyWithoutOverlap verifies that when both
// the queue hero and album page display the same ALAC integrity warning pill
// (with a track-count capsule between them on the hero), partALAC pairs into a
// direct flight (flies) that stays strictly clear of the morphing quality tag,
// settles with zero handoff pop on both Open and Close, and avoids overlapping
// the sibling track-count pill.
func TestHeroSharedALACBadgeFliesSmoothlyWithoutOverlap(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Theme = "light"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Screen = ScreenQueue

	now := time.Now()
	started := now.Add(-2 * time.Second)
	jobID := "j-fragile-alac"
	dmg := &domain.ALACDamage{DamagedEscapeFrames: 3}
	job := domain.Job{
		ID: jobID, Type: "album", Status: domain.JobCompleted,
		Input:        "https://music.apple.com/cn/album/fragile/1820118990",
		ResourceKind: domain.ResourceAlbum, ResourceID: "1820118990",
		Title: "Fragile Violet", ArtistName: "TOGENASHI TOGEARI", Storefront: "cn",
		TotalItems: 1, CompletedItems: 1,
		StartedAt: &started, FinishedAt: &now,
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		Downloads:    []domain.Job{job},
	})
	a.Store.Job(jobID).Items = []domain.JobItem{
		{
			ID: "it-1", JobID: jobID, Index: 1, Title: "Fragile Violet", AdamID: "1820118991",
			Status: domain.ItemCompleted, DurationMS: 207_000,
			Codec: "alac", BitDepth: 16, SampleRate: 44100,
			ALACDamage: dmg,
		},
	}
	a.Sync()

	tt := ui.NewTester(a.View, 1280, 720)
	tt.SetScale(1)
	tt.SetDark(false)
	for range 6 {
		tt.Advance(20 * time.Millisecond)
	}

	badgeLabel := locales.AlbumBadgeALACDamaged()
	tracksLabel := locales.CountTracks(1)
	alacRect, ok := tt.Find(badgeLabel)
	if !ok {
		t.Fatalf("missing ALAC badge %q on hero in %q", badgeLabel, tt.Texts())
	}
	tracksRect, ok := tt.Find(tracksLabel)
	if !ok {
		t.Fatalf("missing track-count pill %q on hero in %q", tracksLabel, tt.Texts())
	}
	if alacRect.X+alacRect.W >= tracksRect.X {
		t.Fatalf("expected ALAC badge (%+v) before track-count pill (%+v) on queue hero", alacRect, tracksRect)
	}

	checkFlyingALAC := func(phase string, step int) bool {
		f := &a.fly
		if !f.moving || f.paired[partALAC] != flies {
			return false
		}
		tv := f.travel()
		tagRight := lerp(f.src[partTag].box.X, f.tag.box.X, tv) + lerp(f.src[partTag].box.W, f.tag.box.W, f.tagExpand())
		ax, ay := f.pillPos(partALAC)
		if ax < tagRight+9.9 {
			t.Fatalf("%s step %d: flying ALAC pill X=%.2f overlapped quality tag right=%.2f", phase, step, ax, tagRight)
		}
		wantY := lerp(f.src[partTag].box.Y, f.tag.box.Y, tv)
		if math.Abs(float64(ay-wantY)) > 1.5 {
			t.Fatalf("%s step %d: flying ALAC pill Y=%.2f drifted off tag row Y=%.2f", phase, step, ay, wantY)
		}
		if f.underShown() > 0.05 {
			if tr, ok := tt.Find(tracksLabel); ok {
				alacRight := ax + lerp(f.src[partALAC].box.W, f.pills[partALAC].box.W, tv)
				if tr.X < alacRight+9.9 {
					t.Fatalf("%s step %d: trailing track-count pill X=%.2f overlapped flying ALAC pill right=%.2f", phase, step, tr.X, alacRight)
				}
				if math.Abs(float64((tr.Y+tr.H/2)-(ay+f.src[partALAC].box.H/2))) > 2.5 {
					t.Fatalf("%s step %d: trailing track-count pill Y=%.2f drifted off ALAC pill row Y=%.2f", phase, step, tr.Y+tr.H/2, ay+f.src[partALAC].box.H/2)
				}
			}
		}
		return true
	}

	// Open Detail from Queue Hero.
	a.openingFrom(heroFrom(a.Store.Job(jobID)))
	a.OpenJob(jobID)
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = client.Album{
		ID: "1820118990", Title: "Fragile Violet", ArtistName: "TOGENASHI TOGEARI",
		Storefront: "cn", TrackCount: 1, DiscCount: 1,
	}
	a.Sync()
	tt.Frame()

	sawOpenFlight := false
	var lastOpenImg = cloneRGBAForTest(testImage(t, tt))
	var openPillBox ui.Rect
	for step := range 50 {
		tt.Advance(16 * time.Millisecond)
		if checkFlyingALAC("open", step) {
			sawOpenFlight = true
			if a.fly.q > 0.96 {
				lastOpenImg = cloneRGBAForTest(testImage(t, tt))
				openPillBox = a.fly.pills[partALAC].box
			}
		}
		if !a.fly.moving && a.fly.q == 1 {
			break
		}
	}
	if !sawOpenFlight {
		t.Fatal("expected partALAC to pair as flies during Open")
	}
	if openPillBox.W > 0 {
		settled := cloneRGBAForTest(testImage(t, tt))
		mad, maxD := regionMAD(t,
			lastOpenImg, settled,
			int(math.Floor(float64(openPillBox.X)))-1, int(math.Ceil(float64(openPillBox.X+openPillBox.W)))+1,
			int(math.Floor(float64(openPillBox.Y)))-1, int(math.Ceil(float64(openPillBox.Y+openPillBox.H)))+1,
		)
		if mad > 1.5 || maxD > 20 {
			t.Fatalf("ALAC badge popped on Open settle: MAD=%.3f max=%d", mad, maxD)
		}
	}

	// Close Back to Queue Hero.
	a.Back()
	a.Sync()
	tt.Frame()

	sawCloseFlight := false
	var lastCloseImg = cloneRGBAForTest(testImage(t, tt))
	var closePillBox ui.Rect
	for step := range 60 {
		tt.Advance(16 * time.Millisecond)
		if checkFlyingALAC("close", step) {
			sawCloseFlight = true
			if a.fly.q < 0.20 {
				lastCloseImg = cloneRGBAForTest(testImage(t, tt))
				closePillBox = a.fly.src[partALAC].box
			}
		}
		if !a.fly.moving && a.fly.q == 0 {
			break
		}
	}
	if !sawCloseFlight {
		t.Fatal("expected partALAC to pair as flies during Close")
	}
	if closePillBox.W > 0 {
		settled := cloneRGBAForTest(testImage(t, tt))
		mad, maxD := regionMAD(t,
			lastCloseImg, settled,
			int(math.Floor(float64(closePillBox.X)))-1, int(math.Ceil(float64(closePillBox.X+closePillBox.W)))+1,
			int(math.Floor(float64(closePillBox.Y)))-1, int(math.Ceil(float64(closePillBox.Y+closePillBox.H)))+1,
		)
		if mad > 1.5 || maxD > 20 {
			t.Fatalf("ALAC badge popped on Close settle: MAD=%.3f max=%d", mad, maxD)
		}
	}
}
