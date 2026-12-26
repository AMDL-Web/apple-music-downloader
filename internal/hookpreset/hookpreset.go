// Package hookpreset is the services a webhook hook can be made for, which
// GET /api/v1/hooks/presets lists and PUT /api/v1/hooks/{name} builds from:
// what each asks for, and the request that calls it. Each request is the one
// the service documents; the backend sends it as built, its body a template
// over the hook payload (internal/hooks renders it).
package hookpreset

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Kind groups the presets in an editor.
type Kind string

const (
	Notify  Kind = "notify"
	Library Kind = "library"
	Custom  Kind = "custom"
)

// Field is one value a preset asks for. A field with Choices is picked from
// them; Multiline takes a body; Secret is shown masked.
type Field struct {
	Key           string   `json:"key"`
	Label         string   `json:"label"`
	Placeholder   string   `json:"placeholder,omitempty"`
	Default       string   `json:"default,omitempty"`
	Secret        bool     `json:"secret,omitempty"`
	Optional      bool     `json:"optional,omitempty"`
	Multiline     bool     `json:"multiline,omitempty"`
	Choices       []string `json:"choices,omitempty"`
	allowTemplate bool
}

// Preset is one service.
type Preset struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind Kind   `json:"kind"`
	// Events are the events a new hook of the preset runs on.
	Events []string `json:"events"`
	// SkipEmpty is the default skip_empty flag for a new hook of the preset
	// (library refresh presets default true so all-skipped jobs do not scan).
	SkipEmpty bool `json:"skip_empty,omitempty"`
	// DebounceSeconds is the default debounce window for a new hook of the
	// preset (library refresh presets default 15s to coalesce batch scans).
	DebounceSeconds int     `json:"debounce_seconds,omitempty"`
	Fields          []Field `json:"fields"`
	build           func(v map[string]string) (Request, error)
}

// Request is the webhook request a preset builds; Body empty sends the JSON
// payload, or nothing for a GET. Secret, when non-empty, enables HMAC-SHA256
// body signing (X-AMDL-Signature-256).
type Request struct {
	Method, URL string
	Headers     map[string]string
	Body        string
	Secret      string
}

// ValidationError describes a structured preset field validation failure while
// keeping Error() identical to the human-readable English message.
type ValidationError struct {
	Code    string   `json:"code"`
	Field   string   `json:"field,omitempty"`
	Choices []string `json:"choices,omitempty"`
	Message string   `json:"message"`
}

func (e *ValidationError) Error() string { return e.Message }

// Build is the request that calls the service with values, keyed by field.
// A required field left empty, a key the preset does not ask for and
// template braces in a value are errors, worded for the person filling the
// fields in.
func (p Preset) Build(values map[string]string) (Request, error) {
	for k := range values {
		if !slices.ContainsFunc(p.Fields, func(f Field) bool { return f.Key == k }) {
			return Request{}, &ValidationError{
				Code:    "unknown_field",
				Field:   k,
				Message: fmt.Sprintf("%s has no field %q", p.Name, k),
			}
		}
	}
	v := map[string]string{}
	for _, f := range p.Fields {
		s := strings.TrimSpace(values[f.Key])
		if f.Multiline {
			s = values[f.Key]
		}
		if s == "" {
			s = f.Default
		}
		if s == "" && !f.Optional {
			return Request{}, &ValidationError{
				Code:    "field_needed",
				Field:   f.Key,
				Message: fmt.Sprintf("%s is needed", f.Label),
			}
		}
		if len(f.Choices) > 0 && s != "" && !slices.Contains(f.Choices, s) {
			return Request{}, &ValidationError{
				Code:    "field_one_of",
				Field:   f.Key,
				Choices: slices.Clone(f.Choices),
				Message: fmt.Sprintf("%s is one of %s", f.Label, strings.Join(f.Choices, ", ")),
			}
		}
		if !f.Multiline && !f.allowTemplate && (strings.Contains(s, "{{") || strings.Contains(s, "}}")) {
			return Request{}, &ValidationError{
				Code:    "field_no_template",
				Field:   f.Key,
				Message: fmt.Sprintf("%s cannot hold {{ or }}", f.Label),
			}
		}
		v[f.Key] = s
	}
	return p.build(v)
}

