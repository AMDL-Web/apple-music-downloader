package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
	"amdl/internal/recognize"
)

// AudioCaptureSource selects the live audio input for song recognition.
type AudioCaptureSource int

const (
	// AudioCaptureMic captures from the system microphone.
	AudioCaptureMic AudioCaptureSource = iota
	// AudioCaptureSystem captures system loopback audio (or browser tab audio).
	AudioCaptureSystem
)

var recognizeFileDrop = transfer.DropOptions{Formats: []transfer.Format{transfer.FileList}}

// Progressive probe thresholds (in 16 kHz mono samples): 3.5s through 30s.
var recognizeMicProbeSamples = []int{
	int(3.5 * recognize.TargetSampleRate),
	7 * recognize.TargetSampleRate,
	11 * recognize.TargetSampleRate,
	15 * recognize.TargetSampleRate,
	19 * recognize.TargetSampleRate,
	23 * recognize.TargetSampleRate,
	27 * recognize.TargetSampleRate,
	30 * recognize.TargetSampleRate,
}

const (
	recognizeMaxMicSamples      = 31 * recognize.TargetSampleRate
	recognizeMaxListenWall      = 31 * time.Second
	recognizeSilenceThreshold   = 0.025
	recognizeSilenceNoticeAfter = 3 * time.Second
	recognizeCollapsedEditions  = 3
	recognizeMicUIThrottleDelay = 60 * time.Millisecond
)

func (a *App) systemAudioSupported() bool {
	return a.StartAudioCapture != nil && a.CanCaptureSystemAudio != nil && a.CanCaptureSystemAudio()
}

func (a *App) systemAudioLabel() string {
	if a.SystemAudioIsTabOnly {
		return locales.RecognizeSourceTab()
	}
	return locales.RecognizeSourceSystem()
}

// recognizeScreen renders the standalone song recognition screen supporting
// live microphone capture, system/tab audio loopback, and local clip matching.
func (a *App) recognizeScreen() {
	a.ensureSignals()
	s := a.Store
	dragOver := ui.NewSignal(false)
	editionsExpanded := ui.NewSignal(false)
	sourceSig := ui.NewSignal(int(AudioCaptureMic))

	// Warm M3U8 + FairPlay keys for the matched song so clicking Play starts
	// immediately instead of waiting on Apple Music manifest/license setup.
	ui.Watch(func() string {
		_ = a.sig.revRecognize.Get()
		res := s.Recognize.Result
		if res == nil || !res.Matched || res.Song == nil || a.Player == nil || !a.canPlaySong(*res.Song) {
			return ""
		}
		if r := s.HitRecord(*res.Song); r != nil && r.SongState == domain.AudioDone {
			return ""
		}
		sf := firstNonEmptyStr(s.PlaybackStorefront(res.Song.URL, ""), res.Storefront, s.SearchRegion())
		return res.Song.ID + "|" + sf
	}, func(key, _ string) {
		if key == "" {
			return
		}
		songID, sf, _ := strings.Cut(key, "|")
		s.PrefetchRecognizedPlayback(songID, sf, a.Settings.AudioPreferences.Stream)
	})

	ui.Show(func() bool {
		_ = a.sig.revConn.Get()
		return s.Conn.Phase == client.Offline
	}, func() {
		a.offlineBanner()
	})

	// Title row mirrors ScreenLibrary / ScreenQueue geometry.
	ui.Row().Style(style.Dynamic(func() style.Attr {
		if a.isPhone() {
			return style.Of(style.Padding(12, 16, 8, 16), style.Gap(8))
		}
		return style.Of(style.Padding(14, 18, 10, 18), style.Gap(12))
	}), style.Align(style.Center)).Children(func() {
		display(locales.NavRecognize(), 22).Style(style.SingleLine(true))
		ui.Spacer()
		ui.Show(func() bool {
			_ = a.sig.revRecognize.Get()
			r := &s.Recognize
			return !r.Busy && !r.Listening && (r.Result != nil || r.Err != "")
		}, func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				offline := a.Store.Conn.Phase == client.Offline
				if a.StartAudioCapture != nil {
					if a.systemAudioSupported() {
						segmented("recognize-source-top", sourceSig, []string{locales.RecognizeSourceMic(), a.systemAudioLabel()}, nil)
					}
					ui.DynamicOn(sourceSig.Get, func(srcIdx int) {
						ic := icMic
						if AudioCaptureSource(srcIdx) == AudioCaptureSystem {
							ic = icHeadset
						}
						buttonOff(buttonPrimary, locales.RecognizeListenAgain(), ic, offline).
							OnClick(func() {
								editionsExpanded.Set(false)
								a.startLiveRecognition(AudioCaptureSource(srcIdx))
							})
					})
				}
				buttonOff(buttonGhost, locales.RecognizeChooseAnother(), icUpload, offline || a.PickRecognizeFile == nil).
					OnClick(func() {
						editionsExpanded.Set(false)
						a.triggerRecognizePick()
					})
			})
		})
	})

	scroll := a.scrollPane("recognize", scrollGutter, func(_ scrollViewport) {
		ui.Column().Style(style.Dynamic(func() style.Attr {
			if a.isPhone() {
				return style.Of(style.Width(style.Fill), style.Padding(8, 16, 28, 16), style.Gap(20))
			}
			return style.Of(style.Width(style.Fill), style.Padding(12, 18, 32, 18), style.Gap(24))
		})).Children(func() {
			ui.DynamicOn(func() uint64 {
				_ = a.sig.revConn.Get()
				_ = a.sig.revServer.Get()
				return a.sig.revRecognize.Get()
			}, func(_ uint64) {
				r := &s.Recognize
				switch {
				case r.Listening:
					a.recognizeListeningView(r)
				case r.Busy:
					a.recognizeBusyView(r)
				case r.Result != nil && r.Result.Matched:
					a.recognizeMatchView(r, editionsExpanded)
				case r.Result != nil && !r.Result.Matched:
					a.recognizeNoMatchView(r, sourceSig, editionsExpanded)
				default:
					a.recognizeEmptyView(r, dragOver, sourceSig, editionsExpanded)
				}
				if len(r.History) > 0 {
					a.recognizeHistorySection(r, editionsExpanded)
				}
			})
		})
	})
	scroll.Style(style.Grow(1), style.Shrink(1), style.Width(style.Fill))
	scroll.OnDataDragOver(func(offer transfer.Offer, over bool) {
		dragOver.Set(over && a.ReadRecognizePath != nil)
	})
	scroll.OnDataDrop(recognizeFileDrop, func(d transfer.Drop) {
		dragOver.Set(false)
		if a.ReadRecognizePath == nil {
			return
		}
		files, err := d.Data.Files()
		if err != nil || len(files) == 0 {
			return
		}
		a.stopMicRecognition()
		editionsExpanded.Set(false)
		a.ReadRecognizePath(files[0], func(name string, data []byte, readErr string) {
			if readErr != "" {
				s.FailRecognize(0, readErr)
				a.SyncStore()
				return
			}
			a.submitRecognizeClip(name, data)
		})
	})
}

