package client

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// PlaybackOptions configures a playback stream resolution call.
type PlaybackOptions struct {
	Quality    string
	Online     bool
	Source     string // "", "local", or "online"
	Storefront string
}

// PlaybackStream is returned by GET /api/v1/playback/songs/{song_id}/resolve.
type PlaybackStream struct {
	SongID     string  `json:"song_id"`
	Source     string  `json:"source"`
	AudioPath  string  `json:"audio_path"`
	Type       string  `json:"type"`
	Quality    string  `json:"quality"`
	Codec      string  `json:"codec,omitempty"`
	BitDepth   int     `json:"bit_depth,omitempty"`
	SampleRate int     `json:"sample_rate,omitempty"`
	BitRate    int     `json:"bit_rate,omitempty"`
	Size       int64   `json:"size,omitempty"`
	DurationMS int     `json:"duration_ms,omitempty"`
	NoAtmos    bool    `json:"no_atmos,omitempty"`
	Gain       float64 `json:"gain,omitempty"`
	Peak       float64 `json:"peak,omitempty"`
	AlbumGain  float64 `json:"album_gain,omitempty"`
	AlbumPeak  float64 `json:"album_peak,omitempty"`
}

// PlaybackLyricWord is a timed word or syllable within a lyric line.
type PlaybackLyricWord struct {
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

// PlaybackLyricLine is a playback-ready lyric line.
type PlaybackLyricLine struct {
	AtMS          int64               `json:"at_ms"`
	EndMS         int64               `json:"end_ms,omitempty"`
	Text          string              `json:"text"`
	Translation   string              `json:"translation,omitempty"`
	Pronunciation string              `json:"pronunciation,omitempty"`
	Other         bool                `json:"other,omitempty"`
	Sung          bool                `json:"sung,omitempty"`
	Words         []PlaybackLyricWord `json:"words,omitempty"`
}

// PlaybackLyrics is returned by GET /api/v1/playback/songs/{song_id}/lyrics.
type PlaybackLyrics struct {
	SongID string              `json:"song_id"`
	Synced bool                `json:"synced"`
	Lines  []PlaybackLyricLine `json:"lines"`
}

// ResolvePlayback resolves songID into a playable audio stream on the backend.
func (c *Client) ResolvePlayback(ctx context.Context, songID string, opts PlaybackOptions) (*PlaybackStream, error) {
	q := url.Values{}
	if opts.Quality != "" {
		q.Set("quality", opts.Quality)
	}
	if opts.Online {
		q.Set("online", "true")
	} else {
		q.Set("online", "false")
	}
	if opts.Source != "" {
		q.Set("source", opts.Source)
	}
	if opts.Storefront != "" {
		q.Set("storefront", opts.Storefront)
	}
	path := "/api/v1/playback/songs/" + url.PathEscape(songID) + "/resolve"
	var out PlaybackStream
	if err := c.do(ctx, http.MethodGet, path, q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PlaybackAudioURL turns a PlaybackStream.AudioPath into an absolute URL for
// the backend.
func (c *Client) PlaybackAudioURL(audioPath string) string {
	if strings.HasPrefix(audioPath, "http://") || strings.HasPrefix(audioPath, "https://") {
		return audioPath
	}
	if !strings.HasPrefix(audioPath, "/") {
		audioPath = "/" + audioPath
	}
	return c.base + audioPath
}

// StreamHTTPClient returns the client's streaming http.Client (without a
// whole-response timeout) for audio playback downloads.
func (c *Client) StreamHTTPClient() *http.Client {
	return c.stream
}

// PlaybackLyrics fetches synced or plain lyrics for songID.
func (c *Client) PlaybackLyrics(ctx context.Context, songID, storefront, lang string) (*PlaybackLyrics, error) {
	q := url.Values{}
	if storefront != "" {
		q.Set("storefront", storefront)
	}
	if lang != "" {
		q.Set("lang", lang)
	}
	path := "/api/v1/playback/songs/" + url.PathEscape(songID) + "/lyrics"
	var out PlaybackLyrics
	if err := c.do(ctx, http.MethodGet, path, q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
