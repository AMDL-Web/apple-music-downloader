package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// corpusStore manages both content-addressed raw HTTP objects (media, HLS,
// artwork, redirects) and entity-indexed Apple Music assets (albums, songs,
// music videos, playlists, lyrics, subPlaybackDispatch plists).
//
// Directory layout under root:
//
//	<root>/
//	  ca.pem, ca-key.pem
//	  manifest.json                  # optional corpus metadata, virtual playlists & edge rules
//	  keys/<sha256(keyURI)>.key      # 32-byte FairPlay content keys (mounted to amdl KeyCacheDir)
//	  albums/<sf>/<albumId>/
//	    catalog.json                 # raw Apple /v1/catalog/{sf}/albums/{id} response
//	    motion.json                  # optional editorialVideo response
//	  tracks/<songId>/
//	    catalog.json                 # raw Apple song/music-video resource object (single data item)
//	    dispatch.plist               # raw Apple subPlaybackDispatch XML plist
//	    lyrics.json                  # raw Apple /lyrics response
//	    syllable-lyrics.json         # raw Apple /syllable-lyrics response
//	    webplayback.json             # optional MV webPlayback response
//	  playlists/<sf>/<playlistId>/
//	    catalog.json                 # raw Apple /v1/catalog/{sf}/playlists/{id} response
//	  obj/<sha256>.{body,json}       # deduplicated media, HLS m3u8, artwork, redirect blobs
//	  artwork-stems/<sha256>.key     # stem -> obj hash mapping for dimension-agnostic cover fallback
type corpusStore struct {
	root string

	mu          sync.RWMutex
	manifest    corpusManifest
	albums      map[string]map[string]string // sf -> albumId -> path to catalog.json
	songs       map[string]json.RawMessage   // songId -> single raw song/mv resource JSON object
	songBySF    map[string]map[string]json.RawMessage
	playlists   map[string]map[string]string // sf -> playlistId -> path to catalog.json
	dispatches  map[string]string            // songId -> path to dispatch.plist
	webPlay     map[string]string            // songId -> path to webplayback.json
	lyrics      map[string]string            // songId -> path to lyrics.json
	syllableLyr map[string]string            // songId -> path to syllable-lyrics.json
	artStems    map[string]string            // artwork stem -> cached object key
	aliasSongs  map[string]string            // synthetic distinct songId -> backing real songId
}

type corpusManifest struct {
	Version          int                        `json:"version"`
	VirtualPlaylists map[string]virtualPlaylist `json:"virtual_playlists,omitempty"`
	EdgeRules        edgeRules                  `json:"edge_rules,omitempty"`
}

type virtualPlaylist struct {
	Name        string   `json:"name"`
	CuratorName string   `json:"curator_name,omitempty"`
	Storefront  string   `json:"storefront,omitempty"`
	SongIDs     []string `json:"song_ids,omitempty"`
	// RepeatTo repeats SongIDs cyclically until reaching RepeatTo total tracks.
	RepeatTo int `json:"repeat_to,omitempty"`
	// DistinctIDs assigns each repeated track a unique synthetic song ID
	// (mapped back to its backing real asset for catalog/lyrics/dispatch) so
	// amdl downloads and writes RepeatTo genuinely distinct files on disk.
	DistinctIDs bool `json:"distinct_ids,omitempty"`
}

type edgeRules struct {
	// Refuse3076 maps storefront (or "*") -> list of song IDs that should return
	// Apple's authentic regional refusal failureType="3076" on subPlaybackDispatch.
	Refuse3076 map[string][]string `json:"refuse_3076,omitempty"`
	// PartialUnavailable maps albumId -> list of song IDs whose extendedAssetUrls
	// and playParams are stripped to simulate storefront-withheld tracks.
	PartialUnavailable map[string][]string `json:"partial_unavailable,omitempty"`
	// ForceNotFoundPaths lists exact request paths (or prefixes ending in "*")
	// that should return 404.
	ForceNotFoundPaths []string `json:"force_not_found_paths,omitempty"`
}

