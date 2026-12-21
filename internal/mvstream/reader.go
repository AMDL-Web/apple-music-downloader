package mvstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"

	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/subtitles"
)

// Reader borrows the playback transport. Only the two initialization
// segments are resident for the session; a seek does not read the prefix.
type Reader struct {
	Video, Audio *TrackReader
	timeline     []entry
	firstAudio   []byte
}

type TrackReader struct {
	http      *http.Client
	track     Track
	raw, init []byte
	initSeg   *mp4ff.InitSegment
	dec       mp4.SampleDecrypter
}

type entry struct {
	start        time.Duration
	video, audio int // -1 when only the other track starts here
}

func Open(ctx context.Context, hc *http.Client, p *Plan) (*Reader, error) {
	return OpenWithStartup(ctx, hc, p, nil)
}

func OpenWithStartup(ctx context.Context, hc *http.Client, p *Plan, cache *Startup) (*Reader, error) {
	if p == nil {
		return nil, errors.New("mv: missing HLS plan")
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var a *TrackReader
	var audioErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		a, audioErr = openTrack(ctx, hc, p.Audio, cache)
		if audioErr != nil {
			cancel()
		}
	}()
	v, err := openTrack(ctx, hc, p.Video, cache)
	if err != nil {
		cancel()
	}
	<-done
	if audioErr != nil && (err == nil || errors.Is(err, context.Canceled)) {
		return nil, fmt.Errorf("mv: audio init: %w", audioErr)
	}
	if err != nil {
		return nil, fmt.Errorf("mv: video init: %w", err)
	}
	return &Reader{Video: v, Audio: a, timeline: mergeTimeline(p.Video, p.Audio)}, nil
}

func openTrack(ctx context.Context, hc *http.Client, t Track, cache *Startup) (*TrackReader, error) {
	if err := validateTrack(t); err != nil {
		return nil, err
	}
	var span ByteRange
	if t.Init.Range != nil {
		span = *t.Init.Range
	}
	raw, err := cache.Read(ctx, t.Init.URL, span, func() ([]byte, error) { return fetchPiece(ctx, hc, t.Init) })
	if err != nil {
		return nil, err
	}
	init, _, err := mp4.ReadInitSegment(bytes.NewReader(raw), 0)
	if err != nil {
		return nil, err
	}
	r := &TrackReader{http: hc, track: t, raw: raw, init: raw, initSeg: init}
	if enc := mp4.InspectInitEncryption(init); enc.Scheme != "" {
		r.dec, err = mp4.NewSampleDecrypterWithIV(enc, t.Key, t.IV)
		if err != nil {
			return nil, err
		}
		if _, err := mp4.PrepareInit(init); err != nil {
			return nil, err
		}
		var b bytes.Buffer
		if err := init.Encode(&b); err != nil {
			return nil, err
		}
		r.init = b.Bytes()
	}
	return r, nil
}

func (r *TrackReader) Init() []byte { return r.init }

// ExtractCC1 extracts timestamped CEA-608 CC1 packets from a decrypted media
// segment using the track's parsed init segment (preferring embedded clcp/c608
// tracks and falling back to H.264/HEVC SEI payloads).
func (r *TrackReader) ExtractCC1(decryptedSeg []byte) ([]subtitles.CEA608Packet, error) {
	if r == nil || r.initSeg == nil || len(decryptedSeg) == 0 {
		return nil, nil
	}
	return subtitles.ExtractFragmentCC1Packets(r.initSeg, decryptedSeg)
}

// SegmentStart returns the nominal HLS media playlist start offset of segment i.
func (r *TrackReader) SegmentStart(i int) time.Duration {
	if r == nil || i <= 0 {
		return 0
	}
	limit := min(i, len(r.track.Segments))
	var sec float64
	for j := range limit {
		sec += r.track.Segments[j].Duration
	}
	return time.Duration(sec * float64(time.Second))
}

// SegmentOrigin returns the earliest media-track tfdt presentation origin
// recorded in decryptedSeg.
func (r *TrackReader) SegmentOrigin(decryptedSeg []byte) (time.Duration, bool) {
	if r == nil || r.initSeg == nil || len(decryptedSeg) == 0 {
		return 0, false
	}
	return subtitles.FragmentMediaOrigin(r.initSeg, decryptedSeg)
}

func (r *TrackReader) Read(ctx context.Context, i int) ([]byte, error) {
	if i < 0 || i >= len(r.track.Segments) {
		return nil, errors.New("mv: invalid segment index")
	}
	s := r.track.Segments[i]
	data, err := fetchPiece(ctx, r.http, s)
	if err != nil || r.dec == nil {
		return data, err
	}
	// amcore's passthrough preserves tfdt/fragment boundaries. Give it a
	// self-contained stream, then omit the already delivered init.
	var out bytes.Buffer
	out.Grow(len(r.init) + len(data))
	src := io.MultiReader(bytes.NewReader(r.raw), bytes.NewReader(data))
	key := func(int, bool) (mp4.SampleDecrypter, error) { return r.dec, nil }
	if err := mp4.DecryptStream(ctx, src, &out, key, mp4.StreamOptions{}); err != nil {
		return nil, err
	}
	frag, ok := bytes.CutPrefix(out.Bytes(), r.init)
	if !ok || len(frag) == 0 {
		return nil, errors.New("mv: inconsistent fragment initialization")
	}
	return frag, nil
}

