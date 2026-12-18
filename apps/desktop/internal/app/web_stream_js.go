//go:build js

package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"syscall/js"
	"time"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"

	"amdl/internal/client"
)

const (
	pcmBackpressureMaxSec = 6.0
	pcmBackpressurePoll   = 50 * time.Millisecond
)

// fetchBrowserBytes fetches a byte range (or full URL) directly from the
// browser via CORS fetch() with zero server or relay fallback.
func fetchBrowserBytes(ctx context.Context, rawURL, rangeHeader string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ac := js.Global().Get("AbortController").New()
	stopAbort := context.AfterFunc(ctx, func() {
		defer func() { _ = recover() }()
		ac.Call("abort")
	})
	defer stopAbort()

	opts := js.Global().Get("Object").New()
	opts.Set("method", "GET")
	opts.Set("signal", ac.Get("signal"))
	opts.Set("mode", "cors")
	opts.Set("credentials", "omit")
	if rangeHeader != "" {
		hdrs := js.Global().Get("Object").New()
		hdrs.Set("Range", rangeHeader)
		opts.Set("headers", hdrs)
	}

	type fetchResult struct {
		data []byte
		err  error
	}
	ch := make(chan fetchResult, 1)

	p := js.Global().Call("fetch", rawURL, opts)
	var onResp, onRespErr, onBuf, onBufErr js.Func
	onResp = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer onResp.Release()
		defer onRespErr.Release()
		if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() {
			ch <- fetchResult{err: errors.New("empty fetch response")}
			return nil
		}
		resp := args[0]
		status := resp.Get("status").Int()
		if status < 200 || status >= 300 {
			ch <- fetchResult{err: fmt.Errorf("http %d", status)}
			return nil
		}
		abPromise := resp.Call("arrayBuffer")
		onBuf = js.FuncOf(func(_ js.Value, bargs []js.Value) any {
			defer onBuf.Release()
			defer onBufErr.Release()
			if len(bargs) == 0 || bargs[0].IsUndefined() || bargs[0].IsNull() {
				ch <- fetchResult{err: errors.New("empty arrayBuffer")}
				return nil
			}
			u8 := js.Global().Get("Uint8Array").New(bargs[0])
			buf := make([]byte, u8.Get("byteLength").Int())
			js.CopyBytesToGo(buf, u8)
			ch <- fetchResult{data: buf}
			return nil
		})
		onBufErr = js.FuncOf(func(_ js.Value, eargs []js.Value) any {
			defer onBuf.Release()
			defer onBufErr.Release()
			msg := "arrayBuffer failed"
			if len(eargs) > 0 && !eargs[0].IsUndefined() && !eargs[0].IsNull() {
				msg = eargs[0].Call("toString").String()
			}
			ch <- fetchResult{err: errors.New(msg)}
			return nil
		})
		abPromise.Call("then", onBuf, onBufErr)
		return nil
	})
	onRespErr = js.FuncOf(func(_ js.Value, eargs []js.Value) any {
		defer onResp.Release()
		defer onRespErr.Release()
		msg := "fetch failed"
		if len(eargs) > 0 && !eargs[0].IsUndefined() && !eargs[0].IsNull() {
			msg = eargs[0].Call("toString").String()
		}
		ch <- fetchResult{err: errors.New(msg)}
		return nil
	})
	p.Call("then", onResp, onRespErr)

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		return res.data, res.err
	}
}

// directSegmentReader feeds the fMP4 init segment followed by each encrypted
// HLS segment from startSegIdx onward into amcore-hiro-go/mp4.DecryptFragments.
type directSegmentReader struct {
	ctx       context.Context
	res       client.PlayerResolveResponse
	initBytes []byte
	nextSeg   int
	cur       []byte
	sentInit  bool
	onPause   func() error // backpressure hook before fetching next segment
}

