//go:build !js

package shell

type browserNotifyState struct{}

// BrowserNotificationPermission reports NotifyPermGranted on native desktops,
// where OS notification capabilities are handled by MyGo.
func BrowserNotificationPermission() NotifyPermission {
	return NotifyPermGranted
}

// RequestBrowserNotificationPermission is a no-op on native desktops.
func RequestBrowserNotificationPermission(done func(NotifyPermission)) {
	if done != nil {
		done(NotifyPermGranted)
	}
}

func (s *Shell) installBrowserNotifications() {}

func (s *Shell) closeBrowserNotifications() {
	s.browser = browserNotifyState{}
}
