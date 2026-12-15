//go:build js

package shell

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"syscall/js"

	"github.com/egoist/mygo"
)

// browserDirectNotifRejected flips to true if a browser accepts permission
// queries but throws on `new Notification(...)` at delivery time, so Settings
// degrades cleanly to NotifyPermUnsupported instead of staying falsely on.
var browserDirectNotifRejected atomic.Bool

type browserNotifEntry struct {
	notif   js.Value
	onClick js.Func
	onClose js.Func
	onError js.Func
	done    bool
}

type browserNotifyState struct {
	mu       sync.Mutex
	active   map[string]*browserNotifEntry
	lastPerm NotifyPermission
	permFn   js.Func
	hasWatch bool
}

// BrowserNotificationPermission inspects window.isSecureContext and the HTML5
// Notification API to classify browser notification support and permission.
func BrowserNotificationPermission() (perm NotifyPermission) {
	defer func() {
		if recover() != nil {
			perm = NotifyPermUnsupported
		}
	}()
	global := js.Global()
	isSecure := true
	if sec := global.Get("isSecureContext"); sec.Type() == js.TypeBoolean {
		isSecure = sec.Bool()
	}
	ctor := global.Get("Notification")
	hasAPI := !ctor.IsUndefined() && !ctor.IsNull() && ctor.Type() == js.TypeFunction
	rawPerm := ""
	if hasAPI {
		if p := ctor.Get("permission"); p.Type() == js.TypeString {
			rawPerm = p.String()
		}
	}
	directBlocked := browserDirectNotifRejected.Load()
	if !directBlocked {
		if nav := global.Get("navigator"); !nav.IsUndefined() && !nav.IsNull() {
			if ua := nav.Get("userAgent"); ua.Type() == js.TypeString && isAndroidChromiumUA(ua.String()) {
				directBlocked = true
			}
		}
	}
	return parseBrowserNotifyState(isSecure, hasAPI, directBlocked, rawPerm)
}

// RequestBrowserNotificationPermission invokes Notification.requestPermission
// synchronously on the caller's stack (preserving transient browser user
// activation) and invokes done once the user responds or the browser rejects.
func RequestBrowserNotificationPermission(done func(NotifyPermission)) {
	cur := BrowserNotificationPermission()
	if cur != NotifyPermPrompt {
		if done != nil {
			done(cur)
		}
		return
	}

	var (
		once       sync.Once
		funcsMu    sync.Mutex
		funcs      []js.Func
		addRelease = func(fn js.Func) {
			funcsMu.Lock()
			funcs = append(funcs, fn)
			funcsMu.Unlock()
		}
	)
	finish := func(raw string) {
		once.Do(func() {
			go func() {
				funcsMu.Lock()
				toRelease := funcs
				funcs = nil
				funcsMu.Unlock()
				for _, fn := range toRelease {
					fn.Release()
				}
			}()
			perm := BrowserNotificationPermission()
			if raw != "" && perm == NotifyPermPrompt {
				perm = parseBrowserNotifyState(true, true, false, raw)
			}
			if done != nil {
				done(perm)
			}
		})
	}

	defer func() {
		if recover() != nil {
			finish("")
		}
	}()

	ctor := js.Global().Get("Notification")
	if ctor.IsUndefined() || ctor.IsNull() || ctor.Type() != js.TypeFunction {
		finish("")
		return
	}

	// Prefer the modern zero-argument Promise form so we never release a
	// passed callback while the browser may still invoke it after the Promise
	// settles. Fall back to the legacy callback signature only when no Promise
	// is returned (Safari < 15).
	var res js.Value
	var callErr bool
	func() {
		defer func() {
			if recover() != nil {
				callErr = true
			}
		}()
		res = ctor.Call("requestPermission")
	}()
	if !callErr && !res.IsUndefined() && !res.IsNull() {
		if then := res.Get("then"); then.Type() == js.TypeFunction {
			onFulfilled := js.FuncOf(func(_ js.Value, args []js.Value) any {
				raw := ""
				if len(args) > 0 && args[0].Type() == js.TypeString {
					raw = args[0].String()
				}
				finish(raw)
				return nil
			})
			onRejected := js.FuncOf(func(_ js.Value, _ []js.Value) any {
				finish("")
				return nil
			})
			addRelease(onFulfilled)
			addRelease(onRejected)
			res.Call("then", onFulfilled, onRejected)
			return
		}
	}

	legacyCB := js.FuncOf(func(_ js.Value, args []js.Value) any {
		raw := ""
		if len(args) > 0 && args[0].Type() == js.TypeString {
			raw = args[0].String()
		}
		finish(raw)
		return nil
	})
	addRelease(legacyCB)
	ctor.Call("requestPermission", legacyCB)
}

func (s *Shell) installBrowserNotifications() {
	s.notificationsSupported = func() bool {
		return BrowserNotificationPermission() == NotifyPermGranted
	}
	s.deliverNotification = s.deliverBrowserNotification
	s.closeNotification = s.closeBrowserNotification
	s.clearNotifications = s.clearBrowserNotifications

	s.browser.mu.Lock()
	s.browser.lastPerm = BrowserNotificationPermission()
	if s.opts.OnPermissionChange != nil && !s.browser.hasWatch {
		s.browser.hasWatch = true
		fn := js.FuncOf(func(_ js.Value, _ []js.Value) any {
			s.checkBrowserPermissionChange()
			return nil
		})
		s.browser.permFn = fn
		s.browser.mu.Unlock()

		func() {
			defer func() { _ = recover() }()
			js.Global().Call("addEventListener", "focus", fn)
			if doc := js.Global().Get("document"); !doc.IsUndefined() && !doc.IsNull() {
				doc.Call("addEventListener", "visibilitychange", fn)
			}
		}()
		return
	}
	s.browser.mu.Unlock()
}