func (r *directSegmentReader) Read(p []byte) (int, error) {
	for len(r.cur) == 0 {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		if !r.sentInit {
			r.sentInit = true
			r.cur = r.initBytes
			continue
		}
		if r.nextSeg >= len(r.res.Segments) {
			return 0, io.EOF
		}
		if r.onPause != nil {
			if err := r.onPause(); err != nil {
				return 0, err
			}
		}
		seg := r.res.Segments[r.nextSeg]
		r.nextSeg++
		segURL := seg.URI
		if segURL == "" {
			segURL = r.res.MediaURL
		}
		rng := segmentByteRangeHeader(seg.Offset, seg.Length)
		data, err := fetchBrowserBytes(r.ctx, segURL, rng)
		if err != nil {
			return 0, err
		}
		r.cur = data
	}
	n := copy(p, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}

type directStreamCallbacks struct {
	onLoudness    func(gainDB, peak float64)
	onRefreshKeys func(ctx context.Context) ([]client.PlayerKeyMaterial, error)
}

// streamDirectTrack fetches encrypted HLS init + segments directly from Apple
// CDN in the browser, decrypts them in pure Go via amcore-hiro-go/mp4 +
// fairplay, decodes ALAC via mp4.ALACDecoder or AAC via WebCodecs AudioDecoder,
// and streams planar Float32 PCM into engine's AudioWorklet slot.
func streamDirectTrack(
	ctx context.Context,
	engine *webAudioEngine,
	slot int,
	gen uint64,
	res client.PlayerResolveResponse,
	startSec float64,
	cb directStreamCallbacks,
) error {
	if res.MediaURL == "" && len(res.Segments) == 0 {
		return errors.New("missing direct stream media_url")
	}

	// 1. Fetch init segment directly from Apple CDN.
	initURL := res.MediaURL
	if initURL == "" && len(res.Segments) > 0 {
		initURL = res.Segments[0].URI
	}
	initRange := ""
	if res.InitRange != nil && res.InitRange.Length > 0 {
		initRange = segmentByteRangeHeader(res.InitRange.Offset, res.InitRange.Length)
	}
	initBytes, err := fetchBrowserBytes(ctx, initURL, initRange)
	if err != nil {
		return err
	}

	// Probe Apple loudness box (ludt) directly from the fetched init segment.
	if l, ok := ammp4.ReadLoudness(initBytes); ok && cb.onLoudness != nil {
		peak := l.Peak
		if peak <= 0 {
			peak = l.SamplePeak
		}
		cb.onLoudness(l.SoundCheckGain(), peak)
	}

	// 2. Parse edit-list priming trim (elst) and locate starting segment.
	elstSec := initBytesEditMediaTimeSec(initBytes)
	startSegIdx, skipSec := findSegmentForTimeWithEdit(res.Segments, startSec, elstSec)

	// 3. Build FairPlay key source from resolved 16-byte Key/IV list.
	var keyMu sync.Mutex
	keyMaterials := append([]client.PlayerKeyMaterial(nil), res.Keys...)
	keyOf := func(desc int, fresh bool) (ammp4.SampleDecrypter, error) {
		if fresh && cb.onRefreshKeys != nil {
			refreshed, rerr := cb.onRefreshKeys(ctx)
			if rerr != nil {
				return nil, rerr
			}
			keyMu.Lock()
			keyMaterials = refreshed
			keyMu.Unlock()
		}
		keyMu.Lock()
		kms := keyMaterials
		keyMu.Unlock()
		if len(kms) == 0 {
			return nil, errors.New("no FairPlay key available")
		}
		idx := desc - 1
		if idx < 0 || idx >= len(kms) {
			idx = 0
		}
		km := kms[idx]
		rawKey, err := base64.StdEncoding.DecodeString(km.Key)
		if err != nil {
			return nil, err
		}
		rawIV, err := base64.StdEncoding.DecodeString(km.IV)
		if err != nil {
			return nil, err
		}
		fpKey, err := fairplay.NewKey(rawKey, rawIV)
		if err != nil {
			return nil, err
		}
		return ammp4.NewFairPlayDecrypter(fpKey)
	}

	// 4. Stream through amcore-hiro-go/mp4.DecryptFragments.
	var (
		alacDec          *ammp4.ALACDecoder
		alacScale        float32
		aacDec           *webCodecsAACDecoder
		sampleRate       int = res.SampleRate
		timescale        uint32
		skipRemaining    int64
		fragSkipApplied  bool
		aacSkipMu        sync.Mutex
		aacSkipSec       float64 = skipSec
		aacSkipInit      bool
		aacSkipRemaining int64
		aacTimestampUs   int64
		pcmScratch       [][]float32
	)
	defer func() {
		if aacDec != nil {
			aacDec.Close()
		}
	}()

	waitBackpressure := func() error {
		for engine.BufferedSec(slot, gen) > pcmBackpressureMaxSec {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pcmBackpressurePoll):
			}
		}
		return ctx.Err()
	}

	yieldMain := func(fctx context.Context) error {
		select {
		case <-fctx.Done():
			return fctx.Err()
		case <-time.After(time.Millisecond):
			return nil
		}
	}

	segReader := &directSegmentReader{
		ctx:       ctx,
		res:       res,
		initBytes: initBytes,
		nextSeg:   startSegIdx,
		onPause:   waitBackpressure,
	}

	err = ammp4.DecryptFragments(ctx, segReader, keyOf, ammp4.FragmentOptions{
		Workers: 1,
		OnInit: func(init *mp4ff.InitSegment, _ ammp4.InitEncryption) (ammp4.InitDecision, error) {
			if es := extractAudioEditMediaTimeSec(init); es > 0 {
				elstSec = es
			}
			entry, ts, err := findAudioSampleEntry(init)
			if err != nil {
				return ammp4.InitDecision{}, err
			}
			timescale = ts
			if sampleRate <= 0 {
				sampleRate = int(entry.SampleRate)
			}
			if sampleRate <= 0 && ts > 0 {
				sampleRate = int(ts)
			}
			if sampleRate <= 0 {
				sampleRate = 44100
			}

			if alacBox := findALACBox(entry); alacBox != nil {
				params := alacParamsFromBox(alacBox)
				if params.SampleRate > 0 {
					sampleRate = int(params.SampleRate)
				}
				dec, err := ammp4.NewALACDecoder(params)
				if err != nil {
					return ammp4.InitDecision{}, err
				}
				alacDec = dec
				alacScale = float32(1.0 / math.Ldexp(1, int(params.SampleSize)-1))
				skipRemaining = int64(math.Round(skipSec * float64(sampleRate)))
			} else if entry.Esds != nil {
				if !engine.SupportsWebCodecs() {
					return ammp4.InitDecision{}, errors.New("browser lacks WebCodecs AudioDecoder for AAC")
				}
				descBytes, codecStr, channels := aacCodecInfoFromEntry(entry)
				dec, err := newWebCodecsAACDecoder(codecStr, sampleRate, channels, descBytes, func(jsPlanes []js.Value, frames, outRate int) {
					aacSkipMu.Lock()
					if !aacSkipInit {
						aacSkipInit = true
						// Use decoded output sample rate (e.g. 44100/48000 for SBR HE-AAC
						// whose stsd box reports half-rate core 22050/24000).
						rate := outRate
						if rate <= 0 {
							rate = sampleRate
						}
						aacSkipRemaining = int64(math.Round(aacSkipSec*float64(rate))) + aacDecoderOutputDelaySamples(codecStr, sampleRate, outRate)
					}
					rem := aacSkipRemaining
					if rem > 0 {
						if int64(frames) <= rem {
							aacSkipRemaining -= int64(frames)
							aacSkipMu.Unlock()
							return
						}
						// Trim leading frames within this AudioData buffer.
						trim := int(rem)
						aacSkipRemaining = 0
						trimmed := make([]js.Value, len(jsPlanes))
						for ch, arr := range jsPlanes {
							trimmed[ch] = arr.Call("slice", trim)
						}
						jsPlanes = trimmed
						frames -= trim
					}
					aacSkipMu.Unlock()
					engine.PushPCMJS(slot, gen, jsPlanes, frames, outRate)
				})
				if err != nil {
					return ammp4.InitDecision{}, err
				}
				aacDec = dec
			} else {
				return ammp4.InitDecision{}, fmt.Errorf("unsupported browser codec entry %q", entry.Type())
			}

			return ammp4.InitDecision{Check: ammp4.PlausibilityChecker(res.Codec)}, nil
		},
		OnFragment: func(fctx context.Context, frag *ammp4.FragmentInput) error {
			if !fragSkipApplied {
				fragSkipApplied = true
				var bmdt uint64
				hasTfdt := frag.Traf != nil && frag.Traf.Tfdt != nil
				if hasTfdt {
					bmdt = frag.Traf.Tfdt.BaseMediaDecodeTime()
				}
				exactSkip := skipSec
				if hasTfdt && timescale > 0 {
					exactSkip = exactFragmentSkipSec(startSec, elstSec, bmdt, timescale, skipSec)
				}
				if alacDec != nil {
					skipRemaining = int64(math.Round(exactSkip * float64(sampleRate)))
				} else if aacDec != nil {
					aacSkipMu.Lock()
					aacSkipSec = exactSkip
					aacSkipMu.Unlock()
				}
			}
			if frag.Encrypted && frag.DecryptFrom < len(frag.Samples) {
				var tailEncs []ammp4.SampleEncryption
				if len(frag.Encs) >= len(frag.Samples) {
					tailEncs = frag.Encs[frag.DecryptFrom:]
				}
				if err := ammp4.DecryptSamples(frag.Decrypter, frag.Samples[frag.DecryptFrom:], tailEncs, 1); err != nil {
					return err
				}
			}
			pushedInBurst := 0
			skippedInBurst := 0
			aacQueuedInBurst := 0
			for i, sample := range frag.Samples {
				if fctx.Err() != nil {
					return fctx.Err()
				}
				if len(sample) == 0 {
					continue
				}
				if alacDec != nil {
					chans, n, err := alacDec.DecodePacket(sample)
					if err != nil {
						return err
					}
					if n <= 0 || len(chans) == 0 {
						continue
					}
					start := 0
					if skipRemaining > 0 {
						if int64(n) <= skipRemaining {
							skipRemaining -= int64(n)
							skippedInBurst++
							if skippedInBurst >= 64 {
								skippedInBurst = 0
								if err := yieldMain(fctx); err != nil {
									return err
								}
							}
							continue
						}
						start = int(skipRemaining)
						skipRemaining = 0
					}
					outCount := n - start
					if outCount <= 0 {
						continue
					}
					outCh := min(len(chans), 2)
					if len(pcmScratch) != outCh {
						pcmScratch = make([][]float32, outCh)
					}
					for ch := range outCh {
						if cap(pcmScratch[ch]) < outCount {
							pcmScratch[ch] = make([]float32, outCount)
						}
						dst := pcmScratch[ch][:outCount]
						src := chans[ch][start:n]
						for j, s := range src {
							dst[j] = float32(s) * alacScale
						}
						pcmScratch[ch] = dst
					}
					if !engine.PushPCMPlanar(slot, gen, pcmScratch, sampleRate) {
						return context.Canceled
					}
					pushedInBurst++
					if pushedInBurst >= 8 {
						pushedInBurst = 0
						if err := yieldMain(fctx); err != nil {
							return err
						}
						if err := waitBackpressure(); err != nil {
							return err
						}
					}
				} else if aacDec != nil {
					var durUs int64 = 23220
					if i < len(frag.Metas) && frag.Metas[i].Duration > 0 && timescale > 0 {
						durUs = int64(float64(frag.Metas[i].Duration) * 1_000_000 / float64(timescale))
					}
					if err := aacDec.Decode(sample, aacTimestampUs, durUs); err != nil {
						return err
					}
					aacTimestampUs += durUs
					aacQueuedInBurst++
					if aacQueuedInBurst >= 16 {
						aacQueuedInBurst = 0
						if err := yieldMain(fctx); err != nil {
							return err
						}
						if err := waitBackpressure(); err != nil {
							return err
						}
					}
				}
			}
			return waitBackpressure()
		},
	})
	if err != nil {
		return err
	}
	if aacDec != nil {
		_ = aacDec.Flush(ctx)
	}
	engine.MarkEOS(slot, gen)
	return nil
}