func (a *App) startLiveRecognition(source AudioCaptureSource) {
	if a.StartAudioCapture == nil || a.Store == nil {
		return
	}
	if source == AudioCaptureSystem && !a.systemAudioSupported() {
		source = AudioCaptureMic
	}
	a.stopMicRecognition()

	// Pause AMDL's own local playback while listening via microphone or system
	// audio so it does not interfere with recognition, and resume when done.
	var pausedTrackID string
	if a.Player != nil && a.Player.playing.Peek() {
		pausedTrackID = a.Player.current.Peek().ID
		a.Player.Pause()
	}
	resumedPlayer := false
	resumePausedPlayer := func() {
		if resumedPlayer || pausedTrackID == "" {
			return
		}
		resumedPlayer = true
		if a.Player != nil && !a.Player.playing.Peek() && a.Player.current.Peek().ID == pausedTrackID {
			a.Player.Resume()
		}
	}

	s := a.Store
	sf := s.SearchRegion()
	srcTag := "mic"
	if source == AudioCaptureSystem {
		srcTag = "system"
	}
	seq := s.BeginRecognizeListen(srcTag)
	a.micSeq = seq
	a.SyncStore()

	var (
		pcmBuf     []int16
		nextProbe  int
		lastUIAt   time.Time
		lastSec    int
		hasAudio   bool
		startedAt  = time.Now()
		stoppedOut bool
		tickDone   = make(chan struct{})
	)

	stopAll := func() {
		if stoppedOut {
			return
		}
		stoppedOut = true
		close(tickDone)
		if a.micSeq == seq && a.micStop != nil {
			fn := a.micStop
			a.micStop = nil
			fn()
		}
		resumePausedPlayer()
	}

	stopFn, err := a.StartAudioCapture(source, func(chunk []int16, level float32) {
		if stoppedOut || a.micSeq != seq || !s.Recognize.Listening {
			return
		}
		if level >= recognizeSilenceThreshold {
			hasAudio = true
		}
		if len(pcmBuf) < recognizeMaxMicSamples {
			remain := recognizeMaxMicSamples - len(pcmBuf)
			if len(chunk) > remain {
				chunk = chunk[:remain]
			}
			pcmBuf = append(pcmBuf, chunk...)
		}

		// Use the larger of captured sample time and wall time so both fast
		// deterministic tests and silent loopback streams stay accurate.
		elapsed := time.Duration(len(pcmBuf)) * time.Second / recognize.TargetSampleRate
		if wall := time.Since(startedAt); wall > elapsed {
			elapsed = wall
		}
		sec := int(elapsed / time.Second)
		now := time.Now()
		if lastUIAt.IsZero() || now.Sub(lastUIAt) >= recognizeMicUIThrottleDelay || sec != lastSec {
			lastUIAt = now
			lastSec = sec
			s.UpdateRecognizeListen(seq, elapsed, level, hasAudio)
			a.SyncStore()
		}

		// Fire progressive Shazam signature probes at 3.5s, 7s, 11s, 15s.
		if nextProbe < len(recognizeMicProbeSamples) && len(pcmBuf) >= recognizeMicProbeSamples[nextProbe] && !s.Recognize.ProbeInFlight {
			final := nextProbe == len(recognizeMicProbeSamples)-1
			nextProbe++

			window := pcmBuf
			winMax := recognize.WindowSeconds * recognize.TargetSampleRate
			if len(window) > winMax {
				window = window[len(window)-winMax:]
			}
			sig := recognize.Generate(window)
			uri, encErr := sig.EncodeURI()
			if encErr != nil {
				if final {
					stopAll()
					s.FailRecognize(seq, encErr.Error())
					a.SyncStore()
				}
				return
			}
			s.ProbeRecognizeListen(seq, sf, client.RecognizeSignature{
				URI:      uri,
				SampleMS: sig.DurationMS(),
			}, final, func() {
				stopAll()
			})
			a.SyncStore()
		}
	}, func(errMsg string) {
		if stoppedOut || a.micSeq != seq {
			return
		}
		stopAll()
		s.FailRecognize(seq, errMsg)
		a.SyncStore()
	})

	if err != nil {
		close(tickDone)
		resumePausedPlayer()
		s.FailRecognize(seq, err.Error())
		a.SyncStore()
		return
	}
	if stoppedOut || a.micSeq != seq {
		if stopFn != nil {
			stopFn()
		}
		resumePausedPlayer()
		return
	}

	// Keep wall clock ticking even when WASAPI loopback emits no packets on silence.
	if a.sig.ctx != nil {
		ctx := a.sig.ctx
		go func() {
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-tickDone:
					return
				case <-ticker.C:
					wall := time.Since(startedAt)
					ctx.Post(func() {
						if stoppedOut || a.micSeq != seq || !s.Recognize.Listening {
							return
						}
						if wall >= recognizeMaxListenWall && !s.Recognize.ProbeInFlight {
							stopAll()
							s.FinishRecognizeNoMatch(seq)
							a.SyncStore()
							return
						}
						if wall > s.Recognize.ListenElapsed {
							s.UpdateRecognizeListen(seq, wall, s.Recognize.ListenLevel*0.75, hasAudio)
							a.SyncStore()
						}
					})
				}
			}
		}()
	}

	a.micStop = func() {
		stopAll()
		if stopFn != nil {
			stopFn()
		}
	}
}

