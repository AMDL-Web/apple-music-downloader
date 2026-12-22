package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// envMetaVars are AMDL_* variables handled outside Config keys: file paths
// and WASM console options (read by amdl serve) and the client server URL
// (read by amdl CLI commands).
var envMetaVars = []string{
	"AMDL_CONFIG",
	"AMDL_HOOKS_CONFIG",
	"AMDL_URL",
	"AMDL_WASM_DIR",
	"AMDL_WASM_BASE_URL",
	"AMDL_CREDENTIALS_KEY",
	"AMDL_CREDENTIALS_KEY_FILE",
	"AMDL_CREDENTIAL_STORAGE",
}

// EnvOverride is one recognized AMDL_<SECTION>_<KEY> environment variable
// that overrides a configuration key at startup.
type EnvOverride struct {
	Key   string
	Var   string
	Value json.RawMessage
}

// EnvVarName returns the environment variable name for a dotted Config key
// (for example "server.listen" -> "AMDL_SERVER_LISTEN").
func EnvVarName(key string) string {
	return "AMDL_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

// EnvKeyMap returns a map from AMDL_<SECTION>_<KEY> to its dotted Config key
// for every leaf field of Config.
func EnvKeyMap() map[string]string {
	fields := configFields()
	out := make(map[string]string, len(fields))
	for _, f := range fields {
		out[EnvVarName(f.key)] = f.key
	}
	return out
}

// LoadEnv parses every recognized AMDL_<SECTION>_<KEY> environment variable
// in environ into typed JSON values ready to overlay onto Config. Invalid
// values fail with an error naming the variable (without echoing secret
// values). Returned overrides are sorted by dotted Config key. On Windows,
// environment variable names are matched case-insensitively.
func LoadEnv(environ []string) (map[string]json.RawMessage, []EnvOverride, error) {
	return loadEnv(environ, runtime.GOOS == "windows")
}

func loadEnv(environ []string, caseInsensitive bool) (map[string]json.RawMessage, []EnvOverride, error) {
	keyMap := EnvKeyMap()
	fieldByKey := make(map[string]configField, len(keyMap))
	for _, f := range configFields() {
		fieldByKey[f.key] = f
	}

	// Keep the last value when an environment slice repeats a variable name.
	rawByKey := map[string]struct {
		envName string
		val     string
	}{}
	for _, kv := range environ {
		name, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		lookup := name
		if caseInsensitive {
			lookup = strings.ToUpper(name)
		}
		key, known := keyMap[lookup]
		if !known {
			continue
		}
		rawByKey[key] = struct {
			envName string
			val     string
		}{envName: name, val: val}
	}

	if len(rawByKey) == 0 {
		return nil, nil, nil
	}

	entries := make(map[string]json.RawMessage, len(rawByKey))
	overrides := make([]EnvOverride, 0, len(rawByKey))
	for _, f := range configFields() {
		raw, ok := rawByKey[f.key]
		if !ok {
			continue
		}
		encoded, err := encodeEnvValue(f, raw.envName, raw.val)
		if err != nil {
			return nil, nil, err
		}
		entries[f.key] = encoded
		overrides = append(overrides, EnvOverride{
			Key:   f.key,
			Var:   raw.envName,
			Value: encoded,
		})
	}
	return entries, overrides, nil
}

func encodeEnvValue(field configField, envName, raw string) (json.RawMessage, error) {
	ft := reflect.TypeOf(Config{}).FieldByIndex(field.index).Type
	switch ft.Kind() {
	case reflect.String:
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", envName, err)
		}
		return b, nil
	case reflect.Bool:
		v, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("%s must be a boolean (true or false)", envName)
		}
		b, _ := json.Marshal(v)
		return b, nil
	case reflect.Int:
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("%s must be an integer", envName)
		}
		b, _ := json.Marshal(v)
		return b, nil
	case reflect.Slice:
		if ft.Elem().Kind() != reflect.String {
			return nil, fmt.Errorf("%s has unsupported slice element type %s", envName, ft.Elem().Kind())
		}
		list, err := parseEnvStringSlice(envName, raw)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(list)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", envName, err)
		}
		return b, nil
	default:
		return nil, fmt.Errorf("%s has unsupported config type %s", envName, ft.Kind())
	}
}

func parseEnvStringSlice(envName, raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []string
		if err := yaml.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil, fmt.Errorf("%s must be a comma-separated list or YAML sequence: %w", envName, err)
		}
		if list == nil {
			list = []string{}
		}
		return list, nil
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out, nil
}

// UnreadEnv returns the AMDL_* variables set in environ that are neither
// recognized config overrides nor meta variables (AMDL_CONFIG,
// AMDL_HOOKS_CONFIG, AMDL_URL), sorted. main logs a warning for each so typos
// or removed 1.x variables (such as AMDL_RUNTIME_CONFIG or AMDL_LISTEN) are
// noticed at startup.
func UnreadEnv(environ []string) []string {
	return unreadEnv(environ, runtime.GOOS == "windows")
}

func unreadEnv(environ []string, caseInsensitive bool) []string {
	known := EnvKeyMap()
	var unread []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		lookup := name
		if caseInsensitive {
			lookup = strings.ToUpper(name)
		}
		if !strings.HasPrefix(lookup, "AMDL_") || slices.Contains(envMetaVars, lookup) {
			continue
		}
		if _, ok := known[lookup]; ok {
			continue
		}
		unread = append(unread, name)
	}
	slices.Sort(unread)
	return slices.Compact(unread)
}
