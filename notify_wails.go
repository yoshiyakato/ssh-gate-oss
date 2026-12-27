//go:build !headless

package main

import (
	"context"
	"errors"
	"log"
	"sync"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// Only main.go and *_wails.go may import the Wails runtime (phase6 §2.2).
func init() { platformNotify = wailsNotify }

var (
	wailsNotifyOnce  sync.Once
	wailsNotifyInit  bool       // the service initialized and reports available
	wailsNotifyReady bool       // and the user allowed notifications
	wailsNotifyMu    sync.Mutex // the Wails notification calls are not documented as concurrent-safe
)

var errNotificationsUnavailable = errors.New("OS notifications are not available or not allowed")

// wailsNotify shows an OS notification (macOS Notification Center, Windows
// toast, Linux D-Bus). The service is initialized, and on macOS the user's
// permission asked, on first use. If permission was missing, it is checked
// again on later notices, so allowing it in the OS settings takes effect
// without restarting the app.
func wailsNotify(ctx context.Context, n pendingNotice) error {
	wailsNotifyMu.Lock()
	defer wailsNotifyMu.Unlock()
	wailsNotifyOnce.Do(func() {
		if err := wruntime.InitializeNotifications(ctx); err != nil {
			log.Printf("approval notification: initialization failed: %v", err)
			return
		}
		if !wruntime.IsNotificationAvailable(ctx) {
			log.Printf("approval notification: OS notifications are not available on this system")
			return
		}
		wailsNotifyInit = true
		ok, err := wruntime.CheckNotificationAuthorization(ctx)
		if err == nil && !ok {
			ok, err = wruntime.RequestNotificationAuthorization(ctx)
		}
		wailsNotifyReady = err == nil && ok
		if !wailsNotifyReady {
			log.Printf("approval notification: not allowed (err=%v); checked again on the next notice", err)
		}
	})
	if wailsNotifyInit && !wailsNotifyReady {
		ok, err := wruntime.CheckNotificationAuthorization(ctx)
		wailsNotifyReady = err == nil && ok
	}
	if !wailsNotifyReady {
		return errNotificationsUnavailable
	}
	return wruntime.SendNotification(ctx, wruntime.NotificationOptions{
		// Subtitle is not shown on Windows: the headline goes in the title.
		ID:    n.RequestID,
		Title: "承認待ち: " + ellipsize(n.headline(), 80),
		Body:  n.body(),
	})
}
