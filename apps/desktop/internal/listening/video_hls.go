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
	mux := http.NewServeMux()
	master := fmt.Sprintf(`#EXTM3U
#EXT-X-VERSION:7
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Default",DEFAULT=YES,AUTOSELECT=YES,URI="audio/index.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=%d,CODECS="%s,%s",AUDIO="audio"
video/index.m3u8
`, max(1, p.Bandwidth), p.Video.Codec, p.Audio.Codec)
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
	serveTrack := func(name string, track mvstream.Track, src *mvstream.TrackReader, window *videoPreroll) {
		root := "/" + name + "/"
		servePlaylist(root+"index.m3u8", vodPlaylist(track))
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
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-r.Context().Done():
				return
			}
			// A slot may be released while the parent cancellation is
			// still propagating to the individual HTTP requests.
			if ctx.Err() != nil {
				return
			}
			data, err := window.read(r.Context(), i, src.Read)
			if err != nil {
				http.Error(w, "media segment unavailable", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", name+"/mp4")
			http.ServeContent(w, r, n+".m4s", time.Time{}, bytes.NewReader(data))
		})
	}
	video, audio := &videoPreroll{budget: 12 << 20}, &videoPreroll{budget: 2 << 20}
	serveTrack("video", p.Video, reader.Video, video)
	serveTrack("audio", p.Audio, reader.Audio, audio)
	url, stop, err := startVideoLoopback(ctx, mux, "master.m3u8")
	if err != nil {
		return "", nil, err
	}
	// Release even if the engine stops requesting fragments while paused.
	expire := func() { video.expire(); audio.expire() }
	timer := time.AfterFunc(8*time.Second, expire)
	return url, func() { timer.Stop(); expire(); stop() }, nil
}

// Native engines can request the same fragments again when an early seek
// lands. Keep only completed responses, private to this track and decoder.
// Don't couple concurrent requests: canceling a speculative read must not
// abort the seek that replaces it.
type videoPreroll struct {
	mu           sync.Mutex
	expired      bool
	budget, used int
	parts        []prerollPart
}

type prerollPart struct {
	index int
	data  []byte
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
	w.mu.Unlock()
	data, err := fetch(ctx, i)
	if err != nil || len(data) == 0 || cap(data) > w.budget || ctx.Err() != nil {
		return data, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.expired || slices.ContainsFunc(w.parts, func(p prerollPart) bool { return p.index == i }) {
		return data, nil
	}
	for len(w.parts) >= 8 || w.used+cap(data) > w.budget {
		w.used -= cap(w.parts[0].data)
		w.parts = slices.Delete(w.parts, 0, 1)
	}
	w.parts = append(w.parts, prerollPart{i, data})
	w.used += cap(data)
	return data, nil
}

func vodPlaylist(track mvstream.Track) string {
	var longest float64
	for _, s := range track.Segments {
		longest = max(longest, s.Duration)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%.0f\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-MAP:URI=\"init.mp4\"\n", math.Ceil(longest))
	for i, s := range track.Segments {
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n%d.m4s\n", s.Duration, i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}