// Playback buffers one complete fragment at a time, unlike streaming
// downloads. Fail a broken or oversized segment instead of buffering a movie.
func fetchPiece(ctx context.Context, hc *http.Client, p Piece) ([]byte, error) {
	const limit = 64 << 20
	var br *hls.ByteRange
	if p.Range != nil {
		if p.Range.Length <= 0 || p.Range.Length > limit || p.Range.Offset < 0 {
			return nil, errors.New("mv: invalid playback range")
		}
		br = &hls.ByteRange{Offset: p.Range.Offset, Length: p.Range.Length, HasOffset: true}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var buf bytes.Buffer
	if err := stream(ctx, hc, p.URL, br, &buf, limit); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Merge start times, not indices: audio and video EXTINF durations, counts
// and final partial segments need not match.
func mergeTimeline(v, a Track) []entry {
	var out []entry
	var vt, at time.Duration
	for vi, ai := 0, 0; vi < len(v.Segments) || ai < len(a.Segments); {
		e := entry{video: -1, audio: -1}
		takeVideo := vi < len(v.Segments) && (ai == len(a.Segments) || vt <= at)
		takeAudio := ai < len(a.Segments) && (vi == len(v.Segments) || at <= vt)
		if takeVideo {
			e.start, e.video = vt, vi
			vt += time.Duration(v.Segments[vi].Duration * float64(time.Second))
			vi++
		}
		if takeAudio {
			e.start, e.audio = at, ai
			at += time.Duration(a.Segments[ai].Duration * float64(time.Second))
			ai++
		}
		out = append(out, e)
	}
	return out
}

func (r *Reader) Duration() time.Duration { return TrackDuration(r.Video.track) }
func (r *Reader) HasAudio() bool          { return true }
func (r *Reader) VideoMIMEType() string   { return `video/mp4; codecs="` + r.Video.track.Codec + `"` }
func (r *Reader) AudioMIMEType() string   { return `audio/mp4; codecs="` + r.Audio.track.Codec + `"` }
func (r *Reader) VideoInit() []byte       { return r.Video.Init() }
func (r *Reader) AudioInit() []byte       { return r.Audio.Init() }
func (r *Reader) SegmentCount() int       { return len(r.timeline) }

func (r *Reader) SegmentInfo(i int) (classic.FMP4SegmentInfo, bool) {
	if i < 0 || i >= len(r.timeline) {
		return classic.FMP4SegmentInfo{}, false
	}
	return classic.FMP4SegmentInfo{Index: i, Start: r.timeline[i].start}, true
}

// VideoSegmentAtTimeline maps a merged timeline index to its underlying video
// segment index and nominal HLS playlist start offset.
func (r *Reader) VideoSegmentAtTimeline(i int) (int, time.Duration, bool) {
	if r == nil || r.Video == nil || i < 0 || i >= len(r.timeline) {
		return -1, 0, false
	}
	vi := r.timeline[i].video
	if vi < 0 {
		return -1, 0, false
	}
	return vi, r.Video.SegmentStart(vi), true
}

func (r *Reader) SegmentIndexForTime(t time.Duration) int {
	i := sort.Search(len(r.timeline), func(i int) bool { return r.timeline[i].start > t }) - 1
	// Start at the earlier of the two covering fragments so the decoder
	// has both the video keyframe and audio covering the seek point.
	var video, audio bool
	for ; i > 0; i-- {
		video = video || r.timeline[i].video >= 0
		audio = audio || r.timeline[i].audio >= 0
		if video && audio {
			return i
		}
	}
	return 0
}

// PrimeAudio lets the MSE pump measure the presentation origin before its
// first read. Reuse that small fragment if starting at the beginning.
func (r *Reader) PrimeAudio(ctx context.Context) ([]byte, error) {
	a, err := r.Audio.Read(ctx, 0)
	r.firstAudio = a
	return a, err
}

func (r *Reader) ReadSegmentPair(ctx context.Context, i int, _ uint32) (v, a []byte, err error) {
	if i < 0 || i >= len(r.timeline) {
		return nil, nil, errors.New("mv: invalid timeline index")
	}
	e := r.timeline[i]
	if e.video >= 0 {
		v, err = r.Video.Read(ctx, e.video)
	}
	if e.audio == 0 && r.firstAudio != nil {
		a = r.firstAudio
	} else if err == nil && e.audio >= 0 {
		a, err = r.Audio.Read(ctx, e.audio)
	}
	r.firstAudio = nil
	return
}
