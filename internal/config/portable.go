package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// PortableSchemaVersion is the current JSON envelope version for portable
// configuration export and import.
const PortableSchemaVersion = 1

// MaxPortableExportBytes bounds the size of an imported portable configuration
// document.
const MaxPortableExportBytes = 256 << 10

// PortableExport is the versioned JSON envelope exchanged by
// GET /api/v1/config/export and POST /api/v1/config/import.
type PortableExport struct {
	Schema int            `json:"schema"`
	Config map[string]any `json:"config"`
}

// PortableRejectError is returned when an imported portable configuration
// contains keys that are unknown or excluded from portable transfer (such as
// machine paths, host proxies, remote wrapper credentials, logging, or
// simulation settings).
type PortableRejectError struct {
	Keys []string
}

func (e *PortableRejectError) Error() string {
	return "non-portable or unknown config keys: " + strings.Join(e.Keys, ", ")
}

var (
	allConfigFieldList = configFields()
	allConfigFieldMap  = func() map[string]configField {
		m := make(map[string]configField, len(allConfigFieldList))
		for _, f := range allConfigFieldList {
			m[f.key] = f
		}
		return m
	}()
)

// IsPortableKey is the single source of truth for which Config keys are safe
// and meaningful to transfer between AMDL installations.
//
// Excluded:
//   - server.* and database.* (host listener and local DB path)
//   - wrapper.* (remote decrypt endpoint and API token)
//   - catalog.proxy (host proxy URL / embedded credentials)
//   - download.downloads_dir, download.temp_dir (machine-local filesystem paths)
//   - download.media_cdn_ip (network-local pinned CDN edge IPs)
//   - download.artist_separator (retired; migrated to processing rules)
//   - simulate.* (local simulation test harness)
//   - logging.* (host diagnostics and log verbosity)
//
// Included: all remaining editable user preference keys in catalog, download,
// library_sync, and apple_library.
func IsPortableKey(key string) bool {
	if _, ok := allConfigFieldMap[key]; !ok || !isEditable(key) {
		return false
	}
	switch key {
	case "catalog.proxy",
		"download.downloads_dir",
		"download.temp_dir",
		"download.media_cdn_ip",
		"download.artist_separator",
		"download.alac_repair_remote_enabled",
		"download.alac_repair_remote_url",
		"download.alac_repair_remote_token",
		"download.alac_repair_remote_timeout_seconds":
		return false
	}
	section, _, _ := strings.Cut(key, ".")
	switch section {
	case "catalog", "download", "library_sync", "apple_library":
		return true
	}
	return false
}

// PortableView returns the nested section->key->value map containing only
// portable preference keys from cfg. Empty slices are normalized to [] so the
// exported JSON never emits null for list fields.
func PortableView(cfg Config) (map[string]any, error) {
	normalized := cfg.Clone()
	if normalized.Download.QualityPriority == nil {
		normalized.Download.QualityPriority = []string{}
	}
	if normalized.Download.DisabledTags == nil {
		normalized.Download.DisabledTags = []string{}
	}
	if normalized.Download.MotionCoverFiles == nil {
		normalized.Download.MotionCoverFiles = []string{}
	}
	if normalized.Download.LyricsFiles == nil {
		normalized.Download.LyricsFiles = []string{}
	}
	if normalized.Download.LyricsExtras == nil {
		normalized.Download.LyricsExtras = []string{}
	}
	if normalized.Download.MusicVideoSubtitleFiles == nil {
		normalized.Download.MusicVideoSubtitleFiles = []string{}
	}

	val := reflect.ValueOf(normalized)
	view := map[string]any{}
	for _, field := range allConfigFieldList {
		if !IsPortableKey(field.key) {
			continue
		}
		section, leaf, _ := strings.Cut(field.key, ".")
		raw, err := json.Marshal(val.FieldByIndex(field.index).Interface())
		if err != nil {
			return nil, fmt.Errorf("encode portable key %s: %w", field.key, err)
		}
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, fmt.Errorf("decode portable key %s: %w", field.key, err)
		}
		secMap, ok := view[section].(map[string]any)
		if !ok {
			secMap = map[string]any{}
			view[section] = secMap
		}
		secMap[leaf] = decoded
	}
	return view, nil
}

