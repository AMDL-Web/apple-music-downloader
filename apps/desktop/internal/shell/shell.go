// Package shell connects the desktop app to the system around its windows:
// the tray icon with the download count, notifications when downloads end,
// the Dock badge, and keeping the computer awake while downloads run.
package shell

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

const (
	// windowsDownloadNotificationID reuses one notification slot on Windows.
	// In egoist/mygo v1.0.0-beta.11, Windows notifications are Shell_NotifyIconW
	// balloons: once an unclicked toast parks in Notification Center without
	// NIN_BALLOONTIMEOUT, the permanent tray's slot stays occupied and every new
	// distinct ID spawns a 6-minute temporary NIM_ADD tray icon. Reusing one ID
	// forces mygo to release and reuse the permanent tray icon in place.
	windowsDownloadNotificationID = "amdl/download"

	maxPendingNotifications = 32
	maxTrackedClickJobs     = 512
)

type notifyRequest struct {
	opts  mygo.NotificationOptions
	jobID string
}

// Options configure a Shell.
type Options struct {
	// Open shows the main window.
	Open func()
	// OpenJob shows the main window with a job's detail.
	OpenJob func(id string)
	// Panel opens the tray icon's panel, or closes it when it is open.
	Panel func()
	// Notify reports whether the settings allow notifications.
	Notify func() bool
	// KeepAwake reports whether the settings ask to keep the computer awake
	// while downloads run.
	KeepAwake func() bool
	Log       *slog.Logger
}

// Shell owns the tray icon and the other system surfaces. Use it on the UI
// thread.
type Shell struct {
	opts  Options
	tray  *mygo.Tray
	menu  *mygo.Menu
	awake func()

	goos                   string
	notificationsSupported func() bool
	deliverNotification    func(ctx context.Context, req notifyRequest) error
	closeNotification      func(id string)
	clearNotifications     func()
	destroyTray            func()
	offClick               func()

	notifyMu       sync.Mutex
	notifyCtx      context.Context
	notifyCancel   context.CancelFunc
	inFlightCancel context.CancelFunc
	notifyWake     chan struct{}
	notifyPending  []notifyRequest
	notifyStarted  bool
	notifyClosed   bool
	notifyActive   bool
	notifyDone     chan struct{}
	clickJobs      map[string]string
	clickOrder     []string

	shownTitle  string
	shownTip    string
	shownLocale string
	shownBadge  int
}

// New makes the tray icon. Without a tray (a Linux desktop missing
// libayatana-appindicator3), the rest still works.
func New(opts Options) *Shell {
	s := newShell(opts, runtime.GOOS)
	s.notificationsSupported = mygo.NotificationsSupported
	s.deliverNotification = func(ctx context.Context, req notifyRequest) error {
		return mygo.NewNotification(req.opts).ShowContext(ctx)
	}
	s.closeNotification = func(id string) {
		mygo.NewNotification(mygo.NotificationOptions{ID: id}).Close()
	}
	s.clearNotifications = mygo.ClearNotifications
	s.offClick = mygo.App.OnNotificationClick(s.handleNotificationClick)

	s.menu = s.buildMenu()
	icon, template := trayIconForOS(s.goos)
	topts := mygo.TrayOptions{
		ID:             "amdl",
		Icon:           icon,
		IconIsTemplate: template,
		ToolTip:        "AMDL",
	}
	if s.goos == "linux" {
		// AppIndicator shows only menus and reports no clicks.
		topts.Menu = s.menu
	}
	tray, err := mygo.NewTray(topts)
	if err != nil {
		s.opts.Log.Warn("no tray icon", "error", err)
		return s
	}
	s.tray = tray
	s.destroyTray = tray.Destroy
	if s.goos != "linux" {
		// A tray with a menu sends clicks to the menu, so the menu is set
		// only for the right click's popup and the left click opens the
		// panel.
		tray.OnClick(opts.Panel)
		tray.OnRightClick(func() {
			tray.SetMenu(s.menu)
			defer tray.SetMenu(nil)
			tray.PopUpMenu()
		})
	}
	return s
}

func newShell(opts Options, goos string) *Shell {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Shell{
		opts:       opts,
		goos:       goos,
		shownBadge: -1,
		clickJobs:  map[string]string{},
	}
}

func (s *Shell) buildMenu() *mygo.Menu {
	items := []*mygo.MenuItem{{Label: locales.ActionOpenAMDL(), Click: func(*mygo.MenuItem, *mygo.Window) { s.opts.Open() }}}
	if runtime.GOOS == "linux" {
		items = append(items, &mygo.MenuItem{Label: locales.TrayDownloads(), Click: func(*mygo.MenuItem, *mygo.Window) { s.opts.Panel() }})
	}
	return mygo.NewMenu(append(items, mygo.Separator(), &mygo.MenuItem{Role: mygo.RoleQuit}))
}