func (s *Shell) checkBrowserPermissionChange() {
	perm := BrowserNotificationPermission()
	s.browser.mu.Lock()
	if !s.browser.hasWatch || perm == s.browser.lastPerm {
		s.browser.mu.Unlock()
		return
	}
	s.browser.lastPerm = perm
	cb := s.opts.OnPermissionChange
	s.browser.mu.Unlock()
	if cb != nil {
		go mygo.RunOnMain(func() { cb(perm) })
	}
}

func (s *Shell) closeBrowserNotifications() {
	s.clearBrowserNotifications()
	s.browser.mu.Lock()
	if !s.browser.hasWatch {
		s.browser.mu.Unlock()
		return
	}
	s.browser.hasWatch = false
	fn := s.browser.permFn
	s.browser.mu.Unlock()

	func() {
		defer func() { _ = recover() }()
		js.Global().Call("removeEventListener", "focus", fn)
		if doc := js.Global().Get("document"); !doc.IsUndefined() && !doc.IsNull() {
			doc.Call("removeEventListener", "visibilitychange", fn)
		}
	}()
	go fn.Release()
}

func (s *Shell) deliverBrowserNotification(ctx context.Context, req notifyRequest) (err error) {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if BrowserNotificationPermission() != NotifyPermGranted {
		return mygo.ErrNotificationsDenied
	}

	defer func() {
		if r := recover(); r != nil {
			err = errors.New("browser notification failed")
		}
	}()

	ctor := js.Global().Get("Notification")
	if ctor.IsUndefined() || ctor.IsNull() || ctor.Type() != js.TypeFunction {
		return errors.ErrUnsupported
	}

	s.closeBrowserNotification(req.opts.ID)

	opts := js.Global().Get("Object").New()
	if req.opts.Body != "" {
		opts.Set("body", req.opts.Body)
	}
	if req.opts.ID != "" {
		opts.Set("tag", req.opts.ID)
	}
	if icon := browserNotificationIconURL(); icon != "" {
		opts.Set("icon", icon)
	}

	var notif js.Value
	var ctorFailed bool
	func() {
		defer func() {
			if recover() != nil {
				ctorFailed = true
			}
		}()
		notif = ctor.New(req.opts.Title, opts)
	}()
	if ctorFailed {
		// Browsers such as Chrome on Android reject direct `new Notification`
		// calls without a ServiceWorkerRegistration. Degrade to unsupported
		// and notify the UI instead of leaving the toggle falsely enabled.
		browserDirectNotifRejected.Store(true)
		s.checkBrowserPermissionChange()
		return errors.ErrUnsupported
	}
	entry := &browserNotifEntry{notif: notif}
	notifID := req.opts.ID

	entry.onClick = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		defer func() { _ = recover() }()
		js.Global().Call("focus")
		notif.Call("close")
		go mygo.RunOnMain(func() { s.handleNotificationClick(notifID) })
		return nil
	})
	cleanup := func() { s.releaseBrowserEntry(notifID, entry) }
	entry.onClose = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		cleanup()
		return nil
	})
	entry.onError = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		cleanup()
		return nil
	})

	notif.Set("onclick", entry.onClick)
	notif.Set("onclose", entry.onClose)
	notif.Set("onerror", entry.onError)

	s.browser.mu.Lock()
	if s.browser.active == nil {
		s.browser.active = make(map[string]*browserNotifEntry)
	}
	s.browser.active[notifID] = entry
	s.browser.mu.Unlock()
	return nil
}

func (s *Shell) releaseBrowserEntry(id string, entry *browserNotifEntry) {
	s.browser.mu.Lock()
	if entry.done {
		s.browser.mu.Unlock()
		return
	}
	entry.done = true
	if s.browser.active[id] == entry {
		delete(s.browser.active, id)
	}
	s.browser.mu.Unlock()

	go func() {
		entry.onClick.Release()
		entry.onClose.Release()
		entry.onError.Release()
	}()
}

func (s *Shell) closeBrowserNotification(id string) {
	s.browser.mu.Lock()
	entry := s.browser.active[id]
	if entry != nil {
		delete(s.browser.active, id)
	}
	s.browser.mu.Unlock()
	if entry == nil {
		return
	}
	func() {
		defer func() { _ = recover() }()
		entry.notif.Call("close")
	}()
	s.releaseBrowserEntry(id, entry)
}

func (s *Shell) clearBrowserNotifications() {
	s.browser.mu.Lock()
	entries := make([]*browserNotifEntry, 0, len(s.browser.active))
	for id, e := range s.browser.active {
		entries = append(entries, e)
		delete(s.browser.active, id)
	}
	s.browser.mu.Unlock()
	for _, entry := range entries {
		func() {
			defer func() { _ = recover() }()
			entry.notif.Call("close")
		}()
		s.releaseBrowserEntry("", entry)
	}
}

func browserNotificationIconURL() (href string) {
	defer func() {
		if recover() != nil {
			href = ""
		}
	}()
	doc := js.Global().Get("document")
	if doc.IsUndefined() || doc.IsNull() {
		return ""
	}
	link := doc.Call("querySelector", `link[rel~="icon"]`)
	if link.IsUndefined() || link.IsNull() {
		return ""
	}
	v := link.Get("href")
	if v.Type() == js.TypeString {
		return v.String()
	}
	return ""
}
