package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	// offlineJWTExp is 2100-01-01T00:00:00Z, well past any skew window.
	offlineJWTExp = 4102444800
)

func isAMPHost(host string) bool {
	h := strings.ToLower(host)
	return h == "amp-api.music.apple.com" || h == "amp-api-edge.music.apple.com" || h == "api.music.apple.com"
}

func isPlayHost(host string) bool {
	h := strings.ToLower(host)
	return h == "play.itunes.apple.com" || strings.HasPrefix(h, "p") && strings.HasSuffix(h, "-buy.itunes.apple.com")
}

func isArtworkHost(host string) bool {
	h := strings.ToLower(host)
	return strings.HasSuffix(h, ".mzstatic.com") && strings.HasPrefix(h, "is")
}

func isTokenHost(host string) bool {
	return strings.EqualFold(host, "sf-api-token-service.itunes.apple.com")
}

func isWebMusicHost(host string) bool {
	return strings.EqualFold(host, "music.apple.com")
}

func isBagHost(host string) bool {
	return strings.EqualFold(host, "init.itunes.apple.com")
}

// mintOfflineJWT builds a syntactically valid WebPlayKid JWT with a year-2100
// exp claim. amcore's client parses exp without signature verification, so
// offline replay works indefinitely with zero live Apple credentials.
func mintOfflineJWT() string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256","kid":"WebPlayKid"}`))
	pay := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"iss":"OFFLINE","iat":1700000000,"exp":%d}`, offlineJWTExp)))
	sig := base64.RawURLEncoding.EncodeToString([]byte("mediareplay-offline-signature-0000000000"))
	return hdr + "." + pay + "." + sig
}

var storefrontDefaults = map[string]struct {
	Name string
	Lang string
	Tags []string
}{
	"jp": {Name: "Japan", Lang: "ja", Tags: []string{"ja", "en-US"}},
	"us": {Name: "United States", Lang: "en-US", Tags: []string{"en-US"}},
	"cn": {Name: "China mainland", Lang: "zh-Hans-CN", Tags: []string{"zh-Hans-CN", "en-GB"}},
	"hk": {Name: "Hong Kong", Lang: "zh-Hant-HK", Tags: []string{"zh-Hant-HK", "en-GB"}},
	"tw": {Name: "Taiwan", Lang: "zh-Hant-TW", Tags: []string{"zh-Hant-TW", "en-GB"}},
	"gb": {Name: "United Kingdom", Lang: "en-GB", Tags: []string{"en-GB"}},
}

// serveFakeAM handles structured Apple Music download/stress routes directly
// from the corpusStore. When dataOnly is true (augment mode), synthetic auth
// and storefront replies are skipped so live Apple authentication still runs.
func (p *proxy) serveFakeAM(w http.ResponseWriter, r *http.Request, reqBody []byte, dataOnly bool) bool {
	if !p.fakeAM || p.corpus == nil {
		return false
	}
	host := strings.ToLower(r.URL.Hostname())
	path := r.URL.Path

	// Check dynamic 404 edge rules first.
	if !dataOnly && p.matchesForced404(path) {
		p.structuredHits.Add(1)
		http.Error(w, `{"errors":[{"status":"404","title":"Resource Not Found"}]}`, http.StatusNotFound)
		return true
	}

	// 1. Offline web developer token scrape (music.apple.com)
	if !dataOnly && isWebMusicHost(host) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		if strings.HasPrefix(path, "/assets/index-offline") && strings.HasSuffix(path, ".js") {
			p.structuredHits.Add(1)
			js := fmt.Sprintf(`window.__AMDL_OFFLINE_BUILD="2.8.3-external";window.__AMDL_OFFLINE_JWT=%q;`, mintOfflineJWT())
			p.writeStructured(w, r, http.StatusOK, "application/javascript; charset=utf-8", []byte(js))
			return true
		}
		if path == "" || path == "/" || path == "/us/browse" || path == "/jp/browse" || path == "/cn/browse" {
			p.structuredHits.Add(1)
			html := `<!doctype html><html><head><script type="module" src="/assets/index-offline.js"></script></head><body></body></html>`
			p.writeStructured(w, r, http.StatusOK, "text/html; charset=utf-8", []byte(html))
			return true
		}
	}

	// 2. Offline Storefront API token & Media-User-Token exchange
	if !dataOnly && isTokenHost(host) && strings.HasPrefix(path, "/apiToken") {
		p.structuredHits.Add(1)
		body, _ := json.Marshal(map[string]string{"token": mintOfflineJWT()})
		p.writeStructured(w, r, http.StatusOK, "application/json", body)
		return true
	}
	if !dataOnly && isPlayHost(host) && strings.HasSuffix(path, "/createMusicToken") {
		p.structuredHits.Add(1)
		sf := storefrontFromHeader(r.Header.Get("X-Apple-Store-Front"))
		body, _ := json.Marshal(map[string]string{"token": "offline_replay_mut_" + sf + "_0000000000000000"})
		p.writeStructured(w, r, http.StatusOK, "application/json", body)
		return true
	}
	if !dataOnly && isBagHost(host) && strings.HasPrefix(path, "/bag.xml") {
		p.structuredHits.Add(1)
		bag := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>sf-api-token-service-url</key><string>https://sf-api-token-service.itunes.apple.com/apiToken</string><key>createMusicToken</key><string>https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/createMusicToken</string></dict></plist>`
		p.writeStructured(w, r, http.StatusOK, "application/xml", []byte(bag))
		return true
	}

	// 3. Store subPlaybackDispatch (POST XML plist) and webPlayback (POST JSON)
	if isPlayHost(host) && strings.HasSuffix(path, "/subPlaybackDispatch") {
		adamID := extractPlistString(reqBody, "salableAdamId")
		if adamID == "" {
			return false
		}
		sf := storefrontFromHeader(r.Header.Get("X-Apple-Store-Front"))
		if !dataOnly && p.isPartialUnavailableSong(adamID) {
			p.structuredHits.Add(1)
			p.recordFault("partial_unavailable_dispatch")
			plistBody := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>failureType</key><string>3076</string><key>customerMessage</key><string>This item is withheld in this storefront (mediareplay partial_unavailable rule).</string></dict></plist>`
			p.writeStructured(w, r, http.StatusOK, "application/x-apple-plist", []byte(plistBody))
			return true
		}
		if !dataOnly && p.shouldRefuse3076(sf, adamID) {
			p.structuredHits.Add(1)
			p.recordFault("refuse_3076")
			plistBody := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>failureType</key><string>3076</string><key>customerMessage</key><string>This item is not currently available in your storefront (mediareplay edge rule).</string></dict></plist>`
			p.writeStructured(w, r, http.StatusOK, "application/x-apple-plist", []byte(plistBody))
			return true
		}
		if raw, ok := p.corpus.dispatchRaw(adamID); ok {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/x-apple-plist", raw)
			return true
		}
		if raw, ok := p.corpus.synthesizeDispatchPlist(sf, adamID); ok {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/x-apple-plist", raw)
			return true
		}
		return false
	}
	if isPlayHost(host) && strings.HasSuffix(path, "/webPlayback") {
		adamID := extractJSONAdamID(reqBody)
		if adamID != "" {
			if raw, ok := p.corpus.webPlaybackRaw(adamID); ok {
				p.structuredHits.Add(1)
				p.writeStructured(w, r, http.StatusOK, "application/json", raw)
				return true
			}
		}
		return false
	}

	// 4. AMP Catalog & Storefront routes
	if isAMPHost(host) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return p.serveStructuredAMP(w, r, dataOnly)
	}

	return false
}