func openCorpusStore(root string) (*corpusStore, error) {
	for _, sub := range []string{"obj", "albums", "tracks", "playlists", "keys", "artwork-stems"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			return nil, err
		}
	}
	cs := &corpusStore{
		root:        root,
		albums:      map[string]map[string]string{},
		songs:       map[string]json.RawMessage{},
		songBySF:    map[string]map[string]json.RawMessage{},
		playlists:   map[string]map[string]string{},
		dispatches:  map[string]string{},
		webPlay:     map[string]string{},
		lyrics:      map[string]string{},
		syllableLyr: map[string]string{},
		artStems:    map[string]string{},
		aliasSongs:  map[string]string{},
	}
	if err := cs.reload(); err != nil {
		return nil, err
	}
	return cs, nil
}

func (c *corpusStore) reload() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if raw, err := os.ReadFile(filepath.Join(c.root, "manifest.json")); err == nil {
		var m corpusManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("parse manifest.json: %w", err)
		}
		c.manifest = m
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	// Index albums/<sf>/<albumId>/catalog.json and harvest embedded tracks.
	sfDirs, _ := os.ReadDir(filepath.Join(c.root, "albums"))
	for _, sfEntry := range sfDirs {
		if !sfEntry.IsDir() {
			continue
		}
		sf := strings.ToLower(sfEntry.Name())
		albDirs, _ := os.ReadDir(filepath.Join(c.root, "albums", sf))
		for _, albEntry := range albDirs {
			if !albEntry.IsDir() {
				continue
			}
			id := albEntry.Name()
			p := filepath.Join(c.root, "albums", sf, id, "catalog.json")
			if raw, err := os.ReadFile(p); err == nil {
				if c.albums[sf] == nil {
					c.albums[sf] = map[string]string{}
				}
				c.albums[sf][id] = p
				c.indexTracksFromAlbumLocked(sf, raw)
			}
		}
	}

	// Index playlists/<sf>/<playlistId>/catalog.json.
	plSFDirs, _ := os.ReadDir(filepath.Join(c.root, "playlists"))
	for _, sfEntry := range plSFDirs {
		if !sfEntry.IsDir() {
			continue
		}
		sf := strings.ToLower(sfEntry.Name())
		plDirs, _ := os.ReadDir(filepath.Join(c.root, "playlists", sf))
		for _, plEntry := range plDirs {
			if !plEntry.IsDir() {
				continue
			}
			id := plEntry.Name()
			p := filepath.Join(c.root, "playlists", sf, id, "catalog.json")
			if _, err := os.Stat(p); err == nil {
				if c.playlists[sf] == nil {
					c.playlists[sf] = map[string]string{}
				}
				c.playlists[sf][id] = p
			}
		}
	}

	// Index tracks/<songId>/*.
	trackDirs, _ := os.ReadDir(filepath.Join(c.root, "tracks"))
	for _, trEntry := range trackDirs {
		if !trEntry.IsDir() {
			continue
		}
		id := trEntry.Name()
		base := filepath.Join(c.root, "tracks", id)
		if raw, err := os.ReadFile(filepath.Join(base, "catalog.json")); err == nil {
			if item := extractFirstDataItem(raw); len(item) > 0 {
				c.songs[id] = item
			}
		}
		if p := filepath.Join(base, "dispatch.plist"); fileExists(p) {
			c.dispatches[id] = p
		}
		if p := filepath.Join(base, "webplayback.json"); fileExists(p) {
			c.webPlay[id] = p
		}
		if p := filepath.Join(base, "lyrics.json"); fileExists(p) {
			c.lyrics[id] = p
		}
		if p := filepath.Join(base, "syllable-lyrics.json"); fileExists(p) {
			c.syllableLyr[id] = p
		}
	}

	// Index artwork stems.
	stemFiles, _ := os.ReadDir(filepath.Join(c.root, "artwork-stems"))
	for _, sf := range stemFiles {
		if sf.IsDir() || !strings.HasSuffix(sf.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(c.root, "artwork-stems", sf.Name()))
		if err != nil {
			continue
		}
		var m struct {
			Stem string `json:"stem"`
			Key  string `json:"key"`
		}
		if json.Unmarshal(raw, &m) == nil && m.Stem != "" && m.Key != "" {
			c.artStems[m.Stem] = m.Key
		}
	}
	return nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func (c *corpusStore) summary() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	albumCount := 0
	albumsBySF := map[string]int{}
	for sf, m := range c.albums {
		albumsBySF[sf] = len(m)
		albumCount += len(m)
	}
	keyFiles, _ := os.ReadDir(filepath.Join(c.root, "keys"))
	keyCount := 0
	for _, f := range keyFiles {
		if !f.IsDir() && strings.HasSuffix(f.Name(), ".key") {
			keyCount++
		}
	}
	vplNames := make([]string, 0, len(c.manifest.VirtualPlaylists))
	for k := range c.manifest.VirtualPlaylists {
		vplNames = append(vplNames, k)
	}
	sort.Strings(vplNames)
	return map[string]any{
		"albums":            albumCount,
		"albums_by_sf":      albumsBySF,
		"songs":             len(c.songs),
		"dispatches":        len(c.dispatches),
		"lyrics":            len(c.lyrics),
		"syllable_lyrics":   len(c.syllableLyr),
		"keys":              keyCount,
		"artwork_stems":     len(c.artStems),
		"virtual_playlists": vplNames,
	}
}