// MarshalPortableExport formats cfg as a schema-versioned portable JSON
// document with 2-space indentation and unescaped HTML characters.
func MarshalPortableExport(cfg Config) ([]byte, error) {
	view, err := PortableView(cfg)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(PortableExport{
		Schema: PortableSchemaVersion,
		Config: view,
	}); err != nil {
		return nil, fmt.Errorf("marshal portable export: %w", err)
	}
	return buf.Bytes(), nil
}

// ParsePortableExport validates a portable export JSON document strictly.
// It requires {"schema": 1, "config": { ... }}, rejects malformed JSON,
// unknown envelope fields, unsupported schema versions, invalid leaf types,
// and any unknown or non-portable keys.
//
// On success it returns the validated portable config map and the sorted list
// of dotted keys present in the document. When unknown or non-portable keys
// are present, it returns nil, the sorted rejected keys, and a
// *PortableRejectError.
func ParsePortableExport(raw []byte) (map[string]any, []string, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return nil, nil, errors.New("portable config JSON is empty")
	}

	var envelope map[string]json.RawMessage
	if err := decodeStrictJSONObject(trimmed, &envelope); err != nil {
		return nil, nil, fmt.Errorf("invalid portable config JSON: %w", err)
	}

	var unknownTop []string
	for k := range envelope {
		if k != "schema" && k != "config" {
			unknownTop = append(unknownTop, k)
		}
	}
	if len(unknownTop) > 0 {
		slices.Sort(unknownTop)
		return nil, unknownTop, fmt.Errorf("unknown top-level field(s): %s", strings.Join(unknownTop, ", "))
	}

	schemaRaw, hasSchema := envelope["schema"]
	if !hasSchema {
		return nil, nil, errors.New("portable config missing required \"schema\" field")
	}
	schemaNum, err := parseExactInt(schemaRaw)
	if err != nil {
		return nil, nil, fmt.Errorf("portable config \"schema\" must be integer %d", PortableSchemaVersion)
	}
	if schemaNum != PortableSchemaVersion {
		return nil, nil, fmt.Errorf("unsupported portable config schema version %d (want %d)", schemaNum, PortableSchemaVersion)
	}

	configRaw, hasConfig := envelope["config"]
	if !hasConfig {
		return nil, nil, errors.New("portable config missing required \"config\" object")
	}
	var sections map[string]json.RawMessage
	if err := decodeStrictJSONObject(configRaw, &sections); err != nil {
		return nil, nil, errors.New("portable config \"config\" must be a JSON object")
	}

	cfgType := reflect.TypeOf(Config{})
	out := map[string]any{}
	var present []string
	var rejected []string

	for _, section := range slices.Sorted(maps.Keys(sections)) {
		var leaves map[string]json.RawMessage
		if err := decodeStrictJSONObject(sections[section], &leaves); err != nil {
			rejected = append(rejected, section)
			continue
		}
		if len(leaves) == 0 {
			continue
		}
		secOut := map[string]any{}
		for _, leaf := range slices.Sorted(maps.Keys(leaves)) {
			key := section + "." + leaf
			if !IsPortableKey(key) {
				rejected = append(rejected, key)
				continue
			}
			leafRaw := bytes.TrimSpace(leaves[leaf])
			if bytes.Equal(leafRaw, []byte("null")) {
				return nil, nil, fmt.Errorf("portable config key %s must not be null", key)
			}
			field := allConfigFieldMap[key]
			ft := cfgType.FieldByIndex(field.index).Type
			if err := validatePortableLeafJSON(key, ft, leafRaw); err != nil {
				return nil, nil, err
			}
			var decoded any
			if err := json.Unmarshal(leafRaw, &decoded); err != nil {
				return nil, nil, fmt.Errorf("decode portable config key %s: %w", key, err)
			}
			secOut[leaf] = decoded
			present = append(present, key)
		}
		if len(secOut) > 0 {
			out[section] = secOut
		}
	}

	if len(rejected) > 0 {
		slices.Sort(rejected)
		rejected = slices.Compact(rejected)
		return nil, rejected, &PortableRejectError{Keys: rejected}
	}
	slices.Sort(present)
	return out, present, nil
}