// webCodecsAACDecoder wraps the browser's native WebCodecs AudioDecoder for
// streaming AAC-LC / HE-AAC / stereo Atmos frames into the shared AudioWorklet.
type webCodecsAACDecoder struct {
	dec      js.Value
	onOutput js.Func
	onError  js.Func
	mu       sync.Mutex
	lastErr  error
	closed   bool
}

func newWebCodecsAACDecoder(codec string, sampleRate, channels int, description []byte, emit func(planes []js.Value, frames, outRate int)) (*webCodecsAACDecoder, error) {
	d := &webCodecsAACDecoder{}
	d.onOutput = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() {
			return nil
		}
		ad := args[0]
		defer ad.Call("close")
		if d.closed {
			return nil
		}
		chCount := ad.Get("numberOfChannels").Int()
		frames := ad.Get("numberOfFrames").Int()
		outRate := ad.Get("sampleRate").Int()
		if chCount <= 0 || frames <= 0 {
			return nil
		}
		format := ad.Get("format").String()
		outCh := min(chCount, 2)
		planes := make([]js.Value, outCh)
		if strings.HasSuffix(format, "-planar") {
			for ch := range outCh {
				arr := js.Global().Get("Float32Array").New(frames)
				copyOpts := js.Global().Get("Object").New()
				copyOpts.Set("planeIndex", ch)
				copyOpts.Set("format", "f32-planar")
				ad.Call("copyTo", arr, copyOpts)
				planes[ch] = arr
			}
		} else {
			interleaved := js.Global().Get("Float32Array").New(frames * chCount)
			copyOpts := js.Global().Get("Object").New()
			copyOpts.Set("planeIndex", 0)
			copyOpts.Set("format", "f32")
			ad.Call("copyTo", interleaved, copyOpts)
			rawBytes := make([]byte, frames*chCount*4)
			u8 := js.Global().Get("Uint8Array").New(interleaved.Get("buffer"), interleaved.Get("byteOffset"), interleaved.Get("byteLength"))
			js.CopyBytesToGo(rawBytes, u8)
			goPlanes := make([][]float32, outCh)
			for ch := range outCh {
				goPlanes[ch] = make([]float32, frames)
			}
			for f := range frames {
				for ch := range outCh {
					off := (f*chCount + ch) * 4
					bits := uint32(rawBytes[off]) | uint32(rawBytes[off+1])<<8 | uint32(rawBytes[off+2])<<16 | uint32(rawBytes[off+3])<<24
					goPlanes[ch][f] = math.Float32frombits(bits)
				}
			}
			for ch := range outCh {
				arr := js.Global().Get("Float32Array").New(frames)
				b := make([]byte, frames*4)
				for f, v := range goPlanes[ch] {
					bits := math.Float32bits(v)
					b[f*4] = byte(bits)
					b[f*4+1] = byte(bits >> 8)
					b[f*4+2] = byte(bits >> 16)
					b[f*4+3] = byte(bits >> 24)
				}
				dstU8 := js.Global().Get("Uint8Array").New(arr.Get("buffer"), arr.Get("byteOffset"), arr.Get("byteLength"))
				js.CopyBytesToJS(dstU8, b)
				planes[ch] = arr
			}
		}
		emit(planes, frames, outRate)
		return nil
	})
	d.onError = js.FuncOf(func(_ js.Value, args []js.Value) any {
		msg := "webcodecs audio decode error"
		if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
			msg = args[0].Call("toString").String()
		}
		d.mu.Lock()
		d.lastErr = errors.New(msg)
		d.mu.Unlock()
		return nil
	})

	initObj := js.Global().Get("Object").New()
	initObj.Set("output", d.onOutput)
	initObj.Set("error", d.onError)
	d.dec = js.Global().Get("AudioDecoder").New(initObj)

	cfg := js.Global().Get("Object").New()
	cfg.Set("codec", codec)
	cfg.Set("sampleRate", sampleRate)
	cfg.Set("numberOfChannels", max(1, channels))
	if len(description) > 0 {
		u8 := js.Global().Get("Uint8Array").New(len(description))
		js.CopyBytesToJS(u8, description)
		cfg.Set("description", u8)
	}
	d.dec.Call("configure", cfg)
	return d, nil
}

