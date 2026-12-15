package shell

import "strings"

// NotifyPermission describes the host environment's notification capability
// and authorization state (used on js/wasm for HTML5 Notification permission).
type NotifyPermission int

const (
	// NotifyPermGranted means notifications can be delivered immediately.
	NotifyPermGranted NotifyPermission = iota
	// NotifyPermPrompt means browser notifications are supported but have not
	// been authorized yet (Notification.permission == "default").
	NotifyPermPrompt
	// NotifyPermDenied means the browser blocked notifications for this origin.
	NotifyPermDenied
	// NotifyPermInsecure means the page is not in a secure context (plain HTTP
	// on a non-localhost origin), where browsers disable notifications.
	NotifyPermInsecure
	// NotifyPermUnsupported means the browser does not expose the Notification API
	// or rejects page-constructed notifications (e.g., Chrome on Android without
	// a service worker).
	NotifyPermUnsupported
)

// Available reports whether the user can toggle notifications in this state.
func (p NotifyPermission) Available() bool {
	return p == NotifyPermGranted || p == NotifyPermPrompt
}

// isAndroidChromiumUA reports whether a browser User-Agent belongs to a
// Chromium-based browser on Android, which exposes window.Notification and
// grants permission but throws TypeError ("Illegal constructor") on direct
// `new Notification(...)` calls without a ServiceWorkerRegistration.
func isAndroidChromiumUA(ua string) bool {
	return strings.Contains(ua, "Android") && strings.Contains(ua, "Chrome/")
}

func parseBrowserNotifyState(isSecure, hasAPI, directBlocked bool, rawPerm string) NotifyPermission {
	if !isSecure {
		return NotifyPermInsecure
	}
	if !hasAPI || directBlocked {
		return NotifyPermUnsupported
	}
	switch rawPerm {
	case "granted":
		return NotifyPermGranted
	case "denied":
		return NotifyPermDenied
	default:
		return NotifyPermPrompt
	}
}