// ApplyPortable merges validated portable keys onto base, skipping any key for
// which skip returns true (for example, keys locked by config.yaml, env, or
// CLI flags). It returns the merged Config, the sorted list of keys whose
// values changed, and the sorted list of skipped keys present in portable.
// The caller must validate the returned Config before persisting it.
func ApplyPortable(base Config, portable map[string]any, skip func(key string) bool) (Config, []string, []string, error) {
	merged := base.Clone()
	target := reflect.ValueOf(&merged).Elem()
	skipped := []string{}

	for _, section := range slices.Sorted(maps.Keys(portable)) {
		secMap, ok := portable[section].(map[string]any)
		if !ok {
			return Config{}, nil, nil, &PortableRejectError{Keys: []string{section}}
		}
		for _, leaf := range slices.Sorted(maps.Keys(secMap)) {
			key := section + "." + leaf
			if !IsPortableKey(key) {
				return Config{}, nil, nil, &PortableRejectError{Keys: []string{key}}
			}
			if skip != nil && skip(key) {
				skipped = append(skipped, key)
				continue
			}
			field := allConfigFieldMap[key]
			fv := target.FieldByIndex(field.index)
			raw, err := json.Marshal(secMap[leaf])
			if err != nil {
				return Config{}, nil, nil, fmt.Errorf("encode portable key %s: %w", key, err)
			}
			ptr := reflect.New(fv.Type())
			if err := json.Unmarshal(raw, ptr.Interface()); err != nil {
				return Config{}, nil, nil, fmt.Errorf("decode portable key %s: %w", key, err)
			}
			val := ptr.Elem()
			if val.Kind() == reflect.Slice && val.IsNil() {
				val = reflect.MakeSlice(val.Type(), 0, 0)
			}
			fv.Set(val)
		}
	}

	// Normalize flexible cover size inputs (e.g. "2000" -> "2000x2000") just
	// like PUT /api/v1/config before change detection and validation.
	if norm, ok := NormalizeCoverSize(merged.Download.CoverSize); ok {
		merged.Download.CoverSize = norm
	}
	if merged.Download.EmbedCoverSize != "" {
		if norm, ok := NormalizeCoverSize(merged.Download.EmbedCoverSize); ok {
			merged.Download.EmbedCoverSize = norm
		}
	}

	applied := changedKeys(base, merged, func(key string) bool {
		if !IsPortableKey(key) {
			return false
		}
		return skip == nil || !skip(key)
	})
	if applied == nil {
		applied = []string{}
	}
	slices.Sort(skipped)
	return merged, applied, skipped, nil
}

func decodeStrictJSONObject(raw []byte, dst *map[string]json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if *dst == nil {
		return errors.New("expected JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing content")
	}
	return nil
}

func parseExactInt(raw []byte) (int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, errors.New("empty integer")
	}
	var n int
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&n); err != nil {
		return 0, err
	}
	// Reject floats like 1.0 or non-integer representations by checking the
	// raw token contains only an optional sign and ASCII digits.
	for i, b := range trimmed {
		if i == 0 && b == '-' {
			continue
		}
		if b < '0' || b > '9' {
			return 0, errors.New("not an integer")
		}
	}
	return n, nil
}

func validatePortableLeafJSON(key string, ft reflect.Type, raw []byte) error {
	if ft.Kind() == reflect.Int {
		if _, err := parseExactInt(raw); err != nil {
			return fmt.Errorf("portable config key %s must be an integer", key)
		}
		return nil
	}
	ptr := reflect.New(ft)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(ptr.Interface()); err != nil {
		return fmt.Errorf("portable config key %s has invalid type: %w", key, err)
	}
	return nil
}
