// Package shareext inspects and manages AMDL's bundled macOS Share Extension
// (me.lyjw.amdl.share) via PlugInKit without overriding explicit user choices.
package shareext

import "strings"

const (
	// ExtensionID is the CFBundleIdentifier of AMDL's bundled macOS Share Extension.
	ExtensionID = "me.lyjw.amdl.share"
	// BundleRelPath is the path of the Share Extension inside AMDL.app.
	BundleRelPath = "Contents/PlugIns/AMDLShareExtension.appex"
	// SystemSettingsURL opens macOS System Settings directly on Sharing extensions.
	SystemSettingsURL = "x-apple.systempreferences:com.apple.ExtensionsPreferences?extensionPointIdentifier=com.apple.share-services"
)

// State describes the availability and PlugInKit election state of the bundled
// macOS Share Extension.
type State int

const (
	// StateUnavailable means the current environment does not ship a macOS Share
	// Extension (non-macOS, browser WASM, or a dev build without Contents/PlugIns).
	StateUnavailable State = iota
	// StateUndecided means the bundled extension is present, but PlugInKit has
	// not yet recorded an explicit enable (+) or disable (-) election.
	StateUndecided
	// StateEnabled means the extension is enabled (+) in macOS Share menus.
	StateEnabled
	// StateDisabled means the user or system explicitly disabled (-) it.
	StateDisabled
)

// Status is a snapshot of the macOS Share Extension state.
type Status struct {
	State       State
	ExtensionID string
	BundlePath  string
}

// Available reports whether the current app bundle ships the Share Extension.
func (s Status) Available() bool { return s.State != StateUnavailable }

// Enabled reports whether the Share Extension is currently active in Share menus.
func (s Status) Enabled() bool { return s.State == StateEnabled }

// Check inspects the current app bundle and PlugInKit state.
func Check() Status { return checkPlatform() }

// Enable registers (if needed) and enables the bundled Share Extension.
func Enable() (Status, error) { return setEnabledPlatform(true) }

// Disable disables the bundled Share Extension in PlugInKit.
func Disable() (Status, error) { return setEnabledPlatform(false) }

// parsePluginkitOutput parses the output of `pluginkit -m -i <id>` for targetID.
// PlugInKit prefixes each matching line with a 4-character election column:
// "+" (enabled), "-" (disabled), "=" (superseded), or " " (undecided).
func parsePluginkitOutput(out, targetID string) State {
	if targetID == "" {
		return StateUndecided
	}
	found := false
	state := StateUndecided
	for _, raw := range strings.Split(out, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if !lineMatchesExtensionID(raw, targetID) {
			continue
		}
		found = true
		switch raw[0] {
		case '+':
			return StateEnabled
		case '-':
			state = StateDisabled
		default:
			if state == StateUndecided {
				state = StateUndecided
			}
		}
	}
	if !found {
		return StateUndecided
	}
	return state
}

func lineMatchesExtensionID(line, targetID string) bool {
	trimmed := strings.TrimLeft(line, " +-=!\t")
	if !strings.HasPrefix(trimmed, targetID) {
		return false
	}
	rest := trimmed[len(targetID):]
	return rest == "" || rest[0] == '(' || rest[0] == ' ' || rest[0] == '\t'
}