func (d *webCodecsAACDecoder) Decode(sample []byte, timestampUs, durationUs int64) error {
	d.mu.Lock()
	err := d.lastErr
	d.mu.Unlock()
	if err != nil {
		return err
	}
	u8 := js.Global().Get("Uint8Array").New(len(sample))
	js.CopyBytesToJS(u8, sample)
	initObj := js.Global().Get("Object").New()
	initObj.Set("type", "key")
	initObj.Set("timestamp", timestampUs)
	initObj.Set("duration", durationUs)
	initObj.Set("data", u8)
	chunk := js.Global().Get("EncodedAudioChunk").New(initObj)
	d.dec.Call("decode", chunk)
	return nil
}

func (d *webCodecsAACDecoder) Flush(ctx context.Context) error {
	if d.closed || d.dec.IsUndefined() || d.dec.IsNull() {
		return nil
	}
	done := make(chan error, 1)
	p := d.dec.Call("flush")
	var onOK, onErr js.Func
	onOK = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		defer onOK.Release()
		defer onErr.Release()
		done <- nil
		return nil
	})
	onErr = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer onOK.Release()
		defer onErr.Release()
		msg := "webcodecs flush failed"
		if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
			msg = args[0].Call("toString").String()
		}
		done <- errors.New(msg)
		return nil
	})
	p.Call("then", onOK, onErr)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