// LegacyMessage is the pre-system-events notification message template prefix
// persisted in older SQLite webhook entries. Editor recognizes it when a user
// adds system event subscriptions to an existing preset hook and upgrades it
// to Message in place without touching stored credentials.
const LegacyMessage = `{{$t := or .job.title .job.input}}{{with .job.artist_name}}{{$t = printf "%s — %s" $t .}}{{end}}` +
	`{{$m := printf "Downloaded %s · %v tracks" $t .job.total_items}}{{if eq .job.type "song"}}{{$m = printf "Downloaded %s" $t}}{{end}}` +
	`{{if eq .event "job_failed"}}{{if .job.failed_items}}{{$m = printf "Failed %s · %v of %v tracks failed" $t .job.failed_items .job.total_items}}` +
	`{{else}}{{$m = printf "Failed %s" $t}}{{with .job.error}}{{$m = printf "%s: %s" $m .}}{{end}}{{end}}` +
	`{{else if eq .event "job_cancelled"}}{{$m = printf "Cancelled %s" $t}}{{else if eq .event "job_queued"}}{{$m = printf "Queued %s" $t}}{{end}}`

// Message sets $m to a notification's line for both download lifecycle events
// and system operational alerts (account auth, library sync, disk check).
const Message = `{{$m := ""}}` +
	`{{if .system}}` +
	`{{if .system.account}}{{$a := or .system.account.account_name .system.account.account_id}}{{if .system.account.region}}{{$a = printf "%s (%s)" $a .system.account.region}}{{end}}{{if and .system.account.needs_login .system.account.device_limit_reached}}{{$m = printf "Account %s needs sign-in and hit device limit" $a}}{{else if .system.account.device_limit_reached}}{{$m = printf "Account %s hit Apple 10-device limit" $a}}{{else}}{{$m = printf "Account %s session expired; sign in again" $a}}{{end}}` +
	`{{else if .system.library_sync}}{{$a := or .system.library_sync.account_name .system.library_sync.account_id}}{{if .system.library_sync.region}}{{$a = printf "%s (%s)" $a .system.library_sync.region}}{{end}}{{$m = printf "Library sync failed for %s" $a}}{{with .system.library_sync.error}}{{$m = printf "%s: %s" $m .}}{{end}}` +
	`{{else if .system.disk_check}}{{if .system.disk_check.aborted_reason}}{{$m = printf "Disk check aborted: %s" .system.disk_check.aborted_reason}}{{else}}{{$m = printf "Disk check found %v missing of %v files" .system.disk_check.missing .system.disk_check.checked}}{{end}}` +
	`{{else}}{{$m = printf "System event: %s" .event}}{{end}}` +
	`{{else}}` +
	`{{$t := or .job.title .job.input}}{{with .job.artist_name}}{{$t = printf "%s — %s" $t .}}{{end}}` +
	`{{$m = printf "Downloaded %s · %v tracks" $t .job.total_items}}{{if eq .job.type "song"}}{{$m = printf "Downloaded %s" $t}}{{end}}` +
	`{{if eq .event "job_failed"}}{{if .job.failed_items}}{{$m = printf "Failed %s · %v of %v tracks failed" $t .job.failed_items .job.total_items}}` +
	`{{else}}{{$m = printf "Failed %s" $t}}{{with .job.error}}{{$m = printf "%s: %s" $m .}}{{end}}{{end}}` +
	`{{else if eq .event "job_cancelled"}}{{$m = printf "Cancelled %s" $t}}{{else if eq .event "job_queued"}}{{$m = printf "Queued %s" $t}}{{end}}` +
	`{{end}}`

