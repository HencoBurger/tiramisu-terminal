package app

import "os/exec"

// Notify shows a desktop notification. Non-blocking; silently does nothing
// where there is no way to show one.
func (a *App) Notify(title, body string) error {
	return a.NotifyAction(title, body, nil)
}

// NotifyAction is Notify with something to do when the user clicks the
// notification: onClick (may be nil) runs on its own goroutine, at most once.
// Clicks are only heard where the notification goes out over the session bus
// (see notifyBus); the notify-send fallback shows the popup but can't report
// a click.
func (a *App) NotifyAction(title, body string, onClick func()) error {
	if notifyBus(title, body, onClick) {
		return nil
	}
	return notifySend(title, body)
}

// notifySend shows a notification via notify-send (libnotify), if installed.
func notifySend(title, body string) error {
	bin, err := exec.LookPath("notify-send")
	if err != nil {
		return nil
	}
	cmd := exec.Command(bin, "-a", "Tiramisu", title, body)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // reap
	return nil
}
