package hookpreset

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"text/template"
)

// render renders body as the backend does (internal/hooks renderBody): a
// text/template over the payload's JSON, with json.
func render(t *testing.T, body string, payload string) string {
	t.Helper()
	tpl, err := template.New("body").Funcs(template.FuncMap{"json": func(v any) (string, error) {
		raw, err := json.Marshal(v)
		return string(raw), err
	}}).Parse(body)
	if err != nil {
		t.Fatalf("body does not parse: %v\n%s", err, body)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := tpl.Execute(&out, data); err != nil {
		t.Fatalf("body does not render: %v", err)
	}
	return out.String()
}

const (
	finishedAlbum = `{"event":"job_finished","job":{"type":"album","title":"Elma","artist_name":"Yorushika","status":"completed","total_items":12,"completed_items":11,"skipped_items":1,"failed_items":0}}`
	failedAlbum   = `{"event":"job_failed","job":{"type":"album","title":"Elma","artist_name":"Yorushika","status":"failed","total_items":12,"completed_items":9,"failed_items":3}}`
	abortedSong   = `{"event":"job_failed","job":{"type":"song","input":"https://music.apple.com/x","status":"failed","total_items":0,"failed_items":0,"error":"wrapper unavailable"}}`
	finishedSong  = `{"event":"job_finished","job":{"type":"song","title":"Ame","artist_name":"Yorushika","status":"completed","total_items":1,"completed_items":1}}`
)

func build(t *testing.T, id string, v map[string]string) Request {
	t.Helper()
	p, ok := Find(id)
	if !ok {
		t.Fatalf("no preset %s", id)
	}
	w, err := p.Build(v)
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	return w
}

func TestNotificationsSayWhatHappened(t *testing.T) {
	t.Parallel()
	w := build(t, "ntfy", map[string]string{"topic": "amdl downloads"})
	if w.URL != "https://ntfy.sh/amdl%20downloads" || w.Method != "POST" || (w.Headers)["Title"] != "AMDL" {
		t.Errorf("ntfy write: %+v %v", w, w.Headers)
	}
	if _, ok := (w.Headers)["Authorization"]; ok {
		t.Errorf("ntfy without a token sends Authorization")
	}
	for payload, want := range map[string]string{
		finishedAlbum: "Downloaded Elma — Yorushika · 12 tracks",
		failedAlbum:   "Failed Elma — Yorushika · 3 of 12 tracks failed",
		abortedSong:   "Failed https://music.apple.com/x: wrapper unavailable",
		finishedSong:  "Downloaded Ame — Yorushika",
	} {
		if got := render(t, w.Body, payload); got != want {
			t.Errorf("ntfy message = %q, want %q", got, want)
		}
	}
	if w := build(t, "ntfy", map[string]string{"server": "https://ntfy.example.com/", "topic": "t", "token": "tk_1"}); w.URL != "https://ntfy.example.com/t" || (w.Headers)["Authorization"] != "Bearer tk_1" {
		t.Errorf("self-hosted ntfy with a token: %+v %v", w, w.Headers)
	}
}

func TestJSONBodiesAreJSON(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id, url string
		values  map[string]string
		want    map[string]any
	}{
		{"telegram", "https://api.telegram.org/bot123:ABC/sendMessage", map[string]string{"token": "123:ABC", "chat": `-100"42`},
			map[string]any{"chat_id": `-100"42`, "text": "Downloaded Elma — Yorushika · 12 tracks"}},
		{"bark", "https://api.day.app/push", map[string]string{"key": "abc"},
			map[string]any{"device_key": "abc", "title": "AMDL", "body": "Downloaded Elma — Yorushika · 12 tracks", "group": "AMDL"}},
	}
	for _, c := range cases {
		w := build(t, c.id, c.values)
		if w.URL != c.url || w.Method != "POST" {
			t.Errorf("%s write: %+v", c.id, w)
		}
		var got map[string]any
		body := render(t, w.Body, finishedAlbum)
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Errorf("%s body is not JSON: %v\n%s", c.id, err, body)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s body %s = %v, want %v", c.id, k, got[k], v)
			}
		}
	}
}