func (a *App) stopMicRecognition() {
	seq := a.micSeq
	if a.micStop != nil {
		fn := a.micStop
		a.micStop = nil
		fn()
	}
	if a.Store != nil && a.Store.Recognize.Listening {
		a.Store.StopRecognizeListen(seq)
		a.SyncStore()
	}
}

func (a *App) triggerRecognizePick() {
	if a.PickRecognizeFile == nil || a.Store == nil {
		return
	}
	a.stopMicRecognition()
	a.PickRecognizeFile(func(name string, data []byte, err string) {
		if err != "" {
			a.Store.FailRecognize(0, err)
			a.SyncStore()
			return
		}
		if len(data) == 0 {
			return
		}
		a.submitRecognizeClip(name, data)
	})
}

func (a *App) submitRecognizeClip(name string, data []byte) {
	a.stopMicRecognition()
	s := a.Store
	sf := s.SearchRegion()
	seq := s.BeginRecognizeDecoding(name, int64(len(data)))
	a.SyncStore()

	if a.DecodeRecognizeAudio == nil {
		s.FailRecognize(seq, locales.RecognizeInvalidFile())
		a.SyncStore()
		return
	}

	// All audio decoding happens locally on the client (native Go decoders on
	// desktop; Web Audio + pure-Go ALAC/FLAC/MP3 fallback in browser Wasm).
	// Only compact (~6 KB) Shazam signatures are ever sent to POST /api/v1/recognize.
	a.DecodeRecognizeAudio(name, data, func(pcm []int16, errMsg string) {
		if errMsg != "" || len(pcm) == 0 {
			if errMsg == "" {
				errMsg = locales.RecognizeInvalidFile()
			}
			s.FailRecognize(seq, errMsg)
			a.SyncStore()
			return
		}
		wins, err := recognize.SelectWindows(pcm, 3)
		if err != nil {
			s.FailRecognize(seq, err.Error())
			a.SyncStore()
			return
		}
		sigs := make([]client.RecognizeSignature, 0, len(wins))
		for _, w := range wins {
			sig := recognize.Generate(w.Samples)
			uri, err := sig.EncodeURI()
			if err != nil {
				s.FailRecognize(seq, err.Error())
				a.SyncStore()
				return
			}
			sigs = append(sigs, client.RecognizeSignature{
				URI:      uri,
				SampleMS: sig.DurationMS(),
				StartSec: w.StartSec,
			})
		}
		s.RecognizeSignatures(seq, name, int64(len(data)), sf, sigs)
		a.SyncStore()
	})
}

