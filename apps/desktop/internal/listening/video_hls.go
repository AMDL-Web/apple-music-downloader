//go:build !js

package listening

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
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
	serveTrack := func(name string, track mvstream.Track, src *mvstream.TrackReader) {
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
			data, err := src.Read(r.Context(), i)
			if err != nil {
				http.Error(w, "media segment unavailable", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", name+"/mp4")
			http.ServeContent(w, r, n+".m4s", time.Time{}, bytes.NewReader(data))
		})
	}
	serveTrack("video", p.Video, reader.Video)
	serveTrack("audio", p.Audio, reader.Audio)
	return startVideoLoopback(ctx, mux, "master.m3u8")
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