func (d *webCodecsAACDecoder) Close() {
	if d.closed {
		return
	}
	d.closed = true
	if !d.dec.IsUndefined() && !d.dec.IsNull() {
		defer func() { _ = recover() }()
		d.dec.Call("close")
	}
	d.onOutput.Release()
	d.onError.Release()
}

func findAudioSampleEntry(init *mp4ff.InitSegment) (*mp4ff.AudioSampleEntryBox, uint32, error) {
	if init == nil || init.Moov == nil {
		return nil, 0, errors.New("missing moov in init segment")
	}
	for _, trak := range init.Moov.Traks {
		if trak.Mdia == nil || trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil || trak.Mdia.Minf.Stbl.Stsd == nil {
			continue
		}
		var ts uint32
		if trak.Mdia.Mdhd != nil {
			ts = trak.Mdia.Mdhd.Timescale
		}
		for _, child := range trak.Mdia.Minf.Stbl.Stsd.Children {
			if ase, ok := child.(*mp4ff.AudioSampleEntryBox); ok {
				return ase, ts, nil
			}
		}
	}
	return nil, 0, errors.New("no audio sample entry in init segment")
}

func findALACBox(entry *mp4ff.AudioSampleEntryBox) *mp4ff.AlacBox {
	if entry == nil {
		return nil
	}
	if entry.Alac != nil {
		return entry.Alac
	}
	for _, child := range entry.Children {
		if b, ok := child.(*mp4ff.AlacBox); ok {
			return b
		}
		if wave, ok := child.(*mp4ff.WaveBox); ok {
			for _, nested := range wave.Children {
				if b, ok := nested.(*mp4ff.AlacBox); ok {
					return b
				}
			}
		}
	}
	return nil
}