// title is what notifications are titled.
const title = "AMDL"

var (
	finishedOrFailed = []string{"job_finished", "job_failed"}
	finished         = []string{"job_finished"}
)

func server(placeholder, def string) Field {
	return Field{Key: "server", Label: "Server", Placeholder: placeholder, Default: def}
}

// joinURL is base with path after it, base's trailing slashes dropped.
func joinURL(base, path string) string { return strings.TrimRight(base, "/") + path }

type jsonField struct {
	key string
	val any // nil emits {{json $m}}
}

// jsonTemplateBody builds a Message-prefixed JSON object template whose static
// values are JSON-encoded via json.Marshal and whose nil field emits {{json $m}}.
func jsonTemplateBody(fields ...jsonField) string {
	var b strings.Builder
	b.WriteString(Message)
	b.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(f.key)
		b.Write(k)
		b.WriteByte(':')
		if f.val == nil {
			b.WriteString("{{json $m}}")
		} else {
			v, _ := json.Marshal(f.val)
			b.Write(v)
		}
	}
	b.WriteByte('}')
	return b.String()
}

func subsonicSalt() (string, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// All is every preset, in the editor's order.
var All = []Preset{
	{ID: "ntfy", Name: "ntfy", Kind: Notify, Events: finishedOrFailed,
		Fields: []Field{
			server("https://ntfy.sh", "https://ntfy.sh"),
			{Key: "topic", Label: "Topic", Placeholder: "amdl-downloads"},
			{Key: "token", Label: "Access token", Placeholder: "tk_…", Secret: true, Optional: true},
		},
		// ntfy publishes a POST to the topic's URL as a message: the body
		// is its text, Title and Tags its headers.
		build: func(v map[string]string) (Request, error) {
			h := map[string]string{"Title": title, "Tags": "musical_note", "Content-Type": "text/plain; charset=utf-8"}
			if v["token"] != "" {
				h["Authorization"] = "Bearer " + v["token"]
			}
			return Request{Method: http.MethodPost, URL: joinURL(v["server"], "/"+url.PathEscape(v["topic"])),
				Headers: h, Body: Message + "{{$m}}"}, nil
		}},
	{ID: "bark", Name: "Bark", Kind: Notify, Events: finishedOrFailed,
		Fields: []Field{
			server("https://api.day.app", "https://api.day.app"),
			{Key: "key", Label: "Device key", Secret: true},
		},
		// Bark's POST /push takes a JSON body with the device's key.
		build: func(v map[string]string) (Request, error) {
			body := jsonTemplateBody(
				jsonField{"device_key", v["key"]},
				jsonField{"title", title},
				jsonField{"body", nil},
				jsonField{"group", title},
			)
			return Request{Method: http.MethodPost, URL: joinURL(v["server"], "/push"), Headers: map[string]string{}, Body: body}, nil
		}},
	{ID: "telegram", Name: "Telegram", Kind: Notify, Events: finishedOrFailed,
		Fields: []Field{
			{Key: "token", Label: "Bot token", Placeholder: "123456:ABC…", Secret: true},
			{Key: "chat", Label: "Chat ID", Placeholder: "123456789"},
		},
		// The Bot API's sendMessage takes chat_id and text as JSON.
		build: func(v map[string]string) (Request, error) {
			if strings.ContainsAny(v["token"], "/ ?#") {
				return Request{}, &ValidationError{
					Code:    "telegram_token",
					Field:   "token",
					Message: "Bot token is the one BotFather gave, as 123456:ABC…",
				}
			}
			body := jsonTemplateBody(
				jsonField{"chat_id", v["chat"]},
				jsonField{"text", nil},
			)
			return Request{Method: http.MethodPost, URL: "https://api.telegram.org/bot" + v["token"] + "/sendMessage",
				Headers: map[string]string{}, Body: body}, nil
		}},
	{ID: "discord", Name: "Discord", Kind: Notify, Events: finishedOrFailed,
		Fields: []Field{
			{Key: "url", Label: "Webhook URL", Placeholder: "https://discord.com/api/webhooks/…", Secret: true},
		},
		// Discord Execute Webhook accepts JSON {"content": "..."} and replies 204.
		build: func(v map[string]string) (Request, error) {
			body := jsonTemplateBody(jsonField{"content", nil})
			return Request{Method: http.MethodPost, URL: v["url"], Headers: map[string]string{}, Body: body}, nil
		}},
	{ID: "slack", Name: "Slack", Kind: Notify, Events: finishedOrFailed,
		Fields: []Field{
			{Key: "url", Label: "Webhook URL", Placeholder: "https://hooks.slack.com/services/…", Secret: true},
		},
		// Slack Incoming Webhooks accept JSON {"text": "..."} and reply 200.
		build: func(v map[string]string) (Request, error) {
			body := jsonTemplateBody(jsonField{"text", nil})
			return Request{Method: http.MethodPost, URL: v["url"], Headers: map[string]string{}, Body: body}, nil
		}},
	{ID: "gotify", Name: "Gotify", Kind: Notify, Events: finishedOrFailed,
		Fields: []Field{
			server("http://192.168.1.10:80", ""),
			{Key: "token", Label: "App token", Secret: true},
		},
		// Gotify POST /message accepts X-Gotify-Key header (keeping the token
		// out of the URL) and JSON {title, message, priority}.
		build: func(v map[string]string) (Request, error) {
			body := jsonTemplateBody(
				jsonField{"title", title},
				jsonField{"message", nil},
				jsonField{"priority", 5},
			)
			return Request{Method: http.MethodPost, URL: joinURL(v["server"], "/message"),
				Headers: map[string]string{"X-Gotify-Key": v["token"]}, Body: body}, nil
		}},
	{ID: "plex", Name: "Plex", Kind: Library, Events: finished, SkipEmpty: true, DebounceSeconds: 15,
		Fields: []Field{
			server("http://192.168.1.10:32400", ""),
			{Key: "token", Label: "Plex token", Secret: true},
			{Key: "section", Label: "Library section ID", Placeholder: "All libraries", Optional: true},
		},
		// Plex scans all libraries on GET /library/sections/all/refresh, or one
		// section on GET /library/sections/{id}/refresh when section is set.
		build: func(v map[string]string) (Request, error) {
			path := "/library/sections/all/refresh"
			if sec := v["section"]; sec != "" {
				for i := 0; i < len(sec); i++ {
					if sec[i] < '0' || sec[i] > '9' {
						return Request{}, &ValidationError{
							Code:    "plex_section_digits",
							Field:   "section",
							Message: "Library section ID must be digits only",
						}
					}
				}
				path = "/library/sections/" + sec + "/refresh"
			}
			return Request{Method: http.MethodGet, URL: joinURL(v["server"], path),
				Headers: map[string]string{"X-Plex-Token": v["token"]}}, nil
		}},
	{ID: "jellyfin", Name: "Jellyfin", Kind: Library, Events: finished, SkipEmpty: true, DebounceSeconds: 15,
		Fields: []Field{
			server("http://192.168.1.10:8096", ""),
			{Key: "key", Label: "API key", Secret: true},
		},
		// Jellyfin scans on POST /Library/Refresh, its key in the
		// Authorization header's MediaBrowser scheme.
		build: func(v map[string]string) (Request, error) {
			if strings.ContainsAny(v["key"], `"\`) {
				return Request{}, &ValidationError{
					Code:    "jellyfin_key",
					Field:   "key",
					Message: "API key is the one Jellyfin's dashboard shows, letters and digits",
				}
			}
			return Request{Method: http.MethodPost, URL: joinURL(v["server"], "/Library/Refresh"),
				Headers: map[string]string{"Authorization": `MediaBrowser Token="` + v["key"] + `"`}}, nil
		}},
	{ID: "emby", Name: "Emby", Kind: Library, Events: finished, SkipEmpty: true, DebounceSeconds: 15,
		Fields: []Field{
			server("http://192.168.1.10:8096", ""),
			{Key: "key", Label: "API key", Secret: true},
		},
		// Emby scans on POST /emby/Library/Refresh with X-Emby-Token.
		build: func(v map[string]string) (Request, error) {
			return Request{Method: http.MethodPost, URL: joinURL(v["server"], "/emby/Library/Refresh"),
				Headers: map[string]string{"X-Emby-Token": v["key"]}}, nil
		}},
	{ID: "navidrome", Name: "Navidrome", Kind: Library, Events: finished, SkipEmpty: true, DebounceSeconds: 15,
		Fields: []Field{
			server("http://192.168.1.10:4533", ""),
			{Key: "username", Label: "Admin username", Placeholder: "admin"},
			{Key: "password", Label: "Password", Secret: true},
		},
		// Navidrome scans on GET /rest/startScan (Subsonic API 1.13+): salted
		// MD5 token auth (u, t=md5(password+salt), s=salt) keeps the plaintext
		// password out of hooks.yaml. Requires an admin account.
		build: func(v map[string]string) (Request, error) {
			salt, err := subsonicSalt()
			if err != nil {
				return Request{}, fmt.Errorf("generate Subsonic salt: %w", err)
			}
			token := md5.Sum([]byte(v["password"] + salt))
			q := url.Values{
				"u": {v["username"]},
				"t": {hex.EncodeToString(token[:])},
				"s": {salt},
				"v": {"1.16.1"},
				"c": {"amdl"},
				"f": {"json"},
			}
			return Request{Method: http.MethodGet, URL: joinURL(v["server"], "/rest/startScan") + "?" + q.Encode(),
				Headers: map[string]string{}}, nil
		}},
	{ID: "custom", Name: "Custom", Kind: Custom, Events: finished,
		Fields: []Field{
			{Key: "url", Label: "Address", Placeholder: "https://example.com/hook"},
			{Key: "method", Label: "Method", Choices: []string{http.MethodPost, http.MethodPut, http.MethodGet}, Default: http.MethodPost},
			{Key: "header", Label: "Header", Placeholder: "Authorization: Bearer …", Secret: true, Optional: true, allowTemplate: true},
			{Key: "secret", Label: "Signing secret", Placeholder: "Optional HMAC-SHA256 secret", Secret: true, Optional: true},
			{Key: "body", Label: "Body", Placeholder: "The JSON payload", Optional: true, Multiline: true},
		},
		build: func(v map[string]string) (Request, error) {
			h := map[string]string{}
			if line := v["header"]; line != "" {
				name, value, ok := strings.Cut(line, ":")
				if !ok || strings.TrimSpace(name) == "" {
					return Request{}, &ValidationError{
						Code:    "header_format",
						Field:   "header",
						Message: "Header is Name: value",
					}
				}
				h[strings.TrimSpace(name)] = strings.TrimSpace(value)
			}
			body := v["body"]
			secret := v["secret"]
			if v["method"] == http.MethodGet {
				body = ""
				if secret != "" {
					return Request{}, &ValidationError{
						Code:    "secret_with_get",
						Field:   "secret",
						Message: "Signing secret cannot be used with GET requests",
					}
				}
			}
			return Request{Method: v["method"], URL: v["url"], Headers: h, Body: body, Secret: secret}, nil
		}},
}

// Find is the preset with id.
func Find(id string) (Preset, bool) {
	i := slices.IndexFunc(All, func(p Preset) bool { return p.ID == id })
	if i < 0 {
		return Preset{}, false
	}
	return All[i], true
}
