package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// generatedFileHeaders are the comment prefixes written by pre-SQLite AMDL
// releases when creating or rewriting config.yaml:
//   - config.example.yaml copied verbatim by EnsureFile
//   - managedFileHeader written by PUT /api/v1/config
//   - configHeader written by internal/local (desktop / embedded backend)
var generatedFileHeaders = []string{
	"# Configuration example.",
	"# Managed by the amdl backend:",
	"# Written by the AMDL clients",
}

// LegacyLocalConfigHeader is the comment header written when an upgrade helper
// rewrites a legacy client-generated server/config.yaml prior to SQLite
// migration. It starts with a generatedFileHeaders prefix so bootstrapState
// still recognizes, imports, and archives the file into amdl.db on next start.
const LegacyLocalConfigHeader = `# Written by the AMDL clients (the desktop app, amdl --server embedded).
# Runtime settings are migrated into amdl.db on the next start.
`

// bootstrapFileHeader tops a minimal bootstrap-only config.yaml written after
// migrating a legacy file or seeding non-default bootstrap keys via --init.
const bootstrapFileHeader = `# Bootstrap configuration for amdl (server.listen / database.path).
# Runtime settings and webhooks are stored in amdl.db and managed through
# Settings or the HTTP API. Any additional keys added to this file act as
# read-only overrides over amdl.db (precedence: CLI > env > config.yaml > amdl.db > defaults).
`

// IsGeneratedFile reports whether raw starts with one of the headers written by
// earlier AMDL versions when auto-generating or rewriting config.yaml.
func IsGeneratedFile(raw []byte) bool {
	trimmed := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	for _, prefix := range generatedFileHeaders {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// LoadPartial reads a config.yaml without running cross-field validation
// against built-in defaults (so partial override files like
// simulate.min_speed_kbps can be validated after merging with amdl.db and env),
// returning the decoded values, the set of dotted keys explicitly present in
// the YAML document (after dropping retired keys and expanding aliases/merges),
// and the raw bytes.
func LoadPartial(path string) (Config, map[string]bool, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Default(), nil, nil, err
	}
	parsed, err := ParsePartial(path, raw, false)
	return parsed.Config, parsed.Explicit, raw, err
}

// LoadPartialGenerated accepts unknown keys in a legacy generated config.
func LoadPartialGenerated(path string) (Config, map[string]bool, []string, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Default(), nil, nil, nil, err
	}
	parsed, err := ParsePartial(path, raw, true)
	return parsed.Config, parsed.Explicit, parsed.Dropped, raw, err
}

// Partial contains the settings and diagnostics of one configuration snapshot.
type Partial struct {
	Config   Config
	Explicit map[string]bool
	Retired  []RetiredKey
	Dropped  []string
}

// ParsePartial decodes a file already read by the caller. Only client-generated
// files in local mode may discard settings unknown to the current version.
func ParsePartial(path string, raw []byte, allowUnknown bool) (Partial, error) {
	p := Partial{Config: Default()}
	cleaned, removed := dropRetiredKeys(raw)
	if !allowUnknown {
		p.Retired = retiredReplacements(removed)
	} else {
		unknown := unknownKeys(cleaned)
		p.Dropped = unknown
		if len(unknown) > 0 {
			var doc map[string]any
			if err := yaml.Unmarshal(cleaned, &doc); err != nil {
				return p, fmt.Errorf("decode %s: %w", path, err)
			}
			for _, key := range unknown {
				section, leaf, ok := strings.Cut(key, ".")
				if !ok {
					delete(doc, section)
				} else if m, isMap := doc[section].(map[string]any); isMap {
					delete(m, leaf)
				}
			}
			var err error
			if cleaned, err = yaml.Marshal(doc); err != nil {
				return p, err
			}
		}
	}
	cfg, err := decodeCleaned(path, cleaned)
	if err != nil {
		return p, err
	}
	p.Config, p.Explicit = cfg, explicitKeys(cleaned)
	return p, nil
}