func (a *App) recognizeEmptyView(r *store.RecognizeState, dragOver *ui.Signal[bool], sourceSig *ui.Signal[int], editionsExpanded *ui.Signal[bool]) {
	offline := a.Store.Conn.Phase == client.Offline
	hasLive := a.StartAudioCapture != nil
	hasSys := a.systemAudioSupported()

	zone := card().Key("recognize-dropzone").Style(
		style.Width(style.Fill),
		style.Padding(34, 24),
		style.Gap(14),
		style.Align(style.Center),
		style.Dynamic(func() style.Attr {
			if dragOver.Get() {
				return style.BorderColor(adaptiveInk.Accent)
			}
			return style.BorderColor(adaptiveInk.Line)
		}),
	)
	zone.Children(func() {
		ui.DynamicOn(sourceSig.Get, func(srcIdx int) {
			src := AudioCaptureSource(srcIdx)
			if !hasSys {
				src = AudioCaptureMic
			}
			ic := icRecognize
			if hasLive {
				ic = icMic
				if src == AudioCaptureSystem {
					ic = icHeadset
				}
			}

			// Interactive pulse medallion: clicking starts listening immediately.
			medallion := ui.ButtonBase().Key("recognize-medallion").Style(
				style.Width(56), style.Height(56), style.Radius(radiusFull),
				style.Background(adaptiveInk.AccentSoft),
				style.Align(style.Center), style.Justify(style.Center),
				style.Cursor(style.CursorPointer),
			).Label(locales.RecognizeListen())
			medallion.OnClick(func() {
				if offline {
					return
				}
				editionsExpanded.Set(false)
				if hasLive {
					a.startLiveRecognition(src)
				} else {
					a.triggerRecognizePick()
				}
			})
			medallion.Children(func() {
				ui.Icon(ic).Style(style.Size(24, 24), style.TextColor(adaptiveInk.Accent))
			})
		})

		title := locales.RecognizeDropTitle()
		hint := locales.RecognizeDropHint()
		if hasLive {
			title = locales.RecognizeEmptyTitle()
			hint = locales.RecognizeEmptyHint()
		}
		ui.Column().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
			ui.Text(title).Style(
				style.FontSize(15), style.FontWeight(650), style.SingleLine(true),
			)
			ui.Text(hint).Style(
				style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.SingleLine(true),
			)
		})

		if hasSys {
			segmented("recognize-source", sourceSig, []string{locales.RecognizeSourceMic(), a.systemAudioLabel()}, nil)
		}

		ui.Row().Style(style.Padding(2, 0, 0, 0), style.Gap(10), style.Align(style.Center)).Children(func() {
			if hasLive {
				ui.DynamicOn(sourceSig.Get, func(srcIdx int) {
					src := AudioCaptureSource(srcIdx)
					if !hasSys {
						src = AudioCaptureMic
					}
					ic := icMic
					if src == AudioCaptureSystem {
						ic = icHeadset
					}
					buttonOff(buttonPrimary, locales.RecognizeListen(), ic, offline).
						OnClick(func() {
							editionsExpanded.Set(false)
							a.startLiveRecognition(src)
						})
				})
				buttonOff(buttonPlain, locales.RecognizePickFile(), icUpload, offline || a.PickRecognizeFile == nil).
					OnClick(func() {
						editionsExpanded.Set(false)
						a.triggerRecognizePick()
					})
			} else {
				buttonOff(buttonPrimary, locales.RecognizePickFile(), icUpload, offline || a.PickRecognizeFile == nil).
					OnClick(func() {
						editionsExpanded.Set(false)
						a.triggerRecognizePick()
					})
			}
		})

		if r.Err != "" {
			ui.Text(r.Err).Style(
				style.FontSize(12.5), style.TextColor(adaptiveInk.Bad),
				style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(style.Percent(100)),
			)
		}
	})
}

