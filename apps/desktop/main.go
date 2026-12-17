// Command amdl-desktop is the AMDL desktop app: a native window over an amdl
// backend, either a remote one or one it runs in-process.
package main

import (
	"flag"
	"log"
	"os"

	"amdl/apps/desktop/internal/app"
)

func main() {
	if ran, code := maybeRunCLI(); ran {
		os.Exit(code)
	}
	var opts app.Options
	flag.StringVar(&opts.DataDir, "data", "", "keep settings and the embedded backend's files in this directory")
	flag.StringVar(&opts.Remote, "remote", "", "use the amdl at this address, without saving it")
	flag.StringVar(&opts.Theme, "theme", "", "force light or dark")
	flag.StringVar(&opts.Lang, "lang", "", "force UI language (BCP 47 tag, e.g. en, zh-Hans, zh-Hant, ja, or en-XA)")
	flag.StringVar(&opts.Shots, "shots", "", "capture every screen into this directory, then quit")
	flag.StringVar(&opts.Only, "only", "", "with -shots, comma-separated shot names or substrings to capture")
	flag.BoolVar(&opts.Headless, "headless", false, "with -shots, render screens offscreen without opening a window")
	flag.StringVar(&opts.Size, "size", "", "with -shots, live capture size as WxH in DIPs (default 1280x800; staged setup shots keep fixed sizes)")
	flag.Float64Var(&opts.Scale, "scale", 2, "with -headless, live capture pixel scale factor in [0.25, 4] (default 2)")
	flag.StringVar(&opts.Submit, "submit", "", "with -shots or -preview, download this link first")
	flag.BoolVar(&opts.Demo, "demo", false, "run on a made-up backend in memory, as the browser build does")
	flag.BoolVar(&opts.Tune, "tune", false, "open the motion debugger overlay on launch")
	flag.StringVar(&opts.Preview, "preview", "", "record deterministic 60fps UI preview frames and motion-player manifest into this directory, then quit")
	flag.StringVar(&opts.PreviewScenes, "preview-scenes", "", "with -preview, comma-separated scene IDs (default: queue-hero-to-detail,detail-to-queue-hero; 'all' or 'list')")
	flag.Float64Var(&opts.PreviewFPS, "preview-fps", 60, "with -preview, capture frame rate (default 60)")
	flag.IntVar(&opts.PreviewFrames, "preview-frames", 50, "with -preview, frames to capture per scene (default 50)")
	flag.IntVar(&opts.PreviewTrigger, "preview-trigger", 4, "with -preview, 0-based trigger frame index (default 4)")
	flag.StringVar(&opts.PreviewFormat, "preview-format", "png", "with -preview, frame image format: png or jpg (default png)")
	flag.StringVar(&opts.PreviewRenderer, "preview-renderer", "auto", "with -preview, render backend: auto, gpu, or cpu (default auto)")
	flag.StringVar(&opts.PreviewThemePreset, "preview-theme-preset", "", "with -preview, built-in theme preset ID override (e.g. default, album-glass)")
	flag.StringVar(&opts.PreviewQuery, "preview-query", "", "with -preview, catalog search query for search/album scenes (default: 迷跡波)")
	flag.Parse()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "scale" {
			opts.ScaleSet = true
		}
	})
	// Browser builds default to the in-memory demo unless ?remote= points at a
	// real backend (for example ?remote=/ behind a same-origin proxy).
	opts = app.ResolveBrowserOptions(opts)
	if err := app.Run(opts); err != nil {
		log.Fatal(err)
	}
}