// explicitKeys returns every known dotted key explicitly present in raw.
func explicitKeys(raw []byte) map[string]bool {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) != 1 {
		return nil
	}
	sections, ok := flattenMapping(doc.Content[0], 0)
	if !ok {
		return nil
	}
	known := knownKeys()
	out := map[string]bool{}
	for i := 0; i+1 < len(sections); i += 2 {
		if sections[i].Kind != yaml.ScalarNode {
			continue
		}
		section := sections[i].Value
		leaves, isMap := flattenMapping(sections[i+1], 0)
		if !isMap {
			continue
		}
		for j := 0; j+1 < len(leaves); j += 2 {
			if leaves[j].Kind != yaml.ScalarNode {
				continue
			}
			key := section + "." + leaves[j].Value
			if known[key] {
				out[key] = true
			}
		}
	}
	return out
}

// WriteBootstrapFile writes a minimal config.yaml holding only the non-empty
// bootstrap keys (server.listen and/or database.path).
func WriteBootstrapFile(path, listen, dbPath string) error {
	doc := map[string]any{}
	if listen != "" {
		doc["server"] = map[string]any{"listen": listen}
	}
	if dbPath != "" {
		doc["database"] = map[string]any{"path": dbPath}
	}
	if len(doc) == 0 {
		return nil
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return WriteFileAtomic(path, append([]byte(bootstrapFileHeader), out...), 0o600)
}

// BackupMigration preserves the original snapshot across retries. Recheck
// only when about to archive or rewrite the source after database work.
func BackupMigration(path string, raw []byte) error {
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, raw) {
		return fmt.Errorf("%s changed during migration; leaving it in place", path)
	}
	dst := path + ".migrated"
	exists, err := fileExists(dst)
	if err != nil || exists {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return WriteFileAtomic(dst, raw, 0o600)
}

// LoopbackListen reports whether addr targets a loopback interface.
func LoopbackListen(addr string) bool {
	return loopbackListen(addr)
}

// IsBootstrapKey reports whether key is a process-bootstrap key (server.listen,
// database.path) that is not stored in SQLite runtime_config.
func IsBootstrapKey(key string) bool {
	return !isEditable(key)
}

// EditableEntries encodes every editable (runtime + restart) field of cfg into
// a map of dotted key -> JSON value.
func EditableEntries(cfg Config) (map[string]json.RawMessage, error) {
	return editableEntriesWhere(cfg, isEditable)
}

// ChangedEditableEntries encodes only the editable keys whose values differ
// between base and updated and are accepted by allow (for example, unlocked keys).
func ChangedEditableEntries(base, updated Config, allow func(key string) bool) (map[string]json.RawMessage, error) {
	baseVal, updVal := reflect.ValueOf(base), reflect.ValueOf(updated)
	out := map[string]json.RawMessage{}
	for _, field := range configFields() {
		if !isEditable(field.key) || (allow != nil && !allow(field.key)) {
			continue
		}
		bv := baseVal.FieldByIndex(field.index).Interface()
		uv := updVal.FieldByIndex(field.index).Interface()
		if reflect.DeepEqual(bv, uv) {
			continue
		}
		raw, err := json.Marshal(uv)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", field.key, err)
		}
		out[field.key] = raw
	}
	return out, nil
}

func editableEntriesWhere(cfg Config, keep func(key string) bool) (map[string]json.RawMessage, error) {
	val := reflect.ValueOf(cfg)
	out := map[string]json.RawMessage{}
	for _, field := range configFields() {
		if !keep(field.key) {
			continue
		}
		raw, err := json.Marshal(val.FieldByIndex(field.index).Interface())
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", field.key, err)
		}
		out[field.key] = raw
	}
	return out, nil
}

// EncodeSeedValue encodes a single --init seed (key=value) into its typed JSON
// representation for runtime_config storage or override application.
func EncodeSeedValue(seed Seed) (json.RawMessage, error) {
	field, err := seedField(seed.Key)
	if err != nil {
		return nil, err
	}
	ft := reflect.TypeOf(Config{}).FieldByIndex(field.index).Type
	switch ft.Kind() {
	case reflect.String:
		return json.Marshal(normalizeSeedValue(seed.Key, seed.Value))
	case reflect.Bool:
		v, err := strconv.ParseBool(strings.TrimSpace(seed.Value))
		if err != nil {
			return nil, fmt.Errorf("--init %s: must be true or false", seed.Key)
		}
		return json.Marshal(v)
	case reflect.Int:
		v, err := strconv.Atoi(strings.TrimSpace(seed.Value))
		if err != nil {
			return nil, fmt.Errorf("--init %s: must be an integer", seed.Key)
		}
		return json.Marshal(v)
	default:
		return nil, fmt.Errorf("--init %s: unsupported type %s", seed.Key, ft.Kind())
	}
}