// RebuildMenu refreshes the tray's menu labels for the current UI language.
func (s *Shell) RebuildMenu() {
	s.menu = s.buildMenu()
	if s.tray != nil && runtime.GOOS == "linux" {
		s.tray.SetMenu(s.menu)
	}
}

// Tray is the tray icon, or nil without one.
func (s *Shell) Tray() *mygo.Tray { return s.tray }

// Sync shows sum on the tray, the badge and the power state. Call it after
// the store changes; it touches the system only when something it shows
// changed.
func (s *Shell) Sync(sum store.Summary) {
	s.syncAwake(sum.Running > 0 && s.opts.KeepAwake())
	if badge := sum.Running; badge != s.shownBadge {
		s.shownBadge = badge
		mygo.App.SetBadgeCount(badge)
	}
	if s.tray == nil {
		return
	}
	// The title follows the album the "downloading now" card shows; the tooltip
	// sums up every running job.
	title := ""
	if sum.Now != nil {
		title = fmt.Sprintf("%d%%", sum.Now.Percent())
	}
	tip := toolTip(sum)
	loc := locales.Current()
	if title != s.shownTitle || tip != s.shownTip || loc != s.shownLocale {
		s.shownTitle, s.shownTip, s.shownLocale = title, tip, loc
		// The menu bar keeps digits the same width, so the item only grows
		// when the number gains a digit.
		s.tray.SetTitle(title)
		s.tray.SetToolTip(tip)
	}
}

func toolTip(sum store.Summary) string {
	if sum.Running == 0 {
		if sum.Queued > 0 {
			return locales.TrayTooltipQueued(sum.Queued)
		}
		return "AMDL"
	}
	return locales.TrayTooltipDownloading(sum.Running, sum.TracksDone, sum.TracksTotal)
}

func (s *Shell) syncAwake(want bool) {
	switch {
	case want && s.awake == nil:
		s.awake = mygo.Power.KeepAwake(locales.TrayKeepAwakeReason(), false)
	case !want && s.awake != nil:
		s.awake()
		s.awake = nil
	}
}

// HasTray reports whether the tray icon exists, so closing the window can
// leave the app running in it.
func (s *Shell) HasTray() bool { return s.tray != nil }

// ClearNotifications dismisses active system notifications and drops any
// notifications still queued or in flight for delivery.
func (s *Shell) ClearNotifications() {
	s.notifyMu.Lock()
	closed := s.notifyClosed
	active := s.notifyActive
	s.notifyActive = false
	s.notifyPending = nil
	cancelInFlight := s.inFlightCancel
	s.notifyMu.Unlock()
	if cancelInFlight != nil {
		cancelInFlight()
	}
	if !closed && active && s.clearNotifications != nil && s.canNotify() {
		s.clearNotifications()
	}
}

// Close releases the power assertion, stops pending notifications, clears any
// active system notifications, and removes the tray icon.
func (s *Shell) Close() {
	s.syncAwake(false)
	active, stopped := s.stopNotifications()
	if !stopped {
		return
	}
	if s.offClick != nil {
		s.offClick()
		s.offClick = nil
	}
	if active && s.clearNotifications != nil && s.canNotify() {
		s.clearNotifications()
	}
	if s.destroyTray != nil {
		s.destroyTray()
		s.destroyTray = nil
		s.tray = nil
	}
}

// JobFinished shows a notification for a download that finished or failed.
// It implements store.Notifier. A record's next run replaces the one still
// shown for it, so a record downloaded again in a row shows once. On Windows,
// all download notifications share one ID so mygo reuses the permanent tray
// icon instead of spawning temporary tray icons.
func (s *Shell) JobFinished(j *store.Job) {
	if s.opts.Notify != nil && !s.opts.Notify() {
		return
	}
	if !s.canNotify() {
		return
	}
	title, body := notification(j)
	req := notifyRequest{
		opts: mygo.NotificationOptions{
			ID:    notificationID(s.goos, j),
			Title: title,
			Body:  body,
			Group: "downloads",
			Image: notificationIconForOS(s.goos),
		},
		jobID: j.ID,
	}
	s.enqueueNotification(req)
}

func (s *Shell) canNotify() bool {
	return s.notificationsSupported != nil && s.notificationsSupported()
}

func notificationID(goos string, j *store.Job) string {
	if goos == "windows" {
		return windowsDownloadNotificationID
	}
	return j.Target() + "/" + string(j.Status)
}