func (a *App) recognizeListeningView(r *store.RecognizeState) {
	secs := int(r.ListenElapsed / time.Second)
	lvl := r.ListenLevel
	weights := [5]float32{0.45, 0.78, 1.0, 0.78, 0.45}
	phase := float64(r.ListenElapsed.Milliseconds()) / 180.0

	title := locales.RecognizeListeningTitle()
	if r.ListenSource == "system" {
		if a.SystemAudioIsTabOnly {
			title = locales.RecognizeListeningTabTitle()
		} else {
			title = locales.RecognizeListeningSystemTitle()
		}
	}
	sub := locales.RecognizeListeningHint(fmt.Sprintf("%02d", secs))
	subColor := adaptiveInk.Muted
	if r.ListenElapsed >= recognizeSilenceNoticeAfter && !r.ListenHasAudio {
		sub = locales.RecognizeSilenceHint()
		subColor = adaptiveInk.Warn
	}

	card().Key("recognize-listening").Style(
		style.Width(style.Fill),
		style.Padding(36, 24),
		style.Gap(14),
		style.Align(style.Center),
		style.BorderColor(adaptiveInk.Accent),
	).Children(func() {
		ui.Row().Style(
			style.Width(56), style.Height(56), style.Radius(radiusFull),
			style.Background(adaptiveInk.AccentSoft),
			style.Align(style.Center), style.Justify(style.Center),
			style.Gap(3),
		).Children(func() {
			for i, w := range weights {
				idle := float32(0.18 + 0.08*math.Sin(phase+float64(i)*0.9))
				mag := max(idle, lvl*w)
				h := float32(8) + mag*22
				if h > 30 {
					h = 30
				}
				ui.Box().Style(
					style.Width(3.5), style.Height(h), style.Radius(2),
					style.Background(adaptiveInk.Accent),
				)
			}
		})

		ui.Column().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
			ui.Text(title).Style(
				style.FontSize(15), style.FontWeight(650), style.SingleLine(true),
			)
			ui.Text(sub).Style(
				style.FontSize(12.5), style.TextColor(subColor), style.SingleLine(true),
			)
		})

		ui.Box().Style(style.Padding(4, 0, 0, 0)).Children(func() {
			button(buttonPlain, locales.RecognizeStop(), icCross).
				OnClick(func() { a.stopMicRecognition() })
		})
	})
}

func (a *App) recognizeBusyView(r *store.RecognizeState) {
	status := locales.RecognizeMatching()
	if r.Stage == "decoding" {
		status = locales.RecognizeDecoding()
	}
	meta := r.FileName
	if r.FileSize > 0 {
		meta = joinParts([]string{r.FileName, format.Bytes(r.FileSize)})
	}
	card().Key("recognize-busy").Style(
		style.Width(style.Fill),
		style.Padding(36, 24),
		style.Gap(12),
		style.Align(style.Center),
	).Children(func() {
		ui.Box().Style(
			style.Width(56), style.Height(56), style.Radius(radiusFull),
			style.Background(adaptiveInk.Wash),
			style.Align(style.Center), style.Justify(style.Center),
		).Children(func() {
			ui.Icon(icRecognize).Style(style.Size(24, 24), style.TextColor(adaptiveInk.Accent))
		})
		ui.Text(status).Style(style.FontSize(15), style.FontWeight(650), style.SingleLine(true))
		if meta != "" {
			ui.Text(meta).Style(
				style.FontSize(12.5), style.TextColor(adaptiveInk.Muted),
				style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(style.Percent(100)),
			)
		}
	})
}