// indexTracksFromAlbumLocked parses an Apple album catalog JSON document and
// registers every embedded track resource into c.songs and c.songBySF so that
// later /songs/{id} or /songs?ids=... requests work even if individual song
// endpoints were never queried during recording.
func (c *corpusStore) indexTracksFromAlbumLocked(sf string, raw []byte) {
	var doc struct {
		Data []struct {
			ID            string `json:"id"`
			Relationships struct {
				Tracks struct {
					Data []json.RawMessage `json:"data"`
				} `json:"tracks"`
			} `json:"relationships"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	if c.songBySF[sf] == nil {
		c.songBySF[sf] = map[string]json.RawMessage{}
	}
	for _, alb := range doc.Data {
		for _, tr := range alb.Relationships.Tracks.Data {
			var head struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(tr, &head) == nil && head.ID != "" {
				cp := append(json.RawMessage(nil), tr...)
				if _, exists := c.songs[head.ID]; !exists {
					c.songs[head.ID] = cp
				}
				if _, exists := c.songBySF[sf][head.ID]; !exists {
					c.songBySF[sf][head.ID] = cp
				}
			}
		}
	}
}

func extractFirstDataItem(raw []byte) json.RawMessage {
	var envelope struct {
		Data []json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) == nil && len(envelope.Data) > 0 {
		return append(json.RawMessage(nil), envelope.Data[0]...)
	}
	var obj struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.ID != "" && obj.Type != "" {
		return append(json.RawMessage(nil), raw...)
	}
	return nil
}

// ingestResponse inspects a freshly recorded origin response and mirrors
// recognized Apple Music structured entities (albums, songs, music-videos,
// playlists, lyrics, dispatch plists, artwork stems) into the structured corpus.
func (c *corpusStore) ingestResponse(r *http.Request, reqBody []byte, status int, respBody []byte) {
	if status != http.StatusOK || len(respBody) == 0 {
		return
	}
	host := strings.ToLower(r.URL.Hostname())
	path := r.URL.Path

	switch {
	case isAMPHost(host):
		c.ingestAMP(path, r.URL.Query(), respBody)
	case isPlayHost(host) && strings.HasSuffix(path, "/subPlaybackDispatch"):
		if adamID := extractPlistString(reqBody, "salableAdamId"); adamID != "" {
			c.saveTrackFile(adamID, "dispatch.plist", respBody)
		}
	case isPlayHost(host) && strings.HasSuffix(path, "/webPlayback"):
		if adamID := extractJSONAdamID(reqBody); adamID != "" {
			c.saveTrackFile(adamID, "webplayback.json", respBody)
		}
	case isArtworkHost(host):
		if stem, ok := artworkStem(r.URL); ok {
			c.saveArtworkStem(stem, cacheKey(r))
		}
	}
}

var (
	reAlbumPath     = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/albums/([^/]+)$`)
	reAlbumsBatch   = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/albums$`)
	reSongPath      = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/songs/([^/]+)$`)
	reSongsBatch    = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/songs$`)
	reMVPath        = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/music-videos/([^/]+)$`)
	reMVsBatch      = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/music-videos$`)
	reLyricsPath    = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/songs/([^/]+)/(syllable-lyrics|lyrics)$`)
	rePlaylistPath  = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/playlists/([^/]+)$`)
	rePlaylistTrks  = regexp.MustCompile(`^/v1/catalog/([a-z]{2})/playlists/([^/]+)/tracks$`)
	reStorefrontPth = regexp.MustCompile(`^/v1/storefronts/([a-z]{2})$`)
)

func (c *corpusStore) ingestAMP(path string, query url.Values, body []byte) {
	if m := reAlbumPath.FindStringSubmatch(path); m != nil {
		sf, id := m[1], m[2]
		if strings.Contains(query.Get("extend"), "editorialVideo") {
			c.saveAlbumFile(sf, id, "motion.json", body)
		} else {
			c.saveAlbumFile(sf, id, "catalog.json", body)
		}
		return
	}
	if m := reAlbumsBatch.FindStringSubmatch(path); m != nil {
		sf := m[1]
		for _, item := range splitDataItems(body) {
			if id := jsonID(item); id != "" {
				wrapped := wrapSingleData(item)
				c.saveAlbumFile(sf, id, "catalog.json", wrapped)
			}
		}
		return
	}
	if m := reSongPath.FindStringSubmatch(path); m != nil {
		c.saveTrackCatalog(m[1], m[2], body)
		return
	}
	if m := reSongsBatch.FindStringSubmatch(path); m != nil {
		for _, item := range splitDataItems(body) {
			if id := jsonID(item); id != "" {
				c.saveTrackCatalog(m[1], id, wrapSingleData(item))
			}
		}
		return
	}
	if m := reMVPath.FindStringSubmatch(path); m != nil {
		c.saveTrackCatalog(m[1], m[2], body)
		return
	}
	if m := reMVsBatch.FindStringSubmatch(path); m != nil {
		for _, item := range splitDataItems(body) {
			if id := jsonID(item); id != "" {
				c.saveTrackCatalog(m[1], id, wrapSingleData(item))
			}
		}
		return
	}
	if m := reLyricsPath.FindStringSubmatch(path); m != nil {
		id, kind := m[2], m[3]
		if kind == "syllable-lyrics" {
			c.saveTrackFile(id, "syllable-lyrics.json", body)
		} else {
			c.saveTrackFile(id, "lyrics.json", body)
		}
		return
	}
	if m := rePlaylistPath.FindStringSubmatch(path); m != nil {
		sf, id := m[1], m[2]
		dir := filepath.Join(c.root, "playlists", sf, id)
		if os.MkdirAll(dir, 0o755) == nil {
			p := filepath.Join(dir, "catalog.json")
			if writeFileAtomic(p, body, 0o644) == nil {
				c.mu.Lock()
				if c.playlists[sf] == nil {
					c.playlists[sf] = map[string]string{}
				}
				c.playlists[sf][id] = p
				c.mu.Unlock()
			}
		}
	}
}

func (c *corpusStore) saveAlbumFile(sf, id, name string, body []byte) {
	dir := filepath.Join(c.root, "albums", sf, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	p := filepath.Join(dir, name)
	if err := writeFileAtomic(p, body, 0o644); err != nil {
		return
	}
	if name == "catalog.json" {
		c.mu.Lock()
		if c.albums[sf] == nil {
			c.albums[sf] = map[string]string{}
		}
		c.albums[sf][id] = p
		c.indexTracksFromAlbumLocked(sf, body)
		c.mu.Unlock()
	}
}

func (c *corpusStore) saveTrackCatalog(sf, id string, body []byte) {
	item := extractFirstDataItem(body)
	if len(item) == 0 {
		return
	}
	dir := filepath.Join(c.root, "tracks", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	p := filepath.Join(dir, "catalog.json")
	if err := writeFileAtomic(p, wrapSingleData(item), 0o644); err != nil {
		return
	}
	c.mu.Lock()
	c.songs[id] = item
	if c.songBySF[sf] == nil {
		c.songBySF[sf] = map[string]json.RawMessage{}
	}
	c.songBySF[sf][id] = item
	c.mu.Unlock()
}

func (c *corpusStore) saveTrackFile(id, name string, body []byte) {
	dir := filepath.Join(c.root, "tracks", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	p := filepath.Join(dir, name)
	if err := writeFileAtomic(p, body, 0o644); err != nil {
		return
	}
	c.mu.Lock()
	switch name {
	case "dispatch.plist":
		c.dispatches[id] = p
	case "webplayback.json":
		c.webPlay[id] = p
	case "lyrics.json":
		c.lyrics[id] = p
	case "syllable-lyrics.json":
		c.syllableLyr[id] = p
	}
	c.mu.Unlock()
}

func (c *corpusStore) saveArtworkStem(stem, key string) {
	sum := sha256.Sum256([]byte(stem))
	p := filepath.Join(c.root, "artwork-stems", hex.EncodeToString(sum[:])+".json")
	raw, _ := json.Marshal(map[string]string{"stem": stem, "key": key})
	if writeFileAtomic(p, raw, 0o644) == nil {
		c.mu.Lock()
		c.artStems[stem] = key
		c.mu.Unlock()
	}
}

func (c *corpusStore) lookupArtworkStem(stem string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	k, ok := c.artStems[stem]
	return k, ok
}

func (c *corpusStore) albumRaw(sf, id string, exactSF bool) ([]byte, bool) {
	c.mu.RLock()
	p := c.albums[sf][id]
	if p == "" && !exactSF {
		for _, m := range c.albums {
			if alt := m[id]; alt != "" {
				p = alt
				break
			}
		}
	}
	c.mu.RUnlock()
	if p == "" {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	return raw, err == nil
}

func (c *corpusStore) albumMotionRaw(sf, id string) ([]byte, bool) {
	p := filepath.Join(c.root, "albums", sf, id, "motion.json")
	if raw, err := os.ReadFile(p); err == nil {
		return raw, true
	}
	return nil, false
}

func (c *corpusStore) registerSongAlias(syntheticID, realSongID string) {
	c.mu.Lock()
	c.aliasSongs[syntheticID] = realSongID
	c.mu.Unlock()
}

func (c *corpusStore) resolveBackingSongID(id string) string {
	c.mu.RLock()
	realID, ok := c.aliasSongs[id]
	c.mu.RUnlock()
	if ok && realID != "" {
		return realID
	}
	return id
}

func (c *corpusStore) songItem(sf, id string) (json.RawMessage, bool) {
	c.mu.RLock()
	realID, aliased := c.aliasSongs[id]
	lookupID := id
	if aliased && realID != "" {
		lookupID = realID
	}
	var raw json.RawMessage
	var ok bool
	if m := c.songBySF[sf]; m != nil {
		raw, ok = m[lookupID]
	}
	if !ok {
		raw, ok = c.songs[lookupID]
	}
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if aliased {
		return rewriteSongID(raw, id, 0), true
	}
	return raw, true
}

func (c *corpusStore) allSongIDs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ids := make([]string, 0, len(c.songs))
	for id, raw := range c.songs {
		var meta struct {
			Type       string `json:"type"`
			Attributes struct {
				ExtendedAssetURLs struct {
					EnhancedHLS string `json:"enhancedHls"`
				} `json:"extendedAssetUrls"`
			} `json:"attributes"`
		}
		if json.Unmarshal(raw, &meta) != nil {
			continue
		}
		if meta.Type != "" && meta.Type != "songs" {
			continue
		}
		if strings.TrimSpace(meta.Attributes.ExtendedAssetURLs.EnhancedHLS) == "" && c.dispatches[id] == "" {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (c *corpusStore) dispatchRaw(songID string) ([]byte, bool) {
	backing := c.resolveBackingSongID(songID)
	c.mu.RLock()
	p := c.dispatches[backing]
	c.mu.RUnlock()
	if p == "" {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	return raw, err == nil
}

// synthesizeDispatchPlist builds a valid subPlaybackDispatch XML plist from a
// track's recorded catalog enhancedHls URL when dispatch.plist was not hit
// during normal recording (for example, during fault fallback or cross-region
// EAFP trials).
func (c *corpusStore) synthesizeDispatchPlist(sf, songID string) ([]byte, bool) {
	item, ok := c.songItem(sf, songID)
	if !ok {
		return nil, false
	}
	var parsed struct {
		Attributes struct {
			Name              string `json:"name"`
			ExtendedAssetURLs struct {
				EnhancedHLS string `json:"enhancedHls"`
			} `json:"extendedAssetUrls"`
		} `json:"attributes"`
	}
	if json.Unmarshal(item, &parsed) != nil {
		return nil, false
	}
	hls := strings.TrimSpace(parsed.Attributes.ExtendedAssetURLs.EnhancedHLS)
	if hls == "" {
		return nil, false
	}
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>songList</key><array><dict>`)
	b.WriteString(`<key>songId</key><string>`)
	b.WriteString(xmlEscape(songID))
	b.WriteString(`</string><key>hls-playlist-url</key><string>`)
	b.WriteString(xmlEscape(hls))
	b.WriteString(`</string></dict></array></dict></plist>`)
	return b.Bytes(), true
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// rewriteSongID clones a raw song JSON object with a synthetic song ID and
// optional unique track index suffix so distinct-ID virtual playlists produce
// distinct records and output files without colliding on disk or in SQLite.
func rewriteSongID(raw json.RawMessage, newID string, ordinal int) json.RawMessage {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	obj["id"] = newID
	if attrs, ok := obj["attributes"].(map[string]any); ok {
		if pp, ok := attrs["playParams"].(map[string]any); ok {
			pp["id"] = newID
		}
		if ordinal > 0 {
			if name, ok := attrs["name"].(string); ok && name != "" {
				attrs["name"] = fmt.Sprintf("%s #%04d", name, ordinal)
			}
			attrs["trackNumber"] = ordinal
		}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

func (c *corpusStore) webPlaybackRaw(songID string) ([]byte, bool) {
	backing := c.resolveBackingSongID(songID)
	c.mu.RLock()
	p := c.webPlay[backing]
	c.mu.RUnlock()
	if p == "" {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	return raw, err == nil
}

func (c *corpusStore) lyricsRaw(songID string, syllable bool) ([]byte, bool) {
	backing := c.resolveBackingSongID(songID)
	c.mu.RLock()
	var p string
	if syllable {
		p = c.syllableLyr[backing]
	} else {
		p = c.lyrics[backing]
	}
	c.mu.RUnlock()
	if p == "" {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	return raw, err == nil
}

func (c *corpusStore) playlistRaw(sf, id string) ([]byte, bool) {
	c.mu.RLock()
	p := c.playlists[sf][id]
	c.mu.RUnlock()
	if p == "" {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	return raw, err == nil
}

func (c *corpusStore) getManifest() corpusManifest {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.manifest
}

func (c *corpusStore) setEdgeRules(rules edgeRules) {
	c.mu.Lock()
	c.manifest.EdgeRules = rules
	c.mu.Unlock()
}

func (c *corpusStore) setVirtualPlaylist(id string, vpl virtualPlaylist) {
	c.mu.Lock()
	if c.manifest.VirtualPlaylists == nil {
		c.manifest.VirtualPlaylists = map[string]virtualPlaylist{}
	}
	c.manifest.VirtualPlaylists[id] = vpl
	c.mu.Unlock()
}

func splitDataItems(body []byte) []json.RawMessage {
	var env struct {
		Data []json.RawMessage `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil {
		return nil
	}
	return env.Data
}

func jsonID(item json.RawMessage) string {
	var head struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(item, &head) != nil {
		return ""
	}
	return head.ID
}

func wrapSingleData(item json.RawMessage) []byte {
	var b bytes.Buffer
	b.WriteString(`{"data":[`)
	b.Write(item)
	b.WriteString(`]}`)
	return b.Bytes()
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// artworkStem strips the final size/variant filename (e.g. "/600x600bb.jpg" or
// "/5000x5000bb.webp") from mzstatic artwork URLs so requests for any dimension
// can fall back to the recorded original size.
func artworkStem(u *url.URL) (string, bool) {
	if u == nil || !strings.Contains(u.Path, "/image/thumb/") {
		return "", false
	}
	idx := strings.LastIndex(u.Path, "/")
	if idx <= 0 {
		return "", false
	}
	return strings.ToLower(u.Hostname()) + u.Path[:idx], true
}

// extractPlistString pulls a <key>name</key><string>value</string> value from
// an XML plist body without external dependencies.
func extractPlistString(body []byte, key string) string {
	s := string(body)
	tag := "<key>" + key + "</key>"
	idx := strings.Index(s, tag)
	if idx < 0 {
		return ""
	}
	rest := s[idx+len(tag):]
	start := strings.Index(rest, "<string>")
	if start < 0 {
		return ""
	}
	rest = rest[start+len("<string>"):]
	end := strings.Index(rest, "</string>")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}

func extractJSONAdamID(body []byte) string {
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	if v, ok := doc["salableAdamId"].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func readBodyLimited(rc io.ReadCloser, max int64) ([]byte, error) {
	if rc == nil {
		return nil, nil
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, max))
}