// ApplyDBEntries overlays persisted runtime_config rows from SQLite onto base.
// Unknown, retired, or non-editable keys stored by an older or newer version
// are ignored (and returned sorted in ignored so startup can log a warning)
// rather than preventing startup. Oversized numeric limits are clamped.
func ApplyDBEntries(base Config, entries map[string]json.RawMessage) (Config, []string, error) {
	base = base.Clone()
	fields := map[string]configField{}
	for _, f := range configFields() {
		fields[f.key] = f
	}
	target := reflect.ValueOf(&base).Elem()
	var ignored []string
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		field, ok := fields[key]
		if !ok || !isEditable(key) {
			ignored = append(ignored, key)
			continue
		}
		fv := target.FieldByIndex(field.index)
		ptr := reflect.New(fv.Type())
		dec := json.NewDecoder(bytes.NewReader(entries[key]))
		if err := dec.Decode(ptr.Interface()); err != nil {
			return Config{}, nil, fmt.Errorf("decode runtime_config key %s: %w", key, err)
		}
		val := ptr.Elem()
		if val.Kind() == reflect.Slice && val.IsNil() {
			val = reflect.MakeSlice(val.Type(), 0, 0)
		}
		fv.Set(val)
	}
	clampCatalogLimits(&base.Catalog)
	clampDownloadLimits(&base.Download)
	base.Download.QualityPriority = normalizeLegacyQualityPriority(base.Download.QualityPriority)
	normalizeCoverSizes(&base.Download)
	normalizeMusicVideoOptions(&base.Download)
	return base, ignored, nil
}

// ApplyOverrideEntries overlays env or CLI JSON entries (including bootstrap
// keys) onto base. Unknown keys return an error.
func ApplyOverrideEntries(base Config, entries map[string]json.RawMessage) (Config, error) {
	base = base.Clone()
	if len(entries) == 0 {
		return base, nil
	}
	fields := map[string]configField{}
	for _, f := range configFields() {
		fields[f.key] = f
	}
	target := reflect.ValueOf(&base).Elem()
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		field, ok := fields[key]
		if !ok {
			return Config{}, fmt.Errorf("unknown override key %s", key)
		}
		fv := target.FieldByIndex(field.index)
		ptr := reflect.New(fv.Type())
		if err := json.Unmarshal(entries[key], ptr.Interface()); err != nil {
			return Config{}, fmt.Errorf("decode override key %s: %w", key, err)
		}
		val := ptr.Elem()
		if val.Kind() == reflect.Slice && val.IsNil() {
			val = reflect.MakeSlice(val.Type(), 0, 0)
		}
		fv.Set(val)
	}
	base.Download.QualityPriority = normalizeLegacyQualityPriority(base.Download.QualityPriority)
	normalizeCoverSizes(&base.Download)
	normalizeMusicVideoOptions(&base.Download)
	return base, nil
}

// ClampLimits clamps bounded catalog and download limits on cfg in place and
// normalizes retired codec aliases (such as "aac-lc" -> "aac") and cover sizes.
func ClampLimits(cfg *Config) {
	clampCatalogLimits(&cfg.Catalog)
	clampDownloadLimits(&cfg.Download)
	cfg.Download.QualityPriority = normalizeLegacyQualityPriority(cfg.Download.QualityPriority)
	normalizeCoverSizes(&cfg.Download)
	normalizeMusicVideoOptions(&cfg.Download)
}

// CopyKeys copies only the keys accepted by keep from source into target.
func CopyKeys(target *Config, source Config, keep func(key string) bool) {
	copyFields(target, source, keep)
}

// ChangedKeys returns the dotted keys accepted by keep whose values differ
// between a and b, in Config order.
func ChangedKeys(a, b Config, keep func(key string) bool) []string {
	return changedKeys(a, b, keep)
}
