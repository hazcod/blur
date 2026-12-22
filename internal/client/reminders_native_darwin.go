//go:build darwin

package client

import (
	"github.com/hazcod/blur/internal/platform/darwin"
	"github.com/hazcod/blur/internal/reminders"
)

// newReminderPort returns the notification port, the task IDs of reminders
// the person opens, and a function that stops what the port started. The
// macOS port runs nothing of its own, so there is nothing to stop.
func newReminderPort() (reminders.NotificationPort, <-chan string, func()) {
	port := darwin.NewNotifications()
	_ = port.Prepare()
	return port, port.Opened(), func() {}
}