func (a *App) recognizeNoMatchView(r *store.RecognizeState, sourceSig *ui.Signal[int], editionsExpanded *ui.Signal[bool]) {
	offline := a.Store.Conn.Phase == client.Offline
	hasLive := a.StartAudioCapture != nil
	hasSys := a.systemAudioSupported()
	card().Key("recognize-nomatch").Style(
		style.Width(style.Fill),
		style.Padding(32, 24),
		style.Gap(12),
		style.Align(style.Center),
	).Children(func() {
		ui.Text(locales.RecognizeNoMatchTitle()).Style(style.FontSize(15), style.FontWeight(650), style.SingleLine(true))
		ui.Text(locales.RecognizeNoMatchHint()).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.SingleLine(true))
		if r.FileName != "" {
			ui.Text(r.FileName).Style(style.FontSize(12), style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.Ellipsis("…"))
		}
		if hasSys {
			segmented("recognize-source-nomatch", sourceSig, []string{locales.RecognizeSourceMic(), a.systemAudioLabel()}, nil)
		}
		ui.Row().Style(style.Padding(4, 0, 0, 0), style.Gap(10), style.Align(style.Center)).Children(func() {
			if hasLive {
				ui.DynamicOn(sourceSig.Get, func(srcIdx int) {
					src := AudioCaptureSource(srcIdx)
					if !hasSys {
						src = AudioCaptureMic
					}
					ic := icMic
					if src == AudioCaptureSystem {
						ic = icHeadset
					}
					buttonOff(buttonPrimary, locales.RecognizeListen(), ic, offline).
						OnClick(func() {
							editionsExpanded.Set(false)
							a.startLiveRecognition(src)
						})
				})
				buttonOff(buttonPlain, locales.RecognizePickFile(), icUpload, offline || a.PickRecognizeFile == nil).
					OnClick(func() {
						editionsExpanded.Set(false)
						a.triggerRecognizePick()
					})
			} else {
				buttonOff(buttonPrimary, locales.RecognizePickFile(), icUpload, offline || a.PickRecognizeFile == nil).
					OnClick(func() {
						editionsExpanded.Set(false)
						a.triggerRecognizePick()
					})
			}
		})
	})
}

func (a *App) recognizeSourceDisplay(fileName, source string) string {
	if fileName != "" {
		return fileName
	}
	if source == "system" {
		return a.systemAudioLabel()
	}
	return locales.RecognizeMicSource()
}