func TestLibraryRefreshes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		id, server, method, url, header, value string
	}{
		{"plex", "http://nas:32400/", "GET", "http://nas:32400/library/sections/all/refresh", "X-Plex-Token", "p"},
		{"jellyfin", "http://nas:8096", "POST", "http://nas:8096/Library/Refresh", "Authorization", `MediaBrowser Token="p"`},
		{"emby", "http://nas:8096", "POST", "http://nas:8096/emby/Library/Refresh", "X-Emby-Token", "p"},
	} {
		p, _ := Find(c.id)
		w := build(t, c.id, map[string]string{"server": c.server, p.Fields[1].Key: "p"})
		if w.Method != c.method || w.URL != c.url || (w.Headers)[c.header] != c.value || w.Body != "" {
			t.Errorf("%s write: %+v %v", c.id, w, w.Headers)
		}
	}

	w := build(t, "navidrome", map[string]string{
		"server":   "http://nas:4533/music/",
		"username": "admin",
		"password": "secret-password",
	})
	if w.Method != "GET" || w.Body != "" || len(w.Headers) != 0 {
		t.Fatalf("navidrome write: %+v %v", w, w.Headers)
	}
	if strings.Contains(w.URL, "secret-password") {
		t.Fatalf("navidrome URL leaked plaintext password: %s", w.URL)
	}
	u, err := url.Parse(w.URL)
	if err != nil {
		t.Fatalf("parse navidrome URL: %v", err)
	}
	if u.Scheme != "http" || u.Host != "nas:4533" || u.Path != "/music/rest/startScan" {
		t.Fatalf("navidrome URL target = %s://%s%s", u.Scheme, u.Host, u.Path)
	}
	q := u.Query()
	salt := q.Get("s")
	if len(salt) < 6 {
		t.Fatalf("navidrome salt %q is shorter than Subsonic's 6-char minimum", salt)
	}
	wantToken := md5.Sum([]byte("secret-password" + salt))
	if q.Get("u") != "admin" || q.Get("t") != hex.EncodeToString(wantToken[:]) || q.Get("v") != "1.16.1" || q.Get("c") != "amdl" || q.Get("f") != "json" {
		t.Fatalf("navidrome query = %v", q)
	}
	w2 := build(t, "navidrome", map[string]string{"server": "http://nas:4533", "username": "admin", "password": "secret-password"})
	u2, _ := url.Parse(w2.URL)
	if u2.Query().Get("s") == salt {
		t.Errorf("two navidrome builds reused the same salt %q", salt)
	}
}

func TestMissingAndUnsafeValuesAreRefused(t *testing.T) {
	t.Parallel()
	p, _ := Find("plex")
	if _, err := p.Build(map[string]string{"token": "p"}); err == nil || !strings.Contains(err.Error(), "Server") {
		t.Errorf("plex without a server: %v", err)
	}
	p, _ = Find("bark")
	if _, err := p.Build(map[string]string{"key": "{{.job}}"}); err == nil {
		t.Errorf("a key with template braces went into the body")
	}
	p, _ = Find("telegram")
	if _, err := p.Build(map[string]string{"token": "123/ABC", "chat": "1"}); err == nil {
		t.Errorf("a bot token with a slash went into the URL")
	}
	p, _ = Find("jellyfin")
	if _, err := p.Build(map[string]string{"server": "http://nas:8096", "key": `k" Client="x`}); err == nil {
		t.Errorf("a key with a quote went into the quoted Authorization token")
	}
	p, _ = Find("custom")
	w, err := p.Build(map[string]string{"url": "https://x.example", "method": "GET", "body": "ignored", "header": "X-Key: v"})
	if err != nil || w.Method != "GET" || w.Body != "" || (w.Headers)["X-Key"] != "v" {
		t.Errorf("custom GET: %+v %v", w, err)
	}
	if _, err := p.Build(map[string]string{"url": "https://x.example", "method": "PATCH"}); err == nil {
		t.Errorf("a method the preset does not offer was taken")
	}
	if _, err := p.Build(map[string]string{"url": "https://x.example", "command": "rm"}); err == nil || !strings.Contains(err.Error(), "command") {
		t.Errorf("a field the preset does not ask for: %v", err)
	}
	if _, err := p.Build(map[string]string{"url": "https://x.example", "method": "GET", "secret": "s"}); err == nil {
		t.Errorf("custom GET with signing secret must be rejected")
	}
	w, err = p.Build(map[string]string{"url": "https://x.example", "method": "POST", "header": "X-Event: {{.event}}", "secret": "my-secret"})
	if err != nil || w.Headers["X-Event"] != "{{.event}}" || w.Secret != "my-secret" {
		t.Errorf("custom POST with templated header and secret: %+v %v", w, err)
	}
}

func TestDiscordSlackGotifyAndPlexSectionPresets(t *testing.T) {
	t.Parallel()
	dw := build(t, "discord", map[string]string{"url": "https://discord.com/api/webhooks/1/tok"})
	if dw.Method != "POST" || dw.URL != "https://discord.com/api/webhooks/1/tok" || !strings.Contains(dw.Body, `"content"`) {
		t.Fatalf("discord build = %+v", dw)
	}
	sw := build(t, "slack", map[string]string{"url": "https://hooks.slack.com/services/T/B/X"})
	if sw.Method != "POST" || sw.URL != "https://hooks.slack.com/services/T/B/X" || !strings.Contains(sw.Body, `"text"`) {
		t.Fatalf("slack build = %+v", sw)
	}
	gw := build(t, "gotify", map[string]string{"server": "http://nas:80/", "token": "app-tok"})
	if gw.Method != "POST" || gw.URL != "http://nas:80/message" || gw.Headers["X-Gotify-Key"] != "app-tok" || !strings.Contains(gw.Body, `"message"`) {
		t.Fatalf("gotify build = %+v", gw)
	}
	pw := build(t, "plex", map[string]string{"server": "http://nas:32400/", "token": "pt", "section": "4"})
	if pw.Method != "GET" || pw.URL != "http://nas:32400/library/sections/4/refresh" || pw.Headers["X-Plex-Token"] != "pt" {
		t.Fatalf("plex section build = %+v", pw)
	}
	p, _ := Find("plex")
	if _, err := p.Build(map[string]string{"server": "http://nas:32400", "token": "pt", "section": "music"}); err == nil {
		t.Fatal("plex non-numeric section should be rejected")
	}
}
