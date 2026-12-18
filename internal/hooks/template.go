package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"text/template"
)

const maxCachedBodyTemplates = 256

var (
	bodyTemplateCacheMu sync.RWMutex
	bodyTemplateCache   = map[string]*template.Template{}
)

// bodyTemplate parses a webhook's body or header template: a Go text/template
// over the payload as its JSON reads (.event, .job.title, .items, .system),
// with json to write a value as a JSON literal inside a JSON body.
func bodyTemplate(src string) (*template.Template, error) {
	bodyTemplateCacheMu.RLock()
	if cached, ok := bodyTemplateCache[src]; ok {
		bodyTemplateCacheMu.RUnlock()
		return cached, nil
	}
	bodyTemplateCacheMu.RUnlock()

	parsed, err := template.New("body").Funcs(template.FuncMap{"json": jsonLiteral}).Parse(src)
	if err != nil {
		return nil, err
	}
	bodyTemplateCacheMu.Lock()
	if len(bodyTemplateCache) >= maxCachedBodyTemplates {
		clear(bodyTemplateCache)
	}
	bodyTemplateCache[src] = parsed
	bodyTemplateCacheMu.Unlock()
	return parsed, nil
}

func jsonLiteral(v any) (string, error) {
	raw, err := json.Marshal(v)
	return string(raw), err
}

func payloadTemplateData(payload Payload) (map[string]any, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return data, nil
}

func renderTemplateData(src string, data map[string]any) ([]byte, error) {
	t, err := bodyTemplate(src)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, data); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// renderBody is the request body of a webhook whose body is src.
func renderBody(src string, payload Payload) ([]byte, error) {
	data, err := payloadTemplateData(payload)
	if err != nil {
		return nil, err
	}
	return renderTemplateData(src, data)
}

func hasTemplateBraces(s string) bool {
	return strings.Contains(s, "{{") || strings.Contains(s, "}}")
}

// renderHeaderValue renders a webhook header value against pre-built template
// data when it contains template syntax, and rejects CR/LF characters to
// prevent header injection without echoing the rendered value in errors.
func renderHeaderValue(src string, data map[string]any) (string, error) {
	val := src
	if hasTemplateBraces(src) {
		raw, err := renderTemplateData(src, data)
		if err != nil {
			return "", errors.New("template evaluation failed")
		}
		val = string(raw)
	}
	if strings.ContainsAny(val, "\r\n") {
		return "", errors.New("rendered header value contains CR or LF")
	}
	return val, nil
}
