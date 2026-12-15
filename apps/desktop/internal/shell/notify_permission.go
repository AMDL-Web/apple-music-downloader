package shell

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
	// NotifyPermUnsupported means the browser does not expose the Notification API.
	NotifyPermUnsupported
)

// Available reports whether the user can toggle notifications in this state.
func (p NotifyPermission) Available() bool {
	return p == NotifyPermGranted || p == NotifyPermPrompt
}

func parseBrowserNotifyState(isSecure, hasAPI bool, rawPerm string) NotifyPermission {
	if !isSecure {
		return NotifyPermInsecure
	}
	if !hasAPI {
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
