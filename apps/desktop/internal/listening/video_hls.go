//go:build !js

package listening

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/internal/mvstream"
)

// The system player owns A/V synchronization and seeking. Only this session's
// opaque loopback path exposes the VOD playlists; no upstream URL appears in
// them and the AMDL backend handles no media requests.
func StartHLSVideoLoopback(ctx context.Context, resolved ResolvedVideo) (string, func(), error) {
	p := resolved.HLS
	reader, err := mvstream.OpenWithStartup(ctx, resolved.HTTPClient, p, resolved.Startup)
	if err != nil {
		return "", nil, err
	}
	var startSec float64
	if total := reader.Duration(); resolved.StartAt > 2*time.Second && total > 2*time.Second {
		clamped := min(resolved.StartAt, total-time.Second)
		if clamped > 2*time.Second {
			startSec = clamped.Seconds()
		}
	}
	mux := http.NewServeMux()
	var startTag string
	if startSec > 0 {
		startTag = fmt.Sprintf("#EXT-X-START:TIME-OFFSET=%.3f,PRECISE=YES\n", startSec)
	}
	master := fmt.Sprintf(`#EXTM3U
#EXT-X-VERSION:7
%s#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Default",DEFAULT=YES,AUTOSELECT=YES,URI="audio/index.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=%d,CODECS="%s,%s",AUDIO="audio"
video/index.m3u8
`, startTag, max(1, p.Bandwidth), p.Video.Codec, p.Audio.Codec)
	servePlaylist := func(route, body string) {
		mux.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			http.ServeContent(w, r, "index.m3u8", time.Time{}, strings.NewReader(body))
		})
	}
	servePlaylist("/master.m3u8", master)
	// Bound memory and outstanding CDN requests even if the host issues
	// speculative requests during a rapid sequence of seeks.
	slots := make(chan struct{}, 4)
	var ccMu sync.Mutex
	ccBySeg := make(map[int][]subtitles.CEA608Packet)
	collectVideoCaptions := func(segIdx int, decrypted []byte) {
		if resolved.OnCaptions == nil || len(decrypted) == 0 {
			return
		}
		pkts, cerr := reader.Video.ExtractCC1(decrypted)
		if cerr != nil || len(pkts) == 0 {
			return
		}
		ccMu.Lock()
		ccBySeg[segIdx] = pkts
		var all []subtitles.CEA608Packet
		for _, list := range ccBySeg {
			all = append(all, list...)
		}
		ccMu.Unlock()
		if cues := subtitles.DecodeCEA608(all); len(cues) > 0 {
			resolved.OnCaptions(cues)
		}
	}

	guardedRead := func(name string, src *mvstream.TrackReader) func(context.Context, int) ([]byte, error) {
		return func(rctx context.Context, i int) ([]byte, error) {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-rctx.Done():
				return nil, rctx.Err()
			}
			// A slot may be released while the parent cancellation is
			// still propagating to the individual HTTP requests.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			data, rerr := src.Read(rctx, i)
			if rerr == nil && name == "video" {
				collectVideoCaptions(i, data)
			}
			return data, rerr
		}
	}
	serveTrack := func(name string, track mvstream.Track, src *mvstream.TrackReader, window *videoPreroll) {
		root := "/" + name + "/"
		read := guardedRead(name, src)
		servePlaylist(root+"index.m3u8", vodPlaylist(track, startSec))
		mux.HandleFunc("GET "+root+"init.mp4", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", name+"/mp4")
			http.ServeContent(w, r, "init.mp4", time.Time{}, bytes.NewReader(src.Init()))
		})
		mux.HandleFunc("GET "+root+"{segment}", func(w http.ResponseWriter, r *http.Request) {
			n, ok := strings.CutSuffix(r.PathValue("segment"), ".m4s")
			i, err := strconv.Atoi(n)
			if !ok || err != nil || i < 0 || i >= len(track.Segments) {
				http.NotFound(w, r)
				return
			}
			data, err := window.read(r.Context(), i, read)
			if err != nil {
				http.Error(w, "media segment unavailable", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", name+"/mp4")
			http.ServeContent(w, r, n+".m4s", time.Time{}, bytes.NewReader(data))
		})
	}
	video, audio := &videoPreroll{budget: 16 << 20}, &videoPreroll{budget: 2 << 20}
	serveTrack("video", p.Video, reader.Video, video)
	serveTrack("audio", p.Audio, reader.Audio, audio)
	url, stop, err := startVideoLoopback(ctx, mux, "master.m3u8")
	if err != nil {
		return "", nil, err
	}
	// When switching mid-playback, prefetch the target video & audio segment
	// immediately while the native decoder parses the master playlist and init
	// segments, so AVPlayer hits decrypted memory instead of waiting on CDN.
	if startSec > 0 {
		prefetch := func(name string, track mvstream.Track, src *mvstream.TrackReader, window *videoPreroll) {
			idx := trackSegmentAt(track, startSec)
			if idx < 0 || idx >= len(track.Segments) {
				return
			}
			read := guardedRead(name, src)
			go func() {
				_, _ = window.read(ctx, idx, read)
			}()
		}
		prefetch("video", p.Video, reader.Video, video)
		prefetch("audio", p.Audio, reader.Audio, audio)
	}
	// Release even if the engine stops requesting fragments while paused.
	expire := func() { video.expire(); audio.expire() }
	timer := time.AfterFunc(8*time.Second, expire)
	return url, func() { timer.Stop(); expire(); stop() }, nil
}

