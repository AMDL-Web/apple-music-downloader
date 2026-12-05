package playback

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	amlyrics "github.com/AMDL-Web/amcore-go/lyrics"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
)

// LyricWord is a single word or syllable timing within a line.
type LyricWord struct {
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

// LyricLine is one playback-ready lyric line.
type LyricLine struct {
	AtMS          int64       `json:"at_ms"`
	EndMS         int64       `json:"end_ms,omitempty"`
	Text          string      `json:"text"`
	Translation   string      `json:"translation,omitempty"`
	Pronunciation string      `json:"pronunciation,omitempty"`
	Other         bool        `json:"other,omitempty"`
	Sung          bool        `json:"sung,omitempty"`
	Words         []LyricWord `json:"words,omitempty"`
}

// LyricsResponse is returned by GET /api/v1/playback/songs/{song_id}/lyrics.
type LyricsResponse struct {
	SongID string      `json:"song_id"`
	Synced bool        `json:"synced"`
	Lines  []LyricLine `json:"lines"`
}

type cachedLyrics struct {
	resp LyricsResponse
	at   time.Time
}

const lyricsCacheTTL = 15 * time.Minute

// Lyrics returns synced or plain lyrics for songID, preferring local sidecar
// files beside a downloaded track before querying Apple Music's lyrics API.
func (s *Service) Lyrics(ctx context.Context, songID, storefront, language string) (*LyricsResponse, error) {
	songID = strings.TrimSpace(songID)
	if songID == "" {
		return nil, &Error{Kind: KindInvalid, Message: "song_id is required"}
	}
	sf := strings.ToLower(strings.TrimSpace(storefront))
	lang := strings.TrimSpace(language)
	cacheKey := songID + "\x00" + sf + "\x00" + lang

	s.lyricsMu.Lock()
	if c, ok := s.lyrics[cacheKey]; ok && time.Since(c.at) < lyricsCacheTTL {
		resp := c.resp
		s.lyricsMu.Unlock()
		return &resp, nil
	}
	s.lyricsMu.Unlock()

	if resp, ok := s.localSidecarLyrics(ctx, songID, lang); ok {
		s.cacheLyrics(cacheKey, resp)
		return &resp, nil
	}

	if s.catalog == nil || s.tokens == nil || s.currentConfig().Simulate.Enabled {
		resp := LyricsResponse{SongID: songID, Lines: []LyricLine{}}
		return &resp, nil
	}
	tok := s.tokens.TokenFor(s.currentConfig(), sf)
	if tok.Value == "" {
		resp := LyricsResponse{SongID: songID, Lines: []LyricLine{}}
		return &resp, nil
	}
	if sf == "" && s.accountStorefront != nil {
		if resolvedSF, err := s.accountStorefront(ctx); err == nil && resolvedSF != "" {
			sf = resolvedSF
		}
	}
	if sf == "" {
		sf = "us"
	}
	if lang == "" {
		lang = s.currentConfig().Catalog.Language
	}
	raw, err := s.catalog.SongLyrics(ctx, tok.Value, sf, songID, lang)
	if err != nil {
		if applemusic.IsNotFound(err) || err == applemusic.ErrNoLyrics {
			resp := LyricsResponse{SongID: songID, Lines: []LyricLine{}}
			s.cacheLyrics(cacheKey, resp)
			return &resp, nil
		}
		return nil, &Error{Kind: KindUpstream, Message: err.Error(), Err: err}
	}
	resp := parseLyricsDocument(songID, raw, lang)
	s.cacheLyrics(cacheKey, resp)
	return &resp, nil
}

func (s *Service) cacheLyrics(key string, resp LyricsResponse) {
	s.lyricsMu.Lock()
	if len(s.lyrics) > 256 {
		clear(s.lyrics)
	}
	s.lyrics[key] = cachedLyrics{resp: resp, at: time.Now()}
	s.lyricsMu.Unlock()
}

func (s *Service) localSidecarLyrics(ctx context.Context, songID, lang string) (LyricsResponse, bool) {
	if s.store == nil {
		return LyricsResponse{}, false
	}
	files, err := s.store.ListSongFiles(ctx, songID)
	if err != nil {
		return LyricsResponse{}, false
	}
	dir := s.store.DownloadsDir()
	for _, f := range files {
		abs := domain.ResolveStoredPath(dir, f.Path)
		if abs == "" {
			continue
		}
		stem := strings.TrimSuffix(abs, filepath.Ext(abs))
		for _, ext := range []string{".ttml", ".lrc"} {
			raw, readErr := os.ReadFile(stem + ext)
			if readErr != nil || len(raw) == 0 {
				continue
			}
			resp := parseLyricsDocument(songID, string(raw), lang)
			if len(resp.Lines) > 0 {
				return resp, true
			}
		}
	}
	return LyricsResponse{}, false
}

func parseLyricsDocument(songID, raw, lang string) LyricsResponse {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return LyricsResponse{SongID: songID, Lines: []LyricLine{}}
	}
	if amlyrics.IsTTML(raw) {
		doc, err := amlyrics.ParseTTML(raw)
		if err == nil {
			resolved := amlyrics.ResolveLines(doc, lang)
			lines := make([]LyricLine, 0, len(resolved))
			for _, rl := range resolved {
				line := LyricLine{
					AtMS:          rl.At.Milliseconds(),
					EndMS:         rl.End.Milliseconds(),
					Text:          rl.Text,
					Translation:   rl.Translation,
					Pronunciation: rl.Pronunciation,
					Other:         rl.Other,
					Sung:          rl.Sung,
				}
				if len(rl.Words) > 0 {
					line.Words = make([]LyricWord, 0, len(rl.Words))
					for _, w := range rl.Words {
						line.Words = append(line.Words, LyricWord{
							StartMS: w.Start.Milliseconds(),
							EndMS:   w.End.Milliseconds(),
							Text:    w.Text,
						})
					}
				}
				lines = append(lines, line)
			}
			return LyricsResponse{
				SongID: songID,
				Synced: len(lines) > 0 && !amlyrics.IsStill(resolved),
				Lines:  lines,
			}
		}
	}
	if lines, synced := parseLRC(raw); len(lines) > 0 {
		return LyricsResponse{SongID: songID, Synced: synced, Lines: lines}
	}
	var lines []LyricLine
	for _, ln := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			lines = append(lines, LyricLine{Text: ln})
		}
	}
	return LyricsResponse{SongID: songID, Synced: false, Lines: lines}
}

