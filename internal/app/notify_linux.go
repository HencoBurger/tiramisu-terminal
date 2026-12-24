//go:build linux

package app

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// Notifications go straight to the desktop's notification service
// (org.freedesktop.Notifications) rather than through notify-send, because
// that is the only way to hear the user click one: the service reports the
// click as an ActionInvoked signal carrying the notification's id.

const (
	notifyService = "org.freedesktop.Notifications"
	notifyPath    = "/org/freedesktop/Notifications"
	// notifyDefaultAction is the action a click on the notification itself
	// invokes (as opposed to a button on it).
	notifyDefaultAction = "default"
)

var notifier struct {
	mu     sync.Mutex
	conn   *dbus.Conn
	failed bool
	clicks map[uint32]func() // what to run when notification <id> is clicked
}

// notifyConn returns the bus connection notifications use, connecting and
// starting the click listener on first use. After a failure it stays off.
func notifyConn() *dbus.Conn {
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if notifier.failed || notifier.conn != nil {
		return notifier.conn
	}
	// A connection of its own: its signals are consumed by the listener below.
	conn, err := dbus.ConnectSessionBus()
	if err == nil {
		err = conn.AddMatchSignal(
			dbus.WithMatchObjectPath(notifyPath),
			dbus.WithMatchInterface(notifyService))
	}
	if err != nil {
		log.Printf("[notify] session bus unusable, falling back to notify-send: %v", err)
		if conn != nil {
			conn.Close()
		}
		notifier.failed = true
		return nil
	}
	notifier.conn = conn
	notifier.clicks = map[uint32]func(){}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	go notifyListen(signals)
	return conn
}

// notifyListen turns the service's signals into click callbacks.
func notifyListen(signals <-chan *dbus.Signal) {
	for sig := range signals {
		if len(sig.Body) == 0 {
			continue
		}
		id, ok := sig.Body[0].(uint32)
		if !ok {
			continue
		}
		switch sig.Name {
		case notifyService + ".ActionInvoked":
			if fn := takeNotifyClick(id); fn != nil {
				go fn()
			}
		case notifyService + ".NotificationClosed":
			// Closing follows a click as well; either way the id is done.
			takeNotifyClick(id)
		}
	}
}

func takeNotifyClick(id uint32) func() {
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	fn := notifier.clicks[id]
	delete(notifier.clicks, id)
	return fn
}

// notifyBus shows a notification through the notification service and
// remembers onClick for it. It reports false when the service can't be
// reached, so the caller can fall back.
func notifyBus(title, body string, onClick func()) bool {
	conn := notifyConn()
	if conn == nil {
		return false
	}
	actions := []string{}
	if onClick != nil {
		actions = []string{notifyDefaultAction, "Open"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Held across the call so a click can't arrive before its id is recorded.
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	var id uint32
	err := conn.Object(notifyService, notifyPath).CallWithContext(ctx, notifyService+".Notify", 0,
		"Tiramisu", uint32(0), "", title, body, actions, map[string]dbus.Variant{}, int32(-1)).Store(&id)
	if err != nil {
		log.Printf("[notify] %v", err)
		return false
	}
	if onClick != nil {
		notifier.clicks[id] = onClick
	}
	return true
}