func alacParamsFromBox(b *mp4ff.AlacBox) ammp4.ALACParams {
	return ammp4.ALACParams{
		MaxSamplesPerFrame: b.FrameLength,
		SampleSize:         b.BitDepth,
		RiceHistoryMult:    b.Pb,
		RiceInitialHistory: b.Mb,
		RiceLimit:          b.Kb,
		Channels:           b.NumChannels,
		SampleRate:         b.SampleRate,
	}
}

func aacCodecInfoFromEntry(entry *mp4ff.AudioSampleEntryBox) (desc []byte, codec string, channels int) {
	channels = int(entry.ChannelCount)
	if channels <= 0 {
		channels = 2
	}
	codec = "mp4a.40.2"
	if entry.Esds != nil && entry.Esds.DecConfigDescriptor != nil && entry.Esds.DecConfigDescriptor.DecSpecificInfo != nil {
		desc = entry.Esds.DecConfigDescriptor.DecSpecificInfo.DecConfig
	}
	if cfg, ok := ammp4.AACConfigFromAudioEntry(entry); ok && cfg.IsAAC {
		switch cfg.ObjectType {
		case 5:
			codec = "mp4a.40.5"
		case 29:
			codec = "mp4a.40.29"
		case 42:
			codec = "mp4a.40.42"
		}
		if cfg.ChannelConfig > 0 && cfg.ChannelConfig <= 6 {
			channels = int(cfg.ChannelConfig)
		}
	}
	return desc, codec, channels
}