var lrcLineStamp = regexp.MustCompile(`^\[(\d+):(\d+(?:\.\d+)?)\]`)

func parseLRC(raw string) ([]LyricLine, bool) {
	var lines []LyricLine
	for _, row := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		row = strings.TrimSpace(row)
		if row == "" {
			continue
		}
		var stamps []int64
		rest := row
		for {
			m := lrcLineStamp.FindStringSubmatch(rest)
			if m == nil {
				break
			}
			mins, err1 := strconv.Atoi(m[1])
			secs, err2 := strconv.ParseFloat(m[2], 64)
			if err1 != nil || err2 != nil {
				break
			}
			stamps = append(stamps, int64(mins)*60*1000+int64(secs*1000+0.5))
			rest = strings.TrimSpace(rest[len(m[0]):])
		}
		if len(stamps) == 0 {
			continue
		}
		text := stripInlineWordStamps(rest)
		if text == "" {
			continue
		}
		for _, at := range stamps {
			lines = append(lines, LyricLine{AtMS: at, Text: text})
		}
	}
	if len(lines) == 0 {
		return nil, false
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].AtMS < lines[j].AtMS })
	for i := range lines {
		if i+1 < len(lines) && lines[i+1].AtMS > lines[i].AtMS {
			lines[i].EndMS = lines[i+1].AtMS
		}
	}
	return lines, true
}

var inlineWordStamp = regexp.MustCompile(`<\d+:\d+(?:\.\d+)?>`)

func stripInlineWordStamps(s string) string {
	return strings.TrimSpace(inlineWordStamp.ReplaceAllString(s, ""))
}