func trackSegmentAt(track mvstream.Track, sec float64) int {
	if len(track.Segments) == 0 || sec <= 0 {
		return 0
	}
	var elapsed float64
	for i, seg := range track.Segments {
		next := elapsed + seg.Duration
		if sec < next {
			return i
		}
		elapsed = next
	}
	return len(track.Segments) - 1
}

// Native engines can request the same fragments again when an early seek
// lands, or immediately after a background switch prefetch starts. Deduplicate
// concurrent fetches without coupling caller cancellations.
type videoPreroll struct {
	mu           sync.Mutex
	expired      bool
	budget, used int
	parts        []prerollPart
	inflight     map[int]*prerollFlight
}

type prerollPart struct {
	index int
	data  []byte
}

type prerollFlight struct {
	done chan struct{}
	data []byte
	err  error
}

func (w *videoPreroll) expire() {
	w.mu.Lock()
	w.expired = true
	w.parts = nil
	w.used = 0
	w.mu.Unlock()
}

func (w *videoPreroll) read(ctx context.Context, i int, fetch func(context.Context, int) ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w.mu.Lock()
	if w.expired {
		w.mu.Unlock()
		return fetch(ctx, i)
	}
	for _, part := range w.parts {
		if part.index == i {
			w.mu.Unlock()
			return part.data, nil
		}
	}
	if f := w.inflight[i]; f != nil {
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-f.done:
			if f.err == nil && len(f.data) > 0 {
				return f.data, nil
			}
			// Previous flight failed or was canceled; retry on our own context.
			return fetch(ctx, i)
		}
	}
	if w.inflight == nil {
		w.inflight = make(map[int]*prerollFlight)
	}
	flight := &prerollFlight{done: make(chan struct{})}
	w.inflight[i] = flight
	w.mu.Unlock()

	data, err := fetch(ctx, i)
	flight.data, flight.err = data, err
	w.mu.Lock()
	if w.inflight[i] == flight {
		delete(w.inflight, i)
	}
	close(flight.done)
	if err == nil && len(data) > 0 && cap(data) <= w.budget && ctx.Err() == nil && !w.expired &&
		!slices.ContainsFunc(w.parts, func(p prerollPart) bool { return p.index == i }) {
		for len(w.parts) >= 8 || w.used+cap(data) > w.budget {
			w.used -= cap(w.parts[0].data)
			w.parts = slices.Delete(w.parts, 0, 1)
		}
		w.parts = append(w.parts, prerollPart{i, data})
		w.used += cap(data)
	}
	w.mu.Unlock()
	return data, err
}

func vodPlaylist(track mvstream.Track, startSec float64) string {
	var longest float64
	for _, s := range track.Segments {
		longest = max(longest, s.Duration)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%.0f\n#EXT-X-PLAYLIST-TYPE:VOD\n", math.Ceil(longest))
	if startSec > 0 {
		fmt.Fprintf(&b, "#EXT-X-START:TIME-OFFSET=%.3f,PRECISE=YES\n", startSec)
	}
	b.WriteString("#EXT-X-MAP:URI=\"init.mp4\"\n")
	for i, s := range track.Segments {
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n%d.m4s\n", s.Duration, i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

// FetchWebVTTSubtitles downloads and merges an HLS WebVTT subtitle rendition
// (or direct .vtt URL) on demand for interactive playback.
func FetchWebVTTSubtitles(ctx context.Context, hc *http.Client, playlistURL string) ([]subtitles.Cue, error) {
	if strings.TrimSpace(playlistURL) == "" {
		return nil, nil
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	raw, err := mvstream.Fetch(ctx, hc, playlistURL, nil)
	if err != nil {
		return nil, err
	}
	body := string(raw)
	pl, err := hls.ParseEncryptedMediaPlaylist(body, playlistURL)
	if err != nil {
		if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(body, "\uFEFF")), "WEBVTT") {
			return subtitles.ParseWebVTT(body), nil
		}
		return nil, err
	}
	segments := make([]string, 0, len(pl.Segments))
	for _, seg := range pl.Segments {
		segURL := mvstream.ResourceURL(playlistURL, seg.URI)
		sb, serr := mvstream.Fetch(ctx, hc, segURL, seg.ByteRange)
		if serr != nil {
			return nil, serr
		}
		segments = append(segments, string(sb))
	}
	return subtitles.MergeWebVTTSegments(segments), nil
}
