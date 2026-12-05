// Package player provides optional audio playback, queue ordering, prefetching,
// OS media-key integration, and synced lyrics loading for amdl-desktop.
package player

import (
	"context"
	"net/http"
	"strings"
	"time"

	"amdl/internal/client"
)

// RepeatMode controls how playback advances at the end of a track or queue.
type RepeatMode int

const (
	RepeatOff RepeatMode = iota
	RepeatAll
	RepeatOne
)

// Track is a playable song in the desktop playback queue.
type Track struct {
	ID          string
	Name        string
	Artist      string
	Album       string
	AlbumID     string
	ArtworkURL  string
	ArtworkBg   string
	DurationMS  int
	Storefront  string
	FromAlbum   bool // enables album-level Sound Check when played sequentially
	HasLyrics   bool
	Unavailable bool
}

// Length returns the track's catalog duration.
func (t Track) Length() time.Duration {
	if t.DurationMS <= 0 {
		return 0
	}
	return time.Duration(t.DurationMS) * time.Millisecond
}

// Stream describes the resolved stream metadata for the active track.
type Stream struct {
	Source     string // "local" or "online"
	URL        string
	Type       string
	Quality    string
	Codec      string
	BitDepth   int
	SampleRate int
	BitRate    int
	Size       int64
	DurationMS int
	NoAtmos    bool
	Gain       float64
	Peak       float64
	AlbumGain  float64
	AlbumPeak  float64
}

// IsLossless reports whether quality is ALAC lossless or Hi-Res lossless.
func IsLossless(quality string) bool {
	return quality == "lossless" || quality == "hires"
}

// IsAtmos reports whether quality is one of Apple's stereo Dolby Atmos renderings.
func IsAtmos(quality string) bool {
	return quality == "atmos-binaural" || quality == "atmos-downmix"
}

// Ask joins a quality level and an Atmos setting into the resolver ask string.
func Ask(level, atmos string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "efficient", "high", "lossless", "hires":
		level = strings.ToLower(strings.TrimSpace(level))
	default:
		level = "hires"
	}
	switch strings.ToLower(strings.TrimSpace(atmos)) {
	case "headphones", "speakers":
		return level + "+" + strings.ToLower(strings.TrimSpace(atmos))
	default:
		return level
	}
}

// LyricWord is a timed word or syllable within a lyric line.
type LyricWord = client.PlaybackLyricWord

// LyricLine is one playback-ready lyric line.
type LyricLine = client.PlaybackLyricLine

// LyricsResult is returned by Source.Lyrics.
type LyricsResult struct {
	Synced bool
	Lines  []LyricLine
}

// Source resolves tracks and lyrics from the connected amdl backend.
type Source interface {
	Resolve(ctx context.Context, songID, quality string, online bool, storefront string) (*Stream, error)
	HTTPClient() *http.Client
	Lyrics(ctx context.Context, songID, storefront, lang string) (*LyricsResult, error)
}

// Settings holds live playback preferences applied to the player.
type Settings struct {
	Enabled         bool
	Online          bool
	Quality         string // "efficient", "high", "lossless", "hires"
	Atmos           string // "off", "headphones", "speakers"
	SoundCheck      bool
	MatchSampleRate bool
	Volume          float64
	CacheMB         int
	LyricsLanguage  string
}

// ClientSource adapts a dynamic backend *client.Client provider to Source.
type ClientSource struct {
	Client func() *client.Client
}

// Resolve resolves songID through the current backend client.
func (s ClientSource) Resolve(ctx context.Context, songID, quality string, online bool, storefront string) (*Stream, error) {
	c := s.current()
	if c == nil {
		return nil, errNotConnected
	}
	res, err := c.ResolvePlayback(ctx, songID, client.PlaybackOptions{
		Quality:    quality,
		Online:     online,
		Storefront: storefront,
	})
	if err != nil {
		return nil, err
	}
	return &Stream{
		Source:     res.Source,
		URL:        c.PlaybackAudioURL(res.AudioPath),
		Type:       res.Type,
		Quality:    res.Quality,
		Codec:      res.Codec,
		BitDepth:   res.BitDepth,
		SampleRate: res.SampleRate,
		BitRate:    res.BitRate,
		Size:       res.Size,
		DurationMS: res.DurationMS,
		NoAtmos:    res.NoAtmos,
		Gain:       res.Gain,
		Peak:       res.Peak,
		AlbumGain:  res.AlbumGain,
		AlbumPeak:  res.AlbumPeak,
	}, nil
}

// HTTPClient returns the current backend's streaming HTTP client.
func (s ClientSource) HTTPClient() *http.Client {
	if c := s.current(); c != nil {
		return c.StreamHTTPClient()
	}
	return http.DefaultClient
}

// Lyrics fetches lyrics for songID through the current backend client.
func (s ClientSource) Lyrics(ctx context.Context, songID, storefront, lang string) (*LyricsResult, error) {
	c := s.current()
	if c == nil {
		return nil, errNotConnected
	}
	res, err := c.PlaybackLyrics(ctx, songID, storefront, lang)
	if err != nil {
		return nil, err
	}
	return &LyricsResult{Synced: res.Synced, Lines: res.Lines}, nil
}

func (s ClientSource) current() *client.Client {
	if s.Client == nil {
		return nil
	}
	return s.Client()
}

type simpleError string

func (e simpleError) Error() string { return string(e) }

const errNotConnected = simpleError("Not connected to an AMDL backend")