func (p *proxy) serveStructuredAMP(w http.ResponseWriter, r *http.Request, dataOnly bool) bool {
	path := r.URL.Path
	query := r.URL.Query()

	// /v1/me/storefront
	if !dataOnly && path == "/v1/me/storefront" {
		sf := storefrontFromUserToken(r.Header.Get("Media-User-Token"))
		p.structuredHits.Add(1)
		p.writeStructured(w, r, http.StatusOK, "application/json", storefrontResponse(sf))
		return true
	}

	// /v1/storefronts/{sf}
	if !dataOnly {
		if m := reStorefrontPth.FindStringSubmatch(path); m != nil {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", storefrontResponse(m[1]))
			return true
		}
	}

	// /v1/catalog/{sf}/albums/{id}
	if m := reAlbumPath.FindStringSubmatch(path); m != nil {
		sf, id := m[1], m[2]
		if strings.Contains(query.Get("extend"), "editorialVideo") {
			if raw, ok := p.corpus.albumMotionRaw(sf, id); ok {
				p.structuredHits.Add(1)
				p.writeStructured(w, r, http.StatusOK, "application/json", raw)
				return true
			}
			if dataOnly {
				return false
			}
		}
		if raw, ok := p.corpus.albumRaw(sf, id, dataOnly); ok {
			if !dataOnly {
				raw = p.applyAlbumEdgeRules(sf, id, raw)
			}
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", raw)
			return true
		}
		return false
	}

	// /v1/catalog/{sf}/albums?ids=...
	if m := reAlbumsBatch.FindStringSubmatch(path); m != nil {
		sf := m[1]
		ids := splitCSV(query.Get("ids"))
		if len(ids) == 0 {
			return false
		}
		items := make([]json.RawMessage, 0, len(ids))
		for _, id := range ids {
			raw, ok := p.corpus.albumRaw(sf, id, dataOnly)
			if !ok {
				if dataOnly {
					return false
				}
				continue
			}
			if !dataOnly {
				raw = p.applyAlbumEdgeRules(sf, id, raw)
			}
			if item := extractFirstDataItem(raw); len(item) > 0 {
				items = append(items, item)
			}
		}
		if len(items) > 0 {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", wrapDataSlice(items))
			return true
		}
		return false
	}

	// /v1/catalog/{sf}/songs/{id}/(syllable-lyrics|lyrics)
	if m := reLyricsPath.FindStringSubmatch(path); m != nil {
		id, kind := m[2], m[3]
		if raw, ok := p.corpus.lyricsRaw(id, kind == "syllable-lyrics"); ok {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", raw)
			return true
		}
		// During augment, allow missing lyrics to pass through to origin so real
		// lyrics are recorded into the corpus; in offline replay, answer 404 for
		// known tracks that have no lyrics.
		if dataOnly {
			return false
		}
		if _, exists := p.corpus.songItem(m[1], id); exists {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusNotFound, "application/json", []byte(`{"errors":[{"status":"404","title":"No lyrics"}]}`))
			return true
		}
		return false
	}

	// /v1/catalog/{sf}/songs/{id} or /music-videos/{id}
	if m := reSongPath.FindStringSubmatch(path); m != nil {
		if item, ok := p.corpus.songItem(m[1], m[2]); ok {
			if !dataOnly {
				item = p.applySongEdgeRules(m[1], m[2], item)
			}
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", wrapSingleData(item))
			return true
		}
		return false
	}
	if m := reMVPath.FindStringSubmatch(path); m != nil {
		if item, ok := p.corpus.songItem(m[1], m[2]); ok {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", wrapSingleData(item))
			return true
		}
		return false
	}

	// /v1/catalog/{sf}/songs?ids=... or /music-videos?ids=...
	if m := reSongsBatch.FindStringSubmatch(path); m != nil {
		return p.serveBatchSongs(w, r, m[1], splitCSV(query.Get("ids")))
	}
	if m := reMVsBatch.FindStringSubmatch(path); m != nil {
		return p.serveBatchSongs(w, r, m[1], splitCSV(query.Get("ids")))
	}

	// /v1/catalog/{sf}/playlists/{id}
	if m := rePlaylistPath.FindStringSubmatch(path); m != nil {
		sf, id := m[1], m[2]
		if body, ok := p.buildVirtualPlaylistResponse(sf, id); ok {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", body)
			return true
		}
		if raw, ok := p.corpus.playlistRaw(sf, id); ok {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", raw)
			return true
		}
		return false
	}

	// /v1/catalog/{sf}/playlists/{id}/tracks?offset=&limit=
	if m := rePlaylistTrks.FindStringSubmatch(path); m != nil {
		sf, id := m[1], m[2]
		offset, _ := strconv.Atoi(query.Get("offset"))
		limit, _ := strconv.Atoi(query.Get("limit"))
		if limit <= 0 || limit > 300 {
			limit = 100
		}
		if body, ok := p.buildVirtualPlaylistTracksPage(sf, id, offset, limit); ok {
			p.structuredHits.Add(1)
			p.writeStructured(w, r, http.StatusOK, "application/json", body)
			return true
		}
		return false
	}

	return false
}