func (a *App) recognizeMatchView(r *store.RecognizeState, editionsExpanded *ui.Signal[bool]) {
	res := r.Result
	m := res.Match
	song := res.Song

	title := m.Title
	artist := m.Artist
	album := m.Album
	artURL := m.CoverURL
	bg := adaptiveInk.Raise
	if song != nil {
		title = song.Name
		artist = song.ArtistName
		album = song.AlbumName
		if song.ArtworkURL != "" {
			artURL = song.ArtworkURL
		}
		bg = hitPalette(*song).Bg
	}

	var metaParts []string
	if m.OffsetSec > 0 {
		metaParts = append(metaParts, locales.RecognizeMatchedAt(formatOffsetSeconds(m.OffsetSec)))
	}
	if sf := strings.ToUpper(strings.TrimSpace(res.Storefront)); sf != "" {
		metaParts = append(metaParts, sf)
	}
	if song != nil {
		if hints := shortHints(song.AudioTraits, 12); hints != "" {
			metaParts = append(metaParts, hints)
		}
		if song.DurationMS > 0 {
			metaParts = append(metaParts, format.Duration(time.Duration(song.DurationMS)*time.Millisecond))
		}
		if badge := recognizeOwnershipText(*song); badge != "" {
			metaParts = append(metaParts, badge)
		}
	}
	metaParts = append(metaParts, a.recognizeSourceDisplay(r.FileName, r.ListenSource))

	ui.Column().Key("recognize-result").Style(style.Width(style.Fill), style.Gap(18)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(18), style.Align(style.Center)).Children(func() {
			widgets.Cover{
				ArtTemplate: artURL,
				ArtPx:       240,
				HoldArt:     a.holdArt,
				ArtKey:      artKey,
				Placeholder: bg,
				Size:        116,
				Radius:      radiusTile,
				Color:       1,
				Border:      lightCoverBorder(),
			}.Show()

			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(title).Style(
						style.FontSize(18), style.FontWeight(700),
						style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1),
					)
					if song != nil && song.ContentRating == "explicit" {
						explicitBadge()
					}
				})

				subtitleParts := []string{}
				if artist != "" {
					subtitleParts = append(subtitleParts, artist)
				}
				if album != "" {
					subtitleParts = append(subtitleParts, album)
				}
				if len(subtitleParts) > 0 {
					ui.Text(joinParts(subtitleParts)).Style(
						style.FontSize(13.5), style.TextColor(adaptiveInk.Muted),
						style.SingleLine(true), style.Ellipsis("…"),
					)
				}

				if len(metaParts) > 0 {
					ui.Text(joinParts(metaParts)).Style(
						style.FontSize(12), style.TextColor(adaptiveInk.Faint),
						style.SingleLine(true), style.Ellipsis("…"),
					)
				}

				ui.Row().Style(style.Padding(6, 0, 0, 0), style.Gap(8), style.Align(style.Center)).Children(func() {
					if song != nil {
						picked := *song
						ui.DynamicOn(func() bool {
							return a.Player != nil && a.canPlaySong(picked)
						}, func(canPlay bool) {
							if canPlay {
								button(buttonPrimary, locales.RecognizePlay(), icNote).OnClick(func() {
									a.playSong(picked, "")
								})
							}
							dlStyle := buttonPlain
							if !canPlay {
								dlStyle = buttonPrimary
							}
							button(dlStyle, locales.ActionDownload(), icDown).OnClick(func() {
								a.openOrDownload(picked)
								a.Sync()
							})
							if picked.AlbumID != "" {
								button(buttonPlain, locales.RecognizeOpenAlbum(), nil).OnClick(func() {
									a.openRecognizedAlbum(picked)
								})
							}
						})
					} else {
						query := strings.TrimSpace(title + " " + artist)
						button(buttonPrimary, locales.RecognizeSearchCatalog(), icSearch).OnClick(func() {
							a.Go(ScreenHome)
							a.Store.SetOmniText(query)
							a.Sync()
						})
					}
				})
			})
		})

		if len(res.Editions) > 0 {
			ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				sectionLabel(locales.RecognizeOtherEditions())
				ui.DynamicOn(editionsExpanded.Get, func(expanded bool) {
					visible := res.Editions
					hiddenCount := 0
					if !expanded && len(visible) > recognizeCollapsedEditions {
						hiddenCount = len(visible) - recognizeCollapsedEditions
						visible = visible[:recognizeCollapsedEditions]
					}
					for i, ed := range visible {
						a.recognizeEditionRow(fmt.Sprintf("ed-%d-%s", i, ed.ID), ed)
					}
					if hiddenCount > 0 {
						ui.Box().Style(style.Padding(4, 0, 0, 0)).Children(func() {
							button(buttonGhost, locales.RecognizeShowMoreEditions(fmt.Sprintf("%d", hiddenCount)), icChevron).
								OnClick(func() { editionsExpanded.Set(true) })
						})
					} else if expanded && len(res.Editions) > recognizeCollapsedEditions {
						ui.Box().Style(style.Padding(4, 0, 0, 0)).Children(func() {
							button(buttonGhost, locales.RecognizeShowLessEditions(), icChevronUp).
								OnClick(func() { editionsExpanded.Set(false) })
						})
					}
				})
			})
		}
	})
}

func recognizeOwnershipText(h client.SearchHit) string {
	if h.Resource != nil {
		return locales.RecognizeDownloaded()
	}
	if h.InAppleLibrary != nil && *h.InAppleLibrary {
		return locales.RecognizeInLibrary()
	}
	return ""
}

func (a *App) recognizeEditionLine(h client.SearchHit) string {
	var parts []string
	if h.AlbumName != "" {
		parts = append(parts, h.AlbumName)
	}
	if len(h.ReleaseDate) >= 4 {
		parts = append(parts, h.ReleaseDate[:4])
	}
	if hints := shortHints(h.AudioTraits, 12); hints != "" {
		parts = append(parts, hints)
	}
	if h.DurationMS > 0 {
		parts = append(parts, format.Duration(time.Duration(h.DurationMS)*time.Millisecond))
	}
	if own := recognizeOwnershipText(h); own != "" {
		parts = append(parts, own)
	}
	if len(parts) == 0 {
		return a.songLine(h)
	}
	return joinParts(parts)
}