func (s *Shell) enqueueNotification(req notifyRequest) {
	s.notifyMu.Lock()
	if s.notifyClosed {
		s.notifyMu.Unlock()
		return
	}
	for i := range s.notifyPending {
		if s.notifyPending[i].opts.ID == req.opts.ID {
			copy(s.notifyPending[i:], s.notifyPending[i+1:])
			s.notifyPending[len(s.notifyPending)-1] = notifyRequest{}
			s.notifyPending = s.notifyPending[:len(s.notifyPending)-1]
			break
		}
	}
	if len(s.notifyPending) >= maxPendingNotifications {
		copy(s.notifyPending, s.notifyPending[1:])
		s.notifyPending[len(s.notifyPending)-1] = req
	} else {
		s.notifyPending = append(s.notifyPending, req)
	}
	if !s.notifyStarted {
		s.notifyStarted = true
		s.notifyCtx, s.notifyCancel = context.WithCancel(context.Background())
		s.notifyWake = make(chan struct{}, 1)
		s.notifyDone = make(chan struct{})
		go s.notifyLoop()
	}
	select {
	case s.notifyWake <- struct{}{}:
	default:
	}
	s.notifyMu.Unlock()
}

func (s *Shell) notifyLoop() {
	defer close(s.notifyDone)
	for {
		s.notifyMu.Lock()
		if s.notifyClosed {
			s.notifyPending = nil
			s.notifyMu.Unlock()
			return
		}
		if len(s.notifyPending) == 0 {
			wake := s.notifyWake
			ctx := s.notifyCtx
			s.notifyMu.Unlock()
			select {
			case <-wake:
			case <-ctx.Done():
				return
			}
			continue
		}
		req := s.notifyPending[0]
		copy(s.notifyPending, s.notifyPending[1:])
		s.notifyPending[len(s.notifyPending)-1] = notifyRequest{}
		s.notifyPending = s.notifyPending[:len(s.notifyPending)-1]
		s.recordClickJobLocked(req.opts.ID, req.jobID)
		reqCtx, reqCancel := context.WithCancel(s.notifyCtx)
		s.inFlightCancel = reqCancel
		s.notifyActive = true
		deliver := s.deliverNotification
		s.notifyMu.Unlock()

		if deliver != nil {
			if err := deliver(reqCtx, req); err != nil && !errors.Is(err, context.Canceled) {
				s.opts.Log.Info("notification not shown", "error", err)
			}
		}

		s.notifyMu.Lock()
		s.inFlightCancel = nil
		s.notifyMu.Unlock()
		reqCancel()
	}
}

func (s *Shell) stopNotifications() (hadActive, stopped bool) {
	s.notifyMu.Lock()
	if s.notifyClosed {
		s.notifyMu.Unlock()
		return false, false
	}
	s.notifyClosed = true
	hadActive = s.notifyActive || s.notifyStarted
	s.notifyActive = false
	s.notifyPending = nil
	clear(s.clickJobs)
	s.clickOrder = nil
	cancel := s.notifyCancel
	inFlightCancel := s.inFlightCancel
	done := s.notifyDone
	s.notifyMu.Unlock()

	if inFlightCancel != nil {
		inFlightCancel()
	}
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	return hadActive, true
}

func (s *Shell) recordClickJobLocked(notifID, jobID string) {
	if _, exists := s.clickJobs[notifID]; !exists {
		s.clickOrder = append(s.clickOrder, notifID)
		for len(s.clickOrder) > maxTrackedClickJobs {
			oldest := s.clickOrder[0]
			s.clickOrder[0] = ""
			s.clickOrder = s.clickOrder[1:]
			delete(s.clickJobs, oldest)
		}
	}
	s.clickJobs[notifID] = jobID
}

func (s *Shell) handleNotificationClick(notifID string) {
	s.notifyMu.Lock()
	jobID, ok := s.clickJobs[notifID]
	if ok {
		delete(s.clickJobs, notifID)
		for i, id := range s.clickOrder {
			if id == notifID {
				copy(s.clickOrder[i:], s.clickOrder[i+1:])
				s.clickOrder[len(s.clickOrder)-1] = ""
				s.clickOrder = s.clickOrder[:len(s.clickOrder)-1]
				break
			}
		}
	}
	s.notifyMu.Unlock()
	if !ok {
		return
	}
	if s.opts.OpenJob != nil {
		s.opts.OpenJob(jobID)
	}
	if s.closeNotification != nil {
		s.closeNotification(notifID)
	}
}

// notification writes a finished job's notification.
func notification(j *store.Job) (title, body string) {
	if j.Status == "failed" {
		reason := strings.TrimSpace(j.Error)
		if reason == "" {
			reason = locales.NotifyDownloadFailedFallback(j.FailedItems, j.TotalItems)
		}
		return locales.NotifyDownloadFailedTitle(), j.Name() + " — " + reason
	}
	if b := j.Bytes(); b > 0 {
		return locales.NotifyDownloadedTitleWithSize(j.TotalItems, format.Bytes(b)), j.Name() + " — " + j.By()
	}
	return locales.NotifyDownloadedTitle(j.TotalItems), j.Name() + " — " + j.By()
}