func (p *proxy) serveBatchSongs(w http.ResponseWriter, r *http.Request, sf string, ids []string) bool {
	if len(ids) == 0 {
		return false
	}
	items := make([]json.RawMessage, 0, len(ids))
	for _, id := range ids {
		if item, ok := p.corpus.songItem(sf, id); ok {
			if !p.augment {
				item = p.applySongEdgeRules(sf, id, item)
			}
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		return false
	}
	p.structuredHits.Add(1)
	p.writeStructured(w, r, http.StatusOK, "application/json", wrapDataSlice(items))
	return true
}

// resolveVirtualPlaylist looks up a configured virtual playlist in manifest.json
// or supports the dynamic naming conventions:
//   - "pl.virtual-stress-<N>"   : N entries cycling real song IDs (tests pagination + dedup)
//   - "pl.virtual-distinct-<N>" : N entries with unique synthetic song IDs (tests N distinct files)
func (p *proxy) resolveVirtualPlaylist(sf, id string) (virtualPlaylist, []json.RawMessage, bool) {
	m := p.corpus.getManifest()
	vpl, ok := m.VirtualPlaylists[id]
	if !ok {
		switch {
		case strings.HasPrefix(id, "pl.virtual-stress-"):
			n, err := strconv.Atoi(strings.TrimPrefix(id, "pl.virtual-stress-"))
			if err != nil || n <= 0 {
				return virtualPlaylist{}, nil, false
			}
			vpl = virtualPlaylist{
				Name:        fmt.Sprintf("AMDL Virtual Stress %d", n),
				CuratorName: "mediareplay",
				Storefront:  sf,
				RepeatTo:    n,
			}
		case strings.HasPrefix(id, "pl.virtual-distinct-"):
			n, err := strconv.Atoi(strings.TrimPrefix(id, "pl.virtual-distinct-"))
			if err != nil || n <= 0 {
				return virtualPlaylist{}, nil, false
			}
			vpl = virtualPlaylist{
				Name:        fmt.Sprintf("AMDL Virtual Distinct %d", n),
				CuratorName: "mediareplay",
				Storefront:  sf,
				RepeatTo:    n,
				DistinctIDs: true,
			}
		default:
			return virtualPlaylist{}, nil, false
		}
	}
	sourceIDs := vpl.SongIDs
	if len(sourceIDs) == 0 {
		sourceIDs = p.corpus.allSongIDs()
	}
	if len(sourceIDs) == 0 {
		return virtualPlaylist{}, nil, false
	}
	target := len(sourceIDs)
	if vpl.RepeatTo > target {
		target = vpl.RepeatTo
	}
	tracks := make([]json.RawMessage, 0, target)
	for i := 0; i < target; i++ {
		sid := sourceIDs[i%len(sourceIDs)]
		item, ok := p.corpus.songItem(sf, sid)
		if !ok {
			continue
		}
		if vpl.DistinctIDs {
			synthID := strconv.FormatInt(9000000001+int64(i), 10)
			p.corpus.registerSongAlias(synthID, sid)
			item = rewriteSongID(item, synthID, i+1)
		}
		tracks = append(tracks, item)
	}
	if len(tracks) == 0 {
		return virtualPlaylist{}, nil, false
	}
	return vpl, tracks, true
}

func (p *proxy) buildVirtualPlaylistResponse(sf, id string) ([]byte, bool) {
	vpl, tracks, ok := p.resolveVirtualPlaylist(sf, id)
	if !ok {
		return nil, false
	}
	const firstPage = 100
	page := tracks
	var next string
	if len(tracks) > firstPage {
		page = tracks[:firstPage]
		next = fmt.Sprintf("/v1/catalog/%s/playlists/%s/tracks?offset=%d&limit=%d", sf, id, firstPage, firstPage)
	}
	doc := map[string]any{
		"data": []any{
			map[string]any{
				"id":   id,
				"type": "playlists",
				"href": fmt.Sprintf("/v1/catalog/%s/playlists/%s", sf, id),
				"attributes": map[string]any{
					"name":        vpl.Name,
					"curatorName": vpl.CuratorName,
					"url":         fmt.Sprintf("https://music.apple.com/%s/playlist/virtual/%s", sf, id),
				},
				"relationships": map[string]any{
					"tracks": map[string]any{
						"href": fmt.Sprintf("/v1/catalog/%s/playlists/%s/tracks", sf, id),
						"next": next,
						"data": page,
					},
				},
			},
		},
	}
	raw, err := json.Marshal(doc)
	return raw, err == nil
}

func (p *proxy) buildVirtualPlaylistTracksPage(sf, id string, offset, limit int) ([]byte, bool) {
	_, tracks, ok := p.resolveVirtualPlaylist(sf, id)
	if !ok {
		return nil, false
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= len(tracks) {
		raw, _ := json.Marshal(map[string]any{"data": []any{}})
		return raw, true
	}
	end := offset + limit
	var next string
	if end < len(tracks) {
		next = fmt.Sprintf("/v1/catalog/%s/playlists/%s/tracks?offset=%d&limit=%d", sf, id, end, limit)
	} else {
		end = len(tracks)
	}
	resp := map[string]any{"data": tracks[offset:end]}
	if next != "" {
		resp["next"] = next
	}
	raw, err := json.Marshal(resp)
	return raw, err == nil
}

func (p *proxy) shouldRefuse3076(sf, songID string) bool {
	rules := p.corpus.getManifest().EdgeRules
	if len(rules.Refuse3076) == 0 {
		return false
	}
	if slices.Contains(rules.Refuse3076["*"], songID) {
		return true
	}
	if sf != "" && slices.Contains(rules.Refuse3076[strings.ToLower(sf)], songID) {
		return true
	}
	return false
}

func (p *proxy) matchesForced404(path string) bool {
	for _, pat := range p.corpus.getManifest().EdgeRules.ForceNotFoundPaths {
		if strings.HasSuffix(pat, "*") {
			if strings.HasPrefix(path, strings.TrimSuffix(pat, "*")) {
				return true
			}
		} else if path == pat {
			return true
		}
	}
	return false
}

func (p *proxy) isPartialUnavailableSong(songID string) bool {
	rules := p.corpus.getManifest().EdgeRules
	for _, blocked := range rules.PartialUnavailable {
		if slices.Contains(blocked, songID) {
			return true
		}
	}
	return false
}

// applyAlbumEdgeRules transforms album catalog responses so configured edge
// scenarios genuinely execute their intended code paths:
//   - partial_unavailable: strips playParams + extendedAssetUrls (and dispatch
//     is also refused above) so the track deterministically lands Unavailable.
//   - refuse_3076: strips extendedAssetUrls (keeping playParams) so amdl must
//     call subPlaybackDispatch and actually receive Apple's 3076 refusal.
func (p *proxy) applyAlbumEdgeRules(sf, albumID string, raw []byte) []byte {
	rules := p.corpus.getManifest().EdgeRules
	blocked := rules.PartialUnavailable[albumID]
	hasRefuse := len(rules.Refuse3076) > 0
	if len(blocked) == 0 && !hasRefuse {
		return raw
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return raw
	}
	changed := false
	data, _ := doc["data"].([]any)
	for _, d := range data {
		alb, _ := d.(map[string]any)
		rels, _ := alb["relationships"].(map[string]any)
		trks, _ := rels["tracks"].(map[string]any)
		tlist, _ := trks["data"].([]any)
		for _, item := range tlist {
			tm, _ := item.(map[string]any)
			tid, _ := tm["id"].(string)
			attrs, ok := tm["attributes"].(map[string]any)
			if !ok {
				continue
			}
			if slices.Contains(blocked, tid) {
				delete(attrs, "playParams")
				delete(attrs, "extendedAssetUrls")
				changed = true
				continue
			}
			if p.shouldRefuse3076(sf, tid) {
				delete(attrs, "extendedAssetUrls")
				changed = true
			}
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return out
}

func (p *proxy) applySongEdgeRules(sf, songID string, raw json.RawMessage) json.RawMessage {
	unavail := p.isPartialUnavailableSong(songID)
	refuse := p.shouldRefuse3076(sf, songID)
	if !unavail && !refuse {
		return raw
	}
	var tm map[string]any
	if json.Unmarshal(raw, &tm) != nil {
		return raw
	}
	if attrs, ok := tm["attributes"].(map[string]any); ok {
		delete(attrs, "extendedAssetUrls")
		if unavail {
			delete(attrs, "playParams")
		}
	}
	out, err := json.Marshal(tm)
	if err != nil {
		return raw
	}
	return out
}

func (p *proxy) writeStructured(w http.ResponseWriter, r *http.Request, status int, contentType string, body []byte) {
	if p.net != nil {
		if !p.net.sleepRTT(r.Context(), r.URL.Hostname()) {
			return
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	n, _ := w.Write(body)
	p.served.Add(int64(n))
}

func storefrontResponse(sf string) []byte {
	sf = strings.ToLower(strings.TrimSpace(sf))
	info, ok := storefrontDefaults[sf]
	if !ok {
		info = storefrontDefaults["us"]
		if sf == "" {
			sf = "us"
		}
	}
	doc := map[string]any{
		"data": []any{
			map[string]any{
				"id":   sf,
				"type": "storefronts",
				"attributes": map[string]any{
					"name":                  info.Name,
					"defaultLanguageTag":    info.Lang,
					"supportedLanguageTags": info.Tags,
				},
			},
		},
	}
	raw, _ := json.Marshal(doc)
	return raw
}

func storefrontFromHeader(hdr string) string {
	code, _, _ := strings.Cut(strings.TrimSpace(hdr), "-")
	switch code {
	case "143462":
		return "jp"
	case "143441":
		return "us"
	case "143465":
		return "cn"
	case "143463":
		return "hk"
	case "143470":
		return "tw"
	case "143444":
		return "gb"
	default:
		return "us"
	}
}

func storefrontFromUserToken(tok string) string {
	low := strings.ToLower(tok)
	for _, sf := range []string{"jp", "cn", "us", "hk", "tw", "gb"} {
		if strings.Contains(low, "_"+sf+"_") || strings.HasSuffix(low, "_"+sf) {
			return sf
		}
	}
	return "us"
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func wrapDataSlice(items []json.RawMessage) []byte {
	var b bytes.Buffer
	b.WriteString(`{"data":[`)
	for i, it := range items {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(it)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// sanitizeQueryForCache canonicalizes query parameters for AMP API cache keys
// so minor ordering differences never cause unnecessary cache misses.
func canonicalQuery(raw string) string {
	if raw == "" {
		return ""
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return raw
	}
	return q.Encode()
}
