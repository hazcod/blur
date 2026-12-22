//go:build linux

package client

import (
	platformlinux "github.com/hazcod/blur/internal/platform/linux"
	"github.com/hazcod/blur/internal/reminders"
)

// newReminderPort returns the desktop notification port, the task IDs of
// reminders the person opens, and a function that stops what the port started.
func newReminderPort() (reminders.NotificationPort, <-chan string, func()) {
	port := platformlinux.NewNotifications()
	port.Start()
	return port, port.Opened(), port.Close
}