func (a *App) recognizeEditionRow(key string, h client.SearchHit) {
	row := ui.Row().Key(key).Style(
		style.Width(style.Fill),
		style.Padding(8, 0),
		style.Gap(12),
		style.Align(style.Center),
		style.BorderWidth(0, 0, 1, 0),
		style.BorderColor(adaptiveInk.Line),
	)
	row.Children(func() {
		widgets.Cover{
			ArtTemplate: h.ArtworkURL,
			ArtPx:       80,
			HoldArt:     a.holdArt,
			ArtKey:      artKey,
			Placeholder: hitPalette(h).Bg,
			Size:        40,
			Radius:      radiusControl,
			Color:       1,
			Border:      lightCoverBorder(),
		}.Show()
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(h.Name).Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
			ui.Text(a.recognizeEditionLine(h)).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
		})
		if h.AlbumID != "" {
			button(buttonGhost, locales.RecognizeOpenAlbum(), nil).OnClick(func() {
				a.openRecognizedAlbum(h)
			})
		}
		button(buttonGhost, locales.ActionDownload(), icDown).OnClick(func() {
			a.openOrDownload(h)
			a.Sync()
		})
	})
}

func (a *App) recognizeHistorySection(r *store.RecognizeState, editionsExpanded *ui.Signal[bool]) {
	ui.Column().Key("recognize-history").Style(style.Width(style.Fill), style.Gap(6), style.Padding(8, 0, 0, 0)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			sectionLabel(locales.RecognizeHistory())
			ui.Spacer()
			button(buttonGhost, locales.RecognizeClearHistory(), nil).OnClick(func() {
				a.Store.ClearRecognizeHistory()
				a.SyncStore()
			})
		})
		for i, entry := range r.History {
			idx := i
			res := entry.Result
			title := res.Match.Title
			sub := res.Match.Artist
			art := res.Match.CoverURL
			bg := adaptiveInk.Raise
			if res.Song != nil {
				title = res.Song.Name
				sub = a.songLine(*res.Song)
				if res.Song.ArtworkURL != "" {
					art = res.Song.ArtworkURL
				}
				bg = hitPalette(*res.Song).Bg
			}
			sourceLabel := a.recognizeSourceDisplay(entry.FileName, entry.Source)
			btn := ui.ButtonBase().Key(fmt.Sprintf("rec-hist-%d", i)).Style(
				style.Width(style.Fill),
				style.Padding(8, 8),
				style.Margin(0, -8),
				style.Gap(12),
				style.Align(style.Center),
				style.Justify(style.Start),
				style.Radius(radiusControl),
				style.Cursor(style.CursorPointer),
				style.Hover(style.Background(adaptiveInk.Wash)),
			).Label(title)
			btn.OnClick(func() {
				a.stopMicRecognition()
				editionsExpanded.Set(false)
				a.Store.SelectRecognizeHistory(idx)
				a.SyncStore()
			})
			btn.Children(func() {
				widgets.Cover{
					ArtTemplate: art,
					ArtPx:       80,
					HoldArt:     a.holdArt,
					ArtKey:      artKey,
					Placeholder: bg,
					Size:        38,
					Radius:      radiusControl,
					Color:       1,
					Border:      lightCoverBorder(),
				}.Show()
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"))
					ui.Text(sub).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
				})
				if sourceLabel != "" {
					ui.Text(sourceLabel).Style(
						style.FontSize(11.5), style.TextColor(adaptiveInk.Faint),
						style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(160),
					)
				}
			})
		}
	})
}

func (a *App) openRecognizedAlbum(h client.SearchHit) {
	a.stopMicRecognition()
	if h.AlbumID == "" {
		a.openOrDownload(h)
		a.Sync()
		return
	}
	a.OpenAlbum(client.SearchHit{
		Type:              "album",
		ID:                h.AlbumID,
		Name:              firstNonEmptyStr(h.AlbumName, h.Name),
		ArtistName:        h.ArtistName,
		ArtistID:          h.ArtistID,
		ArtistCredits:     h.ArtistCredits,
		ArtworkURL:        h.ArtworkURL,
		ArtworkBgColor:    h.ArtworkBgColor,
		ArtworkTextColor1: h.ArtworkTextColor1,
		ArtworkTextColor2: h.ArtworkTextColor2,
		ArtworkTextColor3: h.ArtworkTextColor3,
		ArtworkTextColor4: h.ArtworkTextColor4,
		AudioTraits:       h.AudioTraits,
	})
	a.Sync()
}

func sectionLabel(text string) {
	ui.Text(text).Style(
		style.FontSize(12), style.FontWeight(650),
		style.TextColor(adaptiveInk.Muted), style.SingleLine(true),
	)
}

func formatOffsetSeconds(sec float64) string {
	total := int(sec + 0.5)
	if total < 0 {
		total = 0
	}
	return fmt.Sprintf("%02d:%02d", total/60, total%60)
}
